// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// Predictions, written before the first run (go-testing-010):
//   - pr_20, pr_27, pr_30, pr_31 (PRs that ended in a few reads): the model agrees with the production
//     workflow on every event.
//   - pr_21 (the incident history: three agent runs, then a failure): the model agrees too, because the model
//     encodes the fixes the incident led to (F17, F18, F22).
//   - the same pr_21 against a model with F17 seeded back in ("unlaunched-counts") disagrees, or the
//     comparison would not distinguish the incident from its fix.
//     WRONG: it agreed. pr_21 has no run that failed to launch, and its review ended by a verdict, so neither
//     F17 nor F22 shows. The history ends in FixLimit after three fix runs, so the seed "fix-limit-4" (the
//     model allows a fourth fix) is the one the incident separates.
//   - a history cut short (a running workflow) agrees up to its last event.

// historyOutcomes reads each run child's outcome from the history, the oracle for the comparison.
func historyOutcomes(t *testing.T, h *historypb.History) func(string) (childOutcome, bool) {
	t.Helper()
	ids := map[int64]string{} // initiated event ID -> child workflow ID
	out := map[string]childOutcome{}
	dc := converter.GetDefaultDataConverter()
	for _, e := range h.Events {
		switch e.EventType {
		case enumspb.EVENT_TYPE_START_CHILD_WORKFLOW_EXECUTION_INITIATED:
			ids[e.EventId] = e.GetStartChildWorkflowExecutionInitiatedEventAttributes().WorkflowId
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_COMPLETED:
			a := e.GetChildWorkflowExecutionCompletedEventAttributes()
			var res wf.RunResult
			if err := dc.FromPayloads(a.Result, &res); err != nil {
				t.Fatalf("decode child result: %v", err)
			}
			out[a.WorkflowExecution.WorkflowId] = childOutcome{res: res}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_FAILED:
			out[e.GetChildWorkflowExecutionFailedEventAttributes().WorkflowExecution.WorkflowId] = childOutcome{err: true}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_CANCELED:
			out[e.GetChildWorkflowExecutionCanceledEventAttributes().WorkflowExecution.WorkflowId] = childOutcome{err: true}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_TIMED_OUT:
			out[e.GetChildWorkflowExecutionTimedOutEventAttributes().WorkflowExecution.WorkflowId] = childOutcome{err: true}
		case enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_TERMINATED:
			out[e.GetChildWorkflowExecutionTerminatedEventAttributes().WorkflowExecution.WorkflowId] = childOutcome{err: true}
		}
	}
	return func(id string) (childOutcome, bool) { o, ok := out[id]; return o, ok }
}

// replayWithModel replays a history through the production workflow, observed, and compares the log with the model.
func replayWithModel(t *testing.T, h *historypb.History, seed string) (string, *prModel) {
	t.Helper()
	var in PRInput
	first := h.Events[0].GetWorkflowExecutionStartedEventAttributes()
	if err := converter.GetDefaultDataConverter().FromPayloads(first.Input, &in); err != nil {
		t.Fatalf("decode the workflow input: %v", err)
	}
	rec := &recorder{}
	r, err := worker.NewWorkflowReplayerWithOptions(worker.WorkflowReplayerOptions{
		Interceptors: []interceptor.WorkerInterceptor{&observer{rec: rec}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r.RegisterWorkflow(PR)
	r.RegisterWorkflow(Run)
	if err := r.ReplayWorkflowHistory(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))), h); err != nil {
		t.Fatalf("replay: %v", err)
	}
	m := newPRModel(true, in.T)
	m.seed = seed
	return compare(m, rec.log(), historyOutcomes(t, h)), m
}

func loadHistory(t *testing.T, name string) *historypb.History {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "histories", name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h, err := client.HistoryFromJSON(f, client.HistoryJSONOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// TestReplayAgreesWithModel: the production workflow and the Go model agree after every event of the real PR
// histories (go-testing-010, records PR-1 to PR-5).
func TestReplayAgreesWithModel(t *testing.T) {
	files, _ := filepath.Glob("testdata/histories/pr_*.json")
	if len(files) == 0 {
		t.Fatal("no PR histories")
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			d, m := replayWithModel(t, loadHistory(t, filepath.Base(f)), "")
			if d != "" {
				t.Fatalf("model and workflow disagree: %s", d)
			}
			if m.unmodeled {
				t.Fatalf("the comparison stopped at a quota park, so the history was not compared to its end")
			}
		})
	}
}

// TestReplayIncidentSeparatesSeededModel: the incident history is not vacuous for the comparison.
func TestReplayIncidentSeparatesSeededModel(t *testing.T) {
	h := loadHistory(t, "pr_21.json")
	for _, seed := range []string{"fix-limit-4"} {
		if d, _ := replayWithModel(t, h, seed); d == "" {
			t.Errorf("the model seeded with %q agreed with the incident history", seed)
		} else {
			t.Logf("seed %q: %s", seed, d)
		}
	}
}

// TestReplayTruncatedHistoryAgrees: a history cut after its fourth workflow task is a running workflow; the
// comparison holds as far as the history goes.
func TestReplayTruncatedHistoryAgrees(t *testing.T) {
	h := loadHistory(t, "pr_21.json")
	tasks := 0
	for i, e := range h.Events {
		if e.EventType == enumspb.EVENT_TYPE_WORKFLOW_TASK_COMPLETED {
			if tasks++; tasks == 4 {
				h = &historypb.History{Events: h.Events[:i+1]}
				break
			}
		}
	}
	if d, _ := replayWithModel(t, h, ""); d != "" {
		t.Fatalf("model and workflow disagree on a truncated history: %s", d)
	}
}
