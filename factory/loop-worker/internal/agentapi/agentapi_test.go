// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package agentapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/policy"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/runid"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/workflows"
)

type sent struct {
	id, name string
	arg      any
}

type fakeSignaler struct {
	mu      sync.Mutex
	signals []sent
	state   string
}

func (f *fakeSignaler) Signal(_ context.Context, id, name string, arg any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signals = append(f.signals, sent{id, name, arg})
	return nil
}

func (f *fakeSignaler) Query(_ context.Context, id, name string, out any) error {
	return json.Unmarshal([]byte(f.state), out)
}

func (f *fakeSignaler) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.signals)
}

type fakePub struct {
	mu    sync.Mutex
	kinds []string
}

func (f *fakePub) PublishAgent(kind string, _ []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kinds = append(f.kinds, kind)
	return nil
}

const (
	keyA     = "tbhb-dev/pr-workflow-spike/7/fix/1-100"    // a fix run on PR 7
	keyB     = "tbhb-dev/pr-workflow-spike/8/fix/1-100"    // a fix run on PR 8
	keyRev   = "tbhb-dev/pr-workflow-spike/7/review/2-100" // a review run on PR 7
	keyBuild = "tbhb-dev/pr-workflow-spike/issue-3/build/1"
)

// run is a minted run: its ID and bearer, as the launcher would hand them over.
type run struct{ id, tok, key, name string }

type env struct {
	reg *runid.Registry
	fs  *fakeSignaler
	fp  *fakePub
	srv *httptest.Server
	dir string
}

func newEnv(t *testing.T, state string) *env {
	t.Helper()
	d := t.TempDir()
	e := &env{dir: d, fs: &fakeSignaler{state: state}, fp: &fakePub{},
		reg: &runid.Registry{Dir: filepath.Join(d, "identities"), RunsDir: filepath.Join(d, "runs")}}
	pol, err := policy.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(Handler(e.reg, e.fs, e.fp, pol))
	t.Cleanup(e.srv.Close)
	return e
}

func (e *env) mint(t *testing.T, key string) run {
	t.Helper()
	name := workflows.LaunchName(key) // the launcher's run id
	b, err := runid.BindingFor(key)
	if err != nil {
		t.Fatal(err)
	}
	rec, tok, err := e.reg.Mint("spikehost-a", name, key, b)
	if err != nil {
		t.Fatal(err)
	}
	return run{rec.ID, tok, key, rec.RunID}
}

func call(t *testing.T, srv *httptest.Server, method, path, id, token, body string) (int, map[string]string) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	req.Header.Set(IdentityHeader, id)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

var routes = []struct{ m, p, b string }{
	{"POST", "/agent/v1/signal", `{"kind":"needs-human"}`},
	{"POST", "/agent/v1/progress", `{"message":"x"}`},
	{"POST", "/agent/v1/verdict", `{"kind":"approve","note":"x"}`},
	{"GET", "/agent/v1/next", ""},
}

// A run's report lands on its own PR workflow, carrying the run's identity from the service, not the caller.
func TestReportLandsOnItsStep(t *testing.T) {
	e := newEnv(t, `{"Stage":"fix","Head":"abc","Branch":"agent/x"}`)
	a := e.mint(t, keyA)
	code, out := call(t, e.srv, "POST", "/agent/v1/signal", a.id, a.tok, `{"kind":"fix-pushed","note":"done"}`)
	if code != 200 || out["workflow"] != "pr/tbhb-dev/pr-workflow-spike/7" {
		t.Fatalf("signal: %d %v", code, out)
	}
	if len(e.fs.signals) != 1 || e.fs.signals[0].name != wf.SigAgent {
		t.Fatalf("signals: %+v", e.fs.signals)
	}
	got := e.fs.signals[0].arg.(wf.AgentSignal)
	want := wf.AgentSignal{Run: keyA, Kind: "fix-pushed", Note: "done", RunID: a.name, Identity: a.id, Step: "fix", Attempt: 1}
	if got != want {
		t.Fatalf("signal = %+v, want %+v", got, want)
	}
	if !strings.HasPrefix(a.id, "spiffe://tbhb.dev/spikehost-a/run/") || len(e.fp.kinds) != 1 || e.fp.kinds[0] != "fix-pushed" {
		t.Fatalf("id %q, published %v", a.id, e.fp.kinds)
	}
}

