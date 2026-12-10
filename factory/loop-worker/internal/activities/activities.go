// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package activities holds every side effect: GitHub reads and writes through the in-process client,
// real agent launches, the host's lease table, and command steps in a branch-keyed workspace.
package activities

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/temporal"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/events"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/launcher"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/lease"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/telemetry"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// A is the activity set. One per service instance (one per stand-in host).
type A struct {
	Cfg      *config.Config
	GH       *ghclient.Client
	Reviews  *ghclient.Client // the reviews App: posts the model review run's review; nil = comment as the spike App
	Auto     *ghclient.Client // the tier 0 approver App: wired, used only for a mechanical tier 0 PR (none yet)
	Leases   *lease.Table
	Launcher launcher.Launcher
	TC       client.Client
	Bus      *events.Bus
	CapMax   int
}

func nonRetryable(kind, msg string) error {
	return temporal.NewNonRetryableApplicationError(msg, kind, nil)
}

// ---------- GitHub reads and writes (queue loops-github) ----------

func (a *A) ReadPR(ctx context.Context, repo string, n int) (wf.PRState, error) {
	a.GH.Fresh()
	p, err := a.GH.GetPR(ctx, repo, n)
	if err != nil {
		return wf.PRState{}, err
	}
	st := wf.PRState{
		Number: n, Open: p.State == "open", Merged: p.Merged, Draft: p.Draft, HeadSHA: p.HeadSHA, HeadRef: p.HeadRef,
		BaseRef: p.BaseRef, MergeableState: p.MergeableState, ReviewDecision: p.ReviewDecision, InQueue: p.MergeQueueEntry != nil,
		MergeSHA: p.MergeSHA, Issue: closedIssue(p.Body),
	}
	if !st.Open {
		return st, nil
	}
	ch, err := a.GH.ChecksForSHA(ctx, repo, p.HeadSHA)
	if err != nil {
		return st, err
	}
	st.CI = ch.Conclusion
	if st.CI == "failure" {
		var names []string
		for _, r := range ch.Runs {
			if r.Status == "completed" && r.Conclusion != "success" && r.Conclusion != "skipped" && r.Conclusion != "neutral" {
				names = append(names, r.Name+": "+r.Conclusion)
			}
		}
		st.FailedSummary = strings.Join(names, "\n") + "\n" + a.failureText(ctx, repo, p.HeadSHA)
	}
	revs, err := a.GH.Reviews(ctx, repo, n)
	if err != nil {
		return st, err
	}
	latest := map[string]ghclient.Review{}
	for _, r := range revs {
		if r.State == "APPROVED" || r.State == "CHANGES_REQUESTED" || r.State == "DISMISSED" {
			latest[r.User] = r
		}
	}
	for _, r := range latest {
		if r.CommitID == p.HeadSHA {
			st.ApprovedAtHead = st.ApprovedAtHead || r.State == "APPROVED"
			st.BlockedAtHead = st.BlockedAtHead || r.State == "CHANGES_REQUESTED"
		}
	}
	return st, nil
}

var closesRe = regexp.MustCompile(`(?i)\brefs?\s+#(\d+)`)

