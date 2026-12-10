// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package workflows is P's tree: the PR parent, the build picker, the run child, the cap singleton and
// the repo router. Everything here is deterministic; all I/O is in activities, reached by name.
package workflows

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// IDs, as P writes them.
func PRID(repo string, n int) string { return fmt.Sprintf("pr/%s/%d", repo, n) }
func RunID(key string) string        { return "run/" + key }
func BuildID(repo string, issue int, k int) string {
	return fmt.Sprintf("build/%s/%d/%d", repo, issue, k)
}
func CapID(repo string) string    { return "cap/" + repo }
func RouterID(repo string) string { return "repo/" + repo }

// LaunchName is the agent run's launch name: short, stable per run key.
func LaunchName(key string) string {
	h := sha256.Sum256([]byte(key))
	return "spike-" + hex.EncodeToString(h[:])[:10]
}

// Classes of queue the workflows route to.
type Queues struct {
	Loops, Class string
}

// Input of the long-lived workflows. T carries the timeouts so replays see the same values.
type PRInput struct {
	Repo     string
	PR       int
	T        config.Timeouts
	Hosts    []string
	Class    string
	Seen     []string // delivery IDs already applied, carried across continue-as-new
	Fixes    int
	Bases    int
	Reviews  int
	Requeues int
	Life     LifeState      // carried across continue-as-new
	Layer    *wf.StackState // the stack binding, carried across continue-as-new
	Permit   wf.MergePermit
	Load     bool // load mode: every run this PR starts carries it
}

type BuildInput struct {
	Repo    string
	Issue   int
	Title   string
	Body    string
	Attempt int
	T       config.Timeouts
	Hosts   []string
	Class   string
	Load    bool  // load mode (from the issue read at admission)
	ReadyMs int64 // when the issue became Ready (Intake start), for the lifecycle report
}

type PRView struct {
	Stage    string
	Head     string
	Fixes    int
	Bases    int
	Reviews  int
	Requeues int // merge-queue ejections for failed checks handled since the head last changed
	Applied  []string
	Children []string
	Agent    []wf.AgentSignal // the last maxAgent reports from agent runs
	// Verdicts maps a run key to the verdict kind its agent reported; Active is the run the workflow waits on.
	Verdicts map[string]string
	Active   string
	// Reactions is the log of what agent reports changed (a verdict ending a review, a launch not counted...).
	Reactions   []string
	Runs        int    // agent runs started by this incarnation; names run keys so an uncounted run never reuses a key
	QuotaEvents int    // review runs that ended on a provider usage limit; not spent rounds (F18)
	Unlaunched  int    // runs that never launched; not spent fixes (F17)
	LastError   string // the last launch refusal or parking message
	// Merge is the last local mergeability check, run after a push to the base branch.
	Merge *wf.MergeCheck
	// Main is the decision recorded for each failed job of main's CI after the merge, for the UI.
	Main []MainDecision
	// MainSHA is the merge commit whose CI the workflow watches after the merge.
	MainSHA string
	// Life is the lifecycle timestamps (workflow.Now at each transition).
	Life LifeState
	// Stack: the binding, the permit, and the registration P read for its head branch.
	Layer        *wf.StackState `json:",omitempty"`
	Permit       wf.MergePermit
	Registration wf.Registration
}

// MainDecision is what the workflow decided for one failed job of main's CI, and why.
type MainDecision struct {
	SHA      string
	Job      string
	Class    string
	Decision string // rerun, attach, fix or none
	Reason   string
}

const (
	quotaRetry     = 2 * time.Minute
	maxQuotaEvents = 5
	maxUnlaunched  = 10
	maxRequeues    = 3 // merge-group failures handled before the PR goes to an operator
)

// ejectedForChecks reports whether a dequeued reason says the merge group's checks failed. The exact value GitHub
// sends has not been checked against a captured payload, so this accepts the enum spelling (CI_FAILURE) and the
// prose ones ("failed checks", "failed status checks"); an unrecognised reason is ignored.
func ejectedForChecks(reason string) bool {
	r := strings.ToLower(strings.ReplaceAll(reason, "_", " "))
	return r == "ci failure" || strings.Contains(r, "failed checks") || strings.Contains(r, "failed status checks")
}

// mergeGroupRunWait bounds how long a check-failure ejection waits for the merge group's failed workflow_run,
// which can be delivered after the dequeued event.
const mergeGroupRunWait = 2 * time.Minute

const maxAgent = 20

const maxSeen = 500

func act(ctx workflow.Context, queue string, d time.Duration, hb time.Duration, retries int32) workflow.Context {
	o := workflow.ActivityOptions{
		TaskQueue:           queue,
		StartToCloseTimeout: d,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval: 2 * time.Second, MaximumInterval: time.Minute, MaximumAttempts: retries,
			NonRetryableErrorTypes: []string{"NonRetryable"},
		},
	}
	if hb > 0 {
		o.HeartbeatTimeout = hb
	}
	return workflow.WithActivityOptions(ctx, o)
}

func setStage(ctx workflow.Context, stage string) {
	_ = workflow.UpsertTypedSearchAttributes(ctx, temporal.NewSearchAttributeKeyString(wf.SAStage).ValueSet(stage))
}

// markProgress upserts LastProgress with the workflow time, for the `stalled` command. The version marker keeps
// histories recorded before it replayable.
func markProgress(ctx workflow.Context) {
	if workflow.GetVersion(ctx, "last-progress", workflow.DefaultVersion, 1) < 1 {
		return
	}
	_ = workflow.UpsertTypedSearchAttributes(ctx,
		temporal.NewSearchAttributeKeyString(wf.SALastProgress).ValueSet(workflow.Now(ctx).UTC().Format(time.RFC3339)))
}

// seen keeps the last maxSeen delivery IDs.
func remember(seen []string, id string) ([]string, bool) {
	for _, s := range seen {
		if s == id {
			return seen, true
		}
	}
	seen = append(seen, id)
	if len(seen) > maxSeen {
		seen = seen[len(seen)-maxSeen:]
	}
	return seen, false
}

