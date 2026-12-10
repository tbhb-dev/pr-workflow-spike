// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/converter"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

type workflowLister interface {
	ListWorkflow(context.Context, *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error)
}

// stalled lists running PR workflows with no progress for longer than the bound. Read-only; exit code 0 always.
func stalled(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("stalled", flag.ContinueOnError)
	bound := fs.Duration("bound", 0, "report workflows with no progress for longer than this")
	if err := fs.Parse(args); err != nil {
		return nil
	}
	if *bound <= 0 {
		fmt.Fprintln(os.Stderr, "loop-worker: stalled: --bound DURATION is required")
		return nil
	}
	c, cfg, err := toolClient(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loop-worker: stalled:", err)
		return nil
	}
	defer c.Close()
	if err := reportStalled(ctx, os.Stdout, c, cfg.Namespace, time.Now(), *bound); err != nil {
		fmt.Fprintln(os.Stderr, "loop-worker: stalled:", err)
	}
	return nil
}

func reportStalled(ctx context.Context, out io.Writer, l workflowLister, ns string, now time.Time, bound time.Duration) error {
	dc := converter.GetDefaultDataConverter()
	query := fmt.Sprintf("%s = %q AND ExecutionStatus = \"Running\"", wf.SALoop, "pr")
	n := 0
	var token []byte
	for {
		resp, err := l.ListWorkflow(ctx, &workflowservice.ListWorkflowExecutionsRequest{Namespace: ns, Query: query, PageSize: 100, NextPageToken: token})
		if err != nil {
			return err
		}
		for _, e := range resp.GetExecutions() {
			attrs := e.GetSearchAttributes().GetIndexedFields()
			since := e.GetStartTime().AsTime() // no LastProgress yet: the workflow's own age counts
			var lp string
			if p := attrs[wf.SALastProgress]; p != nil && dc.FromPayload(p, &lp) == nil {
				if t, err := time.Parse(time.RFC3339, lp); err == nil {
					since = t
				}
			}
			age := now.Sub(since)
			if age <= bound {
				continue
			}
			var pr, stage string
			if p := attrs[wf.SAPR]; p != nil {
				_ = dc.FromPayload(p, &pr)
			}
			if p := attrs[wf.SAStage]; p != nil {
				_ = dc.FromPayload(p, &stage)
			}
			fmt.Fprintf(out, "%s pr=%s state=%s age=%s\n", e.GetExecution().GetWorkflowId(), pr, stage, age.Round(time.Second))
			n++
		}
		if token = resp.GetNextPageToken(); len(token) == 0 {
			break
		}
	}
	fmt.Fprintf(out, "stalled=%d\n", n)
	return nil
}
