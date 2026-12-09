// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package agentapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

type sent struct {
	id, name string
	arg      any
}

type fakeSignaler struct {
	signals []sent
	state   string
}

func (f *fakeSignaler) Signal(_ context.Context, id, name string, arg any) error {
	f.signals = append(f.signals, sent{id, name, arg})
	return nil
}

func (f *fakeSignaler) Query(_ context.Context, id, name string, out any) error {
	return json.Unmarshal([]byte(f.state), out)
}

type fakePub struct{ kinds []string }

func (f *fakePub) PublishAgent(kind string, _ []byte) error {
	f.kinds = append(f.kinds, kind)
	return nil
}

const (
	runA = "tbhb-dev/pr-workflow-spike/7/fix/1"
	runB = "tbhb-dev/pr-workflow-spike/8/fix/1"
)

func call(t *testing.T, srv *httptest.Server, method, path, runKey, token, body string) (int, map[string]string) {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
	req.Header.Set(RunKeyHeader, runKey)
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

func TestScopingAndRouting(t *testing.T) {
	key := []byte("test-key")
	fs, fp := &fakeSignaler{state: `{"Stage":"fix","Head":"abc"}`}, &fakePub{}
	srv := httptest.NewServer(Handler(key, fs, fp))
	defer srv.Close()
	tokA, tokB := Token(key, runA), Token(key, runB)

	// A's token drives A's PR workflow.
	code, out := call(t, srv, "POST", "/agent/v1/signal", runA, tokA, `{"kind":"fix-pushed","note":"done"}`)
	if code != 200 || out["workflow"] != "pr/tbhb-dev/pr-workflow-spike/7" {
		t.Fatalf("A signal: %d %v", code, out)
	}
	if len(fs.signals) != 1 || fs.signals[0].name != wf.SigAgent || fs.signals[0].arg.(wf.AgentSignal).Kind != "fix-pushed" {
		t.Fatalf("signals: %+v", fs.signals)
	}
	if len(fp.kinds) != 1 || fp.kinds[0] != "fix-pushed" {
		t.Fatalf("published: %v", fp.kinds)
	}

	// A's token is refused for B's run key, on every route, and nothing is signaled.
	for _, c := range []struct{ m, p, b string }{
		{"POST", "/agent/v1/signal", `{"kind":"needs-human"}`},
		{"POST", "/agent/v1/progress", `{"message":"x"}`},
		{"POST", "/agent/v1/verdict", `{"kind":"approve","note":"x"}`},
		{"GET", "/agent/v1/next", ""},
	} {
		if code, _ := call(t, srv, c.m, c.p, runB, tokA, c.b); code != http.StatusUnauthorized {
			t.Errorf("%s %s with A's token for run B: got %d, want 401", c.m, c.p, code)
		}
	}
	if code, _ := call(t, srv, "POST", "/agent/v1/signal", runB, "", `{"kind":"needs-human"}`); code != 401 {
		t.Errorf("no token: got %d", code)
	}
	if len(fs.signals) != 1 {
		t.Fatalf("a refused call signaled: %+v", fs.signals)
	}
	// B's own token works, and goes to B's workflow.
	if _, out := call(t, srv, "POST", "/agent/v1/progress", runB, tokB, `{"message":"hi"}`); out["workflow"] != "pr/tbhb-dev/pr-workflow-spike/8" {
		t.Fatalf("B: %v", out)
	}
}

func TestRequests(t *testing.T) {
	key := []byte("k")
	fs := &fakeSignaler{state: `{"Stage":"review","Head":"abc"}`}
	srv := httptest.NewServer(Handler(key, fs, &fakePub{}))
	defer srv.Close()
	buildRun := "tbhb-dev/pr-workflow-spike/issue-3/build/1"
	tests := []struct {
		name, method, path, run, body string
		want                          int
	}{
		{"progress", "POST", "/agent/v1/progress", runA, `{"message":"m"}`, 200},
		{"progress empty", "POST", "/agent/v1/progress", runA, `{}`, 400},
		{"bad kind", "POST", "/agent/v1/signal", runA, `{"kind":"approve"}`, 400},
		{"verdict without note", "POST", "/agent/v1/verdict", runA, `{"kind":"approve"}`, 400},
		{"verdict", "POST", "/agent/v1/verdict", runA, `{"kind":"request-changes","note":"n"}`, 200},
		{"bad json", "POST", "/agent/v1/signal", runA, `{`, 400},
		{"build run has no PR", "POST", "/agent/v1/signal", buildRun, `{"kind":"needs-human"}`, 422},
		{"next", "GET", "/agent/v1/next", runA, "", 200},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, out := call(t, srv, tc.method, tc.path, tc.run, Token(key, tc.run), tc.body)
			if code != tc.want {
				t.Fatalf("got %d %v, want %d", code, out, tc.want)
			}
			if tc.name == "next" && !strings.Contains(out["step"], "spike verdict") {
				t.Errorf("step: %v", out)
			}
		})
	}
}

func TestPRWorkflowID(t *testing.T) {
	for in, want := range map[string]string{
		runA:                  "pr/tbhb-dev/pr-workflow-spike/7",
		"o/r/12/base/2":       "pr/o/r/12",
		"o/r/issue-3/build/1": "",
		"o/r/12":              "",
		"":                    "",
	} {
		got, err := PRWorkflowID(in)
		if (err == nil) != (want != "") || got != want {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestNextFollowsRunState(t *testing.T) {
	key := []byte("test-key")
	state := `{"Stage":"review","Head":"abc","Verdicts":{"` + runA + `":"approve"},"Active":"` + runB + `"}`
	srv := httptest.NewServer(Handler(key, &fakeSignaler{state: state}, &fakePub{}))
	defer srv.Close()
	_, a := call(t, srv, "GET", "/agent/v1/next", runA, Token(key, runA), "")
	if !strings.HasPrefix(a["step"], "done:") || !strings.Contains(a["step"], "approve") {
		t.Fatalf("run with a verdict: %v", a)
	}
	_, b := call(t, srv, "GET", "/agent/v1/next", runB, Token(key, runB), "")
	if !strings.Contains(b["step"], "spike verdict") {
		t.Fatalf("active run keeps the stage's step: %v", b)
	}
}