// PR is the PR parent. One per pull request; it owns the order: CI, fix, review, base merge, merge.
func PR(ctx workflow.Context, in PRInput) (prErr error) {
	log := workflow.GetLogger(ctx)
	view := PRView{Stage: "start", Fixes: in.Fixes, Bases: in.Bases, Reviews: in.Reviews, Requeues: in.Requeues, Life: in.Life}
	if view.Life.PROpenMs == 0 {
		view.Life.PROpenMs = workflow.Now(ctx).UnixMilli() // no Build signal yet: this execution's start stands for the open
	}
	defer func() {
		var can *workflow.ContinueAsNewError
		if prErr == nil || errors.As(prErr, &can) {
			return
		}
		reason := "error"
		var ae *temporal.ApplicationError
		if errors.As(prErr, &ae) {
			reason = ae.Type()
		}
		lifeEvent(ctx, in.Repo, view.Life.Issue, in.PR, view.Head, "failed", workflow.Now(ctx).UnixMilli(), "reason", reason)
		lifeCount(ctx, "spike_pr_failed_total", map[string]string{"repo": in.Repo, "reason": reason})
	}()
	// Run keys carry this incarnation tag, so a PR workflow restarted by hand never attaches to the finished runs of an earlier one (launch names are stable per key).
	ep := workflow.GetInfo(ctx).WorkflowExecution.RunID[:6]
	if err := workflow.SetQueryHandler(ctx, wf.QueryState, func() (PRView, error) { return view, nil }); err != nil {
		return err
	}
	_ = workflow.UpsertTypedSearchAttributes(ctx,
		temporal.NewSearchAttributeKeyString(wf.SARepo).ValueSet(in.Repo),
		temporal.NewSearchAttributeKeyString(wf.SAPR).ValueSet(fmt.Sprint(in.PR)),
		temporal.NewSearchAttributeKeyString(wf.SALoop).ValueSet("pr"))
	markProgress(ctx) // opened

	// Agent reports update the view. A verdict also reaches the review step that waits for it (verdictCh)
	// and ends that step. The version markers keep older histories replayable.
	view.Verdicts = map[string]string{}
	verdictCh := workflow.NewBufferedChannel(ctx, 16)
	react := workflow.GetVersion(ctx, "agent-react", workflow.DefaultVersion, 1) >= 1
	// bounded: every wait has a deadline that reconciles against the source of truth, and agent verdicts are
	// deduped by key (event type + source id + head SHA).
	bounded := workflow.GetVersion(ctx, "bounded-waits", workflow.DefaultVersion, 1) >= 1
	var applied []string // dedupe keys of the events already applied
	// stk: PR stacks. A registered layer holds until its stack binds it; a bound layer reports to its stack and
	// queues only with the stack's permit.
	stk := workflow.GetVersion(ctx, "stack", workflow.DefaultVersion, 1) >= 1
	stackCh := workflow.GetSignalChannel(ctx, wf.SigStackState)
	permitCh := workflow.GetSignalChannel(ctx, wf.SigMergePermit)
	view.Layer, view.Permit = in.Layer, in.Permit
	var stackSeen []string
	carries := map[string]string{} // head after a clean base fix -> head before
	regDirty := true               // read the registration at start, and again on opened or reopened
	superseded, splitPending := "", false
	applyStack := func(s wf.StackState) {
		var dup bool
		if stackSeen, dup = remember(stackSeen, s.MsgID); dup {
			return
		}
		if s.Kind == "base_fixed" && s.FromHead != "" && s.ToHead != "" {
			carries[s.ToHead] = s.FromHead
		}
		switch {
		case s.Kind == "supersede":
			superseded = s.Goal
		case s.Kind == "bind" && view.Layer != nil && view.Layer.Stack == s.Stack:
			view.Reactions = append(view.Reactions, fmt.Sprintf("stack %s bound layer %s again; binding kept, no stage restarted", s.Stack, s.Layer))
		default:
			if view.Layer == nil {
				view.Reactions = append(view.Reactions, fmt.Sprintf("bound to stack %s as layer %d of %d (%s), base %s", s.Stack, s.Index, s.Count, s.Layer, s.Base))
			} else if s.Kind != "bind" {
				view.Reactions = append(view.Reactions, fmt.Sprintf("stack %s: %s for layer %s", s.Stack, s.Kind, s.Layer))
			}
			c := s
			view.Layer = &c
			splitPending = false
		}
	}
	applyPermit := func(p wf.MergePermit) {
		if p.Seq > view.Permit.Seq || p.Revision > view.Permit.Revision {
			view.Permit = p
			view.Reactions = append(view.Reactions, fmt.Sprintf("merge permit %d (%t) for layer %s, base %s", p.Seq, p.Grant, p.Layer, p.Base))
		}
	}
	if workflow.GetVersion(ctx, "agent-signal", workflow.DefaultVersion, 1) >= 1 {
		ach := workflow.GetSignalChannel(ctx, wf.SigAgent)
		workflow.Go(ctx, func(gctx workflow.Context) {
			for {
				var s wf.AgentSignal
				ach.Receive(gctx, &s)
				view.Agent = append(view.Agent, s)
				if len(view.Agent) > maxAgent {
					view.Agent = view.Agent[len(view.Agent)-maxAgent:]
				}
				if s.Kind == wf.VerdictApprove || s.Kind == wf.VerdictRequestChanges {
					view.Life.firstVerdict(gctx, in, view.Head)
				}
				if react && (s.Kind == wf.VerdictApprove || s.Kind == wf.VerdictRequestChanges) {
					if bounded {
						var dup bool
						if applied, dup = remember(applied, wf.DedupeKey("review", s.Run, view.Head)); dup {
							continue // a redelivery of a verdict already applied
						}
					}
					view.Verdicts[s.Run] = s.Kind
					if s.Run == view.Active {
						verdictCh.Send(gctx, s)
					}
				}
			}
		})
	}

	// The Build that opened this PR tells it the issue and when the issue became Ready (the signal may arrive
	// before or after the webhook that starts this workflow: the sender uses signal-with-start).
	metaCh := workflow.GetSignalChannel(ctx, SigLifeMeta)
	workflow.Go(ctx, func(gctx workflow.Context) {
		for {
			var m LifeMeta
			metaCh.Receive(gctx, &m)
			if m.Load {
				in.Load = true // the router may have started this PR without it
			}
			if m.Issue > 0 {
				view.Life.Issue = m.Issue
			}
			if m.ReadyMs > 0 {
				view.Life.ReadyMs = m.ReadyMs
			}
			if m.PROpenMs > 0 {
				view.Life.PROpenMs = m.PROpenMs
			}
			view.Life.noteState(in, 0)
		}
	})

	// mq: a dequeued PR is classified, not re-enqueued blindly, and `behind` alone is not a reason to merge the base.
	mq := workflow.GetVersion(ctx, "merge-queue-ejection", workflow.DefaultVersion, 1) >= 1
	var ejected bool // a dequeued delivery has not been handled yet
	var ejectReason string
	// A queue ref names one PR (pr-N); with grouped merges, failures of the other PRs in the group are attributed
	// to the PR in the ref, or missed.
	var mergeGroupRun int64 // the last failed workflow run on a merge-group (queue) ref
	observe := func(e wf.Event) {
		if !mq {
			return
		}
		switch {
		case e.Event == "pull_request" && e.Action == "dequeued":
			ejected, ejectReason = true, e.Reason
		case e.Event == "pull_request" && e.Action == "enqueued":
			mergeGroupRun = 0 // a run seen before this enqueue belongs to an earlier merge group
		case e.Event == "workflow_run" && e.RunID > 0 && strings.HasPrefix(e.Branch, "gh-readonly-queue/") &&
			(e.Conclusion == "failure" || e.Conclusion == "timed_out"):
			mergeGroupRun = e.RunID
		}
	}

	wake := workflow.GetSignalChannel(ctx, wf.SigEvent)
	seen := in.Seen
	pending := 0
	pushed := "" // the base branch a push event named since the last mergeability check
	drain := func() {
		for stk {
			var s wf.StackState
			if !stackCh.ReceiveAsync(&s) {
				break
			}
			applyStack(s)
		}
		for stk {
			var p wf.MergePermit
			if !permitCh.ReceiveAsync(&p) {
				break
			}
			applyPermit(p)
		}
		for {
			var e wf.Event
			if !wake.ReceiveAsync(&e) {
				return
			}
			if stk && e.Event == "pull_request" && (e.Action == "opened" || e.Action == "reopened") {
				regDirty = true
			}
			var dup bool
			seen, dup = remember(seen, e.DeliveryID)
			if !dup {
				pending++
				observe(e)
				if e.Event == "push" {
					pushed = e.Branch
				}
				view.Applied = append(view.Applied, e.DeliveryID)
				// The effect of an event on a PR is to make us look again; head-SHA dedupe is the read itself.
				_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActRecordApply, e.DeliveryID, workflow.GetInfo(ctx).WorkflowExecution.ID).Get(ctx, nil)
			}
		}
	}
	// waitFor sleeps until a new event arrives or the timer ends.
	waitFor := func(d time.Duration) {
		tctx, cancel := workflow.WithCancel(ctx)
		defer cancel()
		sel := workflow.NewSelector(ctx)
		sel.AddFuture(workflow.NewTimer(tctx, d), func(workflow.Future) {})
		if stk {
			sel.AddReceive(stackCh, func(c workflow.ReceiveChannel, _ bool) {
				var s wf.StackState
				c.Receive(ctx, &s)
				applyStack(s)
			})
			sel.AddReceive(permitCh, func(c workflow.ReceiveChannel, _ bool) {
				var p wf.MergePermit
				c.Receive(ctx, &p)
				applyPermit(p)
			})
		}
		sel.AddReceive(wake, func(c workflow.ReceiveChannel, _ bool) {
			var e wf.Event
			c.Receive(ctx, &e)
			if stk && e.Event == "pull_request" && (e.Action == "opened" || e.Action == "reopened") {
				regDirty = true
			}
			var dup bool
			seen, dup = remember(seen, e.DeliveryID)
			if !dup {
				pending++
				observe(e)
				if e.Event == "push" {
					pushed = e.Branch
				}
				view.Applied = append(view.Applied, e.DeliveryID)
				_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActRecordApply, e.DeliveryID, workflow.GetInfo(ctx).WorkflowExecution.ID).Get(ctx, nil)
			}
		})
		sel.Select(ctx)
	}

	read := func() (wf.PRState, error) {
		var st wf.PRState
		err := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActReadPR, in.Repo, in.PR).Get(ctx, &st)
		return st, err
	}

	// run starts a run child, notes it in the view, and (for a review, after the agent-react version) lets
	// an agent verdict end it early.
	loadChecked := false
	run := func(ri wf.RunInput) (wf.RunResult, error) {
		// The router may start this PR before the Build's LifeMeta signal arrives, so a run that finds Load
		// unset asks the issue (once) whether it is a load issue.
		if !in.Load && !loadChecked && workflow.GetVersion(ctx, "pr-load-issue", workflow.DefaultVersion, 1) >= 1 {
			loadChecked = true
			if view.Life.Issue > 0 { // set from the PR body ("Refs #N") on each read, or by LifeMeta
				var info wf.IssueInfo
				if err := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActReadIssue, in.Repo, view.Life.Issue).Get(ctx, &info); err == nil && info.Load {
					in.Load = true
				}
			}
		}
		ri.Load = in.Load
		view.Active = ri.Key
		defer func() { view.Active = "" }()
		var res wf.RunResult
		var err error
		if react && ri.Profile == wf.ProfileReview {
			var rb *reviewBound
			if bounded {
				rb = &reviewBound{head: view.Head, applied: &applied, verdicts: view.Verdicts}
			}
			res, err = runReview(ctx, in, ri, verdictCh, rb)
		} else {
			res, err = runChild(ctx, in, ri)
		}
		view.Children = append(view.Children, res.Key)
		return res, err
	}
	nextRun := func() int { view.Runs++; return view.Runs }
	note := func(s string) { view.Reactions = append(view.Reactions, s) }
	// unlaunched applies F17 after an agent run: a run that never started is not a spent round, and a
	// launch refusal that cannot succeed on retry fails the workflow now, with its message.
	unlaunched := func(res wf.RunResult, err error, spent *int) error {
		if res.LaunchError != "" {
			view.LastError = res.LaunchError
			if spent != nil && *spent > 0 {
				*spent--
			}
			note("launch refused for " + res.Key + ": " + res.LaunchError)
			view.Stage = "launch_refused"
			stageChanged(ctx, in, &view)
			return temporal.NewApplicationError("launch refused: "+res.LaunchError, wf.ErrLaunchRefused)
		}
		if err != nil || !res.Launched {
			if spent != nil && *spent > 0 {
				*spent--
			}
			view.Unlaunched++
			note("run " + res.Key + " never launched; not counted")
			if view.Unlaunched > maxUnlaunched {
				view.LastError = "agent runs kept failing to launch"
				return temporal.NewApplicationError(view.LastError, "LaunchKeptFailing")
			}
			waitFor(in.T.Refusal)
		}
		return nil
	}
	// escalate hands the PR to an operator (a comment and the needs_operator stage; the workflow does not
	// fail) and parks until the head moves or the PR leaves.
	escalate := func(msg, head string) error {
		view.Stage = "needs_operator"
		stageChanged(ctx, in, &view)
		_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActComment, in.Repo, in.PR, msg).Get(ctx, nil)
		for {
			waitFor(24 * time.Hour)
			st, err := read()
			if err != nil {
				return err
			}
			if st.HeadSHA != head || !st.Open || st.Merged || st.InQueue {
				view.Requeues = 0
				return nil
			}
		}
	}
	verdictAt := map[string]string{} // head SHA -> verdict kind from an agent run
	noteAt := map[string]string{}    // head SHA -> the review run's own note, the fix brief when GitHub holds no CHANGES_REQUESTED body

	var lastHead, lastBase string
	freeReview := false
	var ciDeadline time.Time
	var queuedAt time.Time
	rounds := 0
	for {
		drain()
		pending = 0
		if workflow.GetInfo(ctx).GetContinueAsNewSuggested() || rounds > 300 {
			in.Seen, in.Fixes, in.Bases, in.Reviews, in.Requeues = seen, view.Fixes, view.Bases, view.Reviews, view.Requeues
			in.Life = view.Life
			in.Layer, in.Permit = view.Layer, view.Permit
			return workflow.NewContinueAsNewError(ctx, PR, in)
		}
		rounds++
		st, err := read()
		if err != nil {
			return err
		}
		view.Life.noteState(in, st.Issue)
		if stk {
			hold, end, herr := stackGate(ctx, in, &view, st, &regDirty, superseded, splitPending)
			if herr != nil {
				return herr
			}
			if end {
				return nil
			}
			if hold {
				waitFor(in.T.Reconcile)
				continue
			}
		}
		if st.Merged || !st.Open {
			if stk && view.Layer != nil {
				layerReport(ctx, in, &view, st, map[bool]string{true: "merged", false: "closed"}[st.Merged])
			}
			view.Stage = map[bool]string{true: "merged", false: "closed"}[st.Merged]
			stageChanged(ctx, in, &view)
			if st.Merged && workflow.GetVersion(ctx, "main-step", workflow.DefaultVersion, 1) >= 1 {
				return mainStep(ctx, in, &view, st, drain, waitFor)
			}
			return nil
		}
		// A push to the base branch: check locally whether this PR still merges. GitHub's MergeableState stays
		// the reconcile source; this check names the conflicting files without spending the GitHub budget.
		if pushed != "" {
			b := pushed
			pushed = ""
			if b == st.BaseRef && workflow.GetVersion(ctx, "merge-check", workflow.DefaultVersion, 1) >= 1 {
				var mc wf.MergeCheck
				req := wf.MergeCheckRequest{Repo: in.Repo, PR: in.PR, BaseRef: st.BaseRef, HeadSHA: st.HeadSHA}
				if err := workflow.ExecuteActivity(act(ctx, "loops-github", 5*time.Minute, 0, 3), wf.ActCheckMergeable, req).Get(ctx, &mc); err != nil {
					view.Merge = nil
					log.Warn("merge check failed", "error", err)
				} else {
					view.Merge = &mc
				}
			}
		}
		if st.HeadSHA != lastHead {
			if mq && lastHead != "" {
				view.Requeues = 0 // a new head is a new try at the queue
			}
			lastHead = st.HeadSHA
			view.Head = st.HeadSHA
			ciDeadline = workflow.Now(ctx).Add(in.T.CIWait)
			if stk && view.Layer != nil {
				layerReport(ctx, in, &view, st, "progress")
			}
		}
		if stk && view.Layer != nil && lastBase != "" && st.BaseRef != lastBase {
			// A base change at the same head: keep the verdict only if GitHub kept the approval; otherwise one
			// re-review that is not a round, after CI has run against the new base.
			note(fmt.Sprintf("base %s -> %s at head %s; approval at head after the change: %t", lastBase, st.BaseRef, short(st.HeadSHA), st.ApprovedAtHead))
			if !st.ApprovedAtHead {
				delete(verdictAt, st.HeadSHA)
				freeReview = true
			}
			ciDeadline = workflow.Now(ctx).Add(in.T.CIWait)
			lastBase = st.BaseRef
			waitFor(time.Minute) // let the edited event's CI start before the next read
			continue
		}
		lastBase = st.BaseRef

		switch {
		case st.InQueue:
			view.Stage = "in_queue"
			stageChanged(ctx, in, &view)
			if queuedAt.IsZero() {
				queuedAt = workflow.Now(ctx)
			}
			if workflow.Now(ctx).Sub(queuedAt) > in.T.InQueue {
				return temporal.NewApplicationError("stuck in the merge queue", "StuckInQueue")
			}
			waitFor(in.T.Reconcile)
			continue
		case !queuedAt.IsZero():
			queuedAt = time.Time{} // it left the queue without merging: look again from the top
		}

		// The PR left the merge queue because the merge group's checks failed: classify the failure; a flake
		// falls through to be enqueued again, anything else gets a fix run and a fresh review. A cap
		// on this hands the PR to an operator.
		if mq && ejected {
			ejected = false
			if ejectedForChecks(ejectReason) {
				if view.Requeues >= maxRequeues {
					if err := escalate(fmt.Sprintf("The merge queue ejected this pull request %d times for failed checks; handing it to an operator.", view.Requeues), st.HeadSHA); err != nil {
						return err
					}
					continue
				}
				for waited := time.Duration(0); mergeGroupRun == 0 && waited < mergeGroupRunWait; waited += 10 * time.Second {
					waitFor(10 * time.Second)
				}
				view.Requeues++
				view.Stage = "classify"
				stageChanged(ctx, in, &view)
				var jobs []wf.JobClass
				var cerr error
				if mergeGroupRun > 0 {
					cerr = workflow.ExecuteActivity(act(ctx, "loops-github", 5*time.Minute, 0, 3), wf.ActClassifyFailedJobs, in.Repo, mergeGroupRun).Get(ctx, &jobs)
				}
				flake, detail := mergeGroupRun > 0 && cerr == nil && len(jobs) > 0, ""
				for _, j := range jobs {
					flake = flake && j.Rerunnable
					detail += fmt.Sprintf("- %s: %s (%s)\n", j.Job, j.Class, j.Evidence)
				}
				note(fmt.Sprintf("merge group failed (run %d): flake=%t", mergeGroupRun, flake))
				mergeGroupRun = 0
				if !flake {
					// Deterministic (or unknown): fix on the PR branch against main, then review the new head.
					if view.Fixes >= 3 {
						if err := escalate("The fix limit (3) was reached after a merge-group failure; handing this pull request to an operator.", st.HeadSHA); err != nil {
							return err
						}
						continue
					}
					view.Fixes++
					view.Stage = "fix"
					stageChanged(ctx, in, &view)
					res, err := run(wf.RunInput{
						Key: fmt.Sprintf("%s/%d/fix/%d-%s", in.Repo, in.PR, nextRun(), ep), Repo: in.Repo,
						Profile: wf.ProfileFix, Branch: st.HeadRef,
						Brief: "The merge queue's checks failed on this branch merged with main, though its own checks passed. Merge origin/main into the branch, reproduce the failure, fix it and push. Failing jobs:\n" + detail,
					})
					if uerr := unlaunched(res, err, &view.Fixes); uerr != nil {
						return uerr
					}
					delete(verdictAt, st.HeadSHA) // the new head needs a fresh review
					waitFor(30 * time.Second)
					continue
				}
			}
		}

		// A base that moved under us: merge it in before spending a review on a stale head. `behind` alone is
		// not a conflict: the merge queue tests the merge itself.
		if (st.MergeableState == "dirty" || (!mq && st.MergeableState == "behind")) && !(stk && view.Layer != nil && st.BaseRef != "main") {
			if view.Bases >= 3 {
				return temporal.NewApplicationError("base merge limit", "BaseMergeLimit")
			}
			view.Bases++
			view.Stage = "base_merge"
			stageChanged(ctx, in, &view)
			res, err := run(wf.RunInput{
				Key: fmt.Sprintf("%s/%d/base/%d-%s", in.Repo, in.PR, view.Bases, ep), Repo: in.Repo,
				Profile: wf.ProfileBaseMerge, Branch: st.HeadRef,
			})
			if err != nil || !res.OK {
				// A clean merge was not possible: an agent run resolves the conflict on the branch.
				log.Warn("base merge needs a person or an agent", "detail", res.Detail)
				fres, ferr := run(wf.RunInput{
					Key: fmt.Sprintf("%s/%d/fix-conflict/%d-%s", in.Repo, in.PR, nextRun(), ep), Repo: in.Repo,
					Profile: wf.ProfileFix, Branch: st.HeadRef,
					Brief: "The base branch moved and this branch conflicts with it. Merge origin/main into the branch, resolve the conflicts keeping the intent of both sides, run the tests, and commit.",
				})
				if react {
					if uerr := unlaunched(fres, ferr, nil); uerr != nil {
						return uerr
					}
				}
				waitFor(30 * time.Second)
			}
			continue
		}

		switch st.CI {
		case "failure":
			if view.Fixes >= 3 {
				view.Stage = "needs_human"
				stageChanged(ctx, in, &view)
				_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActComment, in.Repo, in.PR,
					"The fix limit (3) was reached; handing this pull request to a person.").Get(ctx, nil)
				return temporal.NewApplicationError("fix limit", "FixLimit")
			}
			view.Fixes++
			view.Stage = "fix"
			stageChanged(ctx, in, &view)
			res, err := run(wf.RunInput{
				Key: fmt.Sprintf("%s/%d/fix/%d-%s", in.Repo, in.PR, nextRun(), ep), Repo: in.Repo,
				Profile: wf.ProfileFix, Branch: st.HeadRef,
				Brief: "CI failed on this pull request. Failing checks:\n" + st.FailedSummary,
			})
			if react {
				if uerr := unlaunched(res, err, &view.Fixes); uerr != nil {
					return uerr
				}
			}
			if err != nil || !res.OK {
				log.Warn("fix did not finish", "detail", res.Detail)
			}
			waitFor(30 * time.Second) // let GitHub see the push before the next read
			continue
		case "none", "pending":
			view.Stage = "ci"
			stageChanged(ctx, in, &view)
			if workflow.Now(ctx).After(ciDeadline) {
				return temporal.NewApplicationError("CI never finished for "+st.HeadSHA, "CITimeout")
			}
			waitFor(in.T.Reconcile)
			continue
		}

		// The clean base-merge rule, extended to a predecessor's tip: a GO at the head before a clean base fix carries.
		if from, ok := carries[st.HeadSHA]; ok && stk && verdictAt[from] == wf.VerdictApprove && verdictAt[st.HeadSHA] == "" {
			verdictAt[st.HeadSHA] = wf.VerdictApprove
			note(fmt.Sprintf("GO at %s carried to %s across a clean base fix (predecessor tip)", short(from), short(st.HeadSHA)))
		}
		// CI green at this head.
		if st.BlockedAtHead || verdictAt[st.HeadSHA] == wf.VerdictRequestChanges {
			view.Stage = "changes_requested"
			stageChanged(ctx, in, &view)
			if view.Fixes >= 3 {
				return temporal.NewApplicationError("fix limit", "FixLimit")
			}
			brief := "A reviewer requested changes. Read the review on the pull request and address it."
			if workflow.GetVersion(ctx, "review-brief", workflow.DefaultVersion, 1) >= 1 {
				// A run cannot read GitHub, so the review text goes into the brief; no text, no fix run.
				var body string
				rerr := workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActReadReview, in.Repo, in.PR, st.HeadSHA).Get(ctx, &body)
				if rerr == nil && body == "" {
					body = noteAt[st.HeadSHA] // the review run posted a COMMENT (single identity), not CHANGES_REQUESTED
				}
				if rerr != nil || body == "" {
					view.Stage = "needs_human"
					stageChanged(ctx, in, &view)
					view.LastError = "could not read the review that requested changes"
					return temporal.NewApplicationError(view.LastError, "ReviewUnreadable")
				}
				brief = "A reviewer requested changes. The review:\n\n" + body
			}
			view.Fixes++
			res, err := run(wf.RunInput{
				Key: fmt.Sprintf("%s/%d/fix/%d-%s", in.Repo, in.PR, nextRun(), ep), Repo: in.Repo,
				Profile: wf.ProfileFix, Branch: st.HeadRef,
				Brief: brief,
			})
			if react {
				if uerr := unlaunched(res, err, &view.Fixes); uerr != nil {
					return uerr
				}
			}
			waitFor(30 * time.Second)
			continue
		}
		if !st.ApprovedAtHead && verdictAt[st.HeadSHA] != wf.VerdictApprove {
			if view.QuotaEvents >= maxQuotaEvents {
				view.Stage = "parked_quota"
				stageChanged(ctx, in, &view)
				view.LastError = fmt.Sprintf("review parked: %d runs hit the provider usage limit; waiting for an event", view.QuotaEvents)
				waitFor(24 * time.Hour)
				if pending > 0 {
					view.QuotaEvents = 0
				}
				continue
			}
			if view.Reviews >= 6 {
				return temporal.NewApplicationError("review limit", "ReviewLimit")
			}
			if freeReview {
				freeReview = false
				note("re-review after a base change at an unchanged head; not a round")
			} else {
				view.Reviews++
			}
			view.Stage = "review"
			stageChanged(ctx, in, &view)
			rin := wf.RunInput{
				Key: fmt.Sprintf("%s/%d/review/%d-%s", in.Repo, in.PR, nextRun(), ep), Repo: in.Repo,
				Profile: wf.ProfileReview, Branch: st.HeadRef,
			}
			if stk {
				rin.Base, rin.Brief = reviewStackBrief(ctx, in, &view, st)
			}
			res, err := run(rin)
			if stk && view.Layer == nil && res.Verdict == wf.VerdictRequestChanges {
				if cut := ParseCut(res.VerdictNote, "SPLIT:"); len(cut) >= 2 {
					splitPending = requestSplit(ctx, in, &view, st, cut, res.Key, ep)
				}
			}
			if res.Verdict != "" {
				verdictAt[st.HeadSHA] = res.Verdict
				noteAt[st.HeadSHA] = res.VerdictNote
				note(fmt.Sprintf("verdict %s from %s ended the review step", res.Verdict, res.Key))
				// One identity authors and posts here, and GitHub refuses its approval of its own PR, so the
				// review lands as a comment at the head; the workflow's verdict is the gate (F22).
				if perr := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActPostReview,
					in.Repo, in.PR, st.HeadSHA, res.Verdict, res.VerdictNote).Get(ctx, nil); perr != nil {
					log.Warn("could not post the review comment", "error", perr)
				}
				waitFor(30 * time.Second) // let GitHub show the review the agent posted
				continue
			}
			var appErr *temporal.ApplicationError
			if errors.As(err, &appErr) && appErr.Type() == "ReviewStalled" {
				// The review launched and never answered: hand the PR to an operator, not another review run.
				if eerr := escalate(res.Detail, st.HeadSHA); eerr != nil {
					return eerr
				}
				continue
			}
			if react {
				if uerr := unlaunched(res, err, &view.Reviews); uerr != nil {
					return uerr
				}
				if res.Quota {
					// F18: a usage limit is a quota event, not a spent review round.
					if view.Reviews > 0 {
						view.Reviews--
					}
					view.QuotaEvents++
					note(fmt.Sprintf("review %s hit a provider usage limit (event %d); not a spent round", res.Key, view.QuotaEvents))
					waitFor(quotaRetry)
					continue
				}
			}
			if err != nil || !res.OK {
				log.Warn("review did not post", "detail", res.Detail)
				waitFor(in.T.Refusal)
			}
			continue
		}

		// A stack layer queues only with the stack's permit, naming this layer, on the default base.
		if stk && view.Layer != nil && !(view.Permit.Grant && view.Permit.Layer == view.Layer.Layer && st.BaseRef == view.Permit.Base && st.BaseRef == "main") {
			if view.Stage != "dependency_hold" {
				view.Stage = "dependency_hold"
				stageChanged(ctx, in, &view)
			}
			waitFor(in.T.Reconcile)
			continue
		}
		// Approved at the head, CI green, mergeable: through the queue.
		view.Stage = "merge"
		stageChanged(ctx, in, &view)
		var out string
		err = workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActMergePR, in.Repo, in.PR, st.HeadSHA).Get(ctx, &out)
		if err != nil {
			log.Warn("enqueue refused", "error", err)
			delete(verdictAt, st.HeadSHA) // the verdict alone was not an approval GitHub accepts: review again
			waitFor(in.T.Reconcile)
		}
	}
}

