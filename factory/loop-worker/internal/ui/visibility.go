// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package ui

import (
	"context"
	"fmt"
	"time"

	"go.temporal.io/api/common/v1"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
)

// maxRows bounds how many workflow rows one query returns.
const maxRows = 200

// WorkflowRow is one workflow execution as visibility lists it.
type WorkflowRow struct {
	ID        string
	Type      string
	Status    string
	Stage     string // TbhbStage search attribute, if set
	PR        string // TbhbPR search attribute, if set (an issue number on intake and build rows)
	Repo      string // TbhbRepo search attribute (owner/repo), if set
	Loop      string // TbhbLoop search attribute: "pr" when PR is a pull request number
	StartTime time.Time
	ParentID  string
}

// Visibility lists workflows matching a Temporal visibility query.
type Visibility interface {
	List(ctx context.Context, query string) ([]WorkflowRow, error)
}

type temporalVisibility struct {
	c  client.Client
	ns string
}

// NewTemporalVisibility adapts a Temporal client to Visibility.
func NewTemporalVisibility(c client.Client, ns string) Visibility {
	return &temporalVisibility{c: c, ns: ns}
}

func (t *temporalVisibility) List(ctx context.Context, query string) ([]WorkflowRow, error) {
	var rows []WorkflowRow
	var token []byte
	dc := converter.GetDefaultDataConverter()
	for len(rows) < maxRows {
		resp, err := t.c.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{
			Namespace: t.ns, Query: query, PageSize: 100, NextPageToken: token,
		})
		if err != nil {
			return nil, err
		}
		for _, e := range resp.GetExecutions() {
			r := WorkflowRow{
				ID:        e.GetExecution().GetWorkflowId(),
				Type:      e.GetType().GetName(),
				Status:    e.GetStatus().String(),
				StartTime: e.GetStartTime().AsTime(),
				ParentID:  e.GetParentExecution().GetWorkflowId(),
			}
			attrs := e.GetSearchAttributes().GetIndexedFields()
			r.Stage = attr(dc, attrs["TbhbStage"])
			r.PR = attr(dc, attrs["TbhbPR"])
			r.Repo = attr(dc, attrs["TbhbRepo"])
			r.Loop = attr(dc, attrs["TbhbLoop"])
			rows = append(rows, r)
		}
		token = resp.GetNextPageToken()
		if len(token) == 0 {
			break
		}
	}
	return rows, nil
}

// attr decodes a search attribute of any scalar type to text; "" when unset.
func attr(dc converter.DataConverter, p *common.Payload) string {
	if p == nil {
		return ""
	}
	var v any
	if err := dc.FromPayload(p, &v); err != nil || v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