// closedIssue is the issue a PR body references ("Refs #N"; a closing keyword would make GitHub close it at merge), or 0.
func closedIssue(body string) int {
	m := closesRe.FindStringSubmatch(body)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// CloseIssue closes an issue as completed. Closing a closed issue is a no-op, so a retry is safe.
func (a *A) CloseIssue(ctx context.Context, repo string, n int) error {
	_, err := a.GH.REST(ctx, "PATCH", fmt.Sprintf("/repos/%s/issues/%d", repo, n), map[string]any{"state": "closed", "state_reason": "completed"})
	return err
}

// maxReviewBrief bounds the review text that goes into a fix brief.
const maxReviewBrief = 6000

// ReadReview returns the body of the latest CHANGES_REQUESTED review at head, cut to maxReviewBrief
// characters. A run has no GitHub access, so the brief has to carry the text.
func (a *A) ReadReview(ctx context.Context, repo string, n int, head string) (string, error) {
	revs, err := a.GH.Reviews(ctx, repo, n)
	if err != nil {
		return "", err
	}
	return latestReviewBody(revs, head), nil
}

// ReconcileReview reads the PR's reviews and reports the latest approval or change request at head. It is the
// source-of-truth read a review wait falls back on when its signal never arrived.
func (a *A) ReconcileReview(ctx context.Context, repo string, n int, head string) (wf.ReviewReconcile, error) {
	revs, err := a.GH.Reviews(ctx, repo, n)
	if err != nil {
		return wf.ReviewReconcile{}, err
	}
	return reconcileReview(revs, head), nil
}

func reconcileReview(revs []ghclient.Review, head string) wf.ReviewReconcile {
	out := wf.ReviewReconcile{Seen: fmt.Sprintf("%d reviews, none verdict-bearing at %s", len(revs), head)}
	for i := len(revs) - 1; i >= 0; i-- {
		r := revs[i]
		if r.CommitID != head {
			continue
		}
		switch r.State {
		case "APPROVED":
			out.Verdict = wf.VerdictApprove
		case "CHANGES_REQUESTED":
			out.Verdict = wf.VerdictRequestChanges
		default:
			continue
		}
		out.Found, out.ReviewID, out.Note = true, r.ID, r.Body
		out.Seen = fmt.Sprintf("review %d (%s) at %s", r.ID, r.State, head)
		return out
	}
	return out
}

func latestReviewBody(revs []ghclient.Review, head string) string {
	for i := len(revs) - 1; i >= 0; i-- {
		if r := revs[i]; r.State == "CHANGES_REQUESTED" && r.CommitID == head && strings.TrimSpace(r.Body) != "" {
			if rs := []rune(r.Body); len(rs) > maxReviewBrief {
				return string(rs[:maxReviewBrief])
			}
			return r.Body
		}
	}
	return ""
}

// failureText pulls the output summary of failed check runs. It is advisory text for the fix brief.
func (a *A) failureText(ctx context.Context, repo, sha string) string {
	v, err := a.GH.REST(ctx, "GET", "/repos/"+repo+"/commits/"+sha+"/check-runs?per_page=100", nil)
	m, _ := v.(map[string]any)
	if err != nil || m == nil {
		return ""
	}
	var b strings.Builder
	runs, _ := m["check_runs"].([]any)
	for _, r := range runs {
		rm, _ := r.(map[string]any)
		if c, _ := rm["conclusion"].(string); c == "failure" {
			if out, _ := rm["output"].(map[string]any); out != nil {
				t, _ := out["title"].(string)
				s, _ := out["summary"].(string)
				fmt.Fprintf(&b, "%s: %s %s\n", rm["name"], t, s)
			}
			// An Actions job leaves its title and summary empty; the message is in the annotations.
			if id, ok := rm["id"].(float64); ok {
				av, aerr := a.GH.REST(ctx, "GET", fmt.Sprintf("/repos/%s/check-runs/%d/annotations?per_page=50", repo, int64(id)), nil)
				if as, _ := av.([]any); aerr == nil {
					for _, x := range as {
						am, _ := x.(map[string]any)
						msg, _ := am["message"].(string)
						path, _ := am["path"].(string)
						fmt.Fprintf(&b, "  %s %s\n", path, msg)
					}
				}
			}
		}
	}
	return b.String()
}

func (a *A) ReadIssue(ctx context.Context, repo string, n int) (wf.IssueInfo, error) {
	var out wf.IssueInfo
	a.GH.Fresh() // Intake asks again after a wait; a memo would hide an unlabel
	v, err := a.GH.REST(ctx, "GET", fmt.Sprintf("/repos/%s/issues/%d", repo, n), nil)
	if m, ok := v.(map[string]any); ok && err == nil {
		out.Title, _ = m["title"].(string)
		out.Body, _ = m["body"].(string)
		st, _ := m["state"].(string)
		out.Open = st == "open"
		ls, _ := m["labels"].([]any)
		for _, l := range ls {
			if lm, _ := l.(map[string]any); lm != nil {
				if name, _ := lm["name"].(string); name != "" {
					out.Labels = append(out.Labels, name)
				}
			}
		}
	}
	out.Load = loadIssue(out.Labels)
	return out, err
}

// loadIssue is true only when load mode is switched on (SPIKE_LOAD=1) and the issue carries the load label.
func loadIssue(labels []string) bool {
	return os.Getenv("SPIKE_LOAD") == "1" && slices.Contains(labels, wf.LabelLoad)
}

// OpenPR makes the PR for an agent branch ready: it opens one, or takes over the one the host's wrapper
// already opened as a rescue draft (new title and body, draft flag off). A branch that never reached origin is an error.
func (a *A) OpenPR(ctx context.Context, repo, branch, title, body string) (int, error) {
	if _, err := a.GH.GetBranchSHA(ctx, repo, branch); err != nil {
		return 0, fmt.Errorf("branch %s is not on origin: %w", branch, err)
	}
	v, err := a.GH.REST(ctx, "GET", "/repos/"+repo+"/pulls?state=open&head="+strings.Split(repo, "/")[0]+":"+branch, nil)
	if err != nil {
		return 0, err
	}
	if l, _ := v.([]any); len(l) > 0 {
		m, _ := l[0].(map[string]any)
		n, _ := m["number"].(float64)
		if _, err := a.GH.REST(ctx, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repo, int(n)), map[string]any{"title": title, "body": body}); err != nil {
			return 0, err
		}
		if d, _ := m["draft"].(bool); d {
			id, _ := m["node_id"].(string)
			if _, err := a.GH.GraphQL(ctx, `mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){pullRequest{number}}}`, map[string]any{"id": id}); err != nil {
				return 0, err
			}
		}
		return int(n), nil
	}
	v, err = a.GH.REST(ctx, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": title, "head": branch, "base": "main", "body": body})
	if err != nil {
		return 0, err
	}
	m, _ := v.(map[string]any)
	n, _ := m["number"].(float64)
	return int(n), nil
}

func (a *A) MergePR(ctx context.Context, repo string, n int, head string) (string, error) {
	ctx, span := telemetry.Tracer().Start(ctx, "merge", trace.WithAttributes(telemetry.Keys{Repo: repo, PR: n, Head: head}.Attrs()...))
	defer span.End()
	e, err := a.GH.EnqueuePR(ctx, repo, n, head)
	if err != nil {
		return "", err
	}
	if e == nil {
		return "enqueued", nil
	}
	return e.State, nil
}

// PostReview posts an agent review run's verdict on the PR as a review at the head SHA, as the reviews
// App: APPROVE on GO, REQUEST_CHANGES on BLOCK, COMMENT for anything else. The reviews App is not the PR's
// author, so GitHub accepts its approval and the ruleset's one required approval is met (F22). Without a
// reviews App the spike App can only comment.
func (a *A) PostReview(ctx context.Context, repo string, n int, head, verdict, note string) error {
	line, event := "VERDICT: NONE", "COMMENT"
	switch verdict {
	case wf.VerdictApprove:
		line, event = "VERDICT: GO", "APPROVE"
	case wf.VerdictRequestChanges:
		line, event = "VERDICT: BLOCK", "REQUEST_CHANGES"
	}
	gh := a.Reviews
	if gh == nil {
		gh, event = a.GH, "COMMENT"
	}
	if len(note) > 20000 {
		note = note[:20000]
	}
	_, err := gh.REST(ctx, "POST", fmt.Sprintf("/repos/%s/pulls/%d/reviews", repo, n),
		map[string]any{"commit_id": head, "event": event, "body": line + "\n\n" + note})
	return err
}

func (a *A) Comment(ctx context.Context, repo string, n int, body string) error {
	_, err := a.GH.CreateIssueComment(ctx, repo, n, body)
	return err
}

// RecordApplied writes the proof that a workflow applied a delivery, once.
func (a *A) RecordApplied(_ context.Context, delivery, workflowID string) error {
	return a.Bus.MarkApplied(workflowID, delivery)
}

// SignalPR is the repo router's fan-out: a PR event goes to its PR; a repo-level event with no PR goes to
// every open agent PR. The delivery ID is the same everywhere, so each workflow dedupes it.
func (a *A) SignalPR(ctx context.Context, ev wf.Event) (int, error) {
	targets := []int{}
	var extra []string // workflow IDs of merged PRs waiting on main
	if ev.PR > 0 {
		targets = append(targets, ev.PR)
	} else {
		prs, err := a.GH.ListOpenPRs(ctx, ev.Repo)
		if err != nil {
			return 0, err
		}
		for _, p := range prs {
			// A push moves one branch: only the PRs based on it can have changed mergeability.
			if ev.Event == "push" && p.BaseRef != ev.Branch {
				continue
			}
			if strings.HasPrefix(p.HeadRef, "agent/") {
				targets = append(targets, p.Number)
			}
		}
		// A merged PR waiting for main's runs is no longer open; it still needs these events.
		q := fmt.Sprintf("%s = %q AND %s = %q AND %s = %q AND ExecutionStatus = \"Running\"",
			wf.SARepo, ev.Repo, wf.SALoop, "pr", wf.SAStage, "main")
		resp, err := a.TC.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{Query: q})
		if err != nil {
			return 0, err
		}
		for _, e := range resp.GetExecutions() {
			extra = append(extra, e.GetExecution().GetWorkflowId())
		}
	}
	ids := extra
	for _, n := range targets {
		ids = append(ids, workflows.PRID(ev.Repo, n))
	}
	for _, id := range ids {
		err := a.TC.SignalWorkflow(ctx, id, "", wf.SigEvent, ev)
		// NotFound covers both a missing workflow and one that already completed
		// ("workflow execution already completed"): nothing to deliver, so no retry.
		var nf *serviceerror.NotFound
		if err != nil && !errors.As(err, &nf) {
			return 0, err
		}
	}
	return len(ids), nil
}

