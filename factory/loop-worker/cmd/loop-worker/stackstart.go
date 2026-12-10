// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// stackStart is `loop-worker stack-start`: start a stack from a recorded cut on an existing branch, as the build
// picker does after SPLIT. It seeds the failure-mode demonstrations without spending a build run.
//
//	loop-worker stack-start --id ID --issue N --title T --source BRANCH --layers 'purpose|path,path;purpose|path'
//	    [--bind-delay LAYER:DURATION] [--as-written] [--idle DURATION]
func stackStart(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("stack-start", flag.ContinueOnError)
	id := fs.String("id", "", "stack id")
	issue := fs.Int("issue", 0, "issue")
	title := fs.String("title", "", "title")
	source := fs.String("source", "", "branch holding the pinned head")
	layers := fs.String("layers", "", "purpose|path,path;...")
	delay := fs.String("bind-delay", "", "LAYER:DURATION (1-based)")
	asWritten := fs.Bool("as-written", false, "write registrations once, never mark them terminal")
	idle := fs.Duration("idle", 0, "no-progress timer")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cut := workflows.ParseCut(strings.ReplaceAll("LAYER: "+strings.ReplaceAll(*layers, ";", "\nLAYER: "), "\n", "\n"), "LAYER:")
	if *id == "" || *source == "" || len(cut) < 2 {
		return errors.New("need --id, --source and at least two --layers")
	}
	cfg, err := config.Parse([]string{"--worker"})
	if err != nil {
		return err
	}
	tc, err := dialTemporal(ctx, cfg)
	if err != nil {
		return err
	}
	defer tc.Close()
	in := workflows.StackInput{Repo: cfg.Repo, ID: *id, Issue: *issue, Title: *title, Source: *source, Layers: cut,
		MarkTerminal: !*asWritten, Idle: *idle, T: cfg.T, Hosts: cfg.AgentHosts, Class: cfg.Class}
	if *delay != "" {
		p := strings.SplitN(*delay, ":", 2)
		if len(p) != 2 {
			return errors.New("--bind-delay LAYER:DURATION or all:DURATION")
		}
		d, err := time.ParseDuration(p[1])
		if err != nil {
			return err
		}
		in.BindDelay = make([]time.Duration, len(cut))
		if p[0] == "all" {
			for i := range in.BindDelay {
				in.BindDelay[i] = d
			}
		} else if n, err := strconv.Atoi(p[0]); err != nil || n < 1 || n > len(cut) {
			return errors.New("--bind-delay LAYER:DURATION or all:DURATION")
		} else {
			in.BindDelay[n-1] = d
		}
	}
	run, err := tc.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: workflows.StackID(cfg.Repo, *id), TaskQueue: "loops",
		WorkflowIDReusePolicy: enumspb.WORKFLOW_ID_REUSE_POLICY_REJECT_DUPLICATE}, workflows.Stack, in)
	if err != nil {
		return err
	}
	fmt.Println(run.GetID(), run.GetRunID())
	return nil
}
