// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// progressProbe runs stageChanged for each stage, sleeping between them, and returns LastProgress after each.
func progressProbe(ctx workflow.Context, stages []string) ([]string, error) {
	in := PRInput{Repo: "o/r", PR: 7}
	view := &PRView{Head: "abc"}
	key := temporal.NewSearchAttributeKeyString(wf.SALastProgress)
	var got []string
	for _, st := range stages {
		if err := workflow.Sleep(ctx, time.Minute); err != nil {
			return nil, err
		}
		view.Stage = st
		stageChanged(ctx, in, view)
		v, _ := workflow.GetTypedSearchAttributes(ctx).GetString(key)
		got = append(got, v)
	}
	return got, nil
}

// Every stage transition upserts LastProgress with the workflow time as RFC 3339.
func TestLastProgressSetAtEachTransition(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(progressProbe)
	start := env.Now()
	env.ExecuteWorkflow(progressProbe, []string{"ci", "review", "merge", "merged"})
	var got []string
	if err := env.GetWorkflowResult(&got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("got %v", got)
	}
	for i, v := range got {
		want := start.Add(time.Duration(i+1) * time.Minute).UTC().Format(time.RFC3339)
		if v != want {
			t.Errorf("transition %d: LastProgress %q, want %q", i, v, want)
		}
	}
}