// SignalLifeMeta tells the PR workflow of a just-opened PR which issue it came from and when that issue became
// Ready. It signal-with-starts, because the pull_request webhook that starts the PR workflow may arrive later.
func (a *A) SignalLifeMeta(ctx context.Context, in workflows.BuildInput, pr int, m workflows.LifeMeta) error {
	id := workflows.PRID(in.Repo, pr)
	_, err := a.TC.SignalWithStartWorkflow(ctx, id, workflows.SigLifeMeta, m, client.StartWorkflowOptions{
		ID: id, TaskQueue: "loops",
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, workflows.PR, workflows.PRInput{Repo: in.Repo, PR: pr, T: in.T, Hosts: in.Hosts, Class: in.Class, Load: in.Load})
	return err
}

// ---------- the cap singleton ----------

func (a *A) ReserveCap(ctx context.Context, repo, key string) (wf.ReserveReply, error) {
	id := workflows.CapID(repo)
	if _, err := a.TC.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID: id, TaskQueue: "loops", WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
	}, workflows.Cap, workflows.CapInput{Repo: repo, Max: a.CapMax, Sweep: a.Cfg.T.Liveness}); err != nil {
		return wf.ReserveReply{}, err
	}
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				activity.RecordHeartbeat(ctx, "waiting for a cap slot")
			}
		}
	}()
	h, err := a.TC.UpdateWorkflow(ctx, client.UpdateWorkflowOptions{
		WorkflowID: id, UpdateID: "reserve-" + key, UpdateName: wf.UpdReserve, Args: []any{wf.ReserveRequest{Key: key}},
		WaitForStage: client.WorkflowUpdateStageCompleted,
	})
	if err != nil {
		return wf.ReserveReply{}, err
	}
	var out wf.ReserveReply
	err = h.Get(ctx, &out)
	return out, err
}

