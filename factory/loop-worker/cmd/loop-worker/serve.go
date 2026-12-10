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

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.temporal.io/sdk/client"
	tlog "go.temporal.io/sdk/log"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/activities"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/agentapi"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/connect"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/events"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/launcher"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/lease"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/model"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/redeliver"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/router"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/runid"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/telemetry"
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
	return newGitHubApp(ctx, cfg, o, cfg.AppOPRef)
}

// newGitHubApp builds a client for the App whose id and key are in the 1Password item opRef. The reviews
// App and the tier 0 App use it with their own refs and no installation id: the installation is found from
// the repo, so an App that is not installed on the repo fails here, plainly.
func newGitHubApp(ctx context.Context, cfg *config.Config, o ghclient.Options, opRef string) (*ghclient.Client, error) {
	if opRef != "" {
		vault, item, ok := strings.Cut(opRef, "/")
		if !ok {
			return nil, fmt.Errorf("an App reference must be vault/item")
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

// tel is the process's telemetry; nil (a no-op) until serve starts it.
var tel *telemetry.T

func telLogger() *slog.Logger {
	if tel != nil && tel.Logger != nil {
		return tel.Logger
	}
	return slog.New(slog.NewTextHandler(os.Stderr, nil))
}

func dialTemporal(ctx context.Context, cfg *config.Config) (client.Client, error) {
	for {
		c, err := client.Dial(tel.ClientOptions(client.Options{HostPort: cfg.TemporalAddress, Namespace: cfg.Namespace, Logger: tlog.NewStructuredLogger(telLogger())}))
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
	var terr error
	if tel, terr = telemetry.Init(ctx, cfg.Instance, cfg.BuildID, log); terr != nil {
		log.Warn("telemetry did not start; running without it", "error", terr)
	}
	log = telLogger().With("instance", cfg.Instance)
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		tel.Shutdown(sctx) // flush spans, metrics and logs on exit
	}()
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
	var redeliverer *redeliver.Redeliverer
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
		a := &activities.A{Cfg: cfg, GH: gh, Leases: table, Launcher: ln, TC: tc, Bus: bus, CapMax: cfg.RunCap}
		// The reviews App and the tier 0 App act as themselves; each key is read from 1Password at startup and
		// kept in memory.
		if cfg.ReviewsOPRef != "" {
			if a.Reviews, err = newGitHubApp(ctx, cfg, ghclient.Options{Repo: cfg.Repo}, cfg.ReviewsOPRef); err != nil {
				return fmt.Errorf("reviews app: %w", err)
			}
		}
		if cfg.AutoOPRef != "" {
			if a.Auto, err = newGitHubApp(ctx, cfg, ghclient.Options{Repo: cfg.Repo}, cfg.AutoOPRef); err != nil {
				return fmt.Errorf("auto-reviews app: %w", err)
			}
		}
		if cfg.Worker {
			go reapLeases(ctx, log, a, cfg.T.Liveness)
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
			r := &router.Router{TC: tc, T: cfg.T, Hosts: cfg.AgentHosts, Class: cfg.Class, RunCap: cfg.RunCap}
			go func() {
				errc <- bus.Consume(ctx, cfg.Instance, 45*time.Second, func(c context.Context, ev wf.Event, seq, n uint64) (string, error) {
					c, span := telemetry.Tracer().Start(telemetry.Extract(c, ev.Traceparent), "route", trace.WithAttributes(
						append(telemetry.Keys{Repo: ev.Repo, PR: ev.PR, Issue: ev.Issue, Head: ev.HeadSHA}.Attrs(), attribute.String("github.event", ev.Event))...))
					act, err := r.Handle(c, ev)
					res := "started"
					switch {
					case err != nil:
						res = "error"
					case strings.HasPrefix(act, "signal"), strings.HasPrefix(act, "cancel"), strings.HasPrefix(act, "already"):
						res = "signaled"
					case strings.HasPrefix(act, "no workflow"), strings.HasPrefix(act, "no intake"), act == "ignored":
						res = "dropped"
					}
					span.SetAttributes(attribute.String("route.action", act), attribute.String("route.result", res))
					telemetry.Count(c, "spike_route_total", "result", res)
					span.End()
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
		// GitHub does not retry failed deliveries; the edge does, as the spike's own App.
		if cfg.T.Redeliver > 0 {
			gh, err := newGitHub(ctx, cfg)
			if err != nil {
				return err
			}
			redeliverer = &redeliver.Redeliverer{GH: gh, Log: log}
			go redeliverer.Run(ctx, cfg.T.Redeliver)
		}
		secret, err := os.ReadFile(cfg.WebhookSecretFile)
		if err != nil {
			return fmt.Errorf("webhook secret: %w", err)
		}
		srv := &http.Server{Addr: cfg.WebhookAddr, Handler: webhook.Handler([]byte(strings.TrimSpace(string(secret))), cfg.Repo, bus), ReadHeaderTimeout: 10 * time.Second}
		go func() { errc <- srv.ListenAndServe() }()
		go func() { <-ctx.Done(); _ = srv.Close() }()
	}
	if cfg.UI {
		ui.BuildID = cfg.BuildID
		d := ui.Deps{
			Visibility: ui.NewTemporalVisibility(tc, cfg.Namespace),
			Deliveries: bus.Deliveries, Events: bus.EventRecords,
			Workers: func(context.Context) []model.WorkerStatus { return bus.Workers() },
			Stream: func(context.Context) (ui.StreamSummary, error) {
				m, c, p, r, n, err := bus.Summary()
				return ui.StreamSummary{Messages: m, Consumers: c, AckPending: p, Redelivered: r, Consumer: n}, err
			},
		}
		if redeliverer != nil {
			d.Redeliveries = redeliverer.Records
			d.RedeliveryCount = redeliverer.Count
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

// workerOpts turns on worker deployment versioning when the process has a build id: workflows in flight stay
// pinned to the build they started on, new ones start on the deployment's current version. Without a build id
// the worker is unversioned (a drainer for workflows that started before versioning).
func workerOpts(cfg *config.Config, o worker.Options) worker.Options {
	if cfg.BuildID != "" {
		o.DeploymentOptions = worker.DeploymentOptions{
			UseVersioning:             true,
			Version:                   worker.WorkerDeploymentVersion{DeploymentName: cfg.Deployment, BuildID: cfg.BuildID},
			DefaultVersioningBehavior: workflow.VersioningBehaviorPinned,
		}
	}
	return o
}

func startWorkers(cfg *config.Config, tc client.Client, a *activities.A, table *lease.Table) ([]worker.Worker, error) {
	q := cfg.Queues()
	var ws []worker.Worker

	w := worker.New(tc, q.Loops, workerOpts(cfg, worker.Options{}))
	w.RegisterWorkflow(workflows.PR)
	w.RegisterWorkflow(workflows.Run)
	w.RegisterWorkflow(workflows.Build)
	w.RegisterWorkflow(workflows.Probe)
	// Singletons never finish, so pinning them to a build would strand them on it: they move to the current build
	// at their next task (replay-safe changes only; see "Changing workflow code").
	w.RegisterWorkflowWithOptions(workflows.Cap, workflow.RegisterOptions{VersioningBehavior: workflow.VersioningBehaviorAutoUpgrade})
	w.RegisterWorkflow(workflows.Intake)
	w.RegisterWorkflowWithOptions(workflows.Admission, workflow.RegisterOptions{VersioningBehavior: workflow.VersioningBehaviorAutoUpgrade})
	w.RegisterWorkflow(workflows.WrongHost)
	w.RegisterWorkflow(workflows.Stack)
	for n, f := range map[string]any{wf.ActPlaceRun: a.PlaceRun, "ReserveCap": a.ReserveCap, "ReleaseCap": a.ReleaseCap,
		wf.ActEnsureAdmission: a.EnsureAdmission, wf.ActAlive: a.AliveWorkflows,
		wf.ActRegisterBranch: a.RegisterBranch, wf.ActReadRegistration: a.ReadRegistration} {
		w.RegisterActivityWithOptions(f, activityName(n))
	}
	ws = append(ws, w)

	w = worker.New(tc, q.Github, workerOpts(cfg, worker.Options{}))
	w.RegisterWorkflowWithOptions(workflows.Router, workflow.RegisterOptions{VersioningBehavior: workflow.VersioningBehaviorAutoUpgrade})
	for n, f := range map[string]any{wf.ActReadPR: a.ReadPR, wf.ActReadIssue: a.ReadIssue, wf.ActOpenPR: a.OpenPR, wf.ActMergePR: a.MergePR,
		wf.ActComment: a.Comment, wf.ActPostReview: a.PostReview, wf.ActRecordApply: a.RecordApplied, wf.ActSignalPR: a.SignalPR,
		wf.ActClassifyFailedJobs: a.ClassifyFailedJobs, wf.ActReadReview: a.ReadReview, wf.ActReconcileReview: a.ReconcileReview, wf.ActCheckMergeable: a.CheckMergeable,
		wf.ActReadMainCI: a.ReadMainCI, wf.ActRerunCI: a.RerunCI, wf.ActCloseIssue: a.CloseIssue,
		workflows.ActSignalLifeMeta: a.SignalLifeMeta,
		wf.ActSizeOf:                a.SizeOf, wf.ActPlanLayers: a.PlanLayers, wf.ActPushLayer: a.PushLayer, wf.ActOpenLayerPR: a.OpenLayerPR,
		wf.ActRetargetPR: a.RetargetPR, wf.ActClosePR: a.ClosePR, wf.ActBindLayer: a.BindLayer, wf.ActSignalStack: a.SignalStack,
		wf.ActBaseFixLayer: a.BaseFixLayer, wf.ActContainsCommit: a.ContainsCommit, wf.ActPostStatus: a.PostStatus,
		workflows.ActStartLateStack: a.StartLateStack} {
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
		w = worker.New(tc, name, workerOpts(cfg, worker.Options{Tuner: tuner}))
		w.RegisterActivityWithOptions(a.ClaimHost, activityName(wf.ActClaimHost))
		ws = append(ws, w)
	}

	w = worker.New(tc, q.Runs, workerOpts(cfg, worker.Options{}))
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

// reapLeases is F24 on the host side: a lease lives only as long as its run workflow. A run that was
// terminated never reaches its release step, so the host asks Temporal about each lease and frees the dead.
func reapLeases(ctx context.Context, log *slog.Logger, a *activities.A, every time.Duration) {
	if every <= 0 {
		return
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if freed := a.ReapDeadLeases(ctx, 2*every); len(freed) > 0 {
				log.Info("freed leases of runs that are gone", "keys", freed)
			}
		}
	}
}
