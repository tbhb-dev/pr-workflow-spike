// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/activities"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/agentapi"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/connect"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/events"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/launcher"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/lease"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/model"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/router"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/runid"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ui"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/webhook"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// identities is the run identity registry under the state folder; the launcher mints into it and the agent
// API resolves from it, in separate processes.
func identities(cfg *config.Config) *runid.Registry {
	return &runid.Registry{Dir: filepath.Join(cfg.StateDir, "identities"), RunsDir: filepath.Join(cfg.StateDir, "runs")}
}

func newLauncher(cfg *config.Config, gh *ghclient.Client) (launcher.Launcher, error) {
	if cfg.LocalRuns {
		l := &launcher.Local{State: cfg.StateDir, Repo: cfg.Repo, TokenDir: cfg.ClaudeTokens, MimirURL: cfg.MimirURL,
			Cap: cfg.RunCap, Timeout: cfg.RunTimeout, Service: cfg.ServiceURL, Identities: identities(cfg),
			GitToken: gh.Token, Gitleaks: cfg.GitleaksPath, RunPath: cfg.RunPath, ClaudeBin: cfg.ClaudeBin}
		return l, nil
	}
	if cfg.LauncherURL != "" {
		return &launcher.HTTP{URL: cfg.LauncherURL}, nil
	}
	return &launcher.Exec{Dir: filepath.Join(cfg.StateDir, "briefs"), Pane: os.Getenv("TMUX_PANE")}, nil
}

// newGitHub builds the in-process GitHub client acting as the spike's own App. The App's key is read from
// 1Password Connect now (SPIKE_APP_OP_REF) and kept in memory; nothing writes it to disk.
func newGitHub(ctx context.Context, cfg *config.Config) (*ghclient.Client, error) {
	o := ghclient.Options{AppID: cfg.AppID, InstallationID: cfg.InstallationID, KeyFile: cfg.AppKeyFile, Repo: cfg.Repo}
	if cfg.AppOPRef != "" {
		vault, item, ok := strings.Cut(cfg.AppOPRef, "/")
		if !ok {
			return nil, fmt.Errorf("SPIKE_APP_OP_REF must be vault/item")
		}
		cc, err := connect.FromHost()
		if err != nil {
			return nil, err
		}
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		f, err := cc.Fields(rctx, vault, item, "app_id", "private_key")
		if err != nil {
			return nil, err
		}
		o.AppID, o.KeyPEM, o.KeyFile = strings.TrimSpace(f["app_id"]), []byte(connect.RebuildPEM(f["private_key"])), ""
	}
	return ghclient.New(o)
}

func dialTemporal(ctx context.Context, cfg *config.Config) (client.Client, error) {
	for {
		c, err := client.Dial(client.Options{HostPort: cfg.TemporalAddress, Namespace: cfg.Namespace})
		if err == nil {
			return c, nil
		}
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(2 * time.Second):
		}
	}
}

func serve(ctx context.Context, args []string) error {
	cfg, err := config.Parse(args)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil)).With("instance", cfg.Instance)
	bus, err := events.Connect(ctx, cfg.NATSURL)
	if err != nil {
		return fmt.Errorf("nats: %w", err)
	}
	defer bus.Close()
	tc, err := dialTemporal(ctx, cfg)
	if err != nil {
		return fmt.Errorf("temporal: %w", err)
	}
	defer tc.Close()

	table := lease.New(filepath.Join(cfg.StateDir, "hosts", cfg.Host), cfg.MaxRuns, cfg.PressureMax, cfg.Ramp, cfg.T.ProvisionalLease)
	if err := os.MkdirAll(table.Dir, 0o755); err != nil {
		return err
	}
	// A restarted host frees leases whose step died with it.
	if freed := table.Reap(2*cfg.T.RunDeadline, func(pid int) bool { return syscall.Kill(pid, 0) == nil }); len(freed) > 0 {
		log.Info("reaped leases", "keys", freed)
	}
	var roles []string
	for r, on := range map[string]bool{"webhook": cfg.Webhook, "nats": cfg.NATS, "worker": cfg.Worker, "ui": cfg.UI, "agent-api": cfg.AgentAPI} {
		if on {
			roles = append(roles, r)
		}
	}
	var queues []string
	errc := make(chan error, 4)

	if cfg.Worker || cfg.NATS {
		gh, err := newGitHub(ctx, cfg)
		if err != nil {
			return err
		}
		ln, err := newLauncher(cfg, gh)
		if err != nil {
			return err
		}
		a := &activities.A{Cfg: cfg, GH: gh, Leases: table, Launcher: ln, TC: tc, Bus: bus, CapMax: 3}
		if cfg.Worker {
			q := cfg.Queues()
			queues = []string{q.Loops, q.Github, q.Class, q.Claim, q.Runs}
			ws, err := startWorkers(cfg, tc, a, table)
			if err != nil {
				return err
			}
			for _, w := range ws {
				go func(w worker.Worker) { errc <- w.Run(worker.InterruptCh()) }(w)
			}
		}
		if cfg.NATS {
			r := &router.Router{TC: tc, T: cfg.T, Hosts: cfg.AgentHosts, Class: cfg.Class}
			go func() {
				errc <- bus.Consume(ctx, cfg.Instance, 45*time.Second, func(c context.Context, ev wf.Event, seq, n uint64) (string, error) {
					act, err := r.Handle(c, ev)
					log.Info("event", "delivery", ev.DeliveryID, "event", ev.Event, "action", act, "deliveries", n, "err", err)
					if d, e := time.ParseDuration(os.Getenv("SPIKE_HANDLER_DELAY")); e == nil && err == nil {
						time.Sleep(d) // test hook: a window between "routed" and "acked" for the kill test
					}
					return act, err
				})
			}()
		}
	}
	if cfg.Webhook {
		secret, err := os.ReadFile(cfg.WebhookSecretFile)
		if err != nil {
			return fmt.Errorf("webhook secret: %w", err)
		}
		srv := &http.Server{Addr: cfg.WebhookAddr, Handler: webhook.Handler([]byte(strings.TrimSpace(string(secret))), cfg.Repo, bus), ReadHeaderTimeout: 10 * time.Second}
		go func() { errc <- srv.ListenAndServe() }()
		go func() { <-ctx.Done(); _ = srv.Close() }()
	}
	if cfg.UI {
		d := ui.Deps{
			Visibility: ui.NewTemporalVisibility(tc, cfg.Namespace),
			Deliveries: bus.Deliveries, Events: bus.EventRecords,
			Workers: func(context.Context) []model.WorkerStatus { return bus.Workers() },
			Stream: func(context.Context) (ui.StreamSummary, error) {
				m, c, p, r, n, err := bus.Summary()
				return ui.StreamSummary{Messages: m, Consumers: c, AckPending: p, Redelivered: r, Consumer: n}, err
			},
		}
		go func() { errc <- ui.ListenLocal(ctx, cfg.UIAddr, ui.New(d)) }()
	}
	if cfg.AgentAPI {
		h := agentapi.Handler(identities(cfg), temporalSignaler{tc}, bus)
		go func() { errc <- ui.ListenLocal(ctx, cfg.AgentAPIAddr, h) }()
	}
	go reportStatus(ctx, cfg, bus, table, roles, queues)
	log.Info("serving", "roles", roles, "queues", queues, "host", cfg.Host)
	select {
	case <-ctx.Done():
		return nil
	case err := <-errc:
		return err
	}
}

