// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"context"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"

	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

func TestMainStepResult(t *testing.T) {
	for stage, want := range map[string]string{"main-red": "red", "main-broken": "red", "main-unknown": "unknown"} {
		if got := mainStepResult(stage); got != want {
			t.Errorf("%s: got %s want %s", stage, got, want)
		}
	}
}

func TestLifeStateDid(t *testing.T) {
	l := &LifeState{Emitted: []string{"merged"}}
	if !l.did("merged") || l.did("done") {
		t.Fatal("did() wrong")
	}
}

// lifeProbe drives stageChanged through a PR's stages, repeating each, and returns the resulting state.
func lifeProbe(ctx workflow.Context, stages []string) (LifeState, error) {
	in := PRInput{Repo: "o/r", PR: 7}
	view := &PRView{Head: "abc"}
	view.Life.noteState(in, 3)
	for _, st := range stages {
		view.Stage = st
		stageChanged(ctx, in, view)
		stageChanged(ctx, in, view)
	}
	view.Life.firstVerdict(ctx, in, "abc")
	view.Life.firstVerdict(ctx, in, "def")
	return view.Life, nil
}

func TestStageChangedOncePerStage(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(lifeProbe)
	env.ExecuteWorkflow(lifeProbe, []string{"merged", "done"})
	var got LifeState
	if err := env.GetWorkflowResult(&got); err != nil {
		t.Fatal(err)
	}
	want := []string{"merged", "done", "first_verdict"}
	if len(got.Emitted) != len(want) {
		t.Fatalf("emitted %v, want %v", got.Emitted, want)
	}
	for i := range want {
		if got.Emitted[i] != want[i] {
			t.Fatalf("emitted %v, want %v", got.Emitted, want)
		}
	}
	if got.Issue != 3 || got.MergedMs == 0 || got.VerdictMs == 0 {
		t.Fatalf("state %+v", got)
	}
}

// timerLog is a metrics handler that records every Timer observation by stage_pair.
type timerLog struct {
	tags map[string]string
	mu   *sync.Mutex
	obs  map[string][]time.Duration
}

func (h timerLog) WithTags(t map[string]string) client.MetricsHandler {
	m := map[string]string{}
	maps.Copy(m, h.tags)
	maps.Copy(m, t)
	return timerLog{tags: m, mu: h.mu, obs: h.obs}
}
func (timerLog) Counter(string) client.MetricsCounter { return client.MetricsNopHandler.Counter("") }
func (timerLog) Gauge(string) client.MetricsGauge     { return client.MetricsNopHandler.Gauge("") }
func (h timerLog) Timer(name string) client.MetricsTimer {
	if name != "spike_stage_seconds" {
		return client.MetricsNopHandler.Timer(name)
	}
	return timerRec(func(d time.Duration) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.obs[h.tags["stage_pair"]] = append(h.obs[h.tags["stage_pair"]], d)
	})
}

type timerRec func(time.Duration)

func (f timerRec) Record(d time.Duration) { f(d) }

// A merged PR whose Build sent its meta records ready_to_done exactly once, measured from the Ready time. A
// second execution of the same PR (what a late `closed` event used to start) has no meta and records nothing,
// which is why the router must not start one.
func TestReadyToDoneRecordedOnceFromReady(t *testing.T) {
	run := func(withMeta bool) []time.Duration {
		obs := map[string][]time.Duration{}
		f := &fakeGH{read: func(n int) wf.PRState {
			st := green("h1")
			st.Issue = 3
			if n > 1 || !withMeta { // with meta: merged once the signal has arrived
				st.Merged, st.Open = true, false
			}
			return st
		}}
		var ws testsuite.WorkflowTestSuite
		ws.SetMetricsHandler(timerLog{mu: &sync.Mutex{}, obs: obs})
		env := ws.NewTestWorkflowEnvironment()
		env.RegisterWorkflow(PR)
		env.RegisterWorkflow(Run)
		env.RegisterActivityWithOptions(f.ReadPR, activity.RegisterOptions{Name: wf.ActReadPR})
		env.RegisterActivityWithOptions(f.Record, activity.RegisterOptions{Name: wf.ActRecordApply})
		env.RegisterActivityWithOptions(f.Comment, activity.RegisterOptions{Name: wf.ActComment})
		env.RegisterActivityWithOptions(f.ReadMainCI, activity.RegisterOptions{Name: wf.ActReadMainCI})
		env.RegisterActivityWithOptions(f.CloseIssue, activity.RegisterOptions{Name: wf.ActCloseIssue})
		env.RegisterActivityWithOptions(f.ReadRegistration, activity.RegisterOptions{Name: wf.ActReadRegistration})
		env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{}, nil)
		if withMeta {
			ready := env.Now().Add(-90 * time.Minute).UnixMilli()
			env.RegisterDelayedCallback(func() {
				env.SignalWorkflow(SigLifeMeta, LifeMeta{Issue: 3, ReadyMs: ready, PROpenMs: ready + 1000})
			}, time.Second)
		}
		env.ExecuteWorkflow(PR, prInput())
		if err := env.GetWorkflowError(); err != nil {
			t.Fatal(err)
		}
		return obs["ready_to_done"]
	}
	if got := run(true); len(got) != 1 || got[0] < 89*time.Minute || got[0] > 91*time.Minute {
		t.Fatalf("ready_to_done observations %v, want one of about 90m", got)
	}
	if got := run(false); len(got) != 0 {
		t.Fatalf("a metaless execution recorded ready_to_done %v", got)
	}
}

// A PR workflow the router started (Load false) takes load mode from the LifeMeta signal, so the runs it starts
// afterwards, the review here, carry Load.
func TestLifeMetaLoadReachesRuns(t *testing.T) {
	f := &fakeGH{read: func(n int) wf.PRState {
		st := green("h1")
		if n > 2 {
			st.Merged, st.Open = true, false
		}
		return st
	}}
	env := newEnv(t, f)
	var mu sync.Mutex
	var loads []bool
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in RunWFInput) (wf.RunResult, error) {
		mu.Lock()
		defer mu.Unlock()
		loads = append(loads, in.Run.Load)
		return wf.RunResult{}, nil
	}).After(time.Hour)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(SigLifeMeta, LifeMeta{Issue: 3, Load: true}) }, 0) // as signal-with-start delivers it: before the first run
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(loads) == 0 {
		t.Fatal("no run started")
	}
	for i, l := range loads {
		if !l {
			t.Fatalf("run %d of %v lacks Load", i, loads)
		}
	}
}

// A PR workflow started before any LifeMeta signal learns Load from the issue its body references.
func TestRunsReadLoadFromIssue(t *testing.T) {
	f := &fakeGH{read: func(n int) wf.PRState {
		st := green("h1")
		st.Issue = 3
		if n > 2 {
			st.Merged, st.Open = true, false
		}
		return st
	}}
	env := newEnv(t, f)
	env.RegisterActivityWithOptions(func(context.Context, string, int) (wf.IssueInfo, error) {
		return wf.IssueInfo{Load: true}, nil
	}, activity.RegisterOptions{Name: wf.ActReadIssue})
	var mu sync.Mutex
	var loads []bool
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in RunWFInput) (wf.RunResult, error) {
		mu.Lock()
		defer mu.Unlock()
		loads = append(loads, in.Run.Load)
		return wf.RunResult{}, nil
	}).After(time.Hour)
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(loads) == 0 {
		t.Fatal("no run started")
	}
	for i, l := range loads {
		if !l {
			t.Fatalf("run %d of %v lacks Load", i, loads)
		}
	}
}
