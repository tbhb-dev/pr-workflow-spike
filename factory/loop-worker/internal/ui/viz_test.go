// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ui

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	taskqueuepb "go.temporal.io/api/taskqueue/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// fakeInspector serves invented histories; the host names are logical ones.
type fakeInspector struct {
	fakeVis
	hist map[string][]*historypb.HistoryEvent
}

func (f *fakeInspector) Describe(_ context.Context, id, _ string) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	st := enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING
	if strings.HasPrefix(id, "run/") {
		st = enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED
	}
	return &workflowservice.DescribeWorkflowExecutionResponse{WorkflowExecutionInfo: &workflowpb.WorkflowExecutionInfo{
		Execution: &commonpb.WorkflowExecution{WorkflowId: id, RunId: "run-" + id},
		Status:    st, StartTime: timestamppb.New(time.Unix(100, 0)),
	}, PendingActivities: pending(id)}, nil
}

func pending(id string) []*workflowpb.PendingActivityInfo {
	if id != "run/o/r/7/fix/1-abc" {
		return nil
	}
	return []*workflowpb.PendingActivityInfo{{
		ActivityType: &commonpb.ActivityType{Name: "RunHarness"}, Attempt: 4,
		State: enumspb.PENDING_ACTIVITY_STATE_STARTED,
	}}
}

func (f *fakeInspector) History(_ context.Context, id, _ string) ([]*historypb.HistoryEvent, error) {
	return f.hist[id], nil
}

func stageAttr(stage string) *commonpb.SearchAttributes {
	p, _ := dc.ToPayload(stage)
	return &commonpb.SearchAttributes{IndexedFields: map[string]*commonpb.Payload{"TbhbStage": p}}
}

func ev(id int64, sec int64, t enumspb.EventType) *historypb.HistoryEvent {
	return &historypb.HistoryEvent{EventId: id, EventType: t, EventTime: timestamppb.New(time.Unix(sec, 0))}
}

func fixture() *fakeInspector {
	up := func(id, sec int64, stage string) *historypb.HistoryEvent {
		e := ev(id, sec, enumspb.EVENT_TYPE_UPSERT_WORKFLOW_SEARCH_ATTRIBUTES)
		e.Attributes = &historypb.HistoryEvent_UpsertWorkflowSearchAttributesEventAttributes{
			UpsertWorkflowSearchAttributesEventAttributes: &historypb.UpsertWorkflowSearchAttributesEventAttributes{SearchAttributes: stageAttr(stage)}}
		return e
	}
	init := ev(5, 13, enumspb.EVENT_TYPE_START_CHILD_WORKFLOW_EXECUTION_INITIATED)
	init.Attributes = &historypb.HistoryEvent_StartChildWorkflowExecutionInitiatedEventAttributes{
		StartChildWorkflowExecutionInitiatedEventAttributes: &historypb.StartChildWorkflowExecutionInitiatedEventAttributes{
			WorkflowId: "run/o/r/7/fix/1-abc", WorkflowType: &commonpb.WorkflowType{Name: "Run"}}}
	started := ev(6, 14, enumspb.EVENT_TYPE_CHILD_WORKFLOW_EXECUTION_STARTED)
	started.Attributes = &historypb.HistoryEvent_ChildWorkflowExecutionStartedEventAttributes{
		ChildWorkflowExecutionStartedEventAttributes: &historypb.ChildWorkflowExecutionStartedEventAttributes{
			InitiatedEventId: 5, WorkflowExecution: &commonpb.WorkflowExecution{WorkflowId: "run/o/r/7/fix/1-abc", RunId: "r1"}}}
	sched := ev(2, 10, enumspb.EVENT_TYPE_ACTIVITY_TASK_SCHEDULED)
	sched.Attributes = &historypb.HistoryEvent_ActivityTaskScheduledEventAttributes{
		ActivityTaskScheduledEventAttributes: &historypb.ActivityTaskScheduledEventAttributes{
			ActivityType: &commonpb.ActivityType{Name: "RunHarness"}, TaskQueue: &taskqueuepb.TaskQueue{Name: "runs-hostx"}}}
	// an agent report as the service signals it: the run's identity fields are set by the service
	rep, _ := dc.ToPayloads(map[string]any{"run": "o/r/7/fix/1-abc", "kind": "fix-pushed", "run_id": "spike-abc123", "step": "fix", "attempt": 1})
	sig := ev(7, 15, enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_SIGNALED)
	sig.Attributes = &historypb.HistoryEvent_WorkflowExecutionSignaledEventAttributes{
		WorkflowExecutionSignaledEventAttributes: &historypb.WorkflowExecutionSignaledEventAttributes{SignalName: "agent", Input: rep}}
	return &fakeInspector{hist: map[string][]*historypb.HistoryEvent{
		"pr/o/r/7":            {ev(1, 9, enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_STARTED), up(3, 11, "ci"), up(4, 12, "ci"), up(4, 12, "fix"), init, started, sig},
		"run/o/r/7/fix/1-abc": {ev(1, 14, enumspb.EVENT_TYPE_WORKFLOW_EXECUTION_STARTED), sched},
	}}
}

func TestWorkflowPage(t *testing.T) {
	f := fixture()
	h := New(Deps{Visibility: f})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/workflow?id=pr%2Fo%2Fr%2F7", nil))
	body := rec.Body.String()
	if rec.Code != 200 {
		t.Fatalf("status %d", rec.Code)
	}
	for _, want := range []string{
		`<svg class="sm"`,
		`class="node visited current"`, // the fix node: visited and current
		"stage → fix",
		`<a href="https://github.com/o/r/pull/7">PR on GitHub</a>`, // the PR on GitHub, from the workflow's own id
		"run/o/r/7/fix/1-abc",
		"signal agent fix-pushed from run spike-abc123 (fix)", // which run reported
		"run " + workflows.LaunchName("o/r/7/fix/1-abc"),      // the child row names its run
		"hostx",      // host from the runs- queue name
		"<td>4</td>", // the pending activity's live attempt count
		"/namespaces/default/workflows/pr%2Fo%2Fr%2F7/run-pr%2Fo%2Fr%2F7/history", // link to the Temporal UI
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Count(body, "stage → ci") != 1 {
		t.Error("consecutive duplicate stage upserts are not collapsed")
	}
}

func TestWorkflowPageRefusesNonPR(t *testing.T) {
	h := New(Deps{Visibility: fixture()})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/workflow?id=cap%2Fx", nil))
	if !strings.Contains(rec.Body.String(), "only pr/ workflows") {
		t.Error("expected a refusal for a non-PR workflow")
	}
}

func TestDiagramFailed(t *testing.T) {
	d := &PRDetail{Status: "Failed", Stage: "fix", Steps: []Step{{"ci", time.Time{}}, {"fix", time.Time{}}}}
	svg := string(diagramSVG(d, "3"))
	if !strings.Contains(svg, "node visited current bad") || !strings.Contains(svg, "issue #3") {
		t.Errorf("failed diagram wrong: %s", svg)
	}
}
