// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/temporal"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

func pendingState(head string) wf.PRState {
	return wf.PRState{Number: 7, Open: true, HeadSHA: head, HeadRef: "agent/x", CI: "pending", MergeableState: "clean"}
}

func burstT() (t PRInput) {
	t = prInput()
	t.T.Debounce = 3 * time.Second
	t.T.CIWait = 6 * time.Hour
	t.T.Reconcile = 5 * time.Minute
	return t
}

func ev(i int, event, action, head string) wf.Event {
	return wf.Event{DeliveryID: fmt.Sprintf("d%d", i), Event: event, Action: action, Repo: "o/r", PR: 7, HeadSHA: head}
}

func TestQuietEvent(t *testing.T) {
	for _, tc := range []struct {
		name string
		e    wf.Event
		head string
		want bool
	}{
		{"check run started", ev(1, "check_run", "created", "h1"), "h1", true},
		{"check run in progress", ev(1, "check_run", "in_progress", "h1"), "h1", true},
		{"workflow run requested", ev(1, "workflow_run", "requested", "h1"), "h1", true},
		{"check run completed", ev(1, "check_run", "completed", "h1"), "h1", false},
		{"rerun requested", ev(1, "check_run", "rerequested", "h1"), "h1", false},
		{"other head", ev(1, "check_run", "created", "h2"), "h1", false},
		{"nothing read yet", ev(1, "check_run", "created", "h1"), "", false},
		{"push", ev(1, "push", "", "h1"), "h1", false},
		{"pull request", ev(1, "pull_request", "synchronize", "h1"), "h1", false},
		{"queue ref", wf.Event{Event: "workflow_run", Action: "in_progress", HeadSHA: "h1", Branch: "gh-readonly-queue/main/pr-7-x"}, "h1", false},
	} {
		if got := quietEvent(tc.e, tc.head); got != tc.want {
			t.Errorf("%s: quietEvent = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// V2: events queued for one PR run one read.
func TestQueuedEventsRunOneRead(t *testing.T) {
	f := &fakeGH{}
	f.read = func(int) wf.PRState { return pendingState("h1") }
	env := newEnv(t, f)
	for i := 0; i < 50; i++ { // 50 completed checks inside 2 s, shorter than the debounce
		e := ev(i, "check_run", "completed", "h1")
		env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigEvent, e) }, 10*time.Second+time.Duration(i)*40*time.Millisecond)
	}
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, time.Minute)
	env.ExecuteWorkflow(PR, burstT())
	if f.n != 2 { // the first read, then one for the whole burst
		t.Fatalf("reads = %d, want 2", f.n)
	}
}

// Started-only events on the head just read do not read again, until the reconcile read; a completed one does.
func TestQuietEventsSkipTheRead(t *testing.T) {
	f := &fakeGH{}
	f.read = func(int) wf.PRState { return pendingState("h1") }
	env := newEnv(t, f)
	for i := 0; i < 100; i++ {
		e := ev(i, "check_run", []string{"created", "in_progress"}[i%2], "h1")
		env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigEvent, e) }, time.Duration(10+i*10)*time.Second)
	}
	done := ev(1000, "check_run", "completed", "h1")
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigEvent, done) }, 20*time.Minute)
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 21*time.Minute)
	env.ExecuteWorkflow(PR, burstT())
	// 100 quiet events over ~17 minutes: reads at 0, then every 5 minutes (reconcile) at 5, 10, 15, then the completed one at 20.
	if f.n > 6 {
		t.Fatalf("reads = %d, want at most 6 (one per reconcile, one for the completed event)", f.n)
	}
	if f.n < 5 {
		t.Fatalf("reads = %d: the reconcile read must still happen", f.n)
	}
}

