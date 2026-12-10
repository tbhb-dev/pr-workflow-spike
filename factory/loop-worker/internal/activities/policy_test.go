// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/policy"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

func prServer(t *testing.T, files, labels string) *ghclient.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/graphql":
			_, _ = w.Write([]byte(`{"data":{"repository":{"pullRequest":{}}}}`))
		case "/repos/o/r/pulls/7":
			_, _ = w.Write([]byte(`{"number":7,"state":"open","head":{"sha":"h1","ref":"agent/x"},"labels":` + labels + `}`))
		case "/repos/o/r/pulls/7/files":
			_, _ = w.Write([]byte(files))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	gh, err := ghclient.New(ghclient.Options{BaseURL: srv.URL, StaticToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	return gh
}

func TestDecideTier(t *testing.T) {
	pol, err := policy.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ files, labels, want string }{
		"docs only":                {`[{"filename":"docs/a.md","additions":3,"deletions":1}]`, `[]`, "tier0"},
		"touches policy/":          {`[{"filename":"docs/a.md","additions":1},{"filename":"policy/rego/tier.rego","additions":1}]`, `[]`, "model_review"},
		"renamed out of policy/":   {`[{"filename":"docs/tier.md","previous_filename":"policy/tier.md","additions":0}]`, `[]`, "model_review"},
		"needs-model-review label": {`[{"filename":"docs/a.md","additions":1}]`, `[{"name":"needs-model-review"}]`, "model_review"},
		"too large":                {`[{"filename":"docs/a.md","additions":41}]`, `[]`, "model_review"},
	} {
		t.Run(name, func(t *testing.T) {
			a := &A{GH: prServer(t, c.files, c.labels), Policy: pol}
			d, err := a.DecideTier(context.Background(), "o/r", 7, "h1")
			if err != nil || d.Outcome != c.want {
				t.Fatalf("%+v %v, want %s", d, err, c.want)
			}
		})
	}
}

func TestDecideTierFailsClosed(t *testing.T) {
	a := &A{GH: prServer(t, `[{"filename":"docs/a.md"}]`, `[]`)} // no policy loaded
	if _, err := a.DecideTier(context.Background(), "o/r", 7, "h1"); err == nil {
		t.Fatal("want an error without a policy")
	}
	pol, _ := policy.Load(nil)
	a.Policy = pol
	if _, err := a.DecideTier(context.Background(), "o/r", 7, "moved"); err == nil {
		t.Fatal("want an error when the head moved")
	}
}

func TestApproveTier0PostsTheApproval(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.URL.Path != "/repos/o/r/pulls/7/reviews" || json.Unmarshal(b, &got) != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	auto, err := ghclient.New(ghclient.Options{BaseURL: srv.URL, StaticToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	a := &A{Auto: auto}
	if err := a.ApproveTier0(context.Background(), "o/r", 7, "h1", "tier-0"); err != nil {
		t.Fatal(err)
	}
	if got["event"] != "APPROVE" || got["commit_id"] != "h1" || got["body"] != "tier 0: approved by policy tier-0" {
		t.Fatalf("review %v", got)
	}
	if err := (&A{}).ApproveTier0(context.Background(), "o/r", 7, "h1", "tier-0"); err == nil || !strings.Contains(err.Error(), "auto-reviews") {
		t.Fatalf("without the App: %v", err)
	}
}

func TestDecideMergeAndRerun(t *testing.T) {
	pol, _ := policy.Load(nil)
	a := &A{Policy: pol}
	ok := wf.MergeQuery{Head: "h", CIConclusion: "success", CIHead: "h", MakerRunID: "m", MakerModel: "a",
		ReviewVerdict: "GO", ReviewHead: "h", ReviewRunID: "r", ReviewModel: "b"}
	if r, _ := a.DecideMerge(context.Background(), ok); !r.Allow {
		t.Errorf("review GO at head: %+v", r)
	}
	ok.CIConclusion = "failure"
	if r, _ := a.DecideMerge(context.Background(), ok); r.Allow || r.Reason == "" {
		t.Errorf("red CI: %+v", r)
	}
	if r, _ := (&A{}).DecideMerge(context.Background(), ok); r.Allow {
		t.Errorf("no policy must deny: %+v", r)
	}
	rs, _ := a.DecideRerun(context.Background(), []wf.RerunQuery{{Class: "network"}, {Class: "network", PriorAttempts: 1}, {Class: "compile"}, {Class: "generated_drift"}, {Class: "unknown"}})
	want := []string{"rerun", "fix_run", "fix_run", "fix_run", "incident"}
	for i, w := range want {
		if rs[i].Outcome != w {
			t.Errorf("query %d: %+v, want %s", i, rs[i], w)
		}
	}
}
