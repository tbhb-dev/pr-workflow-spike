// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

// The PR workflow's side of a stack: the registration hold before binding, the layer's reports to its stack, the
// stack context in a layer's review brief, and a late split request from a typed split BLOCK.

import (
	"fmt"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// ActStartLateStack signal-with-starts the stack for a late split.
const ActStartLateStack = "StartLateStack"

// stackGate runs before any stage and before terminal handling. It returns hold (wait, then read again) or end (the
// workflow ends here, with no stage child and no issue close).
func stackGate(ctx workflow.Context, in PRInput, view *PRView, st wf.PRState, regDirty *bool, superseded string, splitPending bool) (hold, end bool, err error) {
	note := func(s string) { view.Reactions = append(view.Reactions, s) }
	gh := act(ctx, "loops-github", 2*time.Minute, 0, 5)
	if superseded != "" {
		// The replacement layers are bound: close this PR and end closed, without releasing the issue.
		if st.Open {
			if err := workflow.ExecuteActivity(gh, wf.ActClosePR, in.Repo, in.PR, "Superseded by a stack. "+superseded).Get(ctx, nil); err != nil {
				return false, false, err
			}
		}
		note("superseded: " + superseded)
		view.Stage = "superseded"
		stageChanged(ctx, in, view)
		return false, true, nil
	}
	if view.Layer != nil {
		return false, false, nil
	}
	if splitPending {
		if view.Stage != "split_planning" {
			view.Stage = "split_planning"
			stageChanged(ctx, in, view)
		}
		return true, false, nil
	}
	if *regDirty || view.Stage == "awaiting_binding" {
		var r wf.Registration
		if err := workflow.ExecuteActivity(act(ctx, "loops", time.Minute, 0, 5), wf.ActReadRegistration, st.HeadRef).Get(ctx, &r); err != nil {
			return false, false, err
		}
		view.Registration = r
		*regDirty = false
	}
	r := view.Registration
	if !r.Registered() {
		return false, false, nil
	}
	if r.Terminal() {
		// The stack marked this layer finished: no stage and no issue close. A PR reopened after that is closed again.
		note(fmt.Sprintf("registration of %s marks layer %s of %s %s; no stage, no issue close", r.Branch, r.Layer, r.Stack, r.State))
		if st.Open && !st.Merged {
			msg := fmt.Sprintf("This branch was layer %s of stack `%s`, which marked it %s. Closing it again without starting any review or fix.", r.Layer, r.Stack, r.State)
			if err := workflow.ExecuteActivity(gh, wf.ActClosePR, in.Repo, in.PR, msg).Get(ctx, nil); err != nil {
				return false, false, err
			}
		}
		view.Stage = "layer_" + r.State
		stageChanged(ctx, in, view)
		return false, true, nil
	}
	if view.Stage != "awaiting_binding" {
		note(fmt.Sprintf("head branch %s is registered as layer %s of %s (%s) and this execution is unbound: holding, no stage (row 5)", r.Branch, r.Layer, r.Stack, r.State))
		view.Stage = "awaiting_binding"
		stageChanged(ctx, in, view)
	}
	return true, false, nil
}

// layerReport tells the layer's stack about a new head or a terminal.
func layerReport(ctx workflow.Context, in PRInput, view *PRView, st wf.PRState, kind string) {
	l := view.Layer
	s := wf.LayerState{MsgID: fmt.Sprintf("pr%d/%s/%s/%s", in.PR, kind, st.HeadSHA, st.MergeSHA), Layer: l.Layer, Revision: l.Revision,
		PR: in.PR, Kind: kind, Head: st.HeadSHA, Stage: view.Stage, MergeSHA: st.MergeSHA}
	var ok bool
	_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 5), wf.ActSignalStack, l.Stack, wf.SigLayerState, s).Get(ctx, &ok)
	view.Reactions = append(view.Reactions, fmt.Sprintf("layer_state %s (head %s) to %s: delivered=%t", kind, short(st.HeadSHA), l.Stack, ok))
}

// reviewStackBrief returns the base a review diffs against and the stack part of its brief. A layer's reviewer judges
// the layer patch with the stack's goal and order; an unbound PR over the size limit may BLOCK with a typed cut.
func reviewStackBrief(ctx workflow.Context, in PRInput, view *PRView, st wf.PRState) (string, string) {
	if l := view.Layer; l != nil {
		return st.BaseRef, fmt.Sprintf("This pull request is layer %d of %d of a PR stack. %s\nJudge only this layer's patch: the diff against origin/%s. "+
			"The cumulative change from main (`git diff origin/main...HEAD`) is context. If a finding belongs in a lower layer, name that layer in your note.",
			l.Index, l.Count, l.Goal, st.BaseRef)
	}
	var sz wf.SizeReport
	if err := workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 3), wf.ActSizeOf, in.Repo, "main", st.HeadSHA).Get(ctx, &sz); err != nil || !sz.Over {
		return "", ""
	}
	view.Reactions = append(view.Reactions, fmt.Sprintf("head %s is over the size limit (code %d, raw %d): the review may ask for a split", short(st.HeadSHA), sz.Code, sz.Raw))
	return "", fmt.Sprintf("This pull request is over the size limit: %d added code lines (limit %d), %d added lines in all (limit %d). "+
		"If it mixes concerns that can land separately, BLOCK with a typed cut: put one line per layer in your note, bottom layer first, "+
		"in the form `SPLIT: <purpose> | <path>, <path>`, two or three layers, each path a file or directory, every changed file in exactly one layer, "+
		"each layer able to build and pass its tests on top of the layers below it. Use SPLIT lines only for a safe cut; otherwise review it as one change.",
		sz.Code, wf.SizeCodeLimit, sz.Raw, wf.SizeRawLimit)
}

// requestSplit sends split_requested to a new stack for this PR (signal-with-start) and reports whether it went.
func requestSplit(ctx workflow.Context, in PRInput, view *PRView, st wf.PRState, cut []wf.LayerPlan, key, ep string) bool {
	id := fmt.Sprintf("pr%d-%s", in.PR, ep)
	sin := StackInput{Repo: in.Repo, ID: id, Issue: st.Issue, Title: fmt.Sprintf("Split of #%d", in.PR), SourcePR: in.PR,
		MarkTerminal: true, T: in.T, Hosts: in.Hosts, Class: in.Class}
	r := wf.SplitRequest{MsgID: "split/" + key, PR: in.PR, Branch: st.HeadRef, Head: st.HeadSHA, Base: st.BaseRef, Issue: st.Issue, Cut: cut, Source: key}
	err := workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 5), ActStartLateStack, sin, r).Get(ctx, nil)
	view.Reactions = append(view.Reactions, fmt.Sprintf("typed split BLOCK from %s: %d layers; split_requested to %s: err=%v", key, len(cut), StackID(in.Repo, id), err))
	return err == nil
}