// runChild starts a run child and waits for it. The parent only reads the result.
func runChild(ctx workflow.Context, in PRInput, ri wf.RunInput) (wf.RunResult, error) {
	ri.Repo, ri.PR = in.Repo, in.PR
	cctx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{
		WorkflowID: RunID(ri.Key), TaskQueue: "loops",
		WorkflowIDReusePolicy: 3, // reject duplicate: the run key is the idempotency key
	})
	var res wf.RunResult
	err := workflow.ExecuteChildWorkflow(cctx, Run, RunWFInput{Run: ri, T: in.T, Hosts: in.Hosts, Class: in.Class}).Get(ctx, &res)
	res.Key = ri.Key
	return res, err
}

// reviewBound is the deadline-and-reconcile state of a review wait: the head the review is about and the
// workflow's set of applied dedupe keys.
type reviewBound struct {
	head     string
	applied  *[]string
	verdicts map[string]string // the view's verdict per run, set when a reconcile applies one
}

const maxEmptyReconciles = 3

// appliedAt reports whether a review verdict was already applied at head, whichever path applied it.
func appliedAt(applied []string, head string) bool {
	for _, k := range applied {
		if strings.HasPrefix(k, "review:") && strings.HasSuffix(k, "@"+head) {
			return true
		}
	}
	return false
}

