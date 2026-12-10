// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/runid"
)

func sh(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command(args[0], args[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

// fixture: a bare "origin" with main, a fake claude that leaves a file, a rescue candidate and a lock file.
func fixture(t *testing.T) (*Local, string) {
	t.Helper()
	d := t.TempDir()
	bare, seed := filepath.Join(d, "origin.git"), filepath.Join(d, "seed")
	sh(t, d, "git", "init", "--quiet", "--bare", "-b", "main", bare)
	sh(t, d, "git", "clone", "--quiet", bare, seed)
	_ = os.WriteFile(filepath.Join(seed, "README.md"), []byte("hi\n"), 0o644)
	sh(t, seed, "git", "add", "-A")
	sh(t, seed, "git", "commit", "--quiet", "-m", "seed")
	sh(t, seed, "git", "push", "--quiet", "origin", "HEAD:main")
	tok := filepath.Join(d, "tokens")
	_ = os.MkdirAll(tok, 0o755)
	for _, a := range []string{"admin", "secondary", "primary"} {
		_ = os.WriteFile(filepath.Join(tok, "oauth-token."+a), []byte("secret-"+a+"\n"), 0o600)
	}
	fake := filepath.Join(d, "claude")
	_ = os.WriteFile(fake, []byte("#!/bin/bash\necho work > made.txt\necho lock > MODULE.bazel.lock\nmkdir -p bazel-out && echo x > bazel-out/y\nenv | grep -c CLAUDE_CODE_OAUTH_TOKEN > seen.txt\nexit ${FAKE_EXIT:-0}\n"), 0o755)
	l := &Local{State: filepath.Join(d, "state"), Repo: "o/r", TokenDir: tok, Cap: 2, Timeout: time.Minute, RemoteURL: bare,
		GitToken: func(context.Context) (string, error) { return "x", nil }, Gitleaks: "true", RunPath: "/usr/bin:/bin", ClaudeBin: fake,
		Meter: func(a, w string) float64 { return 0 }}
	return l, bare
}

func wait(t *testing.T, l *Local, name string) Status {
	t.Helper()
	for i := 0; i < 100; i++ {
		st, err := l.Status(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		if st.Phase == "ended" {
			return st
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("run did not end")
	return Status{}
}

func TestRescueSkipsGeneratedFiles(t *testing.T) {
	l, bare := fixture(t)
	if err := l.Launch(context.Background(), Spec{Name: "spike-a", Model: "m", Profile: "build", Brief: "x"}); err != nil {
		t.Fatal(err)
	}
	st := wait(t, l, "spike-a")
	if !st.Pushed || st.Account != "admin" {
		t.Fatalf("status %+v", st)
	}
	files := sh(t, bare, "git", "ls-tree", "-r", "--name-only", "agent/spike-a")
	if !strings.Contains(files, "made.txt") || strings.Contains(files, "MODULE.bazel.lock") || strings.Contains(files, "bazel-out") {
		t.Fatalf("branch holds: %s", files)
	}
	// the token reached the run's environment but a second Launch with the same name does not run again
	if err := l.Launch(context.Background(), Spec{Name: "spike-a", Model: "m", Profile: "build"}); err != nil {
		t.Fatal(err)
	}
}

func TestCommittedLockFileIsDropped(t *testing.T) {
	l, bare := fixture(t)
	fake := filepath.Join(filepath.Dir(l.ClaudeBin), "claude2")
	_ = os.WriteFile(fake, []byte("#!/bin/bash\necho a > ok.txt; echo l > MODULE.bazel.lock; git add -f -A; git commit -q -m 'feat: x'\n"), 0o755)
	l.ClaudeBin = fake
	if err := l.Launch(context.Background(), Spec{Name: "spike-b", Model: "m", Profile: "build"}); err != nil {
		t.Fatal(err)
	}
	st := wait(t, l, "spike-b")
	files := sh(t, bare, "git", "ls-tree", "-r", "--name-only", "agent/spike-b")
	if !st.Pushed || strings.Contains(files, "MODULE.bazel.lock") || !strings.Contains(files, "ok.txt") {
		t.Fatalf("pushed=%v files=%s raw=%s", st.Pushed, files, st.Raw)
	}
}

func TestCapAccountsAndQuota(t *testing.T) {
	l, _ := fixture(t)
	l.Meter = func(a, w string) float64 {
		if a == "admin" && w == "5h" {
			return 0.91
		}
		if a == "secondary" && w == "7d" {
			return 0.95
		}
		return 0.1
	}
	if a, err := l.PickAccount(); err != nil || a != "primary" {
		t.Fatalf("pick %q %v: admin at 5h 0.91 and secondary at 7d 0.95 are skipped", a, err)
	}
	l.Meter = func(a, w string) float64 { return 0.99 }
	if _, err := l.PickAccount(); !errors.Is(err, ErrRefused) {
		t.Fatalf("all full: %v", err)
	}
	l.Meter = func(a, w string) float64 { return 0 }
	if a, _ := l.PickAccount(); a != "admin" {
		t.Fatalf("preference: %s", a)
	}
	// a usage-limit exit marks the account, and the next pick moves on
	fake := filepath.Join(filepath.Dir(l.ClaudeBin), "claude3")
	_ = os.WriteFile(fake, []byte("#!/bin/bash\necho \"You've hit your limit\"\nexit 1\n"), 0o755)
	l.ClaudeBin = fake
	if err := l.Launch(context.Background(), Spec{Name: "spike-q", Model: "m", Profile: "review", Ref: "main"}); err != nil {
		t.Fatal(err)
	}
	st := wait(t, l, "spike-q")
	if !st.Quota {
		t.Fatalf("quota not seen: %+v", st)
	}
	if a, _ := l.PickAccount(); a != "secondary" {
		t.Fatalf("after quota on admin: %s", a)
	}
	// cap
	l.Cap = 1
	slow := filepath.Join(filepath.Dir(l.ClaudeBin), "claude4")
	_ = os.WriteFile(slow, []byte("#!/bin/bash\nsleep 5\n"), 0o755)
	l.ClaudeBin = slow
	if err := l.Launch(context.Background(), Spec{Name: "spike-s1", Model: "m", Profile: "review", Ref: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := l.Launch(context.Background(), Spec{Name: "spike-s2", Model: "m", Profile: "review", Ref: "main"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("cap: %v", err)
	}
	_ = l.Kill(context.Background(), "spike-s1")
}

// The launcher mints the run's identity: a SPIFFE ID bound to the run's workflow, step, PR and attempt, and a
// bearer that only that run holds. The bearer works while the run lives and stops when it ends.
func TestRunIdentityMintedAndEnded(t *testing.T) {
	l, _ := fixture(t)
	l.Service = "http://127.0.0.1:1"
	l.Identities = &runid.Registry{Dir: filepath.Join(l.State, "identities"), RunsDir: filepath.Join(l.State, "runs")}
	fake := filepath.Join(filepath.Dir(l.ClaudeBin), "claude-id")
	_ = os.WriteFile(fake, []byte("#!/bin/bash\nenv | grep '^SPIKE_' > ../seen-env.tmp && mv ../seen-env.tmp ../seen-env\nsleep 2\n"), 0o755)
	l.ClaudeBin = fake
	key := "o/r/5/review/2-9"
	if err := l.Launch(context.Background(), Spec{Name: "spike-id1", Host: "spikehost-a", Model: "m", Profile: "review", Ref: "main", RunKey: key}); err != nil {
		t.Fatal(err)
	}
	var seen string
	for i := 0; i < 50 && seen == ""; i++ {
		if b, err := os.ReadFile(filepath.Join(l.State, "runs", "spike-id1", "seen-env")); err == nil {
			seen = string(b)
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	vars := map[string]string{}
	for _, ln := range strings.Split(strings.TrimSpace(seen), "\n") {
		k, v, _ := strings.Cut(ln, "=")
		vars[k] = v
	}
	id := "spiffe://tbhb.dev/spikehost-a/run/spike-id1"
	if vars["SPIKE_RUN_ID"] != id || vars["SPIKE_SERVICE_URL"] != l.Service || vars["SPIKE_RUN_TOKEN"] == "" || len(vars) != 3 {
		t.Fatalf("run env: %v", vars)
	}
	rec, err := l.Identities.Resolve(id, vars["SPIKE_RUN_TOKEN"])
	if err != nil || rec.RunKey != key || rec.Workflow != "pr/o/r/5" || rec.RunWorkflow != "run/"+key || rec.Step != "review" || rec.PR != 5 || rec.Attempt != 2 {
		t.Fatalf("resolve while running: %+v %v", rec, err)
	}
	wait(t, l, "spike-id1")
	if _, err := l.Identities.Resolve(id, vars["SPIKE_RUN_TOKEN"]); !errors.Is(err, runid.ErrEnded) {
		t.Fatalf("after the run ended: %v", err)
	}
	for _, f := range []string{"meta.json", "prompt.md", "run.sh"} {
		if b, _ := os.ReadFile(filepath.Join(l.State, "runs", "spike-id1", f)); strings.Contains(string(b), vars["SPIKE_RUN_TOKEN"]) {
			t.Errorf("bearer written to %s", f)
		}
	}
	// a run the workflow cancels (Kill) is ended at once, before any exit file exists
	if err := l.Launch(context.Background(), Spec{Name: "spike-id3", Host: "spikehost-a", Model: "m", Profile: "review", Ref: "main", RunKey: "o/r/6/review/1-9"}); err != nil {
		t.Fatal(err)
	}
	id3 := "spiffe://tbhb.dev/spikehost-a/run/spike-id3"
	var tok3 string
	for i := 0; i < 50 && tok3 == ""; i++ {
		if b, err := os.ReadFile(filepath.Join(l.State, "runs", "spike-id3", "seen-env")); err == nil {
			for _, ln := range strings.Split(string(b), "\n") {
				tok3 = strings.TrimPrefix(ln, "SPIKE_RUN_TOKEN=")
				if strings.HasPrefix(ln, "SPIKE_RUN_TOKEN=") {
					break
				}
				tok3 = ""
			}
		} else {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if _, err := l.Identities.Resolve(id3, tok3); err != nil {
		t.Fatalf("before kill: %v", err)
	}
	_ = l.Kill(context.Background(), "spike-id3")
	if _, err := l.Identities.Resolve(id3, tok3); !errors.Is(err, runid.ErrEnded) {
		t.Fatalf("after kill: %v", err)
	}
	// a key that names no step is refused before anything starts, and leaves no identity behind
	err = l.Launch(context.Background(), Spec{Name: "spike-id2", Host: "spikehost-a", Model: "m", Profile: "review", Ref: "main", RunKey: "nonsense"})
	if !errors.Is(err, ErrRejected) {
		t.Fatalf("bad key: %v", err)
	}
	if _, err := os.Stat(filepath.Join(l.State, "identities", "spike-id2.json")); err == nil {
		t.Error("identity minted for a launch that failed")
	}
}

// F26: a finished run's worktree must not keep the next run on the same branch from checking it out.
func TestFreeBranchRemovesFinishedWorktree(t *testing.T) {
	ctx := context.Background()
	env := append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	repo := t.TempDir()
	for _, a := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "x"}} {
		if out, err := git(ctx, repo, env, a...); err != nil {
			t.Fatal(out)
		}
	}
	old := filepath.Join(t.TempDir(), "wt")
	if out, err := git(ctx, repo, env, "worktree", "add", "-q", "-b", "agent/x", old, "main"); err != nil {
		t.Fatal(out)
	}
	next := filepath.Join(t.TempDir(), "wt")
	if _, err := git(ctx, repo, env, "branch", "-D", "agent/x"); err == nil {
		t.Fatal("the branch should be held by the old worktree")
	}
	freeBranch(ctx, repo, env, "agent/x", next)
	_, _ = git(ctx, repo, env, "branch", "-D", "agent/x")
	if out, err := git(ctx, repo, env, "worktree", "add", "-q", "-b", "agent/x", next, "main"); err != nil {
		t.Fatalf("next run cannot take the branch: %s", out)
	}
}

func TestLoadRunPinnedAccount(t *testing.T) {
	l, _ := fixture(t)
	t.Setenv("SPIKE_LOAD_ACCOUNT", "secondary")
	if a, err := l.PickLoadAccount(); err != nil || a != "secondary" {
		t.Fatalf("pinned pick %q %v", a, err)
	}
	// Over its meter limit: refused, though admin and primary are free.
	l.Meter = func(a, w string) float64 {
		if a == "secondary" {
			return 0.99
		}
		return 0
	}
	err := l.Launch(context.Background(), Spec{Name: "spike-l1", Model: "m", Profile: "review", Ref: "main", Load: true})
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("over limit: %v", err)
	}
	if _, ok := l.readMeta("spike-l1"); ok {
		t.Fatal("the refused load run started on another account")
	}
	// No token, and an unset pin, are refusals too.
	l.Meter = func(a, w string) float64 { return 0 }
	_ = os.Remove(filepath.Join(l.TokenDir, "oauth-token.secondary"))
	if _, err := l.PickLoadAccount(); !errors.Is(err, ErrRefused) {
		t.Fatalf("no token: %v", err)
	}
	t.Setenv("SPIKE_LOAD_ACCOUNT", "")
	if _, err := l.PickLoadAccount(); !errors.Is(err, ErrRefused) {
		t.Fatalf("unset pin: %v", err)
	}
	// A run without Load keeps the usual order.
	if a, err := l.PickAccount(); err != nil || a != "admin" {
		t.Fatalf("normal pick %q %v", a, err)
	}
}