func reportStatus(ctx context.Context, cfg *config.Config, bus *events.Bus, t *lease.Table, roles, queues []string) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		p := t.Reading()
		ok, why := t.Admitting()
		bus.ReportStatus(model.WorkerStatus{
			Instance: cfg.Instance, Host: cfg.Host, Class: cfg.Class, Queues: queues, Roles: roles, Leases: t.Count(), MaxRuns: cfg.MaxRuns,
			Pressure: p.Load, PressureMax: cfg.PressureMax, Admitting: ok, DenyReason: why, Version: cfg.Version, At: time.Now().UTC(),
		})
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func startWorkers(cfg *config.Config, tc client.Client, a *activities.A, table *lease.Table) ([]worker.Worker, error) {
	q := cfg.Queues()
	var ws []worker.Worker

	w := worker.New(tc, q.Loops, worker.Options{})
	w.RegisterWorkflow(workflows.PR)
	w.RegisterWorkflow(workflows.Run)
	w.RegisterWorkflow(workflows.Build)
	w.RegisterWorkflow(workflows.Probe)
	w.RegisterWorkflow(workflows.Cap)
	w.RegisterWorkflow(workflows.WrongHost)
	for n, f := range map[string]any{wf.ActPlaceRun: a.PlaceRun, "ReserveCap": a.ReserveCap, "ReleaseCap": a.ReleaseCap} {
		w.RegisterActivityWithOptions(f, activityName(n))
	}
	ws = append(ws, w)

	w = worker.New(tc, q.Github, worker.Options{})
	w.RegisterWorkflow(workflows.Router)
	for n, f := range map[string]any{wf.ActReadPR: a.ReadPR, wf.ActReadIssue: a.ReadIssue, wf.ActOpenPR: a.OpenPR, wf.ActMergePR: a.MergePR,
		wf.ActComment: a.Comment, wf.ActPostReview: a.PostReview, wf.ActRecordApply: a.RecordApplied, wf.ActSignalPR: a.SignalPR} {
		w.RegisterActivityWithOptions(f, activityName(n))
	}
	ws = append(ws, w)

	// The class and claim queues are gated: a host that would refuse stops polling them.
	for _, name := range []string{q.Class, q.Claim} {
		gate := &lease.Gate{T: table, Poll: time.Second}
		fixed, err := worker.NewFixedSizeSlotSupplier(10)
		if err != nil {
			return nil, err
		}
		tuner, err := worker.NewCompositeTuner(worker.CompositeTunerOptions{
			WorkflowSlotSupplier: fixed, ActivitySlotSupplier: gate, LocalActivitySlotSupplier: fixed,
		})
		if err != nil {
			return nil, err
		}
		w = worker.New(tc, name, worker.Options{Tuner: tuner})
		w.RegisterActivityWithOptions(a.ClaimHost, activityName(wf.ActClaimHost))
		ws = append(ws, w)
	}

	w = worker.New(tc, q.Runs, worker.Options{})
	for n, f := range map[string]any{wf.ActRunHarness: a.RunHarness, wf.ActRunStep: a.RunStep, wf.ActRelease: a.ReleaseHost} {
		w.RegisterActivityWithOptions(f, activityName(n))
	}
	ws = append(ws, w)
	return ws, nil
}

// temporalSignaler adapts the Temporal client to agentapi.Signaler.
type temporalSignaler struct{ c client.Client }

func (t temporalSignaler) Signal(ctx context.Context, id, name string, arg any) error {
	return t.c.SignalWorkflow(ctx, id, "", name, arg)
}

func (t temporalSignaler) Query(ctx context.Context, id, name string, out any) error {
	v, err := t.c.QueryWorkflow(ctx, id, "", name)
	if err != nil {
		return err
	}
	return v.Get(out)
}
