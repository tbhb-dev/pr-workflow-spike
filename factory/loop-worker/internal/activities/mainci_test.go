// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
)

func TestReadMainCIAttributesAndFlaky(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case p == "/graphql":
			w.Write([]byte(`{"data":{"repository":{"pullRequest":{}}}}`))
		case p == "/repos/o/r/pulls/7":
			w.Write([]byte(`{"number":7,"state":"closed","merged":true,"merge_commit_sha":"m1"}`))
		case p == "/repos/o/r/actions/runs" && r.URL.Query().Get("head_sha") == "m1":
			w.Write([]byte(`{"workflow_runs":[{"id":9,"status":"completed","conclusion":"failure"}]}`))
		case p == "/repos/o/r/actions/runs" && r.URL.Query().Get("head_sha") == "m0":
			w.Write([]byte(`{"workflow_runs":[{"id":8,"status":"completed","conclusion":"failure"}]}`))
		case p == "/repos/o/r/actions/runs":
			w.Write([]byte(`{"workflow_runs":[{"id":6,"status":"completed","conclusion":"success","run_attempt":2}]}`))
		case p == "/repos/o/r/commits/m1":
			w.Write([]byte(`{"parents":[{"sha":"m0"}]}`))
		case p == "/repos/o/r/actions/runs/9/jobs":
			w.Write([]byte(`{"jobs":[{"id":1,"name":"go","status":"completed","conclusion":"failure"},{"id":2,"name":"web","status":"completed","conclusion":"failure"}]}`))
		case p == "/repos/o/r/actions/runs/8/jobs":
			w.Write([]byte(`{"jobs":[{"id":3,"name":"go","status":"completed","conclusion":"failure"}]}`))
		case p == "/repos/o/r/actions/runs/6/attempts/1/jobs":
			w.Write([]byte(`{"jobs":[{"id":4,"name":"web","status":"completed","conclusion":"failure"}]}`))
		case p == "/repos/o/r/actions/jobs/1/logs" || p == "/repos/o/r/actions/jobs/2/logs":
			w.Write([]byte("something odd\n"))
		case len(p) > 12 && p[len(p)-12:] == "/annotations":
			w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	gh, err := ghclient.New(ghclient.Options{BaseURL: srv.URL, StaticToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	a := &A{GH: gh, Cfg: &config.Config{StateDir: t.TempDir()}}
	ms, err := a.ReadMainCI(context.Background(), "o/r", 7)
	if err != nil {
		t.Fatal(err)
	}
	if ms.SHA != "m1" || ms.Prev != "m0" || ms.CI != "failure" || len(ms.Jobs) != 2 {
		t.Fatalf("state %+v", ms)
	}
	if g := ms.Jobs[0]; g.Job != "go" || !g.PrevRed || g.Flaky || g.RunID != 9 {
		t.Errorf("go job %+v", g)
	}
	if w := ms.Jobs[1]; w.Job != "web" || w.PrevRed || !w.Flaky {
		t.Errorf("web job %+v", w)
	}
}