// runReview is runChild for a review: an agent verdict for this run ends the step. The child is
// cancelled (RunHarness kills the agent on cancellation) and the result carries the verdict.
// With rb set the wait has a deadline (T.ReviewWait, the p95 of a review run). At expiry ReconcileReview reads
// the PR's reviews: a review at the head ends the step as if its signal had arrived, otherwise the deadline
// re-arms with doubled length, and after maxEmptyReconciles empty reads the step escalates with what was seen.
func runReview(ctx workflow.Context, in PRInput, ri wf.RunInput, verdicts workflow.ReceiveChannel, rb *reviewBound) (wf.RunResult, error) {
	ri.Repo, ri.PR = in.Repo, in.PR
	cctx, cancel := workflow.WithCancel(ctx)
	defer cancel()
	child := workflow.ExecuteChildWorkflow(workflow.WithChildOptions(cctx, workflow.ChildWorkflowOptions{
		WorkflowID: RunID(ri.Key), TaskQueue: "loops", WorkflowIDReusePolicy: 3,
	}), Run, RunWFInput{Run: ri, T: in.T, Hosts: in.Hosts, Class: in.Class})
	var res wf.RunResult
	var err error
	var verdict, vnote string
	done := false
	rstart := workflow.Now(ctx).UnixMilli()
	wait, empty, lastSeen := in.T.ReviewWait, 0, ""
	// One timer per arming period: a signal for another run must not restart the deadline.
	var timer workflow.Future
	var tcancel workflow.CancelFunc
	defer func() {
		if tcancel != nil {
			tcancel()
		}
	}()
	for !done && verdict == "" {
		expired := false
		if rb != nil && wait > 0 && timer == nil { // a zero T.ReviewWait leaves the wait unbounded
			var tctx workflow.Context
			tctx, tcancel = workflow.WithCancel(ctx)
			timer = workflow.NewTimer(tctx, wait)
		}
		sel := workflow.NewSelector(ctx)
		sel.AddFuture(child, func(f workflow.Future) { err = f.Get(ctx, &res); done = true })
		sel.AddReceive(verdicts, func(c workflow.ReceiveChannel, _ bool) {
			var s wf.AgentSignal
			c.Receive(ctx, &s)
			if s.Run == ri.Key {
				verdict, vnote = s.Kind, s.Note
			}
		})
		if timer != nil {
			sel.AddFuture(timer, func(workflow.Future) { expired = true })
		}
		sel.Select(ctx)
		if !expired {
			continue
		}
		timer = nil // re-armed (with the doubled wait) on the next iteration
		var rr wf.ReviewReconcile
		rerr := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 3), wf.ActReconcileReview, in.Repo, in.PR, rb.head).Get(ctx, &rr)
		if rerr == nil && rr.Found {
			// A review applied at this head, by signal (keyed by run) or by reconcile (keyed by review id), is
			// not this run's verdict: the signal path never learns the GitHub review id, so match on the head.
			if !appliedAt(*rb.applied, rb.head) {
				*rb.applied, _ = remember(*rb.applied, wf.DedupeKey("review", strconv.FormatInt(rr.ReviewID, 10), rb.head))
				verdict, vnote = rr.Verdict, rr.Note // as if the signal had arrived
				rb.verdicts[ri.Key] = verdict
				continue
			}
			// A review already applied (an earlier run's at this head) is not this run's verdict: count it as empty.
			rr.Seen = "already applied: " + rr.Seen
		}
		if rerr != nil {
			rr.Seen = "reconcile failed: " + rerr.Error()
		}
		lastSeen = rr.Seen
		if empty++; empty >= maxEmptyReconciles {
			msg := fmt.Sprintf("No review arrived for %s after %d reconciles; last read: %s.", ri.Key, empty, lastSeen)
			cancel() // the caller escalates: it comments and parks the PR
			return wf.RunResult{Key: ri.Key, Launched: true, Detail: msg}, temporal.NewApplicationError(msg, "ReviewStalled")
		}
		wait *= 2
	}
	if verdict != "" && !done {
		cancel()
		// Give the child a moment to release its slot; do not hang on it.
		tctx, tcancel := workflow.WithCancel(ctx)
		w := workflow.NewSelector(ctx)
		w.AddFuture(child, func(workflow.Future) { done = true })
		w.AddFuture(workflow.NewTimer(tctx, 30*time.Second), func(workflow.Future) {})
		w.Select(ctx)
		tcancel()
		res, err = wf.RunResult{}, nil
	}
	res.Key = ri.Key
	res.Verdict, res.VerdictNote = verdict, vnote
	vk := "none"
	switch verdict {
	case wf.VerdictApprove:
		vk = "GO"
	case wf.VerdictRequestChanges:
		vk = "BLOCK"
	}
	lifeCount(ctx, "spike_verdict_total", map[string]string{"repo": in.Repo, "verdict": vk})
	if verdict != "" {
		lifeObserve(ctx, in.Repo, "review_verdict", rstart)
	}
	return res, err
}