// A call that names another run's step is refused, and so is a kind the step does not report.
func TestRunReportsOnlyOnItsOwnStep(t *testing.T) {
	e := newEnv(t, `{"Stage":"review","Head":"abc","Branch":"agent/x"}`)
	a, rev := e.mint(t, keyA), e.mint(t, keyRev)
	for _, other := range []string{keyB, keyRev, rev.id, rev.name, "pr/tbhb-dev/pr-workflow-spike/8"} {
		code, out := call(t, e.srv, "POST", "/agent/v1/signal", a.id, a.tok, `{"kind":"fix-pushed","run":"`+other+`"}`)
		if code != 403 || out["error"] != "wrong-step" {
			t.Errorf("run %q: %d %v", other, code, out)
		}
	}
	// naming its own step (by key, id or run id) is fine
	for _, own := range []string{keyA, a.id, a.name} {
		if code, out := call(t, e.srv, "POST", "/agent/v1/signal", a.id, a.tok, `{"kind":"fix-pushed","run":"`+own+`"}`); code != 200 {
			t.Errorf("own %q: %d %v", own, code, out)
		}
	}
	// a fix run gives no verdict; a review run pushes no fix
	if code, out := call(t, e.srv, "POST", "/agent/v1/verdict", a.id, a.tok, `{"kind":"approve","note":"n"}`); code != 403 || out["error"] != "wrong-step" {
		t.Errorf("fix run verdict: %d %v", code, out)
	}
	if code, _ := call(t, e.srv, "POST", "/agent/v1/signal", rev.id, rev.tok, `{"kind":"fix-pushed"}`); code != 403 {
		t.Errorf("review run fix-pushed: %d", code)
	}
	if code, _ := call(t, e.srv, "POST", "/agent/v1/verdict", rev.id, rev.tok, `{"kind":"approve","note":"n"}`); code != 200 {
		t.Errorf("review run verdict: %d", code)
	}
	if n := e.fs.count(); n != 4 {
		t.Fatalf("%d signals, want 4 (3 own-step reports and the review verdict)", n)
	}
}

// Forged credentials and ended runs are refused on every route, and nothing reaches the workflow.
func TestForgedAndEndedCallsRefused(t *testing.T) {
	e := newEnv(t, `{"Stage":"fix","Head":"abc","Branch":"agent/x"}`)
	a, b, gone := e.mint(t, keyA), e.mint(t, keyB), e.mint(t, keyRev)
	if err := e.reg.End(gone.name); err != nil {
		t.Fatal(err)
	}
	// a run that finished (exit file) with no one calling End
	done := e.mint(t, "tbhb-dev/pr-workflow-spike/9/fix/1-100")
	_ = os.MkdirAll(filepath.Join(e.dir, "runs", done.name), 0o755)
	_ = os.WriteFile(filepath.Join(e.dir, "runs", done.name, "exit"), []byte("0\n"), 0o644)

	forged := []struct{ name, id, tok string }{
		{"no bearer", a.id, ""},
		{"wrong bearer", a.id, "deadbeef"},
		{"B's bearer for A's ID", a.id, b.tok},
		{"A's bearer for B's ID", b.id, a.tok},
		{"unknown run", "spiffe://tbhb.dev/spikehost-a/run/ghost", a.tok},
		{"other trust domain", strings.Replace(a.id, "tbhb.dev", "evil.example", 1), a.tok},
		{"not a spiffe ID", "tbhb-dev/pr-workflow-spike/7/fix/1-100", a.tok},
		{"run key as the ID", keyA, a.tok},
		{"empty ID", "", a.tok},
	}
	for _, f := range forged {
		for _, r := range routes {
			if code, out := call(t, e.srv, r.m, r.p, f.id, f.tok, r.b); code != http.StatusUnauthorized || out["error"] != "unauthorized" {
				t.Errorf("%s %s %s: %d %v, want 401", f.name, r.m, r.p, code, out)
			}
		}
	}
	for name, r := range map[string]run{"End": gone, "exit file": done} {
		for _, rt := range routes {
			code, out := call(t, e.srv, rt.m, rt.p, r.id, r.tok, rt.b)
			if code != http.StatusForbidden || out["error"] != "run-ended" || !strings.Contains(out["message"], r.name) {
				t.Errorf("ended (%s) %s %s: %d %v, want 403 run-ended naming the run", name, rt.m, rt.p, code, out)
			}
		}
	}
	if n := e.fs.count(); n != 0 {
		t.Fatalf("refused calls signaled: %+v", e.fs.signals)
	}
	// the live run is unaffected by all of that
	if code, _ := call(t, e.srv, "POST", "/agent/v1/progress", a.id, a.tok, `{"message":"hi"}`); code != 200 {
		t.Fatalf("A refused after others failed: %d", code)
	}
}

// Two runs on different PRs report at once: each report reaches its own PR workflow only, as its own run.
func TestConcurrentRunsCannotCrossReport(t *testing.T) {
	e := newEnv(t, `{"Stage":"fix","Head":"abc","Branch":"agent/x"}`)
	a, b := e.mint(t, keyA), e.mint(t, keyB)
	const n = 25
	var wg sync.WaitGroup
	for _, r := range []run{a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < n; i++ {
				if code, out := call(t, e.srv, "POST", "/agent/v1/progress", r.id, r.tok, fmt.Sprintf(`{"message":"%s %d"}`, r.name, i)); code != 200 {
					t.Errorf("%s: %d %v", r.name, code, out)
				}
				// each run also tries the other's identity with its own bearer: refused
				other := a
				if r.id == a.id {
					other = b
				}
				if code, _ := call(t, e.srv, "POST", "/agent/v1/progress", other.id, r.tok, `{"message":"cross"}`); code != 401 {
					t.Errorf("%s crossed to %s: %d", r.name, other.name, code)
				}
			}
		}()
	}
	wg.Wait()
	perWF := map[string]int{}
	for _, s := range e.fs.signals {
		sig := s.arg.(wf.AgentSignal)
		wantKey := map[string]string{"pr/tbhb-dev/pr-workflow-spike/7": keyA, "pr/tbhb-dev/pr-workflow-spike/8": keyB}[s.id]
		if wantKey == "" || sig.Run != wantKey || !strings.HasPrefix(sig.Note, sig.RunID+" ") {
			t.Fatalf("report on %s from run %q (%s): %+v", s.id, sig.Run, sig.RunID, sig)
		}
		perWF[s.id]++
	}
	if len(perWF) != 2 || perWF["pr/tbhb-dev/pr-workflow-spike/7"] != n || perWF["pr/tbhb-dev/pr-workflow-spike/8"] != n {
		t.Fatalf("per workflow: %v", perWF)
	}
}

