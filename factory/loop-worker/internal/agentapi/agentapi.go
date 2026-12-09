// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package agentapi is the read/write HTTP API that agent runs call (through the spike CLI). Every call is
// authenticated by a per-run token, becomes a signal to the PR workflow the run belongs to, and is
// published on NATS. It is mounted only by --agent-api, on its own loopback listener.
package agentapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

// RunKeyHeader carries the run key; the token is valid for that key only.
const RunKeyHeader = "X-Spike-Run-Key"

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

// Token is the bearer token for a run key: hex(HMAC-SHA256(key, runKey)).
func Token(key []byte, runKey string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(runKey))
	return hex.EncodeToString(m.Sum(nil))
}

// PRWorkflowID maps a run key to its PR workflow's ID. Run keys for PR runs are
// "<owner>/<repo>/<pr>/<kind>/<n>" (see workflows.PR); build runs have no PR yet and map to nothing.
func PRWorkflowID(runKey string) (string, error) {
	p := strings.Split(runKey, "/")
	if len(p) < 5 {
		return "", fmt.Errorf("run key %q does not name a pull request", runKey)
	}
	n, err := strconv.Atoi(p[2])
	if err != nil || n <= 0 {
		return "", fmt.Errorf("run key %q does not name a pull request", runKey)
	}
	return workflows.PRID(p[0]+"/"+p[1], n), nil
}

// Handler serves /agent/v1/*.
func Handler(key []byte, s Signaler, p Publisher) http.Handler {
	h := &api{key: key, s: s, p: p}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /agent/v1/progress", h.report("progress", nil))
	mux.HandleFunc("POST /agent/v1/signal", h.report("", map[string]bool{"ready-for-review": true, "fix-pushed": true, "needs-human": true}))
	mux.HandleFunc("POST /agent/v1/verdict", h.report("", map[string]bool{"approve": true, "request-changes": true}))
	mux.HandleFunc("GET /agent/v1/next", h.next)
	return mux
}

type api struct {
	key []byte
	s   Signaler
	p   Publisher
}

type body struct {
	Kind    string `json:"kind"`
	Note    string `json:"note"`
	Message string `json:"message"`
}

// auth returns the run key when the bearer token is the one for it.
func (a *api) auth(w http.ResponseWriter, r *http.Request) (string, bool) {
	runKey := r.Header.Get(RunKeyHeader)
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || runKey == "" || !hmac.Equal([]byte(got), []byte(Token(a.key, runKey))) {
		fail(w, http.StatusUnauthorized, "unauthorized", "token is not valid for this run key")
		return "", false
	}
	return runKey, true
}

func (a *api) report(fixed string, kinds map[string]bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		runKey, ok := a.auth(w, r)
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
		if (kind == "approve" || kind == "request-changes") && note == "" {
			fail(w, http.StatusBadRequest, "bad-request", "a verdict needs a note")
			return
		}
		id, err := PRWorkflowID(runKey)
		if err != nil {
			fail(w, http.StatusUnprocessableEntity, "no-pr", err.Error())
			return
		}
		sig := wf.AgentSignal{Run: runKey, Kind: kind, Note: note}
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
	Stage string
	Head  string
	Agent []wf.AgentSignal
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
	runKey, ok := a.auth(w, r)
	if !ok {
		return
	}
	id, err := PRWorkflowID(runKey)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "no-pr", err.Error())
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
