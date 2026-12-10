// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	commonpb "go.temporal.io/api/common/v1"
	workflowpb "go.temporal.io/api/workflow/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/converter"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

type fakeLister struct {
	execs []*workflowpb.WorkflowExecutionInfo
}

func (f fakeLister) ListWorkflow(context.Context, *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	return &workflowservice.ListWorkflowExecutionsResponse{Executions: f.execs}, nil
}

func execInfo(id, pr, stage string, start time.Time, progress string) *workflowpb.WorkflowExecutionInfo {
	dc := converter.GetDefaultDataConverter()
	f := map[string]*commonpb.Payload{}
	for k, v := range map[string]string{wf.SAPR: pr, wf.SAStage: stage, wf.SALastProgress: progress} {
		if v != "" {
			f[k], _ = dc.ToPayload(v)
		}
	}
	return &workflowpb.WorkflowExecutionInfo{
		Execution:        &commonpb.WorkflowExecution{WorkflowId: id},
		StartTime:        timestamppb.New(start),
		SearchAttributes: &commonpb.SearchAttributes{IndexedFields: f},
	}
}

func TestStalledReportsPastBoundAndIgnoresFresh(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	old := now.Add(-3 * time.Hour)
	l := fakeLister{execs: []*workflowpb.WorkflowExecutionInfo{
		execInfo("pr/a", "1", "ci", old, old.Format(time.RFC3339)),
		execInfo("pr/fresh", "2", "review", old, now.Add(-time.Minute).Format(time.RFC3339)),
		execInfo("pr/nomark-old", "3", "", old, ""),
		execInfo("pr/nomark-new", "4", "", now.Add(-time.Minute), ""),
	}}
	var out bytes.Buffer
	if err := reportStalled(context.Background(), &out, l, "default", now, time.Hour); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"pr/a pr=1 state=ci age=3h0m0s\n", "pr/nomark-old pr=3 state= age=3h0m0s\n", "stalled=2\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "pr/fresh") || strings.Contains(got, "pr/nomark-new") {
		t.Errorf("fresh workflow reported:\n%s", got)
	}
}
