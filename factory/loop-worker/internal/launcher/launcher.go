// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

// Package launcher starts and watches real agent runs with `tbhbdev agent launch|status|kill`. Either it
// runs the command itself, or, from a container that has no such command, it calls a small shim on the
// host (Serve) that runs it. Both paths speak the same Launcher interface.
package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Spec is one launch. Name is the idempotency key: the same name never launches twice.
type Spec struct {
	Name string `json:"name"`
	Host string `json:"host"`
	Repo string `json:"repo"`
	Ref  string `json:"ref,omitempty"`
	// StartRef is refs/heads/<branch>: the run starts from it and publishes back to it (a fix run).
	StartRef string `json:"start_ref,omitempty"`
	Harness  string `json:"harness"`
	Model    string `json:"model"`
	Effort   string `json:"effort"`
	Profile  string `json:"profile"` // build or review
	Reason   string `json:"reason"`
	Brief    string `json:"brief"`             // the brief's text
	RunKey   string `json:"run_key,omitempty"` // the workflow's key for this run: scopes the run's agent token
	// Traceparent is the agent run's own trace root; the run's CLI calls carry it so they join that trace.
	Traceparent string `json:"traceparent,omitempty"`
	// Load pins the run to the account named by SPIKE_LOAD_ACCOUNT, with no fallback.
	Load bool `json:"load,omitempty"`
}

// ProfileTriage is the run kind that classifies one failure: a Haiku-class, single-shot, read-only run.
const (
	// ProfileSizing is the stack's sizing review: single-shot and read-only like triage, at the build's head.
	ProfileSizing = "sizing"
	ProfileTriage = "triage"
	TriageModel   = "claude-haiku-5-5"
)

// Status is what `tbhbdev agent status NAME` said.
type Status struct {
	Name     string `json:"name"`
	Known    bool   `json:"known"`
	Phase    string `json:"phase"`     // running, ended
	ExitCode string `json:"exit_code"` // "running" or a number plus a reason
	Host     string `json:"host"`
	Raw      string `json:"raw"`
	Account  string `json:"account,omitempty"` // which Claude account the run used
	Quota    bool   `json:"quota,omitempty"`   // the run ended on a provider usage limit
	Pushed   bool   `json:"pushed,omitempty"`  // the run's branch reached origin
}

// ErrRefused is an admission refusal (load, memory, no free slot): try another host or later.
var ErrRefused = errors.New("launch refused by host admission")

// ErrRejected is a launch the request itself makes impossible (bad ref, no token): retrying cannot help.
var ErrRejected = errors.New("launch rejected")

// Launcher is what the activities need.
type Launcher interface {
	Launch(ctx context.Context, s Spec) error
	Status(ctx context.Context, name string) (Status, error)
	Kill(ctx context.Context, name string) error
}

var kv = regexp.MustCompile(`(\w+)=(\S+)`)

// ParseStatus reads the one line `tbhbdev agent status` prints.
func ParseStatus(name, out string) Status {
	st := Status{Name: name, Raw: strings.TrimSpace(out)}
	if strings.Contains(out, "unknown run") || strings.Contains(out, "local record absent") || strings.TrimSpace(out) == "" {
		return st
	}
	st.Known = true
	for _, m := range kv.FindAllStringSubmatch(out, -1) {
		switch m[1] {
		case "phase":
			st.Phase = m[2]
		case "exit_code":
			st.ExitCode = m[2]
		case "host":
			st.Host = m[2]
		}
	}
	// "exit_code=10 (review not posted: ...)" keeps its reason in Raw.
	return st
}

// Exec runs tbhbdev on this machine. Pane is the tmux pane whose title names the launching session,
// which a reviewer-role launch requires.
type Exec struct {
	Dir  string // where brief files are written
	Pane string
}

