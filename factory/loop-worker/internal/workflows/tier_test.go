// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// mergedAfter reads a green PR at head h1 until read n, when it shows merged.
func mergedAfter(n int) func(int) wf.PRState {
	return func(i int) wf.PRState {
		st := green("h1")
		if i >= n {
			st.Merged, st.Open = true, false
		}
		return st
	}
}

// Tier 0: the auto App approves at the head, no review run is launched, the view records review_tier=0, and
// the merge policy is asked with the tier 0 facts.
func TestTier0ApprovesWithoutAReviewRun(t *testing.T) {
	f := &fakeGH{tier: "tier0", read: mergedAfter(4)}
	env := newEnv(t, f)
	reviews := 0
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in RunWFInput) (wf.RunResult, error) {
		if in.Run.Profile == wf.ProfileReview {
			reviews++
		}
		return wf.RunResult{}, nil
	})
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	pv := view(t, env)
	if reviews != 0 || len(f.approved) != 1 || f.approved[0] != "h1" {
		t.Fatalf("review runs=%d approvals=%v", reviews, f.approved)
	}
	if pv.ReviewTier == nil || *pv.ReviewTier != 0 || pv.Reviews != 0 {
		t.Fatalf("review_tier=%v reviews=%d", pv.ReviewTier, pv.Reviews)
	}
	if len(f.merges) == 0 {
		t.Fatal("the merge policy was not asked")
	}
	if q := f.merges[0]; !q.Tier0 || q.AppApprovedHead != "h1" || q.ReviewRunID != "" || q.CIConclusion != "success" || q.Head != "h1" {
		t.Fatalf("merge query %+v", q)
	}
}

// Model review: unchanged. The review run is launched, the auto App approves nothing, and the merge policy
// sees the run's verdict at the head.
func TestModelReviewIsUnchanged(t *testing.T) {
	f := &fakeGH{read: mergedAfter(3)}
	env := newEnv(t, f)
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{}, nil).After(time.Hour)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigAgent, wf.AgentSignal{Run: view(t, env).Active, Kind: wf.VerdictApprove, Note: "ok"})
	}, 2*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	pv := view(t, env)
	if pv.Reviews != 1 || len(f.approved) != 0 || pv.ReviewTier != nil {
		t.Fatalf("approvals=%v review_tier=%v review runs=%d", f.approved, pv.ReviewTier, pv.Reviews)
	}
	if len(f.merges) == 0 {
		t.Fatal("the merge policy was not asked")
	}
	if q := f.merges[0]; q.Tier0 || q.ReviewVerdict != "GO" || q.ReviewHead != "h1" || !strings.Contains(q.ReviewRunID, "/review/") || q.ReviewRunID == q.MakerRunID {
		t.Fatalf("merge query %+v", q)
	}
}

// A merge the policy denies does not happen, and the reason is recorded once.
func TestMergeDeniedByPolicyRecordsAReason(t *testing.T) {
	f := &fakeGH{tier: "tier0", denyMerge: true, read: func(int) wf.PRState { return green("h1") }}
	env := newEnv(t, f)
	merged := 0
	env.OnActivity(wf.ActMergePR, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(func(...any) (string, error) {
		merged++
		return "enqueued", nil
	}).Maybe()
	var pv PRView
	env.RegisterDelayedCallback(func() { pv = view(t, env) }, 10*time.Minute)
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 11*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if merged != 0 || len(f.merges) < 2 {
		t.Fatalf("merges=%d asked=%d", merged, len(f.merges))
	}
	n := 0
	for _, r := range pv.Reactions {
		if strings.Contains(r, "merge denied by policy") && strings.Contains(r, "merge-ci-green-at-head") {
			n++
		}
	}
	if n != 1 || !strings.Contains(pv.LastError, "merge denied by policy") {
		t.Fatalf("reactions %q last error %q", pv.Reactions, pv.LastError)
	}
}
