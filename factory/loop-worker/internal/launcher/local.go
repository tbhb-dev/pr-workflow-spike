// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package launcher

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/runid"
)

// Accounts in preference order (the spike's own order, set by tbhb on 2026-12-09): the account with the
// most headroom first, the one near its weekly cap last.
var Accounts = []string{"admin", "secondary", "primary"}

// Local launches one headless `claude -p` per run on this machine, in its own git worktree of the repo under
// the spike state folder, with a hard timeout. It calls no other tool: git, claude and (for the meter) HTTP.
// Every run is a directory <State>/runs/<name>/ with meta.json, prompt.md, log, exit and final.json.
type Local struct {
	State      string // the spike state folder
	Repo       string // owner/name, public
	TokenDir   string // holds oauth-token.<account>
	MimirURL   string // Prometheus-compatible query endpoint base; empty means the meter is unreadable
	Cap        int    // concurrent runs
	Timeout    time.Duration
	Service    string                                    // SPIKE_SERVICE_URL handed to runs
	Identities *runid.Registry                           // mints each run's identity; nil means runs get no agent API credential
	GitToken   func(ctx context.Context) (string, error) // installation token; never reaches a run
	Gitleaks   string
	RunPath    string // PATH for runs: no home bin dir, so no other tools
	ClaudeBin  string // absolute path of claude; default "claude" on RunPath
	RemoteURL  string // clone URL; default https://github.com/<Repo>.git (tests: a local bare repo)
	Now        func() time.Time
	// Meter overrides the Mimir read (tests).
	Meter func(account, window string) float64
}

type meta struct {
	Name, RunKey, Account, Model, Profile, Branch, StartRef, Base string
	Started                                                       time.Time
	Pid                                                           int
}

// Final is what finishing a run produced.
type Final struct {
	Pushed   bool   `json:"pushed"`
	Rescued  bool   `json:"rescued"`
	Dropped  string `json:"dropped,omitempty"` // generated files kept out of the branch
	Note     string `json:"note,omitempty"`
	Quota    bool   `json:"quota"`
	ExitCode string `json:"exit_code"`
}

var quotaRE = regexp.MustCompile(`(?i)(usage limit|hit your limit|limit reached|out of extra usage|you've reached your)`)

// generated paths a run never adds to its branch, even in a rescue commit (F10).
var generated = []string{"MODULE.bazel.lock", "bazel-*", ".claude", "node_modules"}

func (l *Local) remote() string {
	if l.RemoteURL != "" {
		return l.RemoteURL
	}
	return "https://github.com/" + l.Repo + ".git"
}

func (l *Local) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}
func (l *Local) dir(name string) string { return filepath.Join(l.State, "runs", name) }

