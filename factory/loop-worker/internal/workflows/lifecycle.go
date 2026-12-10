// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/telemetry"
)

// LifeState is what a PR workflow knows about its own lifecycle, all from workflow.Now at each transition, so a
// restart or a replay never loses or double-counts a duration. It rides in PRInput across continue-as-new.
// Emitted holds the stages already reported, so a carried-over state reports each once.
type LifeState struct {
	Issue     int
	ReadyMs   int64 // the issue became Ready (Intake start), from the Build's signal
	PROpenMs  int64
	VerdictMs int64
	MergedMs  int64
	Emitted   []string
}

// LifeMeta is the Build workflow's signal to the PR workflow once it has opened the PR.
type LifeMeta struct {
	Issue    int
	ReadyMs  int64
	PROpenMs int64
	Load     bool // the issue is a load issue: the PR's runs use load mode
}

const (
	SigLifeMeta       = "life_meta"
	ActSignalLifeMeta = "SignalLifeMeta"
	lifeTier          = "model" // every spike PR is model-built; the spike has no tier 0 PR
	lifeKind          = "build" // fix-forward PRs (kind main-fix) are not built yet
)

func (l *LifeState) did(stage string) bool {
	for _, s := range l.Emitted {
		if s == stage {
			return true
		}
	}
	return false
}

// lifeEvent writes one lifecycle record (a structured log) through the SDK logger, which skips replays and adds
// the workflow's own keys. Keys the workflow id cannot give (issue, PR, head) are added here.
func lifeEvent(ctx workflow.Context, repo string, issue, pr int, head, stage string, atMs int64, extra ...any) {
	telemetry.NoteIssue(repo, pr, issue)
	derived := telemetry.ParseWorkflowID(workflow.GetInfo(ctx).WorkflowExecution.ID)
	kv := []any{"event.name", "lifecycle", "stage", stage, "at_ms", atMs, "tier", lifeTier, "kind", lifeKind}
	// spike.issue is not added here: the logger already emits it, resolved through NoteIssue above.
	if derived.PR == 0 && pr > 0 {
		kv = append(kv, "spike.pr", pr)
	}
	if head != "" {
		kv = append(kv, "spike.head_sha", head)
	}
	workflow.GetLogger(ctx).Info("lifecycle", append(kv, extra...)...)
}

// lifeObserve records one duration in spike_stage_seconds; d <= 0 or an unknown start (ms == 0) records nothing.
func lifeObserve(ctx workflow.Context, repo, pair string, fromMs int64) {
	if fromMs <= 0 {
		return
	}
	d := time.Duration(workflow.Now(ctx).UnixMilli()-fromMs) * time.Millisecond
	if d < 0 {
		d = 0
	}
	workflow.GetMetricsHandler(ctx).WithTags(map[string]string{"repo": repo, "tier": lifeTier, "kind": lifeKind, "stage_pair": pair}).
		Timer("spike_stage_seconds").Record(d)
}

func lifeCount(ctx workflow.Context, name string, tags map[string]string) {
	workflow.GetMetricsHandler(ctx).WithTags(tags).Counter(name).Inc(1)
}

// stageChanged sets the stage search attribute and reports the lifecycle transition the new stage means.
func stageChanged(ctx workflow.Context, in PRInput, view *PRView) {
	setStage(ctx, view.Stage)
	markProgress(ctx)
	l := &view.Life
	now := workflow.Now(ctx).UnixMilli()
	once := func(stage string, fn func()) {
		if l.did(stage) {
			return
		}
		l.Emitted = append(l.Emitted, stage)
		fn()
	}
	switch view.Stage {
	case "merged":
		once("merged", func() {
			l.MergedMs = now
			lifeEvent(ctx, in.Repo, l.Issue, in.PR, view.Head, "merged", now)
			lifeObserve(ctx, in.Repo, "verdict_to_merged", l.VerdictMs)
			lifeCount(ctx, "spike_merge_total", map[string]string{"repo": in.Repo, "result": "merged"})
		})
	case "closed":
		once("closed", func() {
			lifeEvent(ctx, in.Repo, l.Issue, in.PR, view.Head, "failed", now, "reason", "closed_unmerged")
			lifeCount(ctx, "spike_merge_total", map[string]string{"repo": in.Repo, "result": "closed"})
		})
	case "done":
		once("done", func() {
			lifeEvent(ctx, in.Repo, l.Issue, in.PR, view.Head, "main_green", now)
			lifeObserve(ctx, in.Repo, "merged_to_main_green", l.MergedMs)
			lifeEvent(ctx, in.Repo, l.Issue, in.PR, view.Head, "done", now)
			lifeObserve(ctx, in.Repo, "ready_to_done", l.ReadyMs)
			lifeCount(ctx, "spike_main_step_total", map[string]string{"repo": in.Repo, "result": "green"})
		})
	case "main-red", "main-broken", "main-unknown":
		once(view.Stage, func() {
			lifeEvent(ctx, in.Repo, l.Issue, in.PR, view.Head, "failed", now, "reason", view.Stage)
			lifeCount(ctx, "spike_main_step_total", map[string]string{"repo": in.Repo, "result": mainStepResult(view.Stage)})
		})
	}
}

// mainStepResult maps a PR view stage to the contract's spike_main_step_total result label.
func mainStepResult(stage string) string {
	switch stage {
	case "main-red", "main-broken":
		return "red"
	}
	return "unknown"
}

// firstVerdict records the first review verdict of the PR (any head) once.
func (l *LifeState) firstVerdict(ctx workflow.Context, in PRInput, head string) {
	if l.did("first_verdict") {
		return
	}
	l.Emitted = append(l.Emitted, "first_verdict")
	now := workflow.Now(ctx).UnixMilli()
	l.VerdictMs = now
	lifeEvent(ctx, in.Repo, l.Issue, in.PR, head, "first_verdict", now)
	lifeObserve(ctx, in.Repo, "pr_open_to_first_verdict", l.PROpenMs)
}

// noteState learns the issue and head from a PR read.
func (l *LifeState) noteState(in PRInput, issue int) {
	if issue > 0 && l.Issue == 0 {
		l.Issue = issue
	}
	telemetry.NoteIssue(in.Repo, in.PR, l.Issue)
}
