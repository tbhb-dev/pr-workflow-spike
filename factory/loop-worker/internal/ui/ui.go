// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package ui is the read-only web UI: server-rendered pages over Temporal visibility, the
// webhook delivery log, the NATS event log and the worker status of every service instance.
package ui

import (
	"context"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/model"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/redeliver"
)

// StreamSummary is a one-line view of the JetStream stream and the service's consumer.
type StreamSummary struct {
	Messages, Consumers, AckPending, Redelivered uint64
	Consumer                                     string
}

// BuildID is the worker-versioning build id this process runs, shown on every page (set by serve).
var BuildID string

// Deps is everything the UI reads. All of it is read-only.
type Deps struct {
	Visibility Visibility
	Deliveries func(n int) []model.Delivery
	Events     func(n int) []model.EventRecord
	Workers    func(ctx context.Context) []model.WorkerStatus
	Stream     func(ctx context.Context) (StreamSummary, error)

	// Redeliveries and RedeliveryCount are nil on an instance that does not redeliver webhooks.
	Redeliveries    func(n int) []redeliver.Record
	RedeliveryCount func() int
}

const csp = "default-src 'none'; style-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

const css = `body{font:14px system-ui,sans-serif;margin:1.5rem;color:#222}
nav a{margin-right:1rem}table{border-collapse:collapse;margin:.5rem 0 1.5rem}
td,th{border:1px solid #ccc;padding:.25rem .5rem;text-align:left}th{background:#f2f2f2}
.child td:first-child{padding-left:2rem}.ok{background:#d8f3dc}.bad{background:#fcd5ce}.muted{color:#777}
svg.sm{max-width:100%;height:auto;border:1px solid #ccc;margin:.5rem 0 1rem}
svg.sm .node rect{fill:#fff;stroke:#999;stroke-width:1.5}svg.sm .node.visited rect{fill:#dbe8ff;stroke:#2f5fb3}
svg.sm .node.current rect{stroke:#2f5fb3;stroke-width:4}svg.sm .node.ok rect{fill:#d8f3dc;stroke:#2a7f3f}
svg.sm .node.bad rect{fill:#fcd5ce;stroke:#b3402f}svg.sm text{text-anchor:middle;fill:#222}
svg.sm .l{font:600 14px system-ui,sans-serif}svg.sm .s{font:11px system-ui,sans-serif;fill:#555}
svg.sm .edge{stroke:#999;stroke-width:1.5;fill:none}svg.sm .edge.used{stroke:#2f5fb3}svg.sm .dash{stroke-dasharray:5 4}
svg.sm .ah{fill:#777}.mono{font-family:ui-monospace,monospace;font-size:12px}`

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"ts": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format("2006-01-02 15:04:05Z")
	},
	"join":  func(s []string) string { return strings.Join(s, ", ") },
	"dict":  func(r WorkflowRow, class string) wfRow { return wfRow{r, class} },
	"tui":   temporalUI,
	"isPR":  func(id string) bool { return strings.HasPrefix(id, "pr/") },
	"prURL": prURL,
	"idURL": func(id string) string { return prURL(prFromID(id)) },
	"dur": func(a, b time.Time) string {
		if a.IsZero() {
			return ""
		}
		if b.IsZero() {
			b = time.Now()
		}
		return b.Sub(a).Round(time.Second).String()
	},
	"clock": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.UTC().Format("15:04:05Z")
	},
	"build": func() string {
		if BuildID == "" {
			return "unversioned"
		}
		return BuildID
	},
	"f2": func(f float64) string { return fmt.Sprintf("%.2f", f) },
}).Parse(`
{{define "head"}}<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="refresh" content="5">
<title>{{.Title}}</title><link rel="stylesheet" href="/style.css"></head><body>
<nav><a href="/">Workflows</a><a href="/deliveries">Deliveries</a><a href="/events">Events</a><a href="/workers">Workers</a> <span class="muted">build {{build}}</span></nav>
<h1>{{.Title}}</h1>{{if .Err}}<p class="bad">{{.Err}}</p>{{end}}{{end}}
{{define "foot"}}</body></html>{{end}}

{{define "wfrow"}}<tr class="{{.Class}}"><td>{{if isPR .R.ID}}<a href="/workflow?id={{.R.ID | urlquery}}">{{.R.ID}}</a>{{else}}{{.R.ID}}{{end}} <a class="muted" href="{{tui .R.ID ""}}">[temporal]</a></td><td>{{.R.Type}}</td><td>{{.R.Status}}</td><td>{{.R.Stage}}</td><td>{{if and (eq .R.Loop "pr") (prURL .R.Repo .R.PR)}}<a href="{{prURL .R.Repo .R.PR}}">{{.R.Repo}}#{{.R.PR}}</a>{{else}}{{.R.PR}}{{end}}</td><td>{{ts .R.StartTime}}</td></tr>{{end}}

{{define "index"}}{{template "head" .}}
<h2>PR workflows</h2>
<table><tr><th>Workflow</th><th>Type</th><th>Status</th><th>Stage</th><th>PR</th><th>Started</th></tr>
{{range .PRs}}{{template "wfrow" (dict .Parent "")}}{{range .Children}}{{template "wfrow" (dict . "child")}}{{end}}
{{else}}<tr><td colspan="6" class="muted">none</td></tr>{{end}}</table>
<h2>Intake, admission, build, router and cap</h2>
<table><tr><th>Workflow</th><th>Type</th><th>Status</th><th>Stage</th><th>PR</th><th>Started</th></tr>
{{range .Other}}{{template "wfrow" (dict . "")}}{{else}}<tr><td colspan="6" class="muted">none</td></tr>{{end}}</table>
{{template "foot"}}{{end}}

{{define "workflow"}}{{template "head" .}}
{{with .D}}<p><b>{{.ID}}</b>{{with idURL .ID}} · <a href="{{.}}">PR on GitHub</a>{{end}} · run <span class="mono">{{.RunID}}</span> · status <b>{{.Status}}</b> · stage <b>{{.Stage}}</b> · started {{ts .Started}}{{if not .Closed.IsZero}} · closed {{ts .Closed}}{{end}} · <a href="{{tui .ID .RunID}}">Temporal web UI</a></p>
{{if .ContinuedFrom}}<p class="muted">continued as new from run <a href="{{tui .ID .ContinuedFrom}}">{{.ContinuedFrom}}</a> (only this run's history is shown)</p>{{end}}
{{if .Failure}}<p class="bad">{{.Failure}}</p>{{end}}
{{$.Diagram}}
<h2>Steps</h2>
<table><tr><th>At</th><th>Stage</th></tr>{{range .Steps}}<tr><td>{{ts .At}}</td><td>{{.Stage}}</td></tr>{{else}}<tr><td colspan="2" class="muted">none yet</td></tr>{{end}}</table>
<h2>Children and activities</h2>
<table><tr><th>Workflow / activity</th><th>Step</th><th>Status</th><th>Host</th><th>Attempts</th><th>Queue</th><th>Time</th><th>Detail</th></tr>
{{range .Activities}}<tr><td>{{.Name}}</td><td></td><td>{{.State}}</td><td>{{.Host}}</td><td>{{.Attempt}}</td><td>{{.Queue}}</td><td>{{clock .At}}</td><td>{{.Detail}}</td></tr>{{end}}
{{range .Children}}<tr class="{{if eq .Status "Completed"}}ok{{else if eq .Status "Running"}}{{else}}bad{{end}}"><td><b>{{.ID}}</b> <a class="muted" href="{{tui .ID .RunID}}">[temporal]</a>{{if .Run}}<br><span class="muted">run {{.Run}}</span>{{end}}</td><td>{{.Profile}}</td><td>{{.Status}}</td><td>{{.Host}}{{if .ClaimedBy}} ({{.ClaimedBy}}){{end}}{{if .HostLosses}}, {{.HostLosses}} host losses{{end}}</td><td>{{.Attempts}}</td><td></td><td>{{dur .Started .Closed}}</td><td>{{.Detail}}</td></tr>
{{range .Activities}}<tr class="child"><td>{{.Name}}</td><td></td><td>{{.State}}</td><td>{{.Host}}</td><td>{{.Attempt}}</td><td>{{.Queue}}</td><td>{{clock .At}}</td><td>{{.Detail}}</td></tr>{{end}}
{{end}}</table>
<h2>Timeline</h2>
<table><tr><th>At</th><th>Workflow</th><th>Event</th></tr>{{range .Timeline}}<tr><td>{{ts .At}}</td><td>{{.Workflow}}</td><td>{{.Text}}</td></tr>{{else}}<tr><td colspan="3" class="muted">none</td></tr>{{end}}</table>
{{end}}{{template "foot"}}{{end}}

{{define "deliveries"}}{{template "head" .}}
<table><tr><th>Received</th><th>ID</th><th>Event</th><th>Action</th><th>Repo</th><th>PR</th><th>Verified</th><th>Published</th><th>Duplicate</th><th>Note</th></tr>
{{range .Rows}}<tr><td>{{ts .ReceivedAt}}</td><td>{{.ID}}</td><td>{{.Event}}</td><td>{{.Action}}</td><td>{{.Repo}}</td><td>{{.PR}}</td><td>{{.Verified}}</td><td>{{.Published}}</td><td>{{.Duplicate}}</td><td>{{.Note}}</td></tr>
{{else}}<tr><td colspan="10" class="muted">none</td></tr>{{end}}</table>
<h2>Redeliveries ({{.RedeliveryCount}})</h2>
<table><tr><th>At</th><th>GitHub delivery</th><th>GUID</th><th>Event</th><th>Failed status</th><th>Result</th></tr>
{{range .Redeliveries}}<tr class="{{if .Err}}bad{{else}}ok{{end}}"><td>{{ts .At}}</td><td>{{.ID}}</td><td>{{.GUID}}</td><td>{{.Event}}</td><td>{{.StatusCode}}</td><td>{{if .Err}}{{.Err}}{{else}}redelivered{{end}}</td></tr>
{{else}}<tr><td colspan="6" class="muted">none</td></tr>{{end}}</table>{{template "foot"}}{{end}}

{{define "events"}}{{template "head" .}}
<p>{{if .StreamOK}}stream: {{.Stream.Messages}} messages, {{.Stream.Consumers}} consumers; consumer {{.Stream.Consumer}}: {{.Stream.AckPending}} ack pending, {{.Stream.Redelivered}} redelivered{{else}}<span class="muted">stream summary unavailable</span>{{end}}</p>
<table><tr><th>At</th><th>Subject</th><th>Seq</th><th>Delivery</th><th>Instance</th><th>Deliveries</th><th>Ack</th><th>Action</th></tr>
{{range .Rows}}<tr><td>{{ts .At}}</td><td>{{.Subject}}</td><td>{{.Seq}}</td><td>{{.DeliveryID}}</td><td>{{.Instance}}</td><td>{{.NumDeliver}}</td><td>{{.Ack}}</td><td>{{.Action}}</td></tr>
{{else}}<tr><td colspan="8" class="muted">none</td></tr>{{end}}</table>{{template "foot"}}{{end}}

{{define "workers"}}{{template "head" .}}
<table><tr><th>Instance</th><th>Host</th><th>Class</th><th>Roles</th><th>Queues</th><th>Slots</th><th>Pressure</th><th>Admitting</th><th>Deny reason</th><th>Version</th><th>Reported</th></tr>
{{range .Rows}}<tr><td>{{.Instance}}</td><td>{{.Host}}</td><td>{{.Class}}</td><td>{{join .Roles}}</td><td>{{join .Queues}}</td><td>{{.Leases}}/{{.MaxRuns}}</td><td>{{f2 .Pressure}} / {{f2 .PressureMax}}</td><td class="{{if .Admitting}}ok{{else}}bad{{end}}">{{if .Admitting}}yes{{else}}no{{end}}</td><td>{{.DenyReason}}</td><td>{{.Version}}</td><td>{{ts .At}}</td></tr>
{{else}}<tr><td colspan="11" class="muted">none</td></tr>{{end}}</table>{{template "foot"}}{{end}}
`))

