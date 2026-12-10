// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

// The build picker's size gate and sizing review, and the handoff of a recorded cut to a stack.

import (
	"fmt"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// Issue labels the spike reads as knobs for the stack demonstrations.
const (
	LabelNoSizeGate   = "no-size-gate"                  // publish one PR whatever its size (seeds a late split)
	LabelBindDelay    = "stack-bind-delay"              // hold the top layer's binding 3 minutes after its PR opens
	LabelRegAsWritten = "stack-registration-as-written" // write each registration once, never mark it terminal
	bindDelayKnob     = 3 * time.Minute
)

// sizeGate applies the size gate to the build's pushed head. It returns split=true when a stack took the change.
func sizeGate(ctx workflow.Context, in BuildInput, issue wf.IssueInfo, res *wf.RunResult) (bool, error) {
	if hasLabel(issue.Labels, LabelNoSizeGate) {
		return false, nil
	}
	var sz wf.SizeReport
	if err := workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 5), wf.ActSizeOf, in.Repo, "main", res.Branch).Get(ctx, &sz); err != nil {
		return false, err
	}
	if !sz.Over {
		return false, nil
	}
	setStage(ctx, "size_review_needed")
	key := fmt.Sprintf("%s/issue-%d/sizing/%d", in.Repo, in.Issue, in.Attempt)
	cctx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: RunID(key), TaskQueue: "loops"})
	var sres wf.RunResult
	if err := workflow.ExecuteChildWorkflow(cctx, Run, RunWFInput{
		Run: wf.RunInput{Key: key, Repo: in.Repo, Profile: wf.ProfileSizing, Branch: res.Branch, Brief: sizingBrief(in, issue, sz), Issue: in.Issue},
		T:   in.T, Hosts: in.Hosts, Class: in.Class,
	}).Get(ctx, &sres); err != nil {
		return false, err
	}
	split, layers, reason, ok := ParseSizing(sres.Answer)
	if !ok {
		return false, temporal.NewNonRetryableApplicationError("the sizing review gave no readable SIZE block: "+tailString(sres.Answer, 300), "SizingUnreadable", nil)
	}
	state, desc := "success", "OVERRIDE: "+reason
	if split {
		var p []string
		for _, l := range layers {
			p = append(p, l.Purpose)
		}
		state, desc = "failure", fmt.Sprintf("SPLIT into %d layers: %s", len(layers), strings.Join(p, " / "))
	}
	var who string
	_ = workflow.ExecuteActivity(act(ctx, "loops-github", time.Minute, 0, 5), wf.ActPostStatus, in.Repo, sz.Head, "size-review", state, desc).Get(ctx, &who)
	res.Detail = fmt.Sprintf("%s; size code=%d raw=%d; size-review %s by %s (%s)", res.Detail, sz.Code, sz.Raw, state, who, sres.Key)
	if !split {
		return false, nil
	}
	// split_recorded: hand the cut to the stack, which owns the issue from here.
	sid := fmt.Sprintf("i%d-%d", in.Issue, in.Attempt)
	sin := StackInput{Repo: in.Repo, ID: sid, Issue: in.Issue, Title: issue.Title, Source: res.Branch, SourceHead: sz.Head, Layers: layers,
		MarkTerminal: !hasLabel(issue.Labels, LabelRegAsWritten), T: in.T, Hosts: in.Hosts, Class: in.Class}
	if hasLabel(issue.Labels, LabelBindDelay) {
		sin.BindDelay = make([]time.Duration, len(layers))
		sin.BindDelay[len(layers)-1] = bindDelayKnob
	}
	sctx := workflow.WithChildOptions(ctx, workflow.ChildWorkflowOptions{WorkflowID: StackID(in.Repo, sid), TaskQueue: "loops",
		ParentClosePolicy: enumspb.PARENT_CLOSE_POLICY_ABANDON})
	f := workflow.ExecuteChildWorkflow(sctx, Stack, sin)
	if err := f.GetChildWorkflowExecution().Get(ctx, nil); err != nil {
		return false, err
	}
	setStage(ctx, "split_recorded")
	res.Detail += "; split_recorded: " + StackID(in.Repo, sid)
	return true, nil
}

func tailString(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func sizingBrief(in BuildInput, issue wf.IssueInfo, sz wf.SizeReport) string {
	return fmt.Sprintf(`You are the sizing reviewer for a change another model wrote for issue #%d (%s). You did not write it.
Do not edit, commit or run anything that changes files. You may read files in this checkout (HEAD is the change; its base is origin/main).

The change is over the size limit: %d added code lines (limit %d), %d added lines in all (limit %d). Changed files with added lines:
%s

Decide one of:
- SPLIT: cut it into 2 or 3 layers, bottom first, prerequisites first. Each layer is a set of paths (files or directories); every
  changed file belongs to exactly one layer. Each layer, on top of the layers below it, must build, pass its own tests, and be safe
  to land alone. Keep each layer under the limit if you can.
- OVERRIDE: it cannot be cut safely; give the reason.

End your answer with exactly one of these blocks and nothing after it:

SIZE: SPLIT
LAYER: <purpose, one line> | <path>, <path>
LAYER: <purpose, one line> | <path>, <path>

or

SIZE: OVERRIDE <reason, one line>
`, in.Issue, issue.Title, sz.Code, wf.SizeCodeLimit, sz.Raw, wf.SizeRawLimit, strings.Join(sz.Files, "\n"))
}
