// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type fakeDoer struct {
	status int
	reply  string
	got    *http.Request
	body   string
}

func (f *fakeDoer) Do(r *http.Request) (*http.Response, error) {
	f.got = r
	if r.Body != nil {
		b, _ := io.ReadAll(r.Body)
		f.body = string(b)
	}
	return &http.Response{StatusCode: f.status, Body: io.NopCloser(strings.NewReader(f.reply))}, nil
}

var goodEnv = Env{URL: "http://127.0.0.1:8091/", Token: "tok", ID: "spiffe://tbhb.dev/h/run/r1"}

func TestRun(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		env      Env
		status   int
		reply    string
		wantExit int
		wantOut  string
		wantErr  string
		wantPath string
		wantBody map[string]string
	}{
		{"progress", []string{"progress", "halfway"}, goodEnv, 200, `{"ok":"true"}`, 0, "ok\n", "", "/agent/v1/progress", map[string]string{"message": "halfway"}},
		{"signal with note", []string{"signal", "fix-pushed", "--note", "done"}, goodEnv, 200, `{}`, 0, "ok\n", "", "/agent/v1/signal", map[string]string{"kind": "fix-pushed", "note": "done"}},
		{"signal no note", []string{"signal", "ready-for-review"}, goodEnv, 200, `{}`, 0, "ok\n", "", "/agent/v1/signal", map[string]string{"kind": "ready-for-review", "note": ""}},
		{"verdict", []string{"verdict", "approve", "--note", "lgtm"}, goodEnv, 200, `{}`, 0, "ok\n", "", "/agent/v1/verdict", map[string]string{"kind": "approve", "note": "lgtm"}},
		{"verdict needs note", []string{"verdict", "approve"}, goodEnv, 0, "", 1, "", "error: usage: a verdict needs --note TEXT\n", "", nil},
		{"unknown signal", []string{"signal", "approve"}, goodEnv, 0, "", 1, "", "error: usage: unknown signal \"approve\"", "", nil},
		{"unknown command", []string{"push"}, goodEnv, 0, "", 1, "", "error: usage: unknown command \"push\"\n", "", nil},
		{"no args", nil, goodEnv, 0, "", 1, "", "error: usage:", "", nil},
		{"next", []string{"next"}, goodEnv, 200, `{"stage":"fix","step":"fix it"}`, 0, "fix it\n", "", "/agent/v1/next", nil},
		{"missing env", []string{"next"}, Env{URL: "x"}, 0, "", 4, "", "error: missing-credentials:", "", nil},
		{"usage beats env", []string{"bogus"}, Env{}, 0, "", 1, "", "error: usage:", "", nil},
		{"refused token", []string{"next"}, goodEnv, 401, `{"error":"unauthorized","message":"token is not valid for this run key"}`, 4, "", "error: unauthorized: token is not valid for this run key\n", "/agent/v1/next", nil},
		{"service error", []string{"signal", "needs-human"}, goodEnv, 422, `{"error":"no-pr","message":"no pull request"}`, 1, "", "error: no-pr: no pull request\n", "/agent/v1/signal", nil},
		{"opaque error", []string{"next"}, goodEnv, 500, `boom`, 1, "", "error: http-500:", "/agent/v1/next", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fd := &fakeDoer{status: tc.status, reply: tc.reply}
			var out, errb bytes.Buffer
			code := Run(tc.args, tc.env, fd, &out, &errb)
			if code != tc.wantExit {
				t.Fatalf("exit %d, want %d (stderr %q)", code, tc.wantExit, errb.String())
			}
			if out.String() != tc.wantOut {
				t.Errorf("stdout %q, want %q", out.String(), tc.wantOut)
			}
			if !strings.HasPrefix(errb.String(), tc.wantErr) {
				t.Errorf("stderr %q, want prefix %q", errb.String(), tc.wantErr)
			}
			if tc.wantPath == "" {
				if fd.got != nil {
					t.Errorf("sent a request: %s", fd.got.URL)
				}
				return
			}
			if fd.got.URL.Path != tc.wantPath || fd.got.Header.Get("Authorization") != "Bearer tok" || fd.got.Header.Get("X-Spike-Run-Id") != "spiffe://tbhb.dev/h/run/r1" {
				t.Errorf("request %s %v", fd.got.URL, fd.got.Header)
			}
			if tc.wantBody != nil {
				var got map[string]string
				_ = json.Unmarshal([]byte(fd.body), &got)
				if len(got) != len(tc.wantBody) || got["kind"] != tc.wantBody["kind"] || got["note"] != tc.wantBody["note"] || got["message"] != tc.wantBody["message"] {
					t.Errorf("body %s, want %v", fd.body, tc.wantBody)
				}
			}
		})
	}
}

func TestHelp(t *testing.T) {
	var out, errb bytes.Buffer
	if code := Run([]string{"--help"}, Env{}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "spike next") {
		t.Fatalf("%d %q", code, out.String())
	}
}

func TestTraceparent(t *testing.T) {
	for _, tc := range []struct{ name, val, want string }{
		{"set", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"},
		{"unset", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("SPIKE_TRACEPARENT", tc.val)
			f := &fakeDoer{status: 200, reply: `{}`}
			var out, errb bytes.Buffer
			if code := Run([]string{"progress", "x"}, goodEnv, f, &out, &errb); code != 0 {
				t.Fatalf("%d %q", code, errb.String())
			}
			if got := f.got.Header.Get("traceparent"); got != tc.want {
				t.Fatalf("traceparent = %q, want %q", got, tc.want)
			}
		})
	}
}
