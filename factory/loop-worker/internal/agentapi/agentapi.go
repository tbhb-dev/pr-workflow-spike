// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package agentapi is the read/write HTTP API that agent runs call (through the spike CLI). The principal on
// every call is the run's identity (a SPIFFE ID, see package runid): the service resolves the call to its run
// and authorizes by it. A call becomes a signal to the PR workflow the run belongs to, and is
// published on NATS. It is mounted only by --agent-api, on its own loopback listener.
package agentapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/policy"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/runid"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/telemetry"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// IdentityHeader carries the caller's SPIFFE ID. The bearer proves the caller holds it; with real SVIDs the
// ID would come from the certificate and this header would go away.
const IdentityHeader = "X-Spike-Run-Id"

// Signaler is the Temporal surface the API needs.
type Signaler interface {
	Signal(ctx context.Context, workflowID, name string, arg any) error
	// Query decodes the named query's result into out.
	Query(ctx context.Context, workflowID, name string, out any) error
}

// Publisher puts a report on NATS.
type Publisher interface {
	PublishAgent(kind string, data []byte) error
}

// Handler serves /agent/v1/*. pol decides, for every call a run makes that the authz policy covers (a verdict,
// a push, reading the review), whether it may; the identity checks stay as the input to that decision.
func Handler(reg *runid.Registry, s Signaler, p Publisher, pol policy.Engine) http.Handler {
	h := &api{reg: reg, s: s, p: p, pol: pol}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /agent/v1/progress", h.report("progress", nil))
	mux.HandleFunc("POST /agent/v1/signal", h.report("", map[string]bool{"ready-for-review": true, "fix-pushed": true, "needs-human": true}))
	mux.HandleFunc("POST /agent/v1/verdict", h.report("", map[string]bool{"approve": true, "request-changes": true}))
	mux.HandleFunc("GET /agent/v1/next", h.next)
	return traced(mux)
}

// traced runs each call as a span in the agent run's own trace (the CLI passes the run's traceparent) and counts
// it by call and status. Which run it is gets added once the identity resolves (auth).
func traced(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		ctx, span := telemetry.Tracer().Start(telemetry.Extract(r.Context(), r.Header.Get("traceparent")), "agent.api."+call,
			trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(attribute.String("run.identity", r.Header.Get(IdentityHeader))))
		defer span.End()
		sw := &statusWriter{ResponseWriter: w, code: 200}
		next.ServeHTTP(sw, r.WithContext(ctx))
		span.SetAttributes(attribute.Int("http.status_code", sw.code))
		telemetry.Count(ctx, "spike_identity_call_total", "call", call, "status", strconv.Itoa(sw.code))
	})
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (s *statusWriter) WriteHeader(c int) { s.code = c; s.ResponseWriter.WriteHeader(c) }

type api struct {
	reg *runid.Registry
	s   Signaler
	p   Publisher
	pol policy.Engine
}

// policyKind is the kind segment of a run's principal in the authz policy.
var policyKind = map[string]string{"build": "build", "fix": "fix", "fix-conflict": "fix", "base": "fix", "review": "review"}

// policyAction is the authz action a report kind maps to. Progress and needs-human are not actions of the
// policy: they change nothing a run is trusted with.
var policyAction = map[string]string{"approve": "report_verdict", "request-changes": "report_verdict", "fix-pushed": "push", "ready-for-review": "push"}

// authorize asks the authz policy whether rec may take action on its PR's workflow. The run's binding (PR) comes
// from its record; the head and branch it touches come from the workflow's state, which is also what the run
// is bound to until the registry records a launch head. A policy error or a deny is a 403, and a failed query
// is a 502.
func (a *api) authorize(w http.ResponseWriter, r *http.Request, rec runid.Record, action string) bool {
	var v view
	if err := a.s.Query(r.Context(), rec.Workflow, wf.QueryState, &v); err != nil {
		fail(w, http.StatusBadGateway, "query-failed", err.Error())
		return false
	}
	host, _, _ := runid.Parse(rec.ID)
	principal := "spiffe://" + runid.TrustDomain + "/" + host + "/run/" + policyKind[rec.Step] + "/" + rec.RunID
	pr, _ := strconv.Atoi(rec.Workflow[strings.LastIndex(rec.Workflow, "/")+1:])
	d, err := a.pol.Decide(r.Context(), policy.KindAuthz, map[string]any{
		"action": action, "principal": principal, "run_pr": rec.PR, "run_branch": v.Branch, "run_head_sha": v.Head,
		"pr": pr, "branch": v.Branch, "head_sha": v.Head,
	})
	if err != nil || !d.Allow {
		why := strings.Join(d.Reasons, ",")
		if err != nil {
			why = err.Error()
		}
		fail(w, http.StatusForbidden, "policy-denied", "the policy denied "+action+" for a "+rec.Step+" run: "+why)
		return false
	}
	return true
}

type body struct {
	Kind    string `json:"kind"`
	Note    string `json:"note"`
	Message string `json:"message"`
	// Run optionally names the run (ID, run id or run key) the report is about. The CLI never sends it: the
	// service already knows the caller's run. A value that is not the caller's is refused.
	Run string `json:"run"`
}

// stepKinds is what a run may report in each step. A review run gives verdicts; the other steps push work.
var stepKinds = map[string]map[string]bool{
	"review":       {"progress": true, "needs-human": true, "approve": true, "request-changes": true},
	"fix":          {"progress": true, "needs-human": true, "fix-pushed": true},
	"fix-conflict": {"progress": true, "needs-human": true, "fix-pushed": true},
	"base":         {"progress": true, "needs-human": true, "fix-pushed": true},
	"build":        {"progress": true, "needs-human": true, "ready-for-review": true},
}