// RunWFInput is the run child's input.
type RunWFInput struct {
	Run   wf.RunInput
	T     config.Timeouts
	Hosts []string
	Class string
}

// Run is the run child: place, claim a slot, run on that host, release.
func Run(ctx workflow.Context, in RunWFInput) (wf.RunResult, error) {
	r := in.Run
	res := wf.RunResult{Key: r.Key}
	_ = workflow.UpsertTypedSearchAttributes(ctx,
		temporal.NewSearchAttributeKeyString(wf.SARepo).ValueSet(r.Repo),
		temporal.NewSearchAttributeKeyString(wf.SALoop).ValueSet("run"),
		temporal.NewSearchAttributeKeyString(wf.SAStage).ValueSet(string(r.Profile)))

	// The cap singleton: at most N runs for the repo at once. ReserveCap sends the singleton an Update,
	// which waits until there is room.
	var cres wf.ReserveReply
	err0 := workflow.ExecuteActivity(act(ctx, "loops", in.T.SlotGrant, in.T.HeartbeatTimeout, 3), "ReserveCap", r.Repo, r.Key).Get(ctx, &cres)
	if err0 != nil || !cres.Granted {
		res.Detail = "no cap slot"
		return res, temporal.NewApplicationError("no_slot", "NoSlot")
	}
	defer func() {
		dctx, _ := workflow.NewDisconnectedContext(ctx)
		_ = workflow.ExecuteActivity(act(dctx, "loops", time.Minute, 0, 5), "ReleaseCap", r.Repo, r.Key).Get(dctx, nil)
	}()

	// Claim: the preferred host's claim queue first (2 min schedule-to-start, then the class queue).
	claim := func(queue string, sts time.Duration) (wf.ClaimReply, error) {
		o := workflow.ActivityOptions{
			TaskQueue: queue, ScheduleToStartTimeout: sts, StartToCloseTimeout: time.Minute,
			RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1},
		}
		var cr wf.ClaimReply
		err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, o), wf.ActClaimHost, wf.ClaimRequest{Key: r.Key, Branch: r.Branch}).Get(ctx, &cr)
		return cr, err
	}
	var lost []string // hosts that stopped answering: the host-loss path never goes back to them
	prefer := r.PreferHost
	for loss := 0; ; loss++ {
		var host wf.ClaimReply
		var err error
		for attempt := 1; ; attempt++ {
			res.Attempts++
			var place string
			_ = workflow.ExecuteActivity(act(ctx, "loops", time.Minute, 0, 3), wf.ActPlaceRun, prefer, lost).Get(ctx, &place)
			if place != "" {
				host, err = claim(config.ClaimQueue(place), in.T.ClaimScheduleToStart)
				res.ClaimedBy = "claim queue"
			} else {
				err = errors.New("no placement")
			}
			if err != nil {
				// Fallback: the class queue, any host of the class that admits.
				host, err = claim(config.ClassQueue(in.Class), time.Minute+in.T.ClaimScheduleToStart)
				res.ClaimedBy = "class queue"
			}
			if err == nil {
				break
			}
			if attempt >= 6 {
				res.Detail = "no host admitted the run: " + err.Error()
				return res, temporal.NewApplicationError("no_slot", "NoSlot")
			}
			_ = workflow.Sleep(ctx, in.T.Refusal)
		}
		res.Host = host.Host
		runs := config.RunsQueue(host.Host)
		release := func() {
			dctx, _ := workflow.NewDisconnectedContext(ctx)
			rctx := workflow.WithActivityOptions(dctx, workflow.ActivityOptions{
				TaskQueue: runs, ScheduleToStartTimeout: in.T.ClaimScheduleToStart, StartToCloseTimeout: time.Minute,
				RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2},
			})
			_ = workflow.ExecuteActivity(rctx, wf.ActRelease, r.Key).Get(rctx, nil)
		}

		ropts := act(ctx, runs, in.T.RunDeadline, in.T.HeartbeatTimeout, 8)
		ropts = workflow.WithScheduleToStartTimeout(ropts, in.T.RunScheduleToStart)
		switch r.Profile {
		case wf.ProfileBuild, wf.ProfileFix, wf.ProfileReview, wf.ProfileSizing:
			var hr wf.HarnessReply
			err = workflow.ExecuteActivity(ropts, wf.ActRunHarness, wf.HarnessRequest{
				Key: r.Key, Repo: r.Repo, Profile: r.Profile, Branch: r.Branch, Brief: r.Brief, PR: r.PR, Name: LaunchName(r.Key), Hosts: in.Hosts, Load: r.Load, Base: r.Base,
			}).Get(ctx, &hr)
			res.Answer = hr.Answer
			res.Launch, res.ExitCode, res.Branch, res.Detail = hr.Name, hr.ExitCode, hr.Branch, hr.Raw
			res.Launched, res.Quota, res.Account = hr.Launched, hr.Quota, hr.Account
			res.Ended = err == nil
			res.OK = err == nil && hr.ExitCode == "0" && !hr.Quota
			var ae *temporal.ApplicationError
			lr := "started"
			switch {
			case errors.As(err, &ae) && ae.Type() == wf.ErrLaunchRefused:
				lr = "refused"
			case !hr.Launched:
				lr = "failed"
			}
			lifeCount(ctx, "spike_launch_total", map[string]string{"repo": r.Repo, "result": lr})
			lifeEvent(ctx, r.Repo, 0, r.PR, "", "launch", workflow.Now(ctx).UnixMilli(), "result", lr) // the reader checks the counter against these
			if errors.As(err, &ae) && ae.Type() == wf.ErrLaunchRefused {
				// F17: a launch refusal that retrying cannot fix. No agent ran; say why and stop here.
				res.LaunchError, res.Launched, res.Ended = ae.Message(), false, false
				release()
				return res, nil
			}
			if errors.As(err, &ae) && ae.Type() == wf.ErrAllHostsRefused {
				res.Launched = false
			}
		default:
			var sr wf.StepReply
			err = workflow.ExecuteActivity(ropts, wf.ActRunStep, wf.StepRequest{
				Key: r.Key, Repo: r.Repo, Branch: r.Branch, Kind: string(r.Profile), Sleep: r.Probe,
			}).Get(ctx, &sr)
			res.Ended, res.OK, res.Rebuilt, res.Detail, res.Branch = err == nil, err == nil, sr.Rebuilt, sr.Output, r.Branch
			if sr.Host != "" {
				res.Host = sr.Host
			}
		}
		var te *temporal.TimeoutError
		if errors.As(err, &te) && (te.TimeoutType() == enumspb.TIMEOUT_TYPE_SCHEDULE_TO_START ||
			te.TimeoutType() == enumspb.TIMEOUT_TYPE_HEARTBEAT || te.TimeoutType() == enumspb.TIMEOUT_TYPE_START_TO_CLOSE) && loss < 3 {
			// K's host-loss path: the host stopped answering. Do not wait for it; claim again elsewhere.
			lost = append(lost, host.Host)
			prefer = ""
			res.Detail = fmt.Sprintf("host %s lost (%s); claiming again", host.Host, te.TimeoutType())
			res.HostLosses++
			continue
		}
		release()
		if err != nil && res.Detail == "" {
			res.Detail = err.Error()
		}
		return res, nil
	}
}

