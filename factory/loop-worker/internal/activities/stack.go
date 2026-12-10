// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

// PR stacks: the size gate, the deterministic layer cut, layer publication and retarget, the base fix that
// carries a predecessor's tip upward, and the branch registration store.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// codeExt names the files the size gate counts as code. Docs, data and lock files count only toward Raw.
var codeExt = map[string]bool{".go": true, ".py": true, ".sh": true, ".bzl": true, ".ts": true, ".js": true, ".rs": true,
	".java": true, ".c": true, ".h": true, ".cc": true, ".rego": true, ".cedar": true}

func isCode(path string) bool {
	if strings.HasPrefix(path, "docs/") || filepath.Base(path) == "BUILD.bazel" {
		return false
	}
	return codeExt[filepath.Ext(path)]
}

// SizeOf reads base...head and applies the size gate.
func (a *A) SizeOf(ctx context.Context, repo, base, head string) (wf.SizeReport, error) {
	a.GH.Fresh()
	v, err := a.GH.REST(ctx, "GET", fmt.Sprintf("/repos/%s/compare/%s...%s", repo, url.PathEscape(base), url.PathEscape(head)), nil)
	if err != nil {
		return wf.SizeReport{}, err
	}
	m, _ := v.(map[string]any)
	rep := wf.SizeReport{Base: base, Head: head}
	if mb, _ := m["merge_base_commit"].(map[string]any); mb != nil {
		rep.Base, _ = mb["sha"].(string)
	}
	if cs, _ := m["commits"].([]any); len(cs) > 0 {
		if last, _ := cs[len(cs)-1].(map[string]any); last != nil {
			rep.Head, _ = last["sha"].(string)
		}
	}
	files, _ := m["files"].([]any)
	for _, f := range files {
		fm, _ := f.(map[string]any)
		name, _ := fm["filename"].(string)
		add, _ := fm["additions"].(float64)
		rep.Raw += int(add)
		if isCode(name) {
			rep.Code += int(add)
		}
		rep.Files = append(rep.Files, fmt.Sprintf("%s +%d", name, int(add)))
	}
	rep.Over = rep.Code > wf.SizeCodeLimit || rep.Raw > wf.SizeRawLimit
	return rep, nil
}

// PlanReq is PlanLayers's input.
type PlanReq struct {
	Repo, Stack, Source, SourceHead, PlanRef string
	Layers                                   []wf.LayerPlan
}

// PlanReply is the cut: one commit per layer, each a prefix of the next, and the top tree equal to the pinned head.
type PlanReply struct {
	Base      string
	Commits   []string
	Uncovered []string // changed files no layer named; they went to the top layer
	PlanRef   string
}