// auth resolves the call to its run. An unknown ID or wrong bearer is 401; a run that has ended is 403.
func (a *api) auth(w http.ResponseWriter, r *http.Request) (runid.Record, bool) {
	bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	rec, err := a.reg.Resolve(r.Header.Get(IdentityHeader), bearer)
	switch {
	case errors.Is(err, runid.ErrEnded):
		fail(w, http.StatusForbidden, "run-ended", "run "+rec.RunID+" has ended; a finished run can no longer report")
		return rec, false
	case err != nil:
		fail(w, http.StatusUnauthorized, "unauthorized", "the run identity and bearer do not match a run")
		return rec, false
	}
	k := telemetry.ParseWorkflowID(rec.Workflow)
	k.Run = rec.RunID
	trace.SpanFromContext(r.Context()).SetAttributes(append(k.Attrs(), attribute.String("run.step", rec.Step))...)
	return rec, true
}

func (a *api) report(fixed string, kinds map[string]bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec, ok := a.auth(w, r)
		if !ok {
			return
		}
		var b body
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&b); err != nil {
			fail(w, http.StatusBadRequest, "bad-request", "body is not valid JSON")
			return
		}
		kind, note := fixed, b.Note
		if fixed == "progress" {
			note = b.Message
			if note == "" {
				fail(w, http.StatusBadRequest, "bad-request", "message is required")
				return
			}
		} else if !kinds[b.Kind] {
			fail(w, http.StatusBadRequest, "bad-request", "unknown kind "+strconv.Quote(b.Kind))
			return
		} else {
			kind = b.Kind
		}
		if b.Run != "" && b.Run != rec.ID && b.Run != rec.RunID && b.Run != rec.RunKey {
			fail(w, http.StatusForbidden, "wrong-step", "run "+rec.RunID+" may report only on its own step ("+rec.Step+"), not on "+strconv.Quote(b.Run))
			return
		}
		if !stepKinds[rec.Step][kind] {
			fail(w, http.StatusForbidden, "wrong-step", "a "+rec.Step+" run may not report "+strconv.Quote(kind))
			return
		}
		if (kind == "approve" || kind == "request-changes") && note == "" {
			fail(w, http.StatusBadRequest, "bad-request", "a verdict needs a note")
			return
		}
		id := rec.Workflow
		if id == "" {
			fail(w, http.StatusUnprocessableEntity, "no-pr", "run "+rec.RunID+" has no pull request workflow to report to")
			return
		}
		if action := policyAction[kind]; action != "" && !a.authorize(w, r, rec, action) {
			return
		}
		sig := wf.AgentSignal{Run: rec.RunKey, Kind: kind, Note: note, RunID: rec.RunID, Identity: rec.ID, Step: rec.Step, Attempt: rec.Attempt}
		if err := a.s.Signal(r.Context(), id, wf.SigAgent, sig); err != nil {
			fail(w, http.StatusBadGateway, "signal-failed", err.Error())
			return
		}
		data, _ := json.Marshal(sig)
		// The signal is the record; a bus outage must not fail a report that already reached the workflow.
		pubErr := a.p.PublishAgent(kind, data)
		out := map[string]any{"ok": true, "workflow": id}
		if pubErr != nil {
			out["published"] = false
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

// view is the part of the PR workflow's state query that `next` reads.
type view struct {
	Stage  string
	Head   string
	Branch string
	Agent  []wf.AgentSignal
	// Verdicts maps run key to the verdict the workflow took from it; Active is the run it waits on.
	Verdicts map[string]string
	Active   string
}

// steps says what the workflow expects of an agent run in each stage.
var steps = map[string]string{
	"fix":               "fix the failing checks, push to the branch, then run: spike signal fix-pushed",
	"changes_requested": "address the review, push to the branch, then run: spike signal fix-pushed",
	"base_merge":        "merge the base branch, resolve conflicts, push, then run: spike signal fix-pushed",
	"review":            "review the head commit, then run: spike verdict approve|request-changes --note TEXT",
	"needs_human":       "stop: a person has the pull request",
}

func (a *api) next(w http.ResponseWriter, r *http.Request) {
	rec, ok := a.auth(w, r)
	if !ok {
		return
	}
	id, runKey := rec.Workflow, rec.RunKey
	if id == "" {
		fail(w, http.StatusUnprocessableEntity, "no-pr", "run "+rec.RunID+" has no pull request workflow")
		return
	}
	// A fix run reading what the review asked for is the policy's read_review; other steps only read the stage.
	if policyKind[rec.Step] == "fix" && !a.authorize(w, r, rec, "read_review") {
		return
	}
	var v view
	if err := a.s.Query(r.Context(), id, wf.QueryState, &v); err != nil {
		fail(w, http.StatusBadGateway, "query-failed", err.Error())
		return
	}
	// The answer comes from the workflow's state for this run, not from the stage alone: a run whose
	// verdict the workflow already took is done, and a run the workflow no longer waits on has nothing to do.
	if kind, ok := v.Verdicts[runKey]; ok {
		_ = json.NewEncoder(w).Encode(map[string]string{"stage": v.Stage, "head": v.Head,
			"step": "done: your " + kind + " verdict was recorded and ended this step; stop now"})
		return
	}
	if v.Active != "" && v.Active != runKey {
		_ = json.NewEncoder(w).Encode(map[string]string{"stage": v.Stage, "head": v.Head,
			"step": "done: the workflow moved on and no longer waits on this run; stop now"})
		return
	}
	step, known := steps[v.Stage]
	if !known {
		step = "wait: the workflow is in stage " + strconv.Quote(v.Stage) + " and has nothing for this run"
	}
	_ = json.NewEncoder(w).Encode(map[string]string{"stage": v.Stage, "head": v.Head, "step": step})
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "message": msg})
}