// Build is the build picker: one run child that implements an issue and opens the PR. The PR then
// belongs to the PR workflow, which the webhook starts when the pull_request event arrives.
func Build(ctx workflow.Context, in BuildInput) (wf.RunResult, error) {
	_ = workflow.UpsertTypedSearchAttributes(ctx,
		temporal.NewSearchAttributeKeyString(wf.SARepo).ValueSet(in.Repo),
		temporal.NewSearchAttributeKeyString(wf.SALoop).ValueSet("build"),
		temporal.NewSearchAttributeKeyString(wf.SAStage).ValueSet("build"))
	var issue wf.IssueInfo
	if err := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActReadIssue, in.Repo, in.Issue).Get(ctx, &issue); err != nil {
		return wf.RunResult{}, err
	}
	brief := fmt.Sprintf("Implement issue #%d: %s\n\n%s", in.Issue, issue.Title, issue.Body)
	// A build run may end without a clean publication (a push that timed out, or a push that the host's
	// pre-push check turned into a rescue draft). What counts is whether the branch reached origin; if not,
	// the next attempt is a new run with a new key.
	var res wf.RunResult
	var last error
	for i := 0; i < maxBuildAttempts; i++ {
		key := fmt.Sprintf("%s/issue-%d/build/%d", in.Repo, in.Issue, in.Attempt+i)
		cctx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: RunID(key), TaskQueue: "loops"})
		res = wf.RunResult{}
		if err := workflow.ExecuteChildWorkflow(cctx, Run, RunWFInput{
			Run: wf.RunInput{Key: key, Repo: in.Repo, Profile: wf.ProfileBuild, Brief: brief, Issue: in.Issue, Load: issue.Load},
			T:   in.T, Hosts: in.Hosts, Class: in.Class,
		}).Get(ctx, &res); err != nil {
			if ctx.Err() != nil { // the issue stopped being Ready: do not start another attempt
				return res, ctx.Err()
			}
			last = err
			continue
		}
		if res.Branch == "" {
			last = temporal.NewApplicationError("the build run reported no branch: "+res.Detail, "run_failed")
			continue
		}
		// Size gate before publication: an oversized head goes to a sizing review on another model; SPLIT records the
		// cut and hands it to a stack, OVERRIDE publishes the single PR.
		if workflow.GetVersion(ctx, "stack-build", workflow.DefaultVersion, 1) >= 1 {
			split, err := sizeGate(ctx, in, issue, &res)
			if err != nil {
				return res, err // the gate's own fault: no second build of the same issue
			}
			if split {
				return res, nil
			}
		}
		// The author opens the PR. The pull_request event then starts the PR workflow through the router.
		setStage(ctx, "open_pr")
		var n int
		err := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActOpenPR, in.Repo, res.Branch, issue.Title, fmt.Sprintf("Refs #%d", in.Issue)).Get(ctx, &n)
		if err != nil {
			last = fmt.Errorf("attempt %d: %w (run: %s)", in.Attempt+i, err, res.Detail)
			continue
		}
		res.Detail = fmt.Sprintf("%s; PR #%d", res.Detail, n)
		if workflow.GetVersion(ctx, "life-meta", workflow.DefaultVersion, 1) >= 1 {
			openMs := workflow.Now(ctx).UnixMilli()
			lifeEvent(ctx, in.Repo, in.Issue, n, "", "pr_open", openMs)
			lifeObserve(ctx, in.Repo, "ready_to_pr_open", in.ReadyMs)
			// Signal-with-start: the PR workflow may not exist yet (the webhook can lose the race).
			_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), ActSignalLifeMeta, in, n, LifeMeta{Issue: in.Issue, ReadyMs: in.ReadyMs, PROpenMs: openMs, Load: in.Load}).Get(ctx, nil)
		}
		return res, nil
	}
	return res, last
}