// PlanLayers turns path-based cut points into layer commits. The commits carry the source head's dates and a fixed
// identity, so a retry produces the same SHAs. The plan ref (a non-PR branch) is pushed first: it is the durable
// checkpoint every later layer push reads from.
func (a *A) PlanLayers(ctx context.Context, req PlanReq) (PlanReply, error) {
	var rep PlanReply
	dir, _, head, err := a.EnsureWorkspace(ctx, req.Repo, req.Source)
	if err != nil {
		return rep, err
	}
	if req.SourceHead != "" && head != req.SourceHead {
		return rep, nonRetryable("unexpected_tip", fmt.Sprintf("source %s is at %s, the plan pinned %s", req.Source, head, req.SourceHead))
	}
	env, err := a.gitEnv(ctx)
	if err != nil {
		return rep, err
	}
	g := func(args ...string) (string, error) { return a.git(ctx, dir, env, args...) }
	if rep.Base, err = g("merge-base", "origin/main", head); err != nil {
		return rep, fmt.Errorf("merge-base: %s", rep.Base)
	}
	out, err := g("diff", "--name-only", "--no-renames", rep.Base, head)
	if err != nil {
		return rep, fmt.Errorf("diff: %s", out)
	}
	changed := strings.Fields(out)
	owner := map[string]int{}
	for _, f := range changed {
		owner[f] = -1
		for i, l := range req.Layers {
			for _, p := range l.Paths {
				p = strings.TrimSuffix(strings.TrimSpace(p), "/")
				if p != "" && (f == p || strings.HasPrefix(f, p+"/")) && owner[f] < 0 {
					owner[f] = i
				}
			}
		}
		if owner[f] < 0 {
			owner[f] = len(req.Layers) - 1
			rep.Uncovered = append(rep.Uncovered, f)
		}
	}
	date, _ := g("show", "-s", "--format=%cI", head)
	cenv := append(env, "GIT_AUTHOR_NAME=spike-bot", "GIT_AUTHOR_EMAIL=spike-bot@users.noreply.github.com",
		"GIT_COMMITTER_NAME=spike-bot", "GIT_COMMITTER_EMAIL=spike-bot@users.noreply.github.com",
		"GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	prev := rep.Base
	if out, err := g("checkout", "-q", "--detach", prev); err != nil {
		return rep, fmt.Errorf("checkout base: %s", out)
	}
	for i, l := range req.Layers {
		var mine []string
		for _, f := range changed {
			if owner[f] == i {
				mine = append(mine, f)
			}
		}
		sort.Strings(mine)
		for _, f := range mine {
			if _, err := g("cat-file", "-e", head+":"+f); err == nil {
				if out, err := g("checkout", head, "--", f); err != nil {
					return rep, fmt.Errorf("take %s: %s", f, out)
				}
			} else if out, err := g("rm", "-q", "--ignore-unmatch", "--", f); err != nil {
				return rep, fmt.Errorf("remove %s: %s", f, out)
			}
		}
		msg := fmt.Sprintf("feat(stack): layer %d of %d\n\n%s\n\nStack %s, layer %s.", i+1, len(req.Layers), l.Purpose, req.Stack, l.ID)
		cmd := []string{"-c", "commit.gpgsign=false", "commit", "-q", "--allow-empty", "-m", msg}
		if out, err := a.git(ctx, dir, cenv, cmd...); err != nil {
			return rep, fmt.Errorf("commit layer %d: %s", i+1, out)
		}
		prev, _ = g("rev-parse", "HEAD")
		rep.Commits = append(rep.Commits, prev)
	}
	top, _ := g("rev-parse", prev+"^{tree}")
	want, _ := g("rev-parse", head+"^{tree}")
	if top != want {
		return rep, nonRetryable("unsafe_cut", "the top layer's tree is not the pinned head's tree")
	}
	if out, err := a.scan(ctx, dir, "--no-banner", "--redact", "--log-opts="+rep.Base+".."+prev, "."); err != nil {
		return rep, nonRetryable("scan_failed", "outgoing scan: "+tail(out))
	}
	rep.PlanRef = req.PlanRef
	if out, err := g("push", "-q", "origin", "+"+prev+":refs/heads/"+req.PlanRef); err != nil {
		return rep, fmt.Errorf("push plan ref: %s", out)
	}
	_, _ = g("checkout", "-q", "--detach", head)
	return rep, nil
}

// PushLayer publishes one planned commit to its layer branch and confirms the remote tip. A branch already at the
// commit is adopted; one at another commit stops publication (an unexpected tip).
func (a *A) PushLayer(ctx context.Context, repo, planRef, branch, sha string) (string, error) {
	a.GH.Fresh()
	if cur, err := a.GH.GetBranchSHA(ctx, repo, branch); err == nil && cur != "" {
		if cur == sha {
			return "adopted", nil
		}
		return "", nonRetryable("unexpected_tip", fmt.Sprintf("%s is at %s, the plan has %s", branch, cur, sha))
	}
	dir, _, _, err := a.EnsureWorkspace(ctx, repo, planRef)
	if err != nil {
		return "", err
	}
	env, err := a.gitEnv(ctx)
	if err != nil {
		return "", err
	}
	if out, err := a.git(ctx, dir, env, "push", "-q", "origin", sha+":refs/heads/"+branch); err != nil {
		return "", fmt.Errorf("push %s: %s", branch, out)
	}
	a.GH.Fresh()
	cur, err := a.GH.GetBranchSHA(ctx, repo, branch)
	if err != nil || cur != sha {
		return "", fmt.Errorf("remote tip of %s is %q after the push, want %s", branch, cur, sha)
	}
	return "pushed", nil
}

// OpenLayerPR opens the layer's PR against its base, or adopts the open one for the branch after checking its base.
func (a *A) OpenLayerPR(ctx context.Context, repo, branch, base, title, body string) (int, error) {
	a.GH.Fresh()
	v, err := a.GH.REST(ctx, "GET", "/repos/"+repo+"/pulls?state=open&head="+strings.Split(repo, "/")[0]+":"+branch, nil)
	if err != nil {
		return 0, err
	}
	if l, _ := v.([]any); len(l) > 0 {
		m, _ := l[0].(map[string]any)
		n, _ := m["number"].(float64)
		b, _ := m["base"].(map[string]any)
		if ref, _ := b["ref"].(string); ref != base {
			return 0, nonRetryable("unexpected_base", fmt.Sprintf("PR #%d for %s targets %s, the plan has %s", int(n), branch, ref, base))
		}
		return int(n), nil
	}
	v, err = a.GH.REST(ctx, "POST", "/repos/"+repo+"/pulls", map[string]any{"title": title, "head": branch, "base": base, "body": body})
	if err != nil {
		return 0, err
	}
	m, _ := v.(map[string]any)
	n, _ := m["number"].(float64)
	return int(n), nil
}

// RetargetReply says what the retarget found and left.
type RetargetReply struct {
	Before, After string
	Changed       bool // this call changed the base (false: GitHub or someone had already retargeted it)
	State         string
}

// RetargetPR moves a PR's base and reads it back.
func (a *A) RetargetPR(ctx context.Context, repo string, n int, base string) (RetargetReply, error) {
	a.GH.Fresh()
	p, err := a.GH.GetPR(ctx, repo, n)
	if err != nil {
		return RetargetReply{}, err
	}
	rep := RetargetReply{Before: p.BaseRef, State: p.State}
	if p.BaseRef != base && p.State == "open" {
		if _, err := a.GH.REST(ctx, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repo, n), map[string]any{"base": base}); err != nil {
			return rep, err
		}
		rep.Changed = true
	}
	a.GH.Fresh()
	if p, err = a.GH.GetPR(ctx, repo, n); err != nil {
		return rep, err
	}
	rep.After, rep.State = p.BaseRef, p.State
	return rep, nil
}

