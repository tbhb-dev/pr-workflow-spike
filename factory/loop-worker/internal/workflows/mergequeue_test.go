// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// mq is a PR that is approved with green CI, enqueued by the workflow, and ejected by the test's signals.
type mq struct {
	env        *testsuite.TestWorkflowEnvironment
	enqueued   atomic.Bool
	merged     atomic.Bool
	merges     atomic.Int32
	classes    atomic.Int32
	runs       []wf.Profile
	comments   atomic.Int32
	mergeState string
}

func newMQ(t *testing.T, jobs []wf.JobClass) *mq {
	m := &mq{mergeState: "clean"}
	f := &fakeGH{}
	f.read = func(int) wf.PRState {
		st := green("h1")
		st.ApprovedAtHead, st.MergeableState = true, m.mergeState
		st.InQueue = m.enqueued.Load()
		st.Merged, st.Open = m.merged.Load(), !m.merged.Load()
		return st
	}
	m.env = newEnv(t, f)
	m.env.RegisterActivityWithOptions(func(context.Context, string, int, string) (string, error) {
		m.merges.Add(1)
		m.enqueued.Store(true)
		return "enqueued", nil
	}, activity.RegisterOptions{Name: wf.ActMergePR})
	m.env.RegisterActivityWithOptions(func(context.Context, string, int64) ([]wf.JobClass, error) {
		m.classes.Add(1)
		return jobs, nil
	}, activity.RegisterOptions{Name: wf.ActClassifyFailedJobs})
	m.env.RegisterActivityWithOptions(func(context.Context, string, int, string) error {
		m.comments.Add(1)
		return nil
	}, activity.RegisterOptions{Name: wf.ActComment})
	m.env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{Launched: true, OK: true}, nil).
		Run(func(args mock.Arguments) { m.runs = append(m.runs, args.Get(1).(RunWFInput).Run.Profile) })
	return m
}

// eject leaves the queue at d the way GitHub reports a failed merge group: the failed run, then dequeued.
func (m *mq) eject(d time.Duration, id string) {
	m.env.RegisterDelayedCallback(func() {
		m.enqueued.Store(false)
		m.env.SignalWorkflow(wf.SigEvent, wf.Event{DeliveryID: id + "-run", Event: "workflow_run", Action: "completed", PR: 7,
			Branch: "gh-readonly-queue/main/pr-7-abc", Conclusion: "failure", RunID: 99})
		m.env.SignalWorkflow(wf.SigEvent, wf.Event{DeliveryID: id, Event: "pull_request", Action: "dequeued", PR: 7, Reason: "failed checks"})
	}, d)
}

// GitHub can deliver dequeued before the failed run's workflow_run: the workflow waits for the run.
func TestDequeuedBeforeRunIsClassified(t *testing.T) {
	m := newMQ(t, []wf.JobClass{{Job: "test", Class: "network", Rerunnable: true}})
	m.env.RegisterDelayedCallback(func() {
		m.enqueued.Store(false)
		m.env.SignalWorkflow(wf.SigEvent, wf.Event{DeliveryID: "d1", Event: "pull_request", Action: "dequeued", PR: 7, Reason: "failed checks"})
	}, 100*time.Second)
	m.env.RegisterDelayedCallback(func() {
		m.env.SignalWorkflow(wf.SigEvent, wf.Event{DeliveryID: "d1-run", Event: "workflow_run", Action: "completed", PR: 7,
			Branch: "gh-readonly-queue/main/pr-7-abc", Conclusion: "failure", RunID: 99})
	}, 130*time.Second)
	m.env.RegisterDelayedCallback(func() { m.merged.Store(true) }, 4*time.Minute)
	m.env.ExecuteWorkflow(PR, prInput())
	if err := m.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if m.classes.Load() != 1 || len(m.runs) != 0 {
		t.Fatalf("classified=%d runs=%v", m.classes.Load(), m.runs)
	}
}

// A dequeued PR whose merge group failed is classified; it is not enqueued again straight away.
func TestDequeuedFailedChecksIsClassified(t *testing.T) {
	m := newMQ(t, []wf.JobClass{{Job: "test", Class: "test_assertion"}})
	var merges int32
	m.eject(100*time.Second, "d1")
	m.env.RegisterDelayedCallback(func() { merges = m.merges.Load() }, 110*time.Second)
	m.env.RegisterDelayedCallback(func() { m.merged.Store(true) }, 3*time.Minute)
	m.env.ExecuteWorkflow(PR, prInput())
	if err := m.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if m.classes.Load() != 1 || merges != 1 || len(m.runs) != 1 || m.runs[0] != wf.ProfileFix {
		t.Fatalf("classified=%d merges at +110s=%d runs=%v", m.classes.Load(), merges, m.runs)
	}
}

// A flake is enqueued once more, with no fix run.
func TestDequeuedFlakeIsRequeuedOnce(t *testing.T) {
	m := newMQ(t, []wf.JobClass{{Job: "test", Class: "network", Rerunnable: true}})
	m.eject(100*time.Second, "d1")
	m.env.RegisterDelayedCallback(func() { m.merged.Store(true) }, 3*time.Minute)
	m.env.ExecuteWorkflow(PR, prInput())
	if err := m.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if m.merges.Load() != 2 || len(m.runs) != 0 {
		t.Fatalf("merges=%d runs=%v", m.merges.Load(), m.runs)
	}
}

// Past the cap the PR goes to an operator: a comment and the needs_operator stage, not a failed workflow.
func TestRequeueCapEscalates(t *testing.T) {
	m := newMQ(t, []wf.JobClass{{Job: "test", Class: "network", Rerunnable: true}})
	for i := 1; i <= maxRequeues+1; i++ {
		m.eject(time.Duration(i)*100*time.Second, string(rune('a'+i)))
	}
	var pv PRView
	m.env.RegisterDelayedCallback(func() { pv = view(t, m.env) }, 450*time.Second)
	m.env.RegisterDelayedCallback(func() { m.env.CancelWorkflow() }, 500*time.Second)
	m.env.ExecuteWorkflow(PR, prInput())
	if pv.Stage != "needs_operator" || m.comments.Load() != 1 || m.merges.Load() != maxRequeues+1 {
		t.Fatalf("stage=%s comments=%d merges=%d", pv.Stage, m.comments.Load(), m.merges.Load())
	}
}

// `behind` alone is not a reason to merge the base: the queue tests the merge.
func TestBehindDoesNotStartBaseMerge(t *testing.T) {
	m := newMQ(t, nil)
	m.mergeState = "behind"
	m.env.RegisterDelayedCallback(func() { m.merged.Store(true) }, 2*time.Minute)
	m.env.ExecuteWorkflow(PR, prInput())
	if err := m.env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if m.merges.Load() != 1 || len(m.runs) != 0 {
		t.Fatalf("merges=%d runs=%v", m.merges.Load(), m.runs)
	}
}