func (a *A) ReleaseCap(ctx context.Context, repo, key string) error {
	return a.TC.SignalWorkflow(ctx, workflows.CapID(repo), "", wf.SigReleaseSlot, key)
}

// ---------- placement and the host's lease table ----------

// PlaceRun picks the stand-in host whose claim queue to try first: the preferred one if named, otherwise
// the freshest admitting host with the fewest leases. It returns "" when nothing is known.
func (a *A) PlaceRun(_ context.Context, prefer string, lost []string) (string, error) {
	if prefer != "" {
		return prefer, nil
	}
	best, bestLeases := "", 1<<30
	for _, w := range a.Bus.Workers() {
		if time.Since(w.At) > 30*time.Second || !w.Admitting || w.Host == "" || contains(lost, w.Host) {
			continue
		}
		if w.Leases < bestLeases {
			best, bestLeases = w.Host, w.Leases
		}
	}
	return best, nil
}

// ClaimHost is the gated activity. Its worker only polls while the table would admit, and Claim tests the
// gate again under the file lock. A denial is host_busy, which the run child answers with the class queue.
func (a *A) ClaimHost(_ context.Context, req wf.ClaimRequest) (wf.ClaimReply, error) {
	if _, err := a.Leases.Claim(req.Key, req.Branch); err != nil {
		var d *lease.Denial
		if errors.As(err, &d) {
			return wf.ClaimReply{}, nonRetryable("host_busy", d.Error())
		}
		return wf.ClaimReply{}, err
	}
	return wf.ClaimReply{Host: a.Cfg.Host}, nil
}