const maxBuildAttempts = 3

// Probe runs one probe step as its own run, for tests 1, 3, 4 and 5.
func Probe(ctx workflow.Context, in RunWFInput) (wf.RunResult, error) {
	cctx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: RunID(in.Run.Key), TaskQueue: "loops"})
	var res wf.RunResult
	err := workflow.ExecuteChildWorkflow(cctx, Run, in).Get(ctx, &res)
	return res, err
}

// CapInput is the cap singleton's state; Held carries across continue-as-new.
type CapInput struct {
	Repo  string
	Max   int
	Held  []string
	Sweep time.Duration // how often held keys are checked against their run workflows (F24); 0 = never
}

// Cap is the cap singleton. Reserve is an Update: it blocks until a slot is free, then records the key.
// Release is a signal. State is a plain list, so replays agree.
func Cap(ctx workflow.Context, in CapInput) error {
	held := in.Held
	has := func(k string) bool {
		for _, h := range held {
			if h == k {
				return true
			}
		}
		return false
	}
	err := workflow.SetUpdateHandlerWithOptions(ctx, wf.UpdReserve, func(ctx workflow.Context, req wf.ReserveRequest) (wf.ReserveReply, error) {
		if err := workflow.Await(ctx, func() bool { return has(req.Key) || len(held) < in.Max }); err != nil {
			return wf.ReserveReply{}, err
		}
		if !has(req.Key) {
			held = append(held, req.Key)
		}
		return wf.ReserveReply{Granted: true, Held: len(held)}, nil
	}, workflow.UpdateHandlerOptions{})
	if err != nil {
		return err
	}
	if err := workflow.SetQueryHandler(ctx, wf.QueryState, func() ([]string, error) { return held, nil }); err != nil {
		return err
	}
	rel := workflow.GetSignalChannel(ctx, wf.SigReleaseSlot)
	// F24: a reservation lives only as long as its run workflow. The run releases it in a defer, which a
	// terminated run never reaches, so every Sweep the cap asks which held runs still live and drops the rest.
	if in.Sweep > 0 {
		workflow.Go(ctx, func(gctx workflow.Context) {
			for {
				if err := workflow.Sleep(gctx, in.Sweep); err != nil {
					return
				}
				if len(held) == 0 {
					continue
				}
				ids := make([]string, len(held))
				asked := map[string]bool{}
				for i, h := range held {
					ids[i] = RunID(h)
					asked[ids[i]] = true
				}
				var alive []string
				if err := workflow.ExecuteActivity(act(gctx, "loops", time.Minute, 0, 3), wf.ActAlive, ids).Get(gctx, &alive); err != nil {
					continue // cannot tell: keep everything
				}
				live := map[string]bool{}
				for _, a := range alive {
					live[a] = true
				}
				out := held[:0:0]
				for _, h := range held {
					if live[RunID(h)] || !asked[RunID(h)] { // a key reserved while we asked stays
						out = append(out, h)
					}
				}
				for i := 0; i < len(held)-len(out); i++ {
					lifeCount(gctx, "spike_lease_leak_total", map[string]string{"repo": in.Repo}) // a slot freed by the sweep leaked
				}
				held = out
			}
		})
	}
	for n := 0; n < 500; n++ {
		var k string
		rel.Receive(ctx, &k)
		out := held[:0:0]
		for _, h := range held {
			if h != k {
				out = append(out, h)
			}
		}
		held = out
	}
	in.Held = held
	return workflow.NewContinueAsNewError(ctx, Cap, in)
}