// V3: a budget refusal that outlasts the activity's attempts makes the PR workflow wait and read again.
func TestBudgetRefusalWaitsAndRetries(t *testing.T) {
	var calls atomic.Int64
	f := &fakeGH{}
	f.read = func(n int) wf.PRState { return pendingState("h1") }
	env := newEnv(t, f)
	env.OnActivity(wf.ActReadPR, mock.Anything, mock.Anything, mock.Anything).Return(func(context.Context, string, int) (wf.PRState, error) {
		n := calls.Add(1)
		if n <= 12 { // the first two tries (5 attempts each) are refused
			return wf.PRState{}, temporal.NewApplicationError("request budget: ceiling", wf.ErrBudget)
		}
		st := green("h1")
		st.Merged, st.Open = true, false
		return st, nil
	})
	env.ExecuteWorkflow(PR, burstT())
	if !env.IsWorkflowCompleted() || env.GetWorkflowError() != nil {
		t.Fatalf("workflow: %v", env.GetWorkflowError())
	}
	if calls.Load() != 13 {
		t.Fatalf("read calls = %d, want 13", calls.Load())
	}
}

// A budget that never frees fails the workflow only after the longest wait.
func TestBudgetRefusalGivesUpAfterTheLongestWait(t *testing.T) {
	env := newEnv(t, &fakeGH{read: func(int) wf.PRState { return pendingState("h1") }})
	env.OnActivity(wf.ActReadPR, mock.Anything, mock.Anything, mock.Anything).Return(wf.PRState{}, temporal.NewApplicationError("request budget", wf.ErrBudget))
	env.ExecuteWorkflow(PR, burstT())
	if err := env.GetWorkflowError(); err == nil || !strings.Contains(err.Error(), wf.ErrBudget) {
		t.Fatalf("want a budget failure after the wait, got %v", err)
	}
}

// V1: a replayed burst of 1,400 deliveries over six PRs, with the budget refusing a stretch of reads in the
// middle, fails no workflow, and reads far less than once per delivery. Events come in clumps, as one CI job
// emits them.
func TestReplayedBurstFailsNoWorkflow(t *testing.T) {
	const prs, deliveries = 6, 1400
	var reads, refused atomic.Int64
	for p := 0; p < prs; p++ {
		var over atomic.Bool
		f := &fakeGH{}
		env := newEnv(t, f)
		env.OnActivity(wf.ActReadPR, mock.Anything, mock.Anything, mock.Anything).Return(func(context.Context, string, int) (wf.PRState, error) {
			n := reads.Add(1)
			if n > 60 && n <= 90 { // the budget is out for a stretch
				refused.Add(1)
				return wf.PRState{}, temporal.NewApplicationError("request budget: ceiling", wf.ErrBudget)
			}
			if over.Load() {
				st := green("h1")
				st.Merged, st.Open = true, false
				return st, nil
			}
			return pendingState("h1"), nil
		})
		per := deliveries / prs
		kinds := []struct{ event, action string }{
			{"check_run", "created"}, {"check_run", "in_progress"}, {"check_run", "completed"},
			{"workflow_run", "requested"}, {"workflow_run", "in_progress"}, {"workflow_run", "completed"},
			{"check_suite", "requested"}, {"check_suite", "completed"},
		}
		for i := 0; i < per; i++ {
			k := kinds[(i*7+p)%len(kinds)]
			e := ev(p*10000+i, k.event, k.action, "h1")
			env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigEvent, e) }, time.Duration(i/8)*40*time.Second+time.Duration(i%8)*150*time.Millisecond) // a CI job emits 8 events within 1.2 s; one job per 40 s
		}
		env.RegisterDelayedCallback(func() { over.Store(true); env.SignalWorkflow(wf.SigEvent, ev(99999, "check_suite", "completed", "h1")) }, 40*time.Minute)
		env.ExecuteWorkflow(PR, burstT())
		if !env.IsWorkflowCompleted() || env.GetWorkflowError() != nil {
			t.Fatalf("PR %d workflow failed: %v", p, env.GetWorkflowError())
		}
	}
	if refused.Load() == 0 {
		t.Fatal("the test never exercised a refusal")
	}
	if reads.Load() >= deliveries/4 {
		t.Fatalf("reads = %d for %d deliveries, want under a quarter", reads.Load(), deliveries)
	}
	t.Logf("%d deliveries, %d reads (%d refused and waited out)", deliveries, reads.Load(), refused.Load())
}