type wfRow struct {
	R     WorkflowRow
	Class string
}

type prGroup struct {
	Parent   WorkflowRow
	Children []WorkflowRow
}

// New returns the read-only UI handler.
func New(d Deps) http.Handler {
	s := &server{d: d}
	if in, ok := d.Visibility.(Inspector); ok {
		s.viz = &Viz{In: in}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/{$}", s.index)
	mux.HandleFunc("/workflow", s.workflowPage)
	mux.HandleFunc("/deliveries", s.deliveries)
	mux.HandleFunc("/events", s.events)
	mux.HandleFunc("/workers", s.workers)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, "ok")
	})
	mux.HandleFunc("/style.css", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		fmt.Fprint(w, css)
	})
	return guard(mux)
}

// guard enforces GET/HEAD only and sets the no-store and CSP headers on every response.
func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

type server struct {
	d   Deps
	viz *Viz
}

func render(w http.ResponseWriter, name string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := tmpl.ExecuteTemplate(w, name, data); err != nil {
		fmt.Fprintf(w, "<p>render error</p>")
	}
}

func (s *server) index(w http.ResponseWriter, r *http.Request) {
	data := struct {
		Title, Err string
		PRs        []prGroup
		Other      []WorkflowRow
	}{Title: "Workflows"}
	if s.d.Visibility == nil {
		data.Err = "no Temporal visibility configured"
		render(w, "index", data)
		return
	}
	ctx := r.Context()
	prs, err := s.d.Visibility.List(ctx, "WorkflowId STARTS_WITH 'pr/'")
	if err != nil {
		data.Err = "listing PR workflows: " + err.Error()
	}
	for _, p := range prs {
		g := prGroup{Parent: p}
		kids, err := s.d.Visibility.List(ctx, "ParentWorkflowId = '"+quote(p.ID)+"'")
		if err != nil {
			data.Err = "listing children of " + p.ID + ": " + err.Error()
		}
		g.Children = kids
		data.PRs = append(data.PRs, g)
	}
	for _, prefix := range []string{"intake/", "admit/", "build/", "repo/", "cap/"} {
		rows, err := s.d.Visibility.List(ctx, "WorkflowId STARTS_WITH '"+prefix+"'")
		if err != nil {
			data.Err = "listing " + prefix + " workflows: " + err.Error()
		}
		data.Other = append(data.Other, rows...)
	}
	render(w, "index", data)
}