// ClosePR comments and closes a PR (a superseded layer or source PR). Closing a closed PR is a no-op.
func (a *A) ClosePR(ctx context.Context, repo string, n int, comment string) error {
	if comment != "" {
		if _, err := a.GH.CreateIssueComment(ctx, repo, n, comment); err != nil {
			return err
		}
	}
	_, err := a.GH.REST(ctx, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", repo, n), map[string]any{"state": "closed"})
	return err
}

// BindLayer sends stack_state to a layer's PR workflow by signal-with-start, so the binding works whether it arrives
// before or after the gateway's opened event.
func (a *A) BindLayer(ctx context.Context, in workflows.PRInput, s wf.StackState) error {
	id := workflows.PRID(in.Repo, in.PR)
	_, err := a.TC.SignalWithStartWorkflow(ctx, id, wf.SigStackState, s, client.StartWorkflowOptions{
		ID: id, TaskQueue: "loops",
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE,
	}, workflows.PR, in)
	return err
}

// SignalStack sends a signal to a running workflow (stack to P, or P to its stack). A workflow that has ended is
// not an error: there is nothing to tell it.
func (a *A) SignalStack(ctx context.Context, id, name string, arg any) (bool, error) {
	err := a.TC.SignalWorkflow(ctx, id, "", name, arg)
	var nf *serviceerror.NotFound
	if errors.As(err, &nf) {
		return false, nil
	}
	return err == nil, err
}

// StartLateStack signal-with-starts the stack for a late split (P's split_requested).
func (a *A) StartLateStack(ctx context.Context, in workflows.StackInput, r wf.SplitRequest) error {
	id := workflows.StackID(in.Repo, in.ID) // the stack's workflow ID, not its short id (round 10 started one as pr101-c207d7)
	_, err := a.TC.SignalWithStartWorkflow(ctx, id, wf.SigSplitRequested, r, client.StartWorkflowOptions{
		ID: id, TaskQueue: "loops",
		WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
		WorkflowIDReusePolicy:    enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE,
	}, workflows.Stack, in)
	return err
}

// BaseFixReply is a base fix's outcome.
type BaseFixReply struct {
	Before, After string
	Clean         bool // the merge applied without conflicts
	Moved         bool // the branch moved (false: it already contained the predecessor's tip)
}

// BaseFixLayer merges the predecessor's tip into a layer branch, scans and pushes: the fenced base fix that carries a
// lower-layer change upward. A conflict aborts and fails (a fix run resolves it).
func (a *A) BaseFixLayer(ctx context.Context, repo, branch, pred string) (BaseFixReply, error) {
	var rep BaseFixReply
	dir, _, head, err := a.EnsureWorkspace(ctx, repo, branch)
	if err != nil {
		return rep, err
	}
	rep.Before, rep.After = head, head
	env, err := a.gitEnv(ctx)
	if err != nil {
		return rep, err
	}
	cenv := append(env, "GIT_AUTHOR_NAME=spike-bot", "GIT_AUTHOR_EMAIL=spike-bot@users.noreply.github.com",
		"GIT_COMMITTER_NAME=spike-bot", "GIT_COMMITTER_EMAIL=spike-bot@users.noreply.github.com")
	if out, err := a.git(ctx, dir, env, "merge-base", "--is-ancestor", "origin/"+pred, "HEAD"); err == nil {
		rep.Clean = true
		return rep, nil // already contains the predecessor's tip
	} else if strings.Contains(out, "fatal") {
		return rep, fmt.Errorf("ancestry: %s", out)
	}
	if out, err := a.git(ctx, dir, cenv, "-c", "commit.gpgsign=false", "merge", "--no-edit", "-m", "Merge "+pred+" into "+branch, "origin/"+pred); err != nil {
		_, _ = a.git(ctx, dir, env, "merge", "--abort")
		return rep, nonRetryable("conflict", "base fix conflicts: "+tail(out))
	}
	rep.Clean = true
	if out, err := a.scan(ctx, dir, "--no-banner", "--redact", "--log-opts=origin/"+branch+"..HEAD", "."); err != nil {
		return rep, nonRetryable("scan_failed", "outgoing scan: "+tail(out))
	}
	if out, err := a.git(ctx, dir, env, "push", "-q", "origin", "HEAD:refs/heads/"+branch); err != nil {
		return rep, fmt.Errorf("push %s: %s", branch, out)
	}
	rep.After, _ = a.git(ctx, dir, env, "rev-parse", "HEAD")
	rep.Moved = rep.After != rep.Before
	return rep, nil
}

// ContainsCommit reports whether sha contains ancestor (the merge commit contains the layer's tip).
func (a *A) ContainsCommit(ctx context.Context, repo, ancestor, sha string) (bool, error) {
	a.GH.Fresh()
	v, err := a.GH.REST(ctx, "GET", fmt.Sprintf("/repos/%s/compare/%s...%s", repo, ancestor, sha), nil)
	if err != nil {
		return false, err
	}
	m, _ := v.(map[string]any)
	st, _ := m["status"].(string)
	return st == "ahead" || st == "identical", nil
}

// PostStatus posts a commit status. The size-review status goes out as the reviews App (the design's grant); without
// one it goes out as the spike App.
func (a *A) PostStatus(ctx context.Context, repo, sha, context_, state, desc string) (string, error) {
	gh, who := a.Reviews, "reviews App"
	if gh == nil {
		gh, who = a.GH, "spike App"
	}
	if len(desc) > 140 {
		desc = desc[:140]
	}
	_, err := gh.REST(ctx, "POST", fmt.Sprintf("/repos/%s/statuses/%s", repo, sha), map[string]any{"state": state, "context": context_, "description": desc})
	if err != nil && gh != a.GH {
		who = "spike App (reviews App refused: " + tail(err.Error()) + ")"
		_, err = a.GH.REST(ctx, "POST", fmt.Sprintf("/repos/%s/statuses/%s", repo, sha), map[string]any{"state": state, "context": context_, "description": desc})
	}
	return who, err
}

// scan runs the outgoing secret scan over a log range in dir.
func (a *A) scan(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, a.Cfg.GitleaksPath, append([]string{"git"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// ---------- branch registrations (the router's register_branch record; a file store in the spike) ----------

func (a *A) regPath() string { return filepath.Join(a.Cfg.StateDir, "stack", "registry.json") }

func (a *A) withRegistry(fn func(m map[string]wf.Registration) bool) error {
	p := a.regPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	lf, err := os.OpenFile(p+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()
	m := map[string]wf.Registration{}
	if b, err := os.ReadFile(p); err == nil {
		if err := json.Unmarshal(b, &m); err != nil {
			return err
		}
	}
	if !fn(m) {
		return nil
	}
	b, _ := json.MarshalIndent(m, "", " ")
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// RegisterBranch writes (or updates) a branch's registration. Fields left empty keep their recorded value.
func (a *A) RegisterBranch(_ context.Context, r wf.Registration) error {
	return a.withRegistry(func(m map[string]wf.Registration) bool {
		cur := m[r.Branch]
		if r.Stack != "" {
			cur.Stack = r.Stack
		}
		if r.Layer != "" {
			cur.Layer = r.Layer
		}
		if r.PR > 0 {
			cur.PR = r.PR
		}
		if r.State != "" {
			cur.State = r.State
		}
		if r.Revision > 0 {
			cur.Revision = r.Revision
		}
		cur.Branch = r.Branch
		cur.Updated = time.Now().UTC().Format(time.RFC3339)
		m[r.Branch] = cur
		return true
	})
}

// ReadRegistration returns the branch's registration, or an empty one.
func (a *A) ReadRegistration(_ context.Context, branch string) (wf.Registration, error) {
	var out wf.Registration
	err := a.withRegistry(func(m map[string]wf.Registration) bool { out = m[branch]; return false })
	return out, err
}
