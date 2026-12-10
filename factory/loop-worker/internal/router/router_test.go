// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package router

import (
	"context"
	"strings"
	"testing"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// fakeClient records the Temporal calls a routing decision makes. finished makes a start with the
// reject-duplicate policy fail the way the server does for an ID whose workflow has ended.
type fakeClient struct {
	client.Client
	starts   []enumspb.WorkflowIdReusePolicy
	signals  int
	finished bool
}

func (f *fakeClient) SignalWithStartWorkflow(_ context.Context, id, _ string, _ interface{}, o client.StartWorkflowOptions, _ interface{}, _ ...interface{}) (client.WorkflowRun, error) {
	f.starts = append(f.starts, o.WorkflowIDReusePolicy)
	if f.finished && o.WorkflowIDReusePolicy == enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE {
		return nil, &serviceerror.WorkflowExecutionAlreadyStarted{}
	}
	return nil, nil
}

func (f *fakeClient) SignalWorkflow(context.Context, string, string, string, interface{}) error {
	f.signals++
	return nil
}

func TestFinishedPRIsOnlyRestartedOnRequest(t *testing.T) {
	pr := func(action, label string) wf.Event {
		return wf.Event{Event: "pull_request", Action: action, Repo: "o/r", PR: 7, Branch: "agent/x", Label: label}
	}
	cases := []struct {
		name      string
		ev        wf.Event
		wantReuse enumspb.WorkflowIdReusePolicy
		restarts  bool
	}{
		{"closed", pr("closed", ""), enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE, false},
		{"labeled other", pr("labeled", "bug"), enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE, false},
		{"synchronize", pr("synchronize", ""), enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE, false},
		{"restart label", pr("labeled", wf.LabelRestart), enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE, true},
		{"restart comment", wf.Event{Event: "issue_comment", Action: "created", Repo: "o/r", PR: 7, Command: wf.LabelRestart},
			enumspb.WORKFLOW_ID_REUSE_POLICY_ALLOW_DUPLICATE, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeClient{finished: true}
			out, err := (&Router{TC: f}).Handle(context.Background(), c.ev)
			if err != nil {
				t.Fatalf("%s: %v", out, err)
			}
			if len(f.starts) != 1 || f.starts[0] != c.wantReuse {
				t.Fatalf("start policies %v, want [%v]", f.starts, c.wantReuse)
			}
			if got := strings.HasPrefix(out, "signal_with_start"); got != c.restarts {
				t.Fatalf("restarted=%v, want %v (%s)", got, c.restarts, out)
			}
		})
	}
}

func TestCommentWithoutRestartSignalsOnly(t *testing.T) {
	f := &fakeClient{}
	if _, err := (&Router{TC: f}).Handle(context.Background(), wf.Event{Event: "issue_comment", Repo: "o/r", PR: 7}); err != nil {
		t.Fatal(err)
	}
	if len(f.starts) != 0 || f.signals != 1 {
		t.Fatalf("starts %v signals %d", f.starts, f.signals)
	}
}
