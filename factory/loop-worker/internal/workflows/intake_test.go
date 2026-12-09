// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// aliveExcept stands in for AliveWorkflows: every workflow lives except the named ones.
func aliveExcept(dead ...string) func(context.Context, []string) ([]string, error) {
	return func(_ context.Context, ids []string) ([]string, error) {
		out := []string{}
		for _, id := range ids {
			if !slices.Contains(dead, id) {
				out = append(out, id)
			}
		}
		return out, nil
	}
}

func TestPriority(t *testing.T) {
	for _, c := range []struct {
		labels []string
		want   int
	}{{nil, 2}, {[]string{"ready"}, 2}, {[]string{"ready", "p0"}, 0}, {[]string{"p3", "p1"}, 1}, {[]string{"p9"}, 2}} {
		if got := Priority(c.labels); got != c.want {
			t.Errorf("Priority(%v) = %d, want %d", c.labels, got, c.want)
		}
	}
}

// Admission admits the most urgent queued issue first, ties by arrival, at most Max at once; a done signal
// frees the slot for the next.
func TestAdmissionOrdersByPriorityAndCapacity(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetTestTimeout(time.Minute)
	env.RegisterWorkflow(Admission)
	var admitted []int
	// Intakes are not run here: the admitted signals go to intake/o/r/N, which the test environment records.
	env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, mock.Anything, wf.SigAdmitted, mock.Anything).Return(nil).Run(func(args mock.Arguments) {
		id := args.Get(1).(string)
		n, _ := strconv.Atoi(id[strings.LastIndex(id, "/")+1:])
		admitted = append(admitted, n)
	})
	env.RegisterActivityWithOptions(func(context.Context, []string) ([]string, error) { return nil, nil }, activity.RegisterOptions{Name: wf.ActAlive})
	// Liveness is off for this test (Sweep far away); the signals arrive at 1s.
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigAdmitEnqueue, wf.AdmitEntry{Issue: 9, Prio: 2}) // takes the only slot
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigAdmitEnqueue, wf.AdmitEntry{Issue: 1, Prio: 2})
		env.SignalWorkflow(wf.SigAdmitEnqueue, wf.AdmitEntry{Issue: 2, Prio: 2})
		env.SignalWorkflow(wf.SigAdmitEnqueue, wf.AdmitEntry{Issue: 3, Prio: 0})
	}, 2*time.Second)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigAdmitDone, 9) }, 3*time.Second)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigAdmitDone, 3) }, 4*time.Second)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigAdmitDone, 1) }, 5*time.Second)
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 6*time.Second)
	env.ExecuteWorkflow(Admission, AdmitInput{Repo: "o/r", Max: 1, Sweep: time.Hour})
	got := admitted
	want := []int{9, 3, 1, 2} // the slot is taken; then p0 first, then arrival order
	if !slices.Equal(got, want) {
		t.Fatalf("admitted %v, want %v", got, want)
	}
}

// A queued entry whose Intake no longer lives is dropped at the sweep and its slot goes to the next.
func TestAdmissionSweepDropsDeadIntake(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetTestTimeout(time.Minute)
	env.RegisterWorkflow(Admission)
	env.RegisterActivityWithOptions(aliveExcept("intake/o/r/1"), activity.RegisterOptions{Name: wf.ActAlive})
	env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, mock.Anything, wf.SigAdmitted, mock.Anything).Return(nil)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigAdmitEnqueue, wf.AdmitEntry{Issue: 1})
		env.SignalWorkflow(wf.SigAdmitEnqueue, wf.AdmitEntry{Issue: 2})
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		v, err := env.QueryWorkflow(wf.QueryState)
		if err != nil {
			t.Error(err)
			return
		}
		var av AdmitView
		_ = v.Get(&av)
		if len(av.Running) != 1 || av.Running[0] != 2 || len(av.Queue) != 0 {
			t.Errorf("after the sweep: %+v", av)
		}
		env.CancelWorkflow()
	}, 40*time.Second)
	env.ExecuteWorkflow(Admission, AdmitInput{Repo: "o/r", Max: 1, Sweep: 30 * time.Second})
}