// quote escapes a value for a single-quoted visibility query string.
func quote(s string) string {
	return strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s)
}

func (s *server) deliveries(w http.ResponseWriter, _ *http.Request) {
	var rows []model.Delivery
	if s.d.Deliveries != nil {
		rows = s.d.Deliveries(100)
	}
	data := struct {
		Title           string
		Err             string
		Rows            []model.Delivery
		Redeliveries    []redeliver.Record
		RedeliveryCount int
	}{Title: "Deliveries", Rows: rows}
	if s.d.Redeliveries != nil {
		data.Redeliveries = s.d.Redeliveries(100)
	}
	if s.d.RedeliveryCount != nil {
		data.RedeliveryCount = s.d.RedeliveryCount()
	}
	render(w, "deliveries", data)
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	data := struct {
		Title, Err string
		Rows       []model.EventRecord
		Stream     StreamSummary
		StreamOK   bool
	}{Title: "Events"}
	if s.d.Events != nil {
		data.Rows = s.d.Events(100)
	}
	if s.d.Stream != nil {
		sum, err := s.d.Stream(r.Context())
		data.Stream, data.StreamOK = sum, err == nil
	}
	render(w, "events", data)
}

func (s *server) workers(w http.ResponseWriter, r *http.Request) {
	var rows []model.WorkerStatus
	if s.d.Workers != nil {
		rows = s.d.Workers(r.Context())
	}
	render(w, "workers", struct {
		Title string
		Err   string
		Rows  []model.WorkerStatus
	}{"Workers", "", rows})
}

// ListenLocal serves h on addr until ctx is cancelled. It refuses any address that is not
// loopback, except that 0.0.0.0 is accepted when SPIKE_UI_IN_CONTAINER=1 (the container's
// compose file publishes the port on the host's loopback only).
func ListenLocal(ctx context.Context, addr string, h http.Handler) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("ui listen address %q: %w", addr, err)
	}
	switch host {
	case "127.0.0.1", "::1", "localhost":
	case "0.0.0.0":
		if os.Getenv("SPIKE_UI_IN_CONTAINER") != "1" {
			return fmt.Errorf("ui listen address %q: refusing non-loopback host", addr)
		}
	default:
		return fmt.Errorf("ui listen address %q: refusing non-loopback host", addr)
	}
	srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		return srv.Shutdown(sctx)
	}
}
