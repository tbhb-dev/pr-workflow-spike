// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"testing"

	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

func TestMainStepResult(t *testing.T) {
	for stage, want := range map[string]string{"main-red": "red", "main-broken": "red", "main-unknown": "unknown"} {
		if got := mainStepResult(stage); got != want {
			t.Errorf("%s: got %s want %s", stage, got, want)
		}
	}
}

func TestLifeStateDid(t *testing.T) {
	l := &LifeState{Emitted: []string{"merged"}}
	if !l.did("merged") || l.did("done") {
		t.Fatal("did() wrong")
	}
}

// lifeProbe drives stageChanged through a PR's stages, repeating each, and returns the resulting state.
func lifeProbe(ctx workflow.Context, stages []string) (LifeState, error) {
	in := PRInput{Repo: "o/r", PR: 7}
	view := &PRView{Head: "abc"}
	view.Life.noteState(in, 3)
	for _, st := range stages {
		view.Stage = st
		stageChanged(ctx, in, view)
		stageChanged(ctx, in, view)
	}
	view.Life.firstVerdict(ctx, in, "abc")
	view.Life.firstVerdict(ctx, in, "def")
	return view.Life, nil
}

func TestStageChangedOncePerStage(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(lifeProbe)
	env.ExecuteWorkflow(lifeProbe, []string{"merged", "done"})
	var got LifeState
	if err := env.GetWorkflowResult(&got); err != nil {
		t.Fatal(err)
	}
	want := []string{"merged", "done", "first_verdict"}
	if len(got.Emitted) != len(want) {
		t.Fatalf("emitted %v, want %v", got.Emitted, want)
	}
	for i := range want {
		if got.Emitted[i] != want[i] {
			t.Fatalf("emitted %v, want %v", got.Emitted, want)
		}
	}
	if got.Issue != 3 || got.MergedMs == 0 || got.VerdictMs == 0 {
		t.Fatalf("state %+v", got)
	}
}