// Router is the repo router: it receives repo-level events and tells the PR workflows that care.
func Router(ctx workflow.Context, repo string, seen []string) error {
	ch := workflow.GetSignalChannel(ctx, wf.SigEvent)
	for n := 0; n < 1000; n++ {
		var e wf.Event
		ch.Receive(ctx, &e)
		var dup bool
		seen, dup = remember(seen, e.DeliveryID)
		if dup {
			continue
		}
		_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActRecordApply, e.DeliveryID, workflow.GetInfo(ctx).WorkflowExecution.ID).Get(ctx, nil)
		_ = workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActSignalPR, e).Get(ctx, nil)
	}
	return workflow.NewContinueAsNewError(ctx, Router, repo, seen)
}

// WrongHost is test 3a: the design as written. It claims a slot on host A's claim queue, then sends the run
// activity to host B's queue. B has no lease for the key, so the activity fails with lease_expired.
func WrongHost(ctx workflow.Context, in RunWFInput) (string, error) {
	r := in.Run
	var cr wf.ClaimReply
	co := workflow.ActivityOptions{TaskQueue: config.ClaimQueue(r.PreferHost), ScheduleToStartTimeout: time.Minute, StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}}
	if err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, co), wf.ActClaimHost, wf.ClaimRequest{Key: r.Key, Branch: r.Branch}).Get(ctx, &cr); err != nil {
		return "", err
	}
	other := "spikehost-b"
	if cr.Host == other {
		other = "spikehost-a"
	}
	so := workflow.ActivityOptions{TaskQueue: config.RunsQueue(other), ScheduleToStartTimeout: time.Minute, StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}}
	var sr wf.StepReply
	err := workflow.ExecuteActivity(workflow.WithActivityOptions(ctx, so), wf.ActRunStep, wf.StepRequest{Key: r.Key, Repo: r.Repo, Branch: r.Branch, Kind: "probe", Sleep: time.Second}).Get(ctx, &sr)
	dctx, _ := workflow.NewDisconnectedContext(ctx)
	ro := workflow.ActivityOptions{TaskQueue: config.RunsQueue(cr.Host), StartToCloseTimeout: time.Minute, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 2}}
	_ = workflow.ExecuteActivity(workflow.WithActivityOptions(dctx, ro), wf.ActRelease, r.Key).Get(dctx, nil)
	if err != nil {
		return "claimed on " + cr.Host + ", sent to " + other + ": " + err.Error(), nil
	}
	return "claimed on " + cr.Host + ", sent to " + other + ": ran", nil
}

// decideMain decides what to do about one failed job of main's CI. Attribution comes first: a job that
// was already red before the merge is not this PR's doing. A rerun needs an infrastructure class or a
// flaky history on main, and is spent once per job per commit. Anything else is the PR's to fix forward.
func decideMain(j wf.MainJob, reran bool) (decision, reason string) {
	switch {
	case j.PrevRed:
		return "attach", "the job was already red on the commit before the merge"
	case reran:
		return "none", "already rerun once on this commit"
	case j.Rerunnable:
		return "rerun", "infrastructure class " + j.Class
	case j.Flaky:
		return "rerun", "the job's history on main shows it flaking"
	}
	return "fix", "class " + j.Class + " is not rerunnable"
}

func (v *PRView) decided(d MainDecision) {
	for _, x := range v.Main {
		if x == d {
			return
		}
	}
	v.Main = append(v.Main, d)
}

// mainStep follows a merged PR to main: it waits up to T.MainWait for main's CI at the merge commit.
// Green closes the linked issue and ends in "done". It reruns infrastructure and flaky failures once,
// attaches a failure that was already red before the merge to a main-broken incident, and leaves the
// rest as a PR-caused red main. No result in time ends in "main-unknown" and closes nothing. It never reverts.
func mainStep(ctx workflow.Context, in PRInput, view *PRView, st wf.PRState, drain func(), waitFor func(time.Duration)) error {
	reran := map[string]bool{} // sha/job -> a rerun was spent; only looked up, never iterated
	deadline := workflow.Now(ctx).Add(in.T.MainWait)
	for {
		drain()
		var ms wf.MainState
		if err := workflow.ExecuteActivity(act(ctx, "loops-github", 5*time.Minute, 0, 5), wf.ActReadMainCI, in.Repo, in.PR).Get(ctx, &ms); err != nil {
			return err
		}
		view.MainSHA = ms.SHA
		switch ms.CI {
		case "success":
			if st.Issue > 0 {
				if err := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActCloseIssue, in.Repo, st.Issue).Get(ctx, nil); err != nil {
					return err
				}
			}
			view.Stage = "done"
			stageChanged(ctx, in, view)
			return nil
		case "failure":
		default:
			if !workflow.Now(ctx).Before(deadline) {
				why := "no green result from main's runs on " + ms.SHA + " within " + in.T.MainWait.String() + " (last state: " + ms.CI + ")"
				view.Stage = "main-unknown"
				stageChanged(ctx, in, view)
				view.Reactions = append(view.Reactions, why)
				view.LastError = why
				_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActComment, in.Repo, in.PR, why).Get(ctx, nil)
				return nil
			}
			if view.Stage != "main" {
				view.Stage = "main"
				stageChanged(ctx, in, view)
			}
			waitFor(in.T.Reconcile)
			continue
		}
		var rerun []int64
		var attached, fix []string
		for _, j := range ms.Jobs {
			key := ms.SHA + "/" + j.Job
			d, why := decideMain(j, reran[key])
			view.decided(MainDecision{SHA: ms.SHA, Job: j.Job, Class: j.Class, Decision: d, Reason: why})
			switch d {
			case "rerun":
				reran[key] = true
				dup := false
				for _, id := range rerun {
					dup = dup || id == j.RunID
				}
				if !dup {
					rerun = append(rerun, j.RunID)
				}
			case "attach":
				attached = append(attached, j.Job)
			case "fix", "none": // not rerunnable, or the one rerun is spent
				fix = append(fix, j.Job)
			}
		}
		if len(rerun) > 0 {
			for _, id := range rerun {
				if err := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActRerunCI, in.Repo, id).Get(ctx, nil); err != nil {
					return err
				}
			}
			waitFor(in.T.Reconcile)
			continue
		}
		if len(attached) > 0 {
			msg := fmt.Sprintf("Main is red at %s, but %s was already red on %s before this merge. This pull request is not the cause; the failure is attached to a main-broken incident.",
				ms.SHA, strings.Join(attached, ", "), ms.Prev)
			if err := workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActComment, in.Repo, in.PR, msg).Get(ctx, nil); err != nil {
				return err
			}
		}
		if len(fix) == 0 && len(attached) > 0 {
			view.Stage = "main-broken"
			stageChanged(ctx, in, view)
			return nil
		}
		// The PR's own red, or a red run with no failed job to name (cancelled, startup_failure, ...).
		// Nothing starts a fix-forward run and nothing is reverted; the comment is what tells a person.
		why := "main is red on " + ms.SHA + "; fix forward, nothing was reverted"
		view.Stage = "main-red"
		stageChanged(ctx, in, view)
		view.Reactions = append(view.Reactions, why)
		view.LastError = why
		_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActComment, in.Repo, in.PR, why).Get(ctx, nil)
		return nil
	}
}