func TestRequests(t *testing.T) {
	e := newEnv(t, `{"Stage":"review","Head":"abc","Branch":"agent/x"}`)
	rev, build := e.mint(t, keyRev), e.mint(t, keyBuild)
	tests := []struct {
		name, method, path string
		r                  run
		body               string
		want               int
	}{
		{"progress", "POST", "/agent/v1/progress", rev, `{"message":"m"}`, 200},
		{"progress empty", "POST", "/agent/v1/progress", rev, `{}`, 400},
		{"bad kind", "POST", "/agent/v1/signal", rev, `{"kind":"nope"}`, 400},
		{"verdict without note", "POST", "/agent/v1/verdict", rev, `{"kind":"approve"}`, 400},
		{"verdict", "POST", "/agent/v1/verdict", rev, `{"kind":"request-changes","note":"n"}`, 200},
		{"bad json", "POST", "/agent/v1/signal", rev, `{`, 400},
		{"build run has no PR", "POST", "/agent/v1/signal", build, `{"kind":"needs-human"}`, 422},
		{"next", "GET", "/agent/v1/next", rev, "", 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out := call(t, e.srv, tc.method, tc.path, tc.r.id, tc.r.tok, tc.body)
			if code != tc.want {
				t.Fatalf("got %d %v, want %d", code, out, tc.want)
			}
			if tc.name == "next" && !strings.Contains(out["step"], "spike verdict") {
				t.Errorf("step: %v", out)
			}
		})
	}
}

// The binding repeats the workflow IDs of package workflows; they must not drift apart.
func TestBindingMatchesWorkflowIDs(t *testing.T) {
	for key, want := range map[string]runid.Binding{
		keyA:            {Step: "fix", PR: 7, Attempt: 1, Workflow: workflows.PRID("tbhb-dev/pr-workflow-spike", 7), RunWorkflow: workflows.RunID(keyA)},
		"o/r/12/base/2": {Step: "base", PR: 12, Attempt: 2, Workflow: workflows.PRID("o/r", 12), RunWorkflow: workflows.RunID("o/r/12/base/2")},
		keyBuild:        {Step: "build", Attempt: 1, RunWorkflow: workflows.RunID(keyBuild)},
	} {
		if got, err := runid.BindingFor(key); err != nil || got != want {
			t.Errorf("%q: %+v %v, want %+v", key, got, err, want)
		}
	}
	if _, err := runid.BindingFor("o/r/12"); err == nil {
		t.Error("a short key was accepted")
	}
}

func TestNextFollowsRunState(t *testing.T) {
	state := `{"Stage":"review","Head":"abc","Verdicts":{"` + keyA + `":"approve"},"Active":"` + keyRev + `"}`
	e := newEnv(t, state)
	a, rev := e.mint(t, keyA), e.mint(t, keyRev)
	_, got := call(t, e.srv, "GET", "/agent/v1/next", a.id, a.tok, "")
	if !strings.HasPrefix(got["step"], "done:") || !strings.Contains(got["step"], "approve") {
		t.Fatalf("run with a verdict: %v", got)
	}
	_, act := call(t, e.srv, "GET", "/agent/v1/next", rev.id, rev.tok, "")
	if !strings.Contains(act["step"], "spike verdict") {
		t.Fatalf("active run keeps the stage's step: %v", act)
	}
}

// The policy decides after the identity checks: a push to a branch outside agent/ and a verdict with no head
// to bind to are refused, and nothing reaches the workflow.
func TestPolicyDeniesWhatItDoesNotPermit(t *testing.T) {
	for name, c := range map[string]struct {
		state, key, body string
		path             string
	}{
		"push to a non-agent branch": {`{"Stage":"fix","Head":"abc","Branch":"main"}`, keyA, `{"kind":"fix-pushed"}`, "/agent/v1/signal"},
		"verdict without a head":     {`{"Stage":"review","Head":"","Branch":"agent/x"}`, keyRev, `{"kind":"approve","note":"ok"}`, "/agent/v1/verdict"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, c.state)
			r := e.mint(t, c.key)
			code, out := call(t, e.srv, "POST", c.path, r.id, r.tok, c.body)
			if code != http.StatusForbidden || out["error"] != "policy-denied" || e.fs.count() != 0 {
				t.Fatalf("%d %v, signals=%d", code, out, e.fs.count())
			}
		})
	}
}