func (l *Local) meterRead(account, window string) float64 {
	if l.Meter != nil {
		return l.Meter(account, window)
	}
	if l.MimirURL == "" {
		return 0
	}
	q := fmt.Sprintf(`max(agent_capacity_window_utilization_ratio{agent_account="claude-%s",agent_plan_window="%s"})`, account, window)
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(strings.TrimRight(l.MimirURL, "/") + "/api/v1/query?query=" + url.QueryEscape(q))
	if err != nil {
		return 0 // v7's rule: an unreadable meter does not block
	}
	defer resp.Body.Close()
	var out struct {
		Data struct {
			Result []struct {
				Value [2]any `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out) != nil || len(out.Data.Result) == 0 {
		return 0
	}
	s, _ := out.Data.Result[0].Value[1].(string)
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// PickAccount returns the first account in preference order that has a token, is not in a quota cooldown,
// and is under 0.90 (5h) and 0.95 (7d). The token itself is read later, only into the child's environment.
func (l *Local) PickAccount() (string, error) { return l.pick(Accounts) }

// PickLoadAccount is PickAccount for a load run: only the account named by SPIKE_LOAD_ACCOUNT is eligible, and
// when it is unusable the run is refused (so it queues), never moved to another account.
func (l *Local) PickLoadAccount() (string, error) {
	a := os.Getenv("SPIKE_LOAD_ACCOUNT")
	if a == "" {
		return "", fmt.Errorf("%w: load run but SPIKE_LOAD_ACCOUNT is unset", ErrRefused)
	}
	return l.pick([]string{a})
}

func (l *Local) pick(accounts []string) (string, error) {
	var why []string
	for _, a := range accounts {
		if st, err := os.Stat(filepath.Join(l.TokenDir, "oauth-token."+a)); err != nil || st.Size() == 0 {
			why = append(why, a+": no token")
			continue
		}
		if b, err := os.ReadFile(filepath.Join(l.State, "quota", a)); err == nil {
			if t, _ := time.Parse(time.RFC3339, strings.TrimSpace(string(b))); l.now().Sub(t) < 45*time.Minute {
				why = append(why, a+": quota cooldown")
				continue
			}
		}
		h5, d7 := l.meterRead(a, "5h"), l.meterRead(a, "7d")
		if h5 >= 0.90 || d7 >= 0.95 {
			why = append(why, fmt.Sprintf("%s: 5h=%.2f 7d=%.2f", a, h5, d7))
			continue
		}
		return a, nil
	}
	return "", fmt.Errorf("%w: no Claude account under its limit (%s)", ErrRefused, strings.Join(why, "; "))
}

func (l *Local) gitEnv(ctx context.Context) ([]string, error) {
	tok, err := l.GitToken(ctx)
	if err != nil {
		return nil, err
	}
	hdr := "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+tok))
	return append(os.Environ(), "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.https://github.com/.extraheader", "GIT_CONFIG_VALUE_0="+hdr,
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=spike-bot", "GIT_AUTHOR_EMAIL=spike-bot@users.noreply.github.com",
		"GIT_COMMITTER_NAME=spike-bot", "GIT_COMMITTER_EMAIL=spike-bot@users.noreply.github.com"), nil
}

func git(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir, cmd.Env = dir, env
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// lock takes an exclusive flock on a file under the state folder and returns the unlock func.
func (l *Local) lock(name string) (func(), error) {
	if err := os.MkdirAll(filepath.Join(l.State, "runs"), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(l.State, "runs", name), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}

func alive(pid int) bool { return pid > 0 && syscall.Kill(pid, 0) == nil }

func (l *Local) readMeta(name string) (meta, bool) {
	var m meta
	b, err := os.ReadFile(filepath.Join(l.dir(name), "meta.json"))
	if err != nil || json.Unmarshal(b, &m) != nil {
		return m, false
	}
	return m, true
}

// Running counts runs whose process is alive and has not written an exit file.
func (l *Local) Running() int {
	ents, _ := os.ReadDir(filepath.Join(l.State, "runs"))
	n := 0
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		m, ok := l.readMeta(e.Name())
		if !ok {
			continue
		}
		if _, err := os.Stat(filepath.Join(l.dir(e.Name()), "exit")); err != nil && alive(m.Pid) {
			n++
		}
	}
	return n
}

// mirror makes (or refreshes) the repo's clone that every run's worktree hangs off.
func (l *Local) mirror(ctx context.Context, env []string) (string, error) {
	repoDir := filepath.Join(l.State, "repo")
	if _, err := os.Stat(filepath.Join(repoDir, ".git")); err != nil {
		if err := os.MkdirAll(l.State, 0o755); err != nil {
			return "", err
		}
		if out, err := git(ctx, "", env, "clone", "--quiet", l.remote(), repoDir); err != nil {
			return "", fmt.Errorf("clone: %s", out)
		}
	}
	if out, err := git(ctx, repoDir, env, "fetch", "--quiet", "--prune", "origin", "+refs/heads/*:refs/remotes/origin/*"); err != nil {
		return "", fmt.Errorf("fetch: %s", out)
	}
	// Keep build output out of every worktree's `git add -A` (F10).
	ex := filepath.Join(repoDir, ".git", "info", "exclude")
	_ = os.WriteFile(ex, []byte(strings.Join(generated, "\n")+"\n"), 0o644)
	return repoDir, nil
}

// Launch starts the run, once per name. A refusal (cap, no account) is ErrRefused; anything else a run
// could not start with is a plain error the caller must treat as final.
func (l *Local) Launch(ctx context.Context, s Spec) (err error) {
	var mintedRun string
	defer func() {
		if err != nil && mintedRun != "" {
			_ = l.Identities.End(mintedRun) // no process holds the bearer
		}
	}()
	unlock, err := l.lock(".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if _, ok := l.readMeta(s.Name); ok {
		return nil // already launched: attach
	}
	if s.RunKey != "" && l.Identities != nil { // refuse before a worktree exists
		if _, err := runid.BindingFor(s.RunKey); err != nil {
			return fmt.Errorf("%w: %v", ErrRejected, err)
		}
	}
	cap := l.Cap
	if cap <= 0 {
		cap = 3
	}
	if l.Running() >= cap {
		return fmt.Errorf("%w: spike run cap (%d) reached", ErrRefused, cap)
	}
	pick := l.PickAccount
	if s.Load {
		pick = l.PickLoadAccount
	}
	account, err := pick()
	if err != nil {
		return err
	}
	env, err := l.gitEnv(ctx)
	if err != nil {
		return err
	}
	repoDir, err := l.mirror(ctx, env)
	if err != nil {
		return err
	}
	rd := l.dir(s.Name)
	wt := filepath.Join(rd, "wt")
	m := meta{Name: s.Name, RunKey: s.RunKey, Account: account, Model: s.Model, Profile: s.Profile, Started: l.now().UTC()}
	var base, ref string
	switch {
	case s.StartRef != "": // fix: continue the PR's branch
		m.Branch = strings.TrimPrefix(s.StartRef, "refs/heads/")
		base = "origin/" + m.Branch
	case s.Profile == ProfileTriage: // single-shot, read-only: a detached look at main, nothing published
		ref, base = "main", "origin/main"
	case s.Profile == ProfileSizing: // single-shot, read-only: a detached look at the pinned build head
		ref = s.Ref
		base = "origin/" + s.Ref
	case s.Profile == "review": // read-only look at the PR's branch
		ref = s.Ref
		base = "origin/" + s.Ref
	default: // build: a new branch from main
		m.Branch = "agent/" + s.Name
		base = "origin/main"
	}
	m.Base = base
	if err := os.MkdirAll(rd, 0o755); err != nil {
		return err
	}
	if m.Branch != "" {
		freeBranch(ctx, repoDir, env, m.Branch, wt)
		_, _ = git(ctx, repoDir, env, "branch", "-D", m.Branch) // a stale local branch from an earlier run of the same name
		if out, err := git(ctx, repoDir, env, "worktree", "add", "--quiet", "-b", m.Branch, wt, base); err != nil {
			return fmt.Errorf("%w: worktree for %s: %s", ErrRejected, base, out)
		}
	} else if out, err := git(ctx, repoDir, env, "worktree", "add", "--quiet", "--detach", wt, base); err != nil {
		return fmt.Errorf("%w: worktree for %s: %s", ErrRejected, ref, out)
	}
	prompt := filepath.Join(rd, "prompt.md")
	if err := os.WriteFile(prompt, []byte(s.Brief), 0o644); err != nil {
		return err
	}
	tok, err := os.ReadFile(filepath.Join(l.TokenDir, "oauth-token."+account))
	if err != nil {
		return fmt.Errorf("%w: cannot read the account token", ErrRejected)
	}
	home := filepath.Join(l.State, "runhome")
	_ = os.MkdirAll(home, 0o755)
	claude := l.ClaudeBin
	if claude == "" {
		claude = "claude"
	}
	denied := "SendMessage"
	if s.Profile == ProfileTriage || s.Profile == ProfileSizing {
		denied = "SendMessage Bash Edit Write NotebookEdit" // the answer is the log; the run changes nothing
	}
	script := fmt.Sprintf(`#!/bin/bash
cd %q || exit 99
timeout --signal=TERM --kill-after=20 %d %s -p --model %q --permission-mode bypassPermissions --disallowedTools %q --output-format text < %q > %q 2>&1
echo $? > %q.tmp && mv %q.tmp %q
`, wt, int(l.Timeout.Seconds()), claude, s.Model, denied, prompt, filepath.Join(rd, "log"), filepath.Join(rd, "exit"), filepath.Join(rd, "exit"), filepath.Join(rd, "exit"))
	sp := filepath.Join(rd, "run.sh")
	if err := os.WriteFile(sp, []byte(script), 0o755); err != nil {
		return err
	}
	runEnv := []string{
		"HOME=" + home, "PATH=" + l.RunPath, "LANG=en_US.UTF-8", "TERM=dumb", "TMPDIR=" + os.TempDir(),
		"CLAUDE_CODE_OAUTH_TOKEN=" + strings.TrimSpace(string(tok)),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=spike-bot", "GIT_AUTHOR_EMAIL=spike-bot@users.noreply.github.com",
		"GIT_COMMITTER_NAME=spike-bot", "GIT_COMMITTER_EMAIL=spike-bot@users.noreply.github.com",
	}
	if s.RunKey != "" && l.Service != "" && l.Identities != nil {
		// The run's identity: a SPIFFE ID bound to its workflow, step, PR and attempt, and a bearer that
		// stands in for its SVID. Runs end it (exit file); a failed launch ends it here.
		bind, err := runid.BindingFor(s.RunKey)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrRejected, err)
		}
		host := s.Host
		if _, err := runid.Format(host, s.Name); err != nil {
			host = "local"
		}
		rec, bearer, err := l.Identities.Mint(host, s.Name, s.RunKey, bind)
		if err != nil {
			return fmt.Errorf("mint run identity: %w", err)
		}
		mintedRun = s.Name
		runEnv = append(runEnv, "SPIKE_SERVICE_URL="+l.Service, "SPIKE_RUN_ID="+rec.ID, "SPIKE_RUN_TOKEN="+bearer)
		if s.Traceparent != "" {
			runEnv = append(runEnv, "SPIKE_TRACEPARENT="+s.Traceparent)
		}
	}
	cmd := exec.Command("/bin/bash", sp)
	cmd.Dir, cmd.Env = wt, runEnv
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	go func() { _ = cmd.Wait() }()
	m.Pid = cmd.Process.Pid
	b, _ := json.Marshal(m)
	return os.WriteFile(filepath.Join(rd, "meta.json"), b, 0o644)
}

// Log returns the output of a run that has ended: for a triage run, its answer.
func (l *Local) Log(name string) (string, error) {
	b, err := os.ReadFile(filepath.Join(l.dir(name), "log"))
	return string(b), err
}

// Status reports a run. It finishes the run (rescue commit, scan, push) the first time it sees the exit
// file, under a lock, so the result is the same however many instances ask.
func (l *Local) Status(ctx context.Context, name string) (Status, error) {
	m, ok := l.readMeta(name)
	st := Status{Name: name}
	if !ok {
		return st, nil
	}
	st.Known, st.Host, st.Account = true, "local", m.Account
	rd := l.dir(name)
	exit, err := os.ReadFile(filepath.Join(rd, "exit"))
	if err != nil {
		if !alive(m.Pid) { // the supervisor died without an exit file: treat as a crash
			_ = os.WriteFile(filepath.Join(rd, "exit"), []byte("137\n"), 0o644)
		} else {
			st.Phase, st.ExitCode = "running", "running"
			return st, nil
		}
		exit = []byte("137")
	}
	unlock, err := l.lock("fin-" + name)
	if err != nil {
		return st, err
	}
	defer unlock()
	var f Final
	if b, err := os.ReadFile(filepath.Join(rd, "final.json")); err == nil && json.Unmarshal(b, &f) == nil {
		// already finished
	} else {
		f = l.finish(ctx, m, strings.TrimSpace(string(exit)))
		b, _ := json.Marshal(f)
		_ = os.WriteFile(filepath.Join(rd, "final.json"), b, 0o644)
	}
	if l.Identities != nil {
		_ = l.Identities.End(name) // the exit file already refuses the bearer; this makes it explicit
	}
	st.Phase, st.ExitCode, st.Quota, st.Pushed = "ended", f.ExitCode, f.Quota, f.Pushed
	st.Raw = fmt.Sprintf("phase=ended exit_code=%s account=claude-%s pushed=%v rescued=%v dropped=%q note=%q", f.ExitCode, m.Account, f.Pushed, f.Rescued, f.Dropped, f.Note)
	return st, nil
}

func (l *Local) finish(ctx context.Context, m meta, exit string) Final {
	f := Final{ExitCode: exit}
	rd := l.dir(m.Name)
	if b, err := os.ReadFile(filepath.Join(rd, "log")); err == nil {
		tail := b
		if len(tail) > 2048 {
			tail = tail[len(tail)-2048:]
		}
		if exit != "0" && quotaRE.Match(tail) {
			f.Quota = true
			_ = os.MkdirAll(filepath.Join(l.State, "quota"), 0o755)
			_ = os.WriteFile(filepath.Join(l.State, "quota", m.Account), []byte(l.now().UTC().Format(time.RFC3339)), 0o644)
		}
	}
	if m.Branch == "" { // a review run publishes nothing
		return f
	}
	wt := filepath.Join(rd, "wt")
	env, err := l.gitEnv(ctx)
	if err != nil {
		f.Note = "no git token: " + err.Error()
		return f
	}
	// Rescue: save what the run left uncommitted, but never generated files (F10).
	if out, _ := git(ctx, wt, env, "status", "--porcelain"); out != "" {
		_, _ = git(ctx, wt, env, "add", "-A")
		for _, g := range generated {
			_, _ = git(ctx, wt, env, "reset", "--quiet", "--", g)
		}
		if _, err := git(ctx, wt, env, "diff", "--cached", "--quiet"); err != nil {
			if out, err := git(ctx, wt, env, "commit", "--quiet", "-m", "chore: save uncommitted work from the run"); err == nil {
				f.Rescued = true
			} else {
				f.Note = "rescue commit failed: " + out
			}
		}
	}
	// A commit the run made itself may also hold a generated file: take those out of the branch's diff.
	var dropped []string
	for _, g := range generated {
		if names, _ := git(ctx, wt, env, "diff", "--name-only", "--diff-filter=AM", m.Base+"...HEAD", "--", g); names != "" {
			dropped = append(dropped, strings.Fields(names)...)
		}
	}
	if len(dropped) > 0 {
		for _, p := range dropped {
			if _, err := git(ctx, wt, env, "cat-file", "-e", m.Base+":"+p); err == nil {
				_, _ = git(ctx, wt, env, "checkout", m.Base, "--", p)
			} else {
				_, _ = git(ctx, wt, env, "rm", "-f", "--quiet", "--cached", "--", p)
			}
		}
		if _, err := git(ctx, wt, env, "diff", "--cached", "--quiet"); err != nil {
			_, _ = git(ctx, wt, env, "commit", "--quiet", "-m", "chore: drop generated files from the branch")
		}
		f.Dropped = strings.Join(dropped, ",")
	}
	if n, _ := git(ctx, wt, env, "rev-list", "--count", m.Base+"..HEAD"); n == "" || n == "0" {
		f.Note = strings.TrimSpace(f.Note + " no commits to publish")
		return f
	}
	gl := l.Gitleaks
	if gl == "" {
		gl = "gitleaks"
	}
	if out, err := git(ctx, wt, env, "-c", "alias.leaks=!"+gl+" git --no-banner --redact --log-opts="+m.Base+"..HEAD .", "leaks"); err != nil {
		f.Note = "gitleaks refused the push: " + tailOf(out)
		return f
	}
	if out, err := git(ctx, wt, env, "push", "--quiet", "origin", "HEAD:refs/heads/"+m.Branch); err != nil {
		f.Note = "push failed: " + tailOf(out)
		return f
	}
	f.Pushed = true
	return f
}

func tailOf(s string) string {
	if len(s) > 300 {
		return s[len(s)-300:]
	}
	return s
}

// Kill stops a run's process group. The exit file and Status take it from there.
func (l *Local) Kill(_ context.Context, name string) error {
	m, ok := l.readMeta(name)
	if !ok {
		return nil
	}
	if l.Identities != nil {
		// Killing the process group takes the supervisor down before it writes the exit file, so end the
		// identity here: a cancelled run can no longer report.
		_ = l.Identities.End(name)
	}
	if alive(m.Pid) {
		_ = syscall.Kill(-m.Pid, syscall.SIGTERM)
	}
	return nil
}

// freeBranch removes the worktrees of earlier runs that still hold branch, so the next run on that branch can
// check it out (F26: a finished build run's worktree blocked the fix run for the same PR). keep is the new
// run's own path. Only a finished run's worktree can be here: runs on one branch are serial.
func freeBranch(ctx context.Context, repoDir string, env []string, branch, keep string) {
	out, err := git(ctx, repoDir, env, "worktree", "list", "--porcelain")
	if err != nil {
		return
	}
	var path string
	for _, line := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			path = strings.TrimPrefix(line, "worktree ")
		case line == "branch refs/heads/"+branch && path != "" && path != keep && path != repoDir:
			_, _ = git(ctx, repoDir, env, "worktree", "remove", "--force", path)
		}
	}
	_, _ = git(ctx, repoDir, env, "worktree", "prune")
}