func (a *A) ReleaseHost(_ context.Context, key string) error { return a.Leases.Free(key, false) }

func (a *A) confirm(key string) error {
	if err := a.Leases.Confirm(key); err != nil {
		if errors.Is(err, lease.ErrLeaseExpired) {
			return nonRetryable("lease_expired", "lease_expired: this host has no lease for "+key)
		}
		return err
	}
	return nil
}

// ---------- agent runs ----------

var exitRE = regexp.MustCompile(`^(\d+)`)

func hostOrder(hosts []string, key string) []string {
	if len(hosts) < 2 {
		return hosts
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	off := int(h.Sum32()) % len(hosts)
	return append(append([]string{}, hosts[off:]...), hosts[:off]...)
}

// LoadModel is the model every run uses in load mode, whatever its profile.
const LoadModel = "claude-haiku-5-5"

// RunHarness is start-or-attach. The launch name is stable per run key, so a retry after a worker kill
// finds the run that is already going and waits for it, instead of launching a second one.
func (a *A) RunHarness(ctx context.Context, req wf.HarnessRequest) (wf.HarnessReply, error) {
	if err := a.confirm(req.Key); err != nil {
		return wf.HarnessReply{}, err
	}
	rep := wf.HarnessReply{Name: req.Name, Branch: req.Branch}
	// The agent run is its own trace, linked to the step that launched it (this activity's span) and carried into
	// the run as SPIKE_TRACEPARENT, so the run's API calls as its identity join it. The root span ends with the run.
	keys := telemetry.ParseWorkflowID("run/" + req.Key)
	keys.Run = req.Name
	runCtx, runSpan := telemetry.Tracer().Start(ctx, "agent.run", trace.WithNewRoot(),
		trace.WithLinks(trace.Link{SpanContext: trace.SpanContextFromContext(ctx), Attributes: []attribute.KeyValue{attribute.String("link.kind", "launched_by")}}),
		trace.WithAttributes(append(keys.Attrs(), attribute.String("agent.profile", string(req.Profile)))...))
	defer runSpan.End()
	_, launchSpan := telemetry.Tracer().Start(ctx, "launch", trace.WithAttributes(keys.Attrs()...))
	launchSpan.SetAttributes(attribute.String("agent.run_trace", trace.SpanContextFromContext(runCtx).TraceID().String()))
	defer launchSpan.End()
	st, _ := a.Launcher.Status(ctx, req.Name)
	if !st.Known {
		spec := launcher.Spec{Name: req.Name, Repo: req.Repo, RunKey: req.Key, Reason: "spike: " + req.Key, Traceparent: telemetry.Inject(runCtx), Brief: brief(req), Harness: "claude", Effort: "medium"}
		spec.Load = req.Load
		switch req.Profile {
		case wf.ProfileReview:
			// Never the maker's model: the maker is Sonnet, the reviewer is Opus, and the account is picked per run.
			spec.Model, spec.Profile, spec.Ref = "claude-opus-5-5", "review", req.Branch
		case wf.ProfileSizing:
			// Sizing review: another model family than the maker's (Sonnet), single-shot, read-only.
			spec.Model, spec.Profile, spec.Ref = "claude-opus-5-5", launcher.ProfileSizing, req.Branch
		case wf.ProfileFix:
			spec.Model, spec.Profile, spec.StartRef = "claude-sonnet-5-5", "build", "refs/heads/"+req.Branch
		default:
			spec.Model, spec.Profile = "claude-sonnet-5-5", "build"
		}
		if req.Load {
			spec.Model = LoadModel
		}
		var last error
		for _, h := range hostOrder(a.Cfg.AgentHosts, req.Key) {
			spec.Host = h
			last = a.Launcher.Launch(ctx, spec)
			if last == nil {
				break
			}
			if !errors.Is(last, launcher.ErrRefused) {
				break
			}
		}
		if last != nil {
			rep.LaunchError = last.Error()
			switch {
			case errors.Is(last, launcher.ErrRefused):
				// K: wait the refusal window and ask again; the retry policy does that.
				return rep, temporal.NewApplicationErrorWithOptions("every agent host refused: "+last.Error(), wf.ErrAllHostsRefused,
					temporal.ApplicationErrorOptions{NextRetryDelay: 30 * time.Second})
			case errors.Is(last, launcher.ErrRejected):
				// F17: a request that cannot launch fails fast, with its message, and is never retried.
				return rep, temporal.NewNonRetryableApplicationError(last.Error(), wf.ErrLaunchRefused, nil)
			default:
				return rep, last
			}
		}
	}
	rep.Launched = true
	launchSpan.End()
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for {
		st, err := a.Launcher.Status(ctx, req.Name)
		if err == nil && st.Known {
			activity.RecordHeartbeat(ctx, st.Phase)
			if st.Phase == "ended" {
				rep.Host, rep.Raw, rep.Quota, rep.Account = st.Host, st.Raw, st.Quota, st.Account
				if m := exitRE.FindString(st.ExitCode); m != "" {
					rep.ExitCode = m
				}
				if req.Profile == wf.ProfileBuild {
					rep.Branch = "agent/" + req.Name
				}
				if req.Profile == wf.ProfileSizing {
					if lg, ok := a.Launcher.(interface{ Log(string) (string, error) }); ok {
						rep.Answer, _ = lg.Log(req.Name)
					}
				}
				return rep, nil
			}
		}
		select {
		case <-ctx.Done():
			kctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if errors.Is(ctx.Err(), context.Canceled) {
				_ = a.Launcher.Kill(kctx, req.Name)
			}
			return rep, ctx.Err()
		case <-tick.C:
		}
	}
}

func brief(r wf.HarnessRequest) string {
	if r.Profile == wf.ProfileSizing {
		return r.Brief // the sizing brief is whole: it changes nothing and publishes nothing
	}
	var b strings.Builder
	fmt.Fprintf(&b, "You work in the public repository %s, a throwaway design spike. Read docs/standards/README.md first.\n", r.Repo)
	b.WriteString("Rules: add an SPDX header to every new source file; do not edit .github/, tools/, MODULE.bazel, .bazelrc, .bazelversion or mise.toml; keep the change small; never commit MODULE.bazel.lock or other build output; make every commit subject a Conventional Commit header of at most 64 characters, for example `feat(slug): add MakeN` (types: feat, fix, docs, test, chore, ci); run `bazel test //...` if it is available. Do not push, open or merge a pull request, and do not call any GitHub tool: commit on the branch you are on; the service publishes it.\n\n")
	switch r.Profile {
	case wf.ProfileReview:
		base := r.Base
		if base == "" {
			base = "main"
		}
		fmt.Fprintf(&b, "Review pull request #%d (branch %s). You did not write it. The checkout is that branch, read-only for you. Read the diff against origin/%s, check it does what its description says, builds, and has tests. Do not edit or commit anything.\n", r.PR, r.Branch, base)
		if r.Brief != "" {
			b.WriteString(r.Brief + "\n")
		}
		b.WriteString("Report to the service with the `spike` command (it needs no setup): run `spike progress \"reviewing\"` when you start, and when you have decided run `spike verdict approve --note TEXT` (GO) or `spike verdict request-changes --note TEXT` (BLOCK). TEXT is your review: a Summary, then Findings if any, then what you verified. The verdict ends your run, so send it last, then run `spike next` and do what it says.\n")
	case wf.ProfileFix:
		fmt.Fprintf(&b, "Fix the pull request on branch %s. %s\nCommit the fix on the branch you are on. Run `spike progress \"fixing\"` when you start and `spike signal fix-pushed` when you have committed, then `spike next`.\n", r.Branch, r.Brief)
	default:
		b.WriteString(r.Brief + "\nCommit your work on the branch you are on.\n")
	}
	return b.String()
}

// ---------- command steps in a branch-keyed workspace ----------

func slug(branch string) string { return strings.NewReplacer("/", "__", ":", "_").Replace(branch) }

func (a *A) wsDir(branch string) string {
	return filepath.Join(a.Cfg.StateDir, "ws", a.Cfg.Host, slug(branch))
}

func (a *A) gitEnv(ctx context.Context) ([]string, error) {
	tok, err := a.GH.Token(ctx)
	if err != nil {
		return nil, err
	}
	hdr := "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
	return append(os.Environ(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_0="+hdr,
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null"), nil
}

func (a *A) git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// EnsureWorkspace makes the branch's workspace on this host from origin. The workspace is keyed by the
// branch, and it exists before any PR does. It returns whether it had to be built here.
func (a *A) EnsureWorkspace(ctx context.Context, repo, branch string) (dir string, rebuilt bool, head string, err error) {
	env, err := a.gitEnv(ctx)
	if err != nil {
		return "", false, "", err
	}
	dir = a.wsDir(branch)
	if _, e := os.Stat(filepath.Join(dir, ".git")); e != nil {
		rebuilt = true
		if err = os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return
		}
		if out, e := a.git(ctx, "", env, "clone", "--quiet", "--branch", branch, "https://github.com/"+repo+".git", dir); e != nil {
			_ = os.RemoveAll(dir)
			return "", false, "", fmt.Errorf("clone %s: %s", branch, out)
		}
	} else if out, e := a.git(ctx, dir, env, "fetch", "--quiet", "origin"); e != nil {
		return "", false, "", fmt.Errorf("fetch: %s", out)
	}
	if out, e := a.git(ctx, dir, env, "checkout", "--quiet", "-B", branch, "origin/"+branch); e != nil {
		return "", false, "", fmt.Errorf("checkout: %s", out)
	}
	head, _ = a.git(ctx, dir, env, "rev-parse", "HEAD")
	return
}

// RunStep runs a command profile on this host, under a detached supervisor so that a restarted worker
// attaches to the step that is running (or reads the exit file of one that finished) rather than starting
// it again.
func (a *A) RunStep(ctx context.Context, req wf.StepRequest) (wf.StepReply, error) {
	if err := a.confirm(req.Key); err != nil {
		return wf.StepReply{}, err
	}
	rep := wf.StepReply{Host: a.Cfg.Host}
	dir, rebuilt, head, err := a.EnsureWorkspace(ctx, req.Repo, req.Branch)
	if err != nil {
		return rep, err
	}
	rep.Rebuilt, rep.Head = rebuilt, head
	stepDir := filepath.Join(a.Cfg.StateDir, "steps", a.Cfg.Host, slug(req.Key))
	if err := os.MkdirAll(stepDir, 0o755); err != nil {
		return rep, err
	}
	exitFile, outFile, pidFile := filepath.Join(stepDir, "exit"), filepath.Join(stepDir, "out"), filepath.Join(stepDir, "pid")
	if _, err := os.Stat(pidFile); err != nil { // not started yet on this host
		var script string
		switch req.Kind {
		case string(wf.ProfileProbe):
			script = fmt.Sprintf("sleep %d; echo probe done on %s", int(req.Sleep.Seconds()), a.Cfg.Host)
		case string(wf.ProfileBaseMerge):
			script = baseMerge(a.Cfg.GitleaksPath, req.Branch)
		default:
			return rep, nonRetryable("bad_profile", "unknown step "+req.Kind)
		}
		env, err := a.gitEnv(ctx)
		if err != nil {
			return rep, err
		}
		sh := fmt.Sprintf("(%s) >%q 2>&1; echo $? >%q", script, outFile, exitFile)
		cmd := exec.Command("sh", "-c", sh)
		cmd.Dir, cmd.Env = dir, env
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return rep, err
		}
		_ = os.WriteFile(pidFile, []byte(fmt.Sprint(cmd.Process.Pid)), 0o644)
		_ = a.Leases.SetPid(req.Key, cmd.Process.Pid)
		go func() { _ = cmd.Wait() }()
	}
	for {
		if b, err := os.ReadFile(exitFile); err == nil {
			out, _ := os.ReadFile(outFile)
			rep.Output = strings.TrimSpace(string(out))
			if strings.TrimSpace(string(b)) != "0" {
				return rep, nonRetryable("step_failed", "step failed: "+tail(rep.Output))
			}
			if req.Kind == string(wf.ProfileBaseMerge) {
				rep.Head, _ = a.git(ctx, dir, os.Environ(), "rev-parse", "HEAD")
			}
			return rep, nil
		}
		activity.RecordHeartbeat(ctx, "step running")
		select {
		case <-ctx.Done():
			return rep, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

func tail(s string) string {
	if len(s) > 400 {
		return s[len(s)-400:]
	}
	return s
}

// baseMerge merges origin/main into the branch, scans what it adds, and pushes. A conflict aborts the
// merge and fails the step; the PR workflow then asks an agent to resolve it.
func baseMerge(gitleaks, branch string) string {
	return strings.Join([]string{
		"set -e",
		"git -c user.name=spike-bot -c user.email=spike-bot@users.noreply.github.com merge --no-edit origin/main -m 'Merge main into " + branch + "' || { git merge --abort; echo conflict; exit 3; }",
		gitleaks + " git --no-banner --redact --log-opts=origin/" + branch + "..HEAD .",
		"git push origin HEAD:refs/heads/" + branch,
	}, "; ")
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// ---------- intake and liveness ----------

// EnsureAdmission starts the repo's Admission workflow if it is not running.
func (a *A) EnsureAdmission(ctx context.Context, repo string, max int) error {
	_, err := a.TC.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID: workflows.AdmitID(repo), TaskQueue: "loops", WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
	}, workflows.Admission, workflows.AdmitInput{Repo: repo, Max: max, Sweep: a.Cfg.T.Liveness})
	return err
}

// running reports whether a workflow execution is still running. A workflow Temporal does not know is not.
func (a *A) running(ctx context.Context, id string) (bool, error) {
	d, err := a.TC.DescribeWorkflowExecution(ctx, id, "")
	if err != nil {
		var nf *serviceerror.NotFound
		if errors.As(err, &nf) {
			return false, nil
		}
		return false, err
	}
	return d.WorkflowExecutionInfo.Status == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING, nil
}

// AliveWorkflows returns those of the given workflow IDs that are running. An error means "cannot tell".
func (a *A) AliveWorkflows(ctx context.Context, ids []string) ([]string, error) {
	var out []string
	for _, id := range ids {
		ok, err := a.running(ctx, id)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, id)
		}
	}
	return out, nil
}

// ReapDeadLeases frees this host's leases whose run workflow is no longer running (F24). A lease younger than
// grace is left alone, and a quarantined one stays: its process may still be alive. It returns the keys freed.
func (a *A) ReapDeadLeases(ctx context.Context, grace time.Duration) []string {
	var freed []string
	for _, l := range a.Leases.Keys() {
		if l.State == lease.Quarantined || time.Since(l.Taken) < grace {
			continue
		}
		ok, err := a.running(ctx, workflows.RunID(l.RunKey))
		if err != nil || ok {
			continue
		}
		if a.Leases.Free(l.RunKey, false) == nil {
			telemetry.Count(ctx, "spike_lease_leak_total", "repo", a.Cfg.Repo)
			freed = append(freed, l.RunKey)
		}
	}
	return freed
}
