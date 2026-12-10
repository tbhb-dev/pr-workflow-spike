// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

func layerReg(state string) map[string]wf.Registration {
	return map[string]wf.Registration{"agent/x": {Branch: "agent/x", Stack: "stack/o/r/s1", Layer: "L2", State: state}}
}

func bind(id string) wf.StackState {
	return wf.StackState{MsgID: id, Stack: "stack/o/r/s1", Layer: "L2", Index: 2, Count: 3, Revision: 1, Kind: "bind", Base: "agent/stk-s1-l1"}
}

// V3: the gateway's opened starts P before the stack binds it. P reads the registration, holds under row 5 and starts no
// stage child; the binding then releases it.
func TestOpenedBeforeBindingHolds(t *testing.T) {
	f := &fakeGH{reg: layerReg("planned")}
	f.read = func(int) wf.PRState { st := green("h1"); st.BaseRef = "agent/stk-s1-l1"; return st }
	env := newEnv(t, f)
	runs := 0
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in RunWFInput) (wf.RunResult, error) {
		runs++
		return wf.RunResult{}, nil
	}).After(time.Hour)
	var before PRView
	runsBefore := -1
	env.RegisterDelayedCallback(func() { before, runsBefore = view(t, env), runs }, 3*time.Minute)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigStackState, bind("b1")) }, 4*time.Minute)
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 10*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if before.Stage != "awaiting_binding" || runsBefore != 0 {
		t.Fatalf("before binding: stage %q, runs %d", before.Stage, runsBefore)
	}
	if runs == 0 {
		t.Fatalf("no stage child after binding")
	}
}

// V3: the stack's binding arrives first (signal-with-start); the gateway's opened and a repeated reopened then keep the
// binding and restart nothing.
func TestBindingBeforeOpenedAndRepeatedReopenedKeepBinding(t *testing.T) {
	f := &fakeGH{reg: layerReg("bound")}
	f.read = func(int) wf.PRState { st := green("h1"); st.BaseRef = "agent/stk-s1-l1"; return st }
	env := newEnv(t, f)
	// Signals that arrive while a stage child runs are applied when it returns.
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{}, nil).After(3 * time.Minute)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigStackState, bind("b1")) }, 0)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigEvent, wf.Event{DeliveryID: "d1", Event: "pull_request", Action: "opened", PR: 7})
	}, time.Minute)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigEvent, wf.Event{DeliveryID: "d2", Event: "pull_request", Action: "reopened", PR: 7})
		env.SignalWorkflow(wf.SigEvent, wf.Event{DeliveryID: "d3", Event: "pull_request", Action: "reopened", PR: 7})
		env.SignalWorkflow(wf.SigStackState, bind("b2")) // the stack's reconcile binds again
	}, 2*time.Minute)
	var pv PRView
	env.RegisterDelayedCallback(func() { pv = view(t, env) }, 5*time.Minute)
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 6*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if pv.Layer == nil || pv.Layer.Layer != "L2" || pv.Stage == "awaiting_binding" {
		t.Fatalf("binding lost: layer %+v stage %q", pv.Layer, pv.Stage)
	}
	kept := false
	for _, r := range pv.Reactions {
		kept = kept || r == "stack stack/o/r/s1 bound layer L2 again; binding kept, no stage restarted"
	}
	if !kept {
		t.Fatalf("reactions: %v", pv.Reactions)
	}
}

// V3: a terminal observed before binding is deferred; after binding P reports it to the stack and ends with no issue
// close (the stack owns PlanSync).
func TestTerminalBeforeBindingDeferred(t *testing.T) {
	f := &fakeGH{reg: layerReg("planned")}
	f.read = func(int) wf.PRState {
		st := green("h1")
		st.Open, st.Issue = false, 5
		return st
	}
	env := newEnv(t, f)
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{}, nil)
	var before PRView
	env.RegisterDelayedCallback(func() { before = view(t, env) }, 2*time.Minute)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigStackState, bind("b1")) }, 3*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if before.Stage != "awaiting_binding" {
		t.Fatalf("before binding: %q", before.Stage)
	}
	if !env.IsWorkflowCompleted() || env.GetWorkflowError() != nil {
		t.Fatalf("workflow: %v", env.GetWorkflowError())
	}
	if len(f.toStack) != 1 || f.toStack[0].Kind != "closed" || len(f.closed) != 0 {
		t.Fatalf("to stack %+v, issues closed %v", f.toStack, f.closed)
	}
}

// r4: a registration that outlives its layer. As the design is written (no terminal mark), a P started for a reopened
// layer after its stack ended holds with no owner; with the mark, it closes the PR and ends without a stage.
func TestRegistrationOutlivesLayer(t *testing.T) {
	for _, tc := range []struct {
		state string
		ends  bool
	}{{"bound", false}, {"closed", true}} {
		f := &fakeGH{reg: layerReg(tc.state)}
		f.read = func(int) wf.PRState { return green("h1") }
		env := newEnv(t, f)
		runs := 0
		env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(workflow.Context, RunWFInput) (wf.RunResult, error) {
			runs++
			return wf.RunResult{}, nil
		})
		var pv PRView
		env.RegisterDelayedCallback(func() { pv = view(t, env) }, 2*time.Hour)
		env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 2*time.Hour+time.Minute)
		env.ExecuteWorkflow(PR, prInput())
		if tc.ends {
			if env.GetWorkflowError() != nil || len(f.prClosed) != 1 || runs != 0 || len(f.closed) != 0 {
				t.Fatalf("%s: err %v, PRs closed %v, runs %d, issues closed %v", tc.state, env.GetWorkflowError(), f.prClosed, runs, f.closed)
			}
		} else if pv.Stage != "awaiting_binding" || runs != 0 {
			t.Fatalf("%s: stage %q runs %d (expected the as-written hold)", tc.state, pv.Stage, runs)
		}
	}
}

// A bound layer with GO and green CI queues only with a permit naming it, on main.
func TestLayerQueuesOnlyWithPermit(t *testing.T) {
	f := &fakeGH{reg: layerReg("bound")}
	f.read = func(int) wf.PRState { st := green("h1"); st.BaseRef = "main"; st.ApprovedAtHead = true; return st }
	env := newEnv(t, f)
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{}, nil)
	env.RegisterDelayedCallback(func() { env.SignalWorkflow(wf.SigStackState, bind("b1")) }, 0)
	merges := -1
	env.RegisterDelayedCallback(func() { merges = f.merges }, 30*time.Minute)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigMergePermit, wf.MergePermit{Stack: "stack/o/r/s1", Layer: "L2", Revision: 1, Seq: 1, Grant: true, Base: "main"})
	}, 31*time.Minute)
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 33*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if merges != 0 || f.merges == 0 {
		t.Fatalf("merges before permit %d, after %d", merges, f.merges)
	}
}
