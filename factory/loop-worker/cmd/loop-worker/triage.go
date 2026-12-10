// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/policy"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/triage"
)

// seedAsker stands in for the Haiku run: a canned answer per seeded input, so the path runs without a launcher.
type seedAsker struct{}

func (seedAsker) Ask(context.Context, string, string) (string, error) {
	return `{"new_fault":{"name":"worker_clock_skew","signature":"clock skew detected"}}`, nil
}

// triageSeed feeds seeded failures through the whole triage path and prints each decision.
func triageSeed(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("triage-seed", flag.ContinueOnError)
	state := fs.String("state", os.TempDir()+"/spike-triage", "state folder; faults.jsonl goes here")
	if err := fs.Parse(args); err != nil {
		return err
	}
	pol, err := policy.Load(os.Stderr)
	if err != nil {
		return err
	}
	tr := &triage.Triager{Model: seedAsker{}, State: *state, Logger: slog.New(slog.NewJSONHandler(os.Stderr, nil))}
	seeds := []triage.Failure{
		{Kind: "ci", Job: "build", Log: "The runner has received a shutdown signal"},
		{Kind: "ci", Job: "test", Log: "--- FAIL: TestMerge (0.01s)"},
		{Kind: "ci", Job: "gen", Log: "generated files are out of date"},
		{Kind: "workflow", ErrType: "ApplicationError", Message: "fix limit reached"},
		{Kind: "activity", ErrType: "ApplicationError", AppType: "lease_expired", Message: "lease gone"},
		{Kind: "activity", ErrType: "PanicError", Message: "runtime error: nil pointer dereference"},
		{Kind: "activity", ErrType: "ApplicationError", Message: "clock skew detected between hosts", OnMain: true},
	}
	for _, f := range seeds {
		r := tr.Triage(ctx, f)
		d, err := pol.Decide(ctx, policy.KindRerun, r.RerunInput(f.OnMain, 0, 0))
		if err != nil {
			return err
		}
		fmt.Printf("%-8s class=%-11s source=%-5s decision=%-11s %s\n", f.Kind, r.Class, r.Source, d.Outcome, r.Reason)
	}
	return nil
}
