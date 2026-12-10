// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

func IntakeID(repo string, issue int) string { return fmt.Sprintf("intake/%s/%d", repo, issue) }
func AdmitID(repo string) string             { return "admit/" + repo }

// Priority reads the priority label (p0 most urgent .. p3); no label is p2.
func Priority(labels []string) int {
	best := -1
	for _, l := range labels {
		if len(l) == 2 && l[0] == 'p' && l[1] >= '0' && l[1] <= '3' {
			if p := int(l[1] - '0'); best < 0 || p < best {
				best = p
			}
		}
	}
	if best < 0 {
		return 2
	}
	return best
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, want) {
			return true
		}
	}
	return false
}

// IntakeInput is the Intake workflow's input. One Intake per Ready issue.
type IntakeInput struct {
	Repo    string
	Issue   int
	Attempt int
	T       config.Timeouts
	Hosts   []string
	Class   string
	Max     int // the run cap: builds admitted at once
}

// IntakeView is the Intake workflow's query answer and the UI's source.
type IntakeView struct {
	Stage    string // ready, queued, building, built, withdrawn, cancelled
	Priority int
	Note     string
}

// Intake takes one Ready issue to a Build. It waits in the repo's Admission queue, runs Build when
// admitted, and ends cancelled when the issue stops being Ready (the label removed, the issue closed),
// cancelling a Build that is already running.
func Intake(ctx workflow.Context, in IntakeInput) (string, error) {
	view := IntakeView{Stage: "ready"}
	if err := workflow.SetQueryHandler(ctx, wf.QueryState, func() (IntakeView, error) { return view, nil }); err != nil {
		return "", err
	}
	stage := func(s string) {
		view.Stage = s
		setStage(ctx, s)
	}
	_ = workflow.UpsertTypedSearchAttributes(ctx,
		temporal.NewSearchAttributeKeyString(wf.SARepo).ValueSet(in.Repo),
		temporal.NewSearchAttributeKeyString(wf.SAPR).ValueSet(fmt.Sprint(in.Issue)),
		temporal.NewSearchAttributeKeyString(wf.SALoop).ValueSet("intake"))
	stage("ready")
	readyMs := workflow.Now(ctx).UnixMilli() // the issue became Ready (the router started this Intake on the label)
	lifeEvent(ctx, in.Repo, in.Issue, 0, "", "ready", readyMs)

	cancelCh := workflow.GetSignalChannel(ctx, wf.SigIntakeCancel)
	admittedCh := workflow.GetSignalChannel(ctx, wf.SigAdmitted)
	cancelled := false
	var reason string
	workflow.Go(ctx, func(gctx workflow.Context) {
		cancelCh.Receive(gctx, &reason)
		cancelled = true
	})

	readIssue := func() (wf.IssueInfo, error) {
		var iss wf.IssueInfo
		err := workflow.ExecuteActivity(act(ctx, "loops-github", 2*time.Minute, 0, 5), wf.ActReadIssue, in.Repo, in.Issue).Get(ctx, &iss)
		return iss, err
	}
	// signalAdmit tells the repo's Admission workflow something; it is sent from a context that outlives a cancel.
	signalAdmit := func(name string, arg any) {
		dctx, _ := workflow.NewDisconnectedContext(ctx)
		_ = workflow.SignalExternalWorkflow(dctx, AdmitID(in.Repo), "", name, arg).Get(dctx, nil)
	}
	finish := func(s, note string) (string, error) {
		stage(s)
		if s == "withdrawn" || s == "cancelled" {
			lifeEvent(ctx, in.Repo, in.Issue, 0, "", "failed", workflow.Now(ctx).UnixMilli(), "reason", "intake_"+s)
		}
		view.Note = note
		return s + ": " + note, nil
	}

	iss, err := readIssue()
	if err != nil {
		return "", err
	}
	if !iss.Open || !hasLabel(iss.Labels, wf.LabelReady) {
		return finish("withdrawn", "the issue was not Ready when intake read it")
	}
	view.Priority = Priority(iss.Labels)

	if err := workflow.ExecuteActivity(act(ctx, "loops", time.Minute, 0, 3), wf.ActEnsureAdmission, in.Repo, in.Max).Get(ctx, nil); err != nil {
		return "", err
	}
	stage("queued")
	if err := workflow.SignalExternalWorkflow(ctx, AdmitID(in.Repo), "", wf.SigAdmitEnqueue, wf.AdmitEntry{Issue: in.Issue, Prio: view.Priority}).Get(ctx, nil); err != nil {
		return "", err
	}

	// Wait for a slot, or for the issue to stop being Ready.
	admitted := false
	workflow.Go(ctx, func(gctx workflow.Context) {
		admittedCh.Receive(gctx, nil)
		admitted = true
	})
	if err := workflow.Await(ctx, func() bool { return admitted || cancelled }); err != nil {
		return "", err
	}
	if cancelled {
		signalAdmit(wf.SigAdmitWithdraw, in.Issue)
		return finish("cancelled", "stopped being Ready while queued: "+reason)
	}

	// Admitted: check again that it is still Ready (a missed unlabel must not start a build).
	if iss, err = readIssue(); err != nil {
		signalAdmit(wf.SigAdmitDone, in.Issue)
		return "", err
	}
	if !iss.Open || !hasLabel(iss.Labels, wf.LabelReady) {
		signalAdmit(wf.SigAdmitDone, in.Issue)
		return finish("withdrawn", "no longer Ready at admission")
	}
	stage("building")
	lifeEvent(ctx, in.Repo, in.Issue, 0, "", "admitted", workflow.Now(ctx).UnixMilli())
	lifeCount(ctx, "spike_intake_admitted_total", map[string]string{"repo": in.Repo})
	bctx, bcancel := workflow.WithCancel(ctx)
	defer bcancel()
	var res wf.RunResult
	buildDone := false
	var buildErr error
	fut := workflow.ExecuteChildWorkflow(workflow.WithChildOptions(bctx, workflow.ChildWorkflowOptions{
		WorkflowID: BuildID(in.Repo, in.Issue, in.Attempt), TaskQueue: "loops",
	}), Build, BuildInput{Repo: in.Repo, Issue: in.Issue, Attempt: in.Attempt, T: in.T, Hosts: in.Hosts, Class: in.Class, ReadyMs: readyMs, Load: iss.Load})
	workflow.Go(ctx, func(gctx workflow.Context) {
		buildErr = fut.Get(gctx, &res)
		buildDone = true
	})
	_ = workflow.Await(ctx, func() bool { return buildDone || cancelled })
	if cancelled && !buildDone {
		stage("cancelling")
		bcancel() // the Build and its run child stop; RunHarness kills the agent run
		_ = workflow.Await(ctx, func() bool { return buildDone })
	}
	signalAdmit(wf.SigAdmitDone, in.Issue)
	var ce *temporal.CanceledError
	switch {
	case cancelled:
		return finish("cancelled", "stopped being Ready while building: "+reason)
	case buildErr != nil && errors.As(buildErr, &ce):
		return finish("cancelled", "build cancelled")
	case buildErr != nil:
		stage("failed")
		return "", buildErr
	}
	return finish("built", res.Detail)
}