func (e *Exec) run(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "tbhbdev", args...)
	cmd.Env = append(os.Environ(), "TMUX_PANE="+e.Pane)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (e *Exec) Launch(ctx context.Context, s Spec) error {
	if st, _ := e.Status(ctx, s.Name); st.Known {
		return nil // already launched: attach, never launch twice
	}
	if err := os.MkdirAll(e.Dir, 0o755); err != nil {
		return err
	}
	brief := filepath.Join(e.Dir, s.Name+".md")
	if err := os.WriteFile(brief, []byte(s.Brief), 0o644); err != nil {
		return err
	}
	args := []string{"agent", "launch", "--host", s.Host, "--repo", s.Repo, "--harness", s.Harness, "--model", s.Model,
		"--effort", s.Effort, "--profile", s.Profile, "--reason", s.Reason}
	if s.Ref != "" {
		args = append(args, "--ref", s.Ref)
	}
	if s.StartRef != "" {
		// tbhbdev now refuses --start-ref unless the same ref is also in --fetch-ref.
		args = append(args, "--start-ref", s.StartRef, "--fetch-ref", s.StartRef)
	}
	args = append(args, s.Name, brief)
	out, err := e.run(ctx, args...)
	if err == nil && strings.Contains(out, "launched") {
		return nil
	}
	last := lastLine(out)
	for _, marker := range []string{"memory available", "load ", "no free slot", "limit", "recently admitted"} {
		if strings.Contains(last, marker) {
			return fmt.Errorf("%w: %s", ErrRefused, last)
		}
	}
	if strings.Contains(last, "run metadata already exists") {
		return nil // launched by an earlier attempt
	}
	return fmt.Errorf("agent launch: %s", last)
}

func (e *Exec) Status(ctx context.Context, name string) (Status, error) {
	out, _ := e.run(ctx, "agent", "status", name)
	return ParseStatus(name, lastNonTelemetry(out)), nil
}

func (e *Exec) Kill(ctx context.Context, name string) error {
	_, err := e.run(ctx, "agent", "kill", name)
	return err
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(l[len(l)-1])
}

func lastNonTelemetry(s string) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if strings.HasPrefix(l, "telemetry:") {
			continue
		}
		keep = append(keep, l)
	}
	return strings.Join(keep, "\n")
}

// HTTP calls the host-side shim.
type HTTP struct {
	URL    string
	Client *http.Client
}

func (h *HTTP) do(ctx context.Context, path string, in, out any) error {
	b, _ := json.Marshal(in)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(h.URL, "/")+path, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	c := h.Client
	if c == nil {
		c = &http.Client{Timeout: 2 * time.Minute}
	}
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		return ErrRefused
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("launcher shim %s: %s", path, resp.Status)
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

func (h *HTTP) Launch(ctx context.Context, s Spec) error { return h.do(ctx, "/launch", s, nil) }
func (h *HTTP) Status(ctx context.Context, name string) (Status, error) {
	var st Status
	err := h.do(ctx, "/status", map[string]string{"name": name}, &st)
	return st, err
}
func (h *HTTP) Kill(ctx context.Context, name string) error {
	return h.do(ctx, "/kill", map[string]string{"name": name}, nil)
}

// Handler is the shim: it serves the same three calls over HTTP and runs them with an Exec. Run it on the
// host, bound to loopback only; a container reaches it as host.docker.internal.
func Handler(e *Exec) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/launch", func(w http.ResponseWriter, r *http.Request) {
		var s Spec
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&s) != nil || !validName(s.Name) {
			http.Error(w, "bad request", 400)
			return
		}
		switch err := e.Launch(r.Context(), s); {
		case err == nil:
			w.WriteHeader(200)
		case errors.Is(err, ErrRefused):
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			http.Error(w, err.Error(), 500)
		}
	})
	named := func(f func(context.Context, string) (any, error)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Name string }
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in) != nil || !validName(in.Name) {
				http.Error(w, "bad request", 400)
				return
			}
			out, err := f(r.Context(), in.Name)
			if err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_ = json.NewEncoder(w).Encode(out)
		}
	}
	mux.HandleFunc("/status", named(func(c context.Context, n string) (any, error) { return e.Status(c, n) }))
	mux.HandleFunc("/kill", named(func(c context.Context, n string) (any, error) { return struct{}{}, e.Kill(c, n) }))
	return mux
}

var nameRE = regexp.MustCompile(`^spike-[a-z0-9-]{1,48}$`)

func validName(n string) bool { return nameRE.MatchString(n) }
