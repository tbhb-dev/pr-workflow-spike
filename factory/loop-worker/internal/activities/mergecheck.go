// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package activities

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// mirrorMu serialises updates of the mirror clone: every open PR workflow checks after one push.
var mirrorMu sync.Mutex

// CheckMergeable tries the PR's head against the base branch in a mirror clone with git merge-tree. It spends
// no GitHub API budget (only a git fetch). A PR whose changed paths do not overlap the paths the base changed
// is skipped without a merge.
func (a *A) CheckMergeable(ctx context.Context, req wf.MergeCheckRequest) (wf.MergeCheck, error) {
	env, err := a.gitEnv(ctx)
	if err != nil {
		return wf.MergeCheck{}, err
	}
	dir := filepath.Join(a.Cfg.StateDir, "mirror", slug(req.Repo)+".git")
	mirrorMu.Lock()
	err = a.updateMirror(ctx, dir, env, req.Repo)
	mirrorMu.Unlock()
	if err != nil {
		return wf.MergeCheck{}, err
	}
	return mergeCheck(ctx, dir, env, "refs/heads/"+req.BaseRef, req.HeadSHA)
}

func (a *A) updateMirror(ctx context.Context, dir string, env []string, repo string) error {
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return err
		}
		if out, err := a.git(ctx, "", env, "clone", "--quiet", "--mirror", "https://github.com/"+repo+".git", dir); err != nil {
			_ = os.RemoveAll(dir)
			return fmt.Errorf("mirror clone: %s", out)
		}
		return nil
	}
	if out, err := a.git(ctx, dir, env, "fetch", "--quiet", "--prune", "origin"); err != nil {
		return fmt.Errorf("mirror fetch: %s", out)
	}
	return nil
}

// mergeCheck is the git half: base is a ref (or sha) and head a sha, both present in dir.
func mergeCheck(ctx context.Context, dir string, env []string, base, head string) (wf.MergeCheck, error) {
	run := func(args ...string) (string, int, error) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir, cmd.Env = dir, env
		out, err := cmd.Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return string(out), ee.ExitCode(), nil
		}
		return string(out), 0, err
	}
	mb, code, err := run("merge-base", base, head)
	if err != nil || code != 0 {
		return wf.MergeCheck{}, fmt.Errorf("merge-base %s %s failed (%d): %v", base, head, code, err)
	}
	mb = strings.TrimSpace(mb)
	changed := func(tip string) (map[string]bool, error) {
		out, code, err := run("diff", "--name-only", "--no-renames", mb, tip)
		if err != nil || code != 0 {
			return nil, fmt.Errorf("diff %s %s failed (%d): %v", mb, tip, code, err)
		}
		m := map[string]bool{}
		for _, f := range strings.Fields(out) {
			m[f] = true
		}
		return m, nil
	}
	theirs, err := changed(base)
	if err != nil {
		return wf.MergeCheck{}, err
	}
	ours, err := changed(head)
	if err != nil {
		return wf.MergeCheck{}, err
	}
	overlap := false
	for f := range ours {
		overlap = overlap || theirs[f]
	}
	if !overlap {
		return wf.MergeCheck{Skipped: true}, nil
	}
	// Exit 0: clean. Exit 1: conflicts; the lines after the tree id, up to a blank line, name the files.
	out, code, err := run("merge-tree", "--write-tree", "--name-only", "--no-messages", base, head)
	if err != nil {
		return wf.MergeCheck{}, err
	}
	switch code {
	case 0:
		return wf.MergeCheck{}, nil
	case 1:
		res := wf.MergeCheck{Conflict: true}
		lines := strings.Split(out, "\n")
		for _, l := range lines[min(1, len(lines)):] {
			if l == "" {
				break
			}
			res.Files = append(res.Files, l)
		}
		return res, nil
	}
	return wf.MergeCheck{}, fmt.Errorf("merge-tree exited %d", code)
}
