// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
)

const (
	loadMaxPerMinute = 20 // never create faster than this, whatever --per-minute says
	loadMaxTries     = 5
	loadBaseWait     = 60 * time.Second
)

var rateWords = regexp.MustCompile(`(?i)rate limit|abuse`)

// restAPI is the one call the load generator needs; *ghclient.Client satisfies it.
type restAPI interface {
	REST(ctx context.Context, method, path string, body any) (any, error)
}

// loader files and cleans load-test issues. The clock and the sleep are fields so a test can fake them.
type loader struct {
	api   restAPI
	repo  string
	state string
	out   io.Writer
	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

type loadOpts struct {
	N, Wave                    int
	Overlap, CIFail, BlockOnce float64
	PerMinute                  int
}

// loadCmd is `loop-worker load run|clean`. It refuses to run unless SPIKE_LOAD=1.
func loadCmd(ctx context.Context, args []string) error {
	if os.Getenv("SPIKE_LOAD") != "1" {
		return errors.New("load: refusing to run unless SPIKE_LOAD=1")
	}
	if len(args) < 1 || (args[0] != "run" && args[0] != "clean") {
		return errors.New("usage: loop-worker load run|clean [flags]")
	}
	fs := flag.NewFlagSet("load "+args[0], flag.ContinueOnError)
	var o loadOpts
	state := fs.String("state", "", "state folder (default SPIKE_STATE_DIR)")
	fs.IntVar(&o.Wave, "wave", 1, "wave number")
	if args[0] == "run" {
		fs.IntVar(&o.N, "n", 0, "number of issues")
		fs.Float64Var(&o.Overlap, "overlap", 0, "percent of issues that touch load/shared/shared.go")
		fs.Float64Var(&o.CIFail, "ci-fail", 0, "percent of issues whose first commit fails CI")
		fs.Float64Var(&o.BlockOnce, "block-once", 0, "percent of issues whose first review requests changes")
		fs.IntVar(&o.PerMinute, "per-minute", loadMaxPerMinute, "issue creations per minute (at most 20)")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	cfg, err := config.Parse([]string{"--worker"})
	if err != nil {
		return err
	}
	gh, err := newGitHub(ctx, cfg)
	if err != nil {
		return err
	}
	if *state == "" {
		*state = cfg.StateDir
	}
	l := &loader{api: gh, repo: cfg.Repo, state: *state, out: os.Stdout, now: time.Now, sleep: sleepFor}
	if args[0] == "run" {
		_, err = l.run(ctx, o)
		return err
	}
	return l.clean(ctx, o.Wave)
}

func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// share is how many of n issues a percentage covers, rounded to the nearest whole issue.
func share(n int, pct float64) int {
	return min(n, max(0, int(math.Round(float64(n)*pct/100))))
}

// plan marks which of n issues carry each share. The three runs of issues start one after the other
// (wrapping), so the counts are exact and the shares overlap only when they must.
func plan(o loadOpts) (overlap, ciFail, block []bool) {
	overlap, ciFail, block = make([]bool, o.N), make([]bool, o.N), make([]bool, o.N)
	at := 0
	for _, s := range []struct {
		marks []bool
		pct   float64
	}{{overlap, o.Overlap}, {ciFail, o.CIFail}, {block, o.BlockOnce}} {
		k := share(o.N, s.pct)
		for i := range k {
			s.marks[(at+i)%o.N] = true
		}
		at += k
	}
	return
}

func issueText(o loadOpts, i int, overlap, ciFail, block bool) (title, body string) {
	pkg := fmt.Sprintf("w%02di%02d", o.Wave, i)
	fn := fmt.Sprintf("Fn%s", strings.ToUpper(pkg[:1])+pkg[1:])
	var b strings.Builder
	if overlap {
		fn = fmt.Sprintf("Shared%02d%02d", o.Wave, i)
		fmt.Fprintf(&b, "Add function `%s` in the Go package `load/shared`, in the file `load/shared/shared.go`, with a test. Other load issues add functions to the same file, so their PRs conflict once one merges.\n", fn)
	} else {
		fmt.Fprintf(&b, "Add function `%s` in the Go package `load/%s` with a test.\n", fn, pkg)
	}
	fmt.Fprintf(&b, "\nLoad test wave %d, issue %d of %d. Share settings for this wave: overlap %g%%, ci-fail %g%%, block-once %g%%.\n", o.Wave, i, o.N, o.Overlap, o.CIFail, o.BlockOnce)
	if overlap {
		b.WriteString("\n- This issue is in the overlap share: it edits `load/shared/shared.go`.\n")
	}
	if ciFail {
		b.WriteString("\n- This issue is in the ci-fail share: the first commit must include a test that fails, and the second commit fixes it, so CI fails once.\n")
	}
	if block {
		fmt.Fprintf(&b, "\n- This issue is in the block-once share: the reviewer must request changes on the first review with the finding \"add a doc comment to %s\", and approve once that is done.\n", fn)
	}
	return fmt.Sprintf("load w%02d i%02d: add %s", o.Wave, i, fn), b.String()
}

// call makes one REST call, and on a secondary rate limit prints a `ratelimit` line, waits and tries again.
func (l *loader) call(ctx context.Context, method, path string, body any) (any, error) {
	wait := loadBaseWait
	for try := 1; ; try++ {
		v, err := l.api.REST(ctx, method, path, body)
		status, ok := rateLimitStatus(err)
		if !ok || try >= loadMaxTries {
			return v, err
		}
		fmt.Fprintf(l.out, "ratelimit status=%d wait=%s try=%d %s %s\n", status, wait, try, method, path)
		if err := l.sleep(ctx, wait); err != nil {
			return nil, err
		}
		wait *= 2
	}
}

// rateLimitStatus reports a 429, or a 403 that says rate limit or abuse.
func rateLimitStatus(err error) (int, bool) {
	var ge *ghclient.GitHubError
	var rl *ghclient.RateLimited
	switch {
	case errors.As(err, &rl):
		ge = &rl.GitHubError
	case !errors.As(err, &ge):
		return 0, false
	}
	if ge.Status == http.StatusTooManyRequests ||
		(ge.Status == http.StatusForbidden && rateWords.MatchString(ge.Message)) {
		return ge.Status, true
	}
	return 0, false
}

func (l *loader) run(ctx context.Context, o loadOpts) ([]int, error) {
	if o.N < 1 {
		return nil, errors.New("load run: --n must be at least 1")
	}
	perMin := min(max(o.PerMinute, 1), loadMaxPerMinute)
	gap := time.Minute / time.Duration(perMin)
	overlap, ciFail, block := plan(o)
	var nums []int
	var last time.Time
	for i := range o.N {
		if !last.IsZero() {
			if d := last.Add(gap).Sub(l.now()); d > 0 {
				if err := l.sleep(ctx, d); err != nil {
					return nums, err
				}
			}
		}
		title, body := issueText(o, i+1, overlap[i], ciFail[i], block[i])
		last = l.now()
		v, err := l.call(ctx, "POST", "/repos/"+l.repo+"/issues", map[string]any{"title": title, "body": body, "labels": []string{"load"}})
		if err != nil {
			return nums, err
		}
		m, _ := v.(map[string]any)
		f, ok := m["number"].(float64)
		if !ok {
			return nums, errors.New("load run: no issue number in the answer")
		}
		n := int(f)
		if _, err := l.call(ctx, "POST", fmt.Sprintf("/repos/%s/issues/%d/labels", l.repo, n), map[string]any{"labels": []string{"ready", "p2"}}); err != nil {
			return nums, err
		}
		nums = append(nums, n)
		fmt.Fprintf(l.out, "issue #%d %s overlap=%t ci-fail=%t block-once=%t\n", n, title, overlap[i], ciFail[i], block[i])
	}
	return nums, l.writeWave(o.Wave, nums)
}

func (l *loader) wavePath(wave int) string {
	return filepath.Join(l.state, "load", fmt.Sprintf("wave-%d.json", wave))
}

func (l *loader) writeWave(wave int, nums []int) error {
	p := l.wavePath(wave)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, _ := json.Marshal(nums)
	return os.WriteFile(p, b, 0o644)
}

// clean closes the wave's issues, closes their open PRs and deletes those PRs' agent/ branches.
func (l *loader) clean(ctx context.Context, wave int) error {
	raw, err := os.ReadFile(l.wavePath(wave))
	if err != nil {
		return err
	}
	var nums []int
	if err := json.Unmarshal(raw, &nums); err != nil {
		return err
	}
	var prs []map[string]any
	for page := 1; ; page++ {
		v, err := l.call(ctx, "GET", fmt.Sprintf("/repos/%s/pulls?state=open&per_page=100&page=%d", l.repo, page), nil)
		if err != nil {
			return err
		}
		items, _ := v.([]any)
		for _, it := range items {
			if m, ok := it.(map[string]any); ok {
				prs = append(prs, m)
			}
		}
		if len(items) < 100 {
			break
		}
	}
	var issues, closedPRs, branches int
	for _, n := range nums {
		if _, err := l.call(ctx, "PATCH", fmt.Sprintf("/repos/%s/issues/%d", l.repo, n), map[string]any{"state": "closed"}); err != nil {
			return err
		}
		issues++
		ref := regexp.MustCompile(fmt.Sprintf(`#%d\b`, n))
		for _, pr := range prs {
			title, _ := pr["title"].(string)
			body, _ := pr["body"].(string)
			if !ref.MatchString(title + "\n" + body) {
				continue
			}
			pn, _ := pr["number"].(float64)
			if _, err := l.call(ctx, "PATCH", fmt.Sprintf("/repos/%s/pulls/%d", l.repo, int(pn)), map[string]any{"state": "closed"}); err != nil {
				return err
			}
			closedPRs++
			head, _ := pr["head"].(map[string]any)
			name, _ := head["ref"].(string)
			if strings.HasPrefix(name, "agent/") {
				if _, err := l.call(ctx, "DELETE", fmt.Sprintf("/repos/%s/git/refs/heads/%s", l.repo, name), nil); err != nil {
					return err
				}
				branches++
			}
		}
	}
	fmt.Fprintf(l.out, "closed issues=%d prs=%d deleted branches=%d\n", issues, closedPRs, branches)
	return nil
}
