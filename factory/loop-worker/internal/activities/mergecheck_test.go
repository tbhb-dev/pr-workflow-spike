// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/client"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// commitOn makes a branch from `from` with one commit writing the files, and returns its head sha.
func commitOn(t *testing.T, dir, branch, from string, files map[string]string) string {
	t.Helper()
	gitIn(t, dir, "checkout", "-q", "-B", branch, from)
	for n, b := range files {
		write(t, dir, n, b)
		gitIn(t, dir, "add", n)
	}
	gitIn(t, dir, "commit", "-q", "-m", "c")
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func TestMergeCheck(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "a.txt", "one\n")
	write(t, dir, "b.txt", "one\n")
	write(t, dir, "c.txt", "one\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	root := gitIn(t, dir, "rev-parse", "HEAD")

	conflicting := commitOn(t, dir, "pr-conflict", root, map[string]string{"a.txt": "mine\n", "b.txt": "mine\n"})
	disjoint := commitOn(t, dir, "pr-disjoint", root, map[string]string{"c.txt": "mine\n"})
	commitOn(t, dir, "main", root, map[string]string{"a.txt": "theirs\n", "b.txt": "theirs\n"})

	cases := []struct {
		name string
		head string
		want wf.MergeCheck
	}{
		{"conflict names the files", conflicting, wf.MergeCheck{Conflict: true, Files: []string{"a.txt", "b.txt"}}},
		{"non-overlapping PR is skipped", disjoint, wf.MergeCheck{Skipped: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := mergeCheck(context.Background(), dir, nil, "refs/heads/main", c.head)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, want %+v", got, c.want)
			}
		})
	}
}

func TestMergeCheckCleanOverlap(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	write(t, dir, "a.txt", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "init")
	root := gitIn(t, dir, "rev-parse", "HEAD")
	head := commitOn(t, dir, "pr", root, map[string]string{"a.txt": "one\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"})
	commitOn(t, dir, "main", root, map[string]string{"a.txt": "1\n2\n3\n4\n5\n6\n7\n8\n9\nten\n"})
	got, err := mergeCheck(context.Background(), dir, nil, "refs/heads/main", head)
	if err != nil {
		t.Fatal(err)
	}
	if got.Conflict || got.Skipped {
		t.Fatalf("got %+v, want a clean merge", got)
	}
}

type recTC struct {
	client.Client
	mu  sync.Mutex
	ids []string
}

func (r *recTC) SignalWorkflow(_ context.Context, id, _, _ string, _ interface{}) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ids = append(r.ids, id)
	return nil
}

// A push to the base signals every open agent PR on that base, and no PR based elsewhere.
func TestSignalPRPushFansOutToBase(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		_, _ = w.Write([]byte(`[
			{"number":1,"head":{"ref":"agent/a"},"base":{"ref":"main"}},
			{"number":2,"head":{"ref":"agent/b"},"base":{"ref":"main"}},
			{"number":3,"head":{"ref":"agent/c"},"base":{"ref":"release"}},
			{"number":4,"head":{"ref":"human/d"},"base":{"ref":"main"}}]`))
	}))
	defer srv.Close()
	gh, err := ghclient.New(ghclient.Options{BaseURL: srv.URL, StaticToken: "t"})
	if err != nil {
		t.Fatal(err)
	}
	tc := &recTC{}
	a := &A{TC: tc, GH: gh}
	n, err := a.SignalPR(context.Background(), wf.Event{Event: "push", Repo: "o/r", Branch: "main", DeliveryID: "d1"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"pr/o/r/1", "pr/o/r/2"}
	if n != 2 || !reflect.DeepEqual(tc.ids, want) {
		t.Fatalf("n=%d signalled %v, want %v", n, tc.ids, want)
	}
}

// ListWorkflow finds no PR workflows waiting on main.
func (r *recTC) ListWorkflow(context.Context, *workflowservice.ListWorkflowExecutionsRequest) (*workflowservice.ListWorkflowExecutionsResponse, error) {
	return &workflowservice.ListWorkflowExecutionsResponse{}, nil
}
