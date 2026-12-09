// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
)

func TestClassifyFailedJobs(t *testing.T) {
	logs := map[string]string{
		"/repos/o/r/actions/jobs/1/logs": "x\nThe runner has received a shutdown signal.\n",
		"/repos/o/r/actions/jobs/2/logs": "pkg/a.go:1:1: undefined: x\n",
		"/repos/o/r/actions/jobs/3/logs": "something odd\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/jobs") && r.URL.Path == "/repos/o/r/actions/runs/9/jobs":
			w.Write([]byte(`{"jobs":[
				{"id":1,"name":"go","status":"completed","conclusion":"failure"},
				{"id":2,"name":"lint","status":"completed","conclusion":"failure"},
				{"id":3,"name":"misc","status":"completed","conclusion":"failure"},
				{"id":4,"name":"ok","status":"completed","conclusion":"success"}]}`))
		case strings.HasSuffix(r.URL.Path, "/annotations"):
			w.Write([]byte(`[]`))
		case logs[r.URL.Path] != "":
			w.Write([]byte(logs[r.URL.Path]))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gh, err := ghclient.New(ghclient.Options{BaseURL: srv.URL, StaticToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	a := &A{GH: gh, Cfg: &config.Config{StateDir: dir}}
	got, err := a.ClassifyFailedJobs(context.Background(), "o/r", 9)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		job, class string
		rerun      bool
	}{{"go", "runner_lost", true}, {"lint", "compile", false}, {"misc", "unknown", false}}
	if len(got) != len(want) {
		t.Fatalf("got %d classes, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Job != w.job || got[i].Class != w.class || got[i].Rerunnable != w.rerun {
			t.Errorf("job %d = %+v, want %+v", i, got[i], w)
		}
	}
	rec, err := os.ReadFile(filepath.Join(dir, "unclassified.jsonl"))
	if err != nil || strings.Count(string(rec), "\n") != 1 || !strings.Contains(string(rec), `"job":"misc"`) {
		t.Fatalf("unclassified record = %q, %v", rec, err)
	}
}