// F24: a Cap reservation held by a run workflow that no longer runs is dropped at the sweep, so a waiting
// reservation can take the slot.
func TestCapSweepFreesTerminatedRun(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetTestTimeout(time.Minute)
	env.RegisterWorkflow(Cap)
	env.RegisterActivityWithOptions(aliveExcept("run/dead"), activity.RegisterOptions{Name: wf.ActAlive})
	env.RegisterDelayedCallback(func() {
		v, _ := env.QueryWorkflow(wf.QueryState)
		var held []string
		_ = v.Get(&held)
		if len(held) != 1 || held[0] != "live" {
			t.Errorf("held after the sweep = %v, want [live]", held)
		}
		env.CancelWorkflow()
	}, 45*time.Second)
	env.ExecuteWorkflow(Cap, CapInput{Repo: "o/r", Max: 2, Held: []string{"dead", "live"}, Sweep: 30 * time.Second})
}

// Intake: a Ready issue is queued, admitted, built; removing Ready while the build runs cancels the build.
func intakeEnv(t *testing.T, labels []string, open bool) (*testsuite.TestWorkflowEnvironment, *bool) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetTestTimeout(time.Minute)
	env.RegisterWorkflow(Intake)
	env.RegisterActivityWithOptions(func(context.Context, string, int) (wf.IssueInfo, error) {
		return wf.IssueInfo{Title: "t", Open: open, Labels: labels}, nil
	}, activity.RegisterOptions{Name: wf.ActReadIssue})
	env.RegisterActivityWithOptions(func(context.Context, string, int) error { return nil }, activity.RegisterOptions{Name: wf.ActEnsureAdmission})
	buildCancelled := false
	// The Build is a stand-in that waits for a cancel, so the test sees Intake cancel it.
	env.RegisterWorkflowWithOptions(func(ctx workflow.Context, in BuildInput) (wf.RunResult, error) {
		err := workflow.Sleep(ctx, time.Hour)
		if err != nil {
			buildCancelled = true
		}
		return wf.RunResult{}, err
	}, workflow.RegisterOptions{Name: "Build"})
	env.OnSignalExternalWorkflow(mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(nil)
	return env, &buildCancelled
}

func TestIntakeWithdrawsWhenNotReady(t *testing.T) {
	env, _ := intakeEnv(t, []string{"bug"}, true)
	env.ExecuteWorkflow(Intake, IntakeInput{Repo: "o/r", Issue: 5, Attempt: 1, T: testT, Max: 3})
	var out string
	if err := env.GetWorkflowResult(&out); err != nil || !strings.HasPrefix(out, "withdrawn") {
		t.Fatalf("result %q err %v", out, err)
	}
}

func TestIntakeCancelsABuildInProgress(t *testing.T) {
	env, buildCancelled := intakeEnv(t, []string{"ready", "p1"}, true)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigAdmitted, nil) }, time.Second)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigIntakeCancel, "the ready label was removed") }, 10*time.Second)
	env.ExecuteWorkflow(Intake, IntakeInput{Repo: "o/r", Issue: 5, Attempt: 1, T: testT, Max: 3})
	var out string
	if err := env.GetWorkflowResult(&out); err != nil || !strings.HasPrefix(out, "cancelled: stopped being Ready while building") {
		t.Fatalf("result %q err %v", out, err)
	}
	if !*buildCancelled {
		t.Error("the Build child was not cancelled")
	}
}

func TestIntakeCancelsWhileQueued(t *testing.T) {
	env, _ := intakeEnv(t, []string{"ready"}, true)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigIntakeCancel, "closed") }, 5*time.Second)
	env.ExecuteWorkflow(Intake, IntakeInput{Repo: "o/r", Issue: 5, Attempt: 1, T: testT, Max: 3})
	var out string
	if err := env.GetWorkflowResult(&out); err != nil || !strings.HasPrefix(out, "cancelled: stopped being Ready while queued") {
		t.Fatalf("result %q err %v", out, err)
	}
}
