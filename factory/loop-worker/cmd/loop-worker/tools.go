// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/events"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/launcher"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/webhook"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// shim runs the host-side launcher shim: the same three calls over HTTP on loopback, for containers.
func shim(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("launcher-shim", flag.ContinueOnError)
	addr := fs.String("listen", "127.0.0.1:47651", "loopback address")
	dir := fs.String("dir", os.Getenv("SPIKE_STATE_DIR")+"/briefs", "where briefs are written")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !strings.HasPrefix(*addr, "127.0.0.1:") && !strings.HasPrefix(*addr, "0.0.0.0:") {
		return errors.New("the shim must bind loopback (or the docker bridge via 0.0.0.0 behind a firewall)")
	}
	srv := &http.Server{Addr: *addr, Handler: launcher.Handler(&launcher.Exec{Dir: *dir, Pane: os.Getenv("TMUX_PANE")}), ReadHeaderTimeout: 10 * time.Second}
	go func() { <-ctx.Done(); _ = srv.Close() }()
	return srv.ListenAndServe()
}

func toolClient(ctx context.Context) (client.Client, *config.Config, error) {
	cfg, err := config.Parse([]string{"--worker"})
	if err != nil {
		return nil, nil, err
	}
	c, err := dialTemporal(ctx, cfg)
	return c, cfg, err
}

// probe starts a probe run: a real command step that sleeps on whichever host claims it.
func probe(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	key := fs.String("key", "", "run key (idempotency key)")
	branch := fs.String("branch", "", "branch whose workspace the step uses")
	prefer := fs.String("prefer", "", "stand-in host to try first")
	sleep := fs.Duration("sleep", 20*time.Second, "how long the step sleeps")
	wait := fs.Bool("wait", true, "wait for the result")
	kind := fs.String("kind", "probe", "probe or base-merge")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *key == "" || *branch == "" {
		return errors.New("--key and --branch are required")
	}
	c, cfg, err := toolClient(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	in := workflows.RunWFInput{
		Run: wf.RunInput{Key: *key, Repo: cfg.Repo, Profile: wf.Profile(*kind), Branch: *branch, Probe: *sleep, PreferHost: *prefer},
		T:   cfg.T, Hosts: cfg.AgentHosts, Class: cfg.Class,
	}
	var wfn any = workflows.Probe
	if *kind == "wrong-host" {
		wfn = workflows.WrongHost
	}
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID: "probe/" + *key, TaskQueue: "loops", WorkflowIDConflictPolicy: enumspb.WORKFLOW_ID_CONFLICT_POLICY_USE_EXISTING,
	}, wfn, in)
	if err != nil {
		return err
	}
	fmt.Println("workflow", run.GetID(), "run", run.GetRunID())
	if !*wait {
		return nil
	}
	var res any = &wf.RunResult{}
	if *kind == "wrong-host" {
		res = new(string)
	}
	if err := run.Get(ctx, res); err != nil {
		return err
	}
	b, _ := json.Marshal(res)
	fmt.Println(string(b))
	return nil
}

// send posts one signed delivery to the receiver, as GitHub would.
func send(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	url := fs.String("url", "http://127.0.0.1:47650/github", "receiver")
	secretFile := fs.String("secret-file", os.Getenv("SPIKE_WEBHOOK_SECRET_FILE"), "")
	event := fs.String("event", "pull_request", "")
	id := fs.String("id", "", "delivery id")
	file := fs.String("file", "", "payload file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	body, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	secret, err := os.ReadFile(*secretFile)
	if err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, *url, bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", *event)
	req.Header.Set("X-GitHub-Delivery", *id)
	req.Header.Set("X-Hub-Signature-256", webhook.Sign([]byte(strings.TrimSpace(string(secret))), body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	fmt.Println(resp.Status)
	if resp.StatusCode >= 300 {
		return errors.New("receiver refused")
	}
	return nil
}

// replay fetches a workflow's history and replays it against the current workflow code.
func replay(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	id := fs.String("id", "", "workflow id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, _, err := toolClient(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	r := worker.NewWorkflowReplayer()
	r.RegisterWorkflow(workflows.PR)
	r.RegisterWorkflow(workflows.Run)
	r.RegisterWorkflow(workflows.Build)
	r.RegisterWorkflow(workflows.Probe)
	r.RegisterWorkflow(workflows.Cap)
	r.RegisterWorkflow(workflows.Router)
	r.RegisterWorkflow(workflows.WrongHost)
	it := c.GetWorkflowHistory(ctx, *id, "", false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	hist, err := collect(it)
	if err != nil {
		return err
	}
	if err := r.ReplayWorkflowHistory(nil, hist); err != nil {
		return fmt.Errorf("replay diverged: %w", err)
	}
	fmt.Println("replay ok:", *id, len(hist.Events), "events")
	return nil
}

// applied prints the applied-keys (workflow.delivery), or the count for one delivery.
func applied(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("applied", flag.ContinueOnError)
	delivery := fs.String("delivery", "", "count the keys for this delivery")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Parse([]string{"--worker"})
	if err != nil {
		return err
	}
	bus, err := events.Connect(ctx, cfg.NATSURL)
	if err != nil {
		return err
	}
	defer bus.Close()
	n := 0
	for _, k := range bus.AppliedKeys() {
		if *delivery == "" {
			fmt.Println(k)
		} else if strings.HasSuffix(k, "."+strings.NewReplacer(":", "_", " ", "_", "@", "_").Replace(*delivery)) {
			n++
		}
	}
	if *delivery != "" {
		fmt.Println(n)
	}
	return nil
}