// AdmitInput is the Admission workflow's state. Queue and Running carry across continue-as-new.
type AdmitInput struct {
	Repo    string
	Max     int
	Sweep   time.Duration
	Queue   []wf.AdmitEntry
	Running []int
	Seq     int
}

// AdmitView is the Admission workflow's query answer.
type AdmitView struct {
	Queue   []wf.AdmitEntry
	Running []int
	Max     int
}

// Admission is the per-repo singleton that orders Ready issues by priority label (then arrival) and lets at
// most Max builds run at once. An Intake that is gone (terminated, failed without telling) frees its place
// at the next liveness sweep.
func Admission(ctx workflow.Context, in AdmitInput) error {
	queue, running, seq := in.Queue, in.Running, in.Seq
	view := func() AdmitView { return AdmitView{Queue: queue, Running: running, Max: in.Max} }
	if err := workflow.SetQueryHandler(ctx, wf.QueryState, func() (AdmitView, error) { return view(), nil }); err != nil {
		return err
	}
	_ = workflow.UpsertTypedSearchAttributes(ctx,
		temporal.NewSearchAttributeKeyString(wf.SARepo).ValueSet(in.Repo),
		temporal.NewSearchAttributeKeyString(wf.SALoop).ValueSet("admit"))
	enq := workflow.GetSignalChannel(ctx, wf.SigAdmitEnqueue)
	wd := workflow.GetSignalChannel(ctx, wf.SigAdmitWithdraw)
	dn := workflow.GetSignalChannel(ctx, wf.SigAdmitDone)

	remove := func(l []int, n int) []int {
		out := []int{}
		for _, x := range l {
			if x != n {
				out = append(out, x)
			}
		}
		return out
	}
	dequeue := func(n int) {
		out := queue[:0:0]
		for _, e := range queue {
			if e.Issue != n {
				out = append(out, e)
			}
		}
		queue = out
	}
	grant := func() {
		sort.SliceStable(queue, func(i, j int) bool {
			if queue[i].Prio != queue[j].Prio {
				return queue[i].Prio < queue[j].Prio
			}
			return queue[i].Seq < queue[j].Seq
		})
		for len(running) < in.Max && len(queue) > 0 {
			e := queue[0]
			queue = queue[1:]
			running = append(running, e.Issue)
			// A refused signal (the Intake is gone) is cleaned up by the sweep.
			workflow.SignalExternalWorkflow(ctx, IntakeID(in.Repo, e.Issue), "", wf.SigAdmitted, nil)
		}
	}
	for n := 0; n < 500; n++ {
		sel := workflow.NewSelector(ctx)
		sweep := false
		sel.AddReceive(enq, func(c workflow.ReceiveChannel, _ bool) {
			var e wf.AdmitEntry
			c.Receive(ctx, &e)
			for _, q := range queue {
				if q.Issue == e.Issue {
					return
				}
			}
			for _, r := range running {
				if r == e.Issue {
					return
				}
			}
			seq++
			e.Seq = seq
			queue = append(queue, e)
		})
		sel.AddReceive(wd, func(c workflow.ReceiveChannel, _ bool) {
			var i int
			c.Receive(ctx, &i)
			dequeue(i)
			running = remove(running, i)
		})
		sel.AddReceive(dn, func(c workflow.ReceiveChannel, _ bool) {
			var i int
			c.Receive(ctx, &i)
			running = remove(running, i)
		})
		tctx, tcancel := workflow.WithCancel(ctx)
		sel.AddFuture(workflow.NewTimer(tctx, in.Sweep), func(workflow.Future) { sweep = true })
		sel.Select(ctx)
		tcancel()
		if sweep && len(running)+len(queue) > 0 {
			ids := map[string]int{}
			var all []string
			for _, i := range append(append([]int{}, running...), entryIssues(queue)...) {
				id := IntakeID(in.Repo, i)
				ids[id] = i
				all = append(all, id)
			}
			var alive []string
			if err := workflow.ExecuteActivity(act(ctx, "loops", time.Minute, 0, 3), wf.ActAlive, all).Get(ctx, &alive); err == nil {
				live := map[string]bool{}
				for _, a := range alive {
					live[a] = true
				}
				// Sorted key order: the body only filters local state today, so any order is safe, but a
				// command added here later must not depend on Go's random map order (replay rule, README).
				sort.Strings(all)
				for _, id := range all {
					i := ids[id]
					if !live[id] {
						dequeue(i)
						running = remove(running, i)
					}
				}
			}
		}
		grant()
	}
	in.Queue, in.Running, in.Seq = queue, running, seq
	return workflow.NewContinueAsNewError(ctx, Admission, in)
}

func entryIssues(q []wf.AdmitEntry) []int {
	var out []int
	for _, e := range q {
		out = append(out, e.Issue)
	}
	return out
}
