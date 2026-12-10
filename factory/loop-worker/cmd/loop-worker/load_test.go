// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/ghclient"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }
func (c *fakeClock) sleep(_ context.Context, d time.Duration) error {
	c.t = c.t.Add(d)
	return nil
}

type fakeAPI struct {
	clock    *fakeClock
	next     int
	creates  []time.Time
	fail403s int // answer this many creations with a secondary rate limit first
}

func (f *fakeAPI) REST(_ context.Context, method, path string, _ any) (any, error) {
	if method == "POST" && strings.HasSuffix(path, "/issues") {
		if f.fail403s > 0 {
			f.fail403s--
			return nil, &ghclient.GitHubError{Status: 403, Message: "You have exceeded a secondary rate limit"}
		}
		f.creates = append(f.creates, f.clock.now())
		f.next++
		return map[string]any{"number": float64(f.next)}, nil
	}
	return map[string]any{}, nil
}

func newTestLoader(t *testing.T, api *fakeAPI, clock *fakeClock) (*loader, *bytes.Buffer) {
	out := &bytes.Buffer{}
	api.clock = clock
	return &loader{api: api, repo: "o/r", state: t.TempDir(), out: out, now: clock.now, sleep: clock.sleep}, out
}

func TestLoadRefusesWithoutEnv(t *testing.T) {
	t.Setenv("SPIKE_LOAD", "")
	err := loadCmd(context.Background(), []string{"run", "--n", "1"})
	if err == nil || !strings.Contains(err.Error(), "SPIKE_LOAD=1") {
		t.Fatalf("want a refusal, got %v", err)
	}
}

func TestLoadPacing(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1000, 0)}
	api := &fakeAPI{}
	l, _ := newTestLoader(t, api, clock)
	// 100 per minute asked for: it must be held to 20.
	if _, err := l.run(context.Background(), loadOpts{N: 45, Wave: 1, PerMinute: 100}); err != nil {
		t.Fatal(err)
	}
	if len(api.creates) != 45 {
		t.Fatalf("created %d", len(api.creates))
	}
	for i := range api.creates {
		inWindow := 0
		for _, c := range api.creates[i:] {
			if c.Sub(api.creates[i]) < time.Minute {
				inWindow++
			}
		}
		if inWindow > loadMaxPerMinute {
			t.Fatalf("%d creations within a minute of #%d", inWindow, i)
		}
	}
}

func TestLoadSharesExact(t *testing.T) {
	o := loadOpts{N: 10, Wave: 1, Overlap: 30, CIFail: 30, BlockOnce: 30}
	clock := &fakeClock{t: time.Unix(0, 0)}
	l, out := newTestLoader(t, &fakeAPI{}, clock)
	if _, err := l.run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	s := out.String()
	for _, k := range []string{"overlap=true", "ci-fail=true", "block-once=true"} {
		if n := strings.Count(s, k); n != 3 {
			t.Errorf("%s lines: %d, want 3", k, n)
		}
	}
	if n := strings.Count("\n"+s, "\nissue #"); n != 10 {
		t.Errorf("issue lines: %d, want 10", n)
	}
}

func TestLoadRateLimitWaits(t *testing.T) {
	clock := &fakeClock{t: time.Unix(0, 0)}
	api := &fakeAPI{fail403s: 1}
	l, out := newTestLoader(t, api, clock)
	start := clock.now()
	nums, err := l.run(context.Background(), loadOpts{N: 1, Wave: 1})
	if err != nil || len(nums) != 1 {
		t.Fatalf("nums=%v err=%v", nums, err)
	}
	if clock.now().Sub(start) < loadBaseWait {
		t.Errorf("waited only %s", clock.now().Sub(start))
	}
	if !strings.Contains(out.String(), "ratelimit status=403 wait=1m0s") {
		t.Errorf("no ratelimit line in %q", out.String())
	}
}
