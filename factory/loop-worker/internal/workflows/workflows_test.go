// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

var testT = config.Timeouts{
	CIWait: time.Hour, Reconcile: time.Minute, InQueue: time.Hour, Refusal: time.Second, SlotGrant: time.Minute,
	HeartbeatTimeout: time.Minute, RunDeadline: time.Hour, MainWait: 20 * time.Minute, ClaimScheduleToStart: time.Minute, RunScheduleToStart: time.Minute,
}

// fakeGH serves ReadPR from a function of the call count, and records the other GitHub activities.
type fakeGH struct {
	read      func(n int) wf.PRState
	n         int
	main      func(n int) wf.MainState // main's CI after the merge; nil means green
	tier      string                   // the tier policy's outcome; "" means model_review
	approved  []string                 // heads the auto App approved
	merges    []wf.MergeQuery          // what the merge policy was asked
	denyMerge bool
	mn        int
	closed    []int
}

func (f *fakeGH) ReadMainCI(context.Context, string, int) (wf.MainState, error) {
	f.mn++
	if f.main == nil {
		return wf.MainState{SHA: "m1", CI: "success"}, nil
	}
	return f.main(f.mn), nil
}
func (f *fakeGH) CloseIssue(_ context.Context, _ string, n int) error {
	f.closed = append(f.closed, n)
	return nil
}

func (f *fakeGH) ReadPR(context.Context, string, int) (wf.PRState, error) {
	f.n++
	return f.read(f.n), nil
}
func (f *fakeGH) Record(context.Context, string, string) error               { return nil }
func (f *fakeGH) Comment(context.Context, string, int, string) error         { return nil }
func (f *fakeGH) Merge(context.Context, string, int, string) (string, error) { return "enqueued", nil }

func (f *fakeGH) DecideTier(context.Context, string, int, string) (wf.TierDecision, error) {
	if f.tier == "" {
		return wf.TierDecision{Outcome: "model_review"}, nil
	}
	return wf.TierDecision{Outcome: f.tier, Policy: "tier-0"}, nil
}
func (f *fakeGH) ApproveTier0(_ context.Context, _ string, _ int, head, _ string) error {
	f.approved = append(f.approved, head)
	return nil
}
func (f *fakeGH) DecideMerge(_ context.Context, q wf.MergeQuery) (wf.PolicyResult, error) {
	f.merges = append(f.merges, q)
	if f.denyMerge {
		return wf.PolicyResult{Outcome: "deny", Reason: "merge-ci-green-at-head"}, nil
	}
	return wf.PolicyResult{Allow: true, Outcome: "allow"}, nil
}

// DecideRerun is the rerun policy's table for the classes the tests use: an infrastructure class reruns
// on its first failure and needs a fix after; anything else needs a fix.
func (f *fakeGH) DecideRerun(_ context.Context, qs []wf.RerunQuery) ([]wf.PolicyResult, error) {
	out := make([]wf.PolicyResult, len(qs))
	for i, q := range qs {
		out[i] = wf.PolicyResult{Outcome: "fix_run", Reason: "fix-run-deterministic"}
		if infra[q.Class] && q.PriorAttempts == 0 {
			out[i] = wf.PolicyResult{Allow: true, Outcome: "rerun", Reason: "rerun-flake-infra"}
		} else if infra[q.Class] {
			out[i] = wf.PolicyResult{Outcome: "fix_run", Reason: "fix-run-repeat"}
		}
	}
	return out, nil
}

var infra = map[string]bool{"runner_lost": true, "network": true, "cache_io": true, "github_5xx": true, "timeout": true, "flake_infra": true}

func newEnv(t *testing.T, f *fakeGH) *testsuite.TestWorkflowEnvironment {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetTestTimeout(10 * time.Minute)
	env.RegisterWorkflow(PR)
	env.RegisterWorkflow(Run)
	env.RegisterActivityWithOptions(f.ReadPR, activity.RegisterOptions{Name: wf.ActReadPR})
	env.RegisterActivityWithOptions(f.Record, activity.RegisterOptions{Name: wf.ActRecordApply})
	env.RegisterActivityWithOptions(f.Comment, activity.RegisterOptions{Name: wf.ActComment})
	env.RegisterActivityWithOptions(f.ReadMainCI, activity.RegisterOptions{Name: wf.ActReadMainCI})
	env.RegisterActivityWithOptions(f.CloseIssue, activity.RegisterOptions{Name: wf.ActCloseIssue})
	env.RegisterActivityWithOptions(f.Merge, activity.RegisterOptions{Name: wf.ActMergePR})
	env.RegisterActivityWithOptions(f.DecideTier, activity.RegisterOptions{Name: wf.ActDecideTier})
	env.RegisterActivityWithOptions(f.ApproveTier0, activity.RegisterOptions{Name: wf.ActApproveTier0})
	env.RegisterActivityWithOptions(f.DecideMerge, activity.RegisterOptions{Name: wf.ActDecideMerge})
	env.RegisterActivityWithOptions(f.DecideRerun, activity.RegisterOptions{Name: wf.ActDecideRerun})
	return env
}

func prInput() PRInput { return PRInput{Repo: "o/r", PR: 7, T: testT, Class: "default"} }

func view(t *testing.T, env *testsuite.TestWorkflowEnvironment) PRView {
	t.Helper()
	v, err := env.QueryWorkflow(wf.QueryState)
	if err != nil {
		t.Fatal(err)
	}
	var pv PRView
	if err := v.Get(&pv); err != nil {
		t.Fatal(err)
	}
	return pv
}

func green(head string) wf.PRState {
	return wf.PRState{Number: 7, Open: true, HeadSHA: head, HeadRef: "agent/x", CI: "success", MergeableState: "clean"}
}

// The verdict an agent reports for the running review ends the review step, and GO leads to the merge.
func TestVerdictEndsReview(t *testing.T) {
	f := &fakeGH{}
	f.read = func(n int) wf.PRState {
		st := green("h1")
		if n >= 3 { // after the verdict, GitHub shows the merge
			st.Merged, st.Open = true, false
		}
		return st
	}
	env := newEnv(t, f)
	reviews := 0
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in RunWFInput) (wf.RunResult, error) {
		if in.Run.Profile == wf.ProfileReview {
			reviews++
		}
		return wf.RunResult{}, nil
	}).After(time.Hour)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigAgent, wf.AgentSignal{Run: view(t, env).Active, Kind: wf.VerdictApprove, Note: "ok"})
	}, 2*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if !env.IsWorkflowCompleted() || env.GetWorkflowError() != nil {
		t.Fatalf("workflow: %v", env.GetWorkflowError())
	}
	if f.n < 3 {
		t.Fatalf("expected the workflow to read again after the verdict, reads=%d", f.n)
	}
}

func TestVerdictReactionIsVisible(t *testing.T) {
	f := &fakeGH{}
	f.read = func(n int) wf.PRState { return green("h1") }
	env := newEnv(t, f)
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{}, nil).After(time.Hour)
	var pv PRView
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigAgent, wf.AgentSignal{Run: view(t, env).Active, Kind: wf.VerdictRequestChanges, Note: "no"})
	}, 2*time.Minute)
	env.RegisterDelayedCallback(func() { pv = view(t, env) }, 3*time.Minute)
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 4*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if len(pv.Reactions) == 0 || !strings.Contains(pv.Reactions[0], "ended the review step") {
		t.Fatalf("reactions: %v", pv.Reactions)
	}
	if pv.Verdicts[pv.Children[0]] != wf.VerdictRequestChanges {
		t.Fatalf("verdicts: %v children %v", pv.Verdicts, pv.Children)
	}
}

// F17: a fix run that never launched is not a spent fix.
func TestNeverLaunchedIsNotAFix(t *testing.T) {
	f := &fakeGH{}
	f.read = func(n int) wf.PRState {
		st := green("h1")
		if n <= 2 {
			st.CI, st.FailedSummary = "failure", "bazel: failure"
		}
		if n >= 4 {
			st.Merged, st.Open = true, false
		}
		return st
	}
	env := newEnv(t, f)
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{Launched: false}, nil)
	var pv PRView
	env.RegisterDelayedCallback(func() { pv = view(t, env) }, 30*time.Second)
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if pv.Fixes != 0 || pv.Unlaunched == 0 {
		t.Fatalf("fixes=%d unlaunched=%d", pv.Fixes, pv.Unlaunched)
	}
}

// F17: a non-retryable launch refusal fails the PR workflow now, with the message in its state and error.
func TestLaunchRefusedFailsFast(t *testing.T) {
	f := &fakeGH{}
	f.read = func(int) wf.PRState {
		st := green("h1")
		st.CI, st.FailedSummary = "failure", "bazel: failure"
		return st
	}
	env := newEnv(t, f)
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{LaunchError: "request --start-ref must also appear in --fetch-ref"}, nil)
	env.ExecuteWorkflow(PR, prInput())
	err := env.GetWorkflowError()
	if err == nil || !strings.Contains(err.Error(), "must also appear in --fetch-ref") {
		t.Fatalf("error: %v", err)
	}
	if f.n != 1 {
		t.Fatalf("expected one read, got %d", f.n)
	}
}

// F18: a review run that hit the provider's usage limit is a quota event, not a spent round.
func TestQuotaIsNotASpentReview(t *testing.T) {
	f := &fakeGH{}
	f.read = func(n int) wf.PRState {
		st := green("h1")
		if n >= 4 {
			st.ApprovedAtHead = true
		}
		if n >= 5 {
			st.Merged, st.Open = true, false
		}
		return st
	}
	env := newEnv(t, f)
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{Launched: true, Quota: true, Account: "claude-admin"}, nil)
	var pv PRView
	env.RegisterDelayedCallback(func() { pv = view(t, env) }, 5*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if pv.Reviews != 0 || pv.QuotaEvents < 2 {
		t.Fatalf("reviews=%d quota=%d", pv.Reviews, pv.QuotaEvents)
	}
}

// Run turns the activity's launch_refused error into a result with LaunchError, and does not retry it.
func TestRunLaunchRefused(t *testing.T) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.RegisterWorkflow(Run)
	harness := 0
	env.RegisterActivityWithOptions(func(context.Context, string, string) (wf.ReserveReply, error) {
		return wf.ReserveReply{Granted: true}, nil
	}, activity.RegisterOptions{Name: "ReserveCap"})
	env.RegisterActivityWithOptions(func(context.Context, string, string) error { return nil }, activity.RegisterOptions{Name: "ReleaseCap"})
	env.RegisterActivityWithOptions(func(context.Context, string, []string) (string, error) { return "h", nil }, activity.RegisterOptions{Name: wf.ActPlaceRun})
	env.RegisterActivityWithOptions(func(context.Context, wf.ClaimRequest) (wf.ClaimReply, error) { return wf.ClaimReply{Host: "h"}, nil }, activity.RegisterOptions{Name: wf.ActClaimHost})
	env.RegisterActivityWithOptions(func(context.Context, string) error { return nil }, activity.RegisterOptions{Name: wf.ActRelease})
	env.RegisterActivityWithOptions(func(context.Context, wf.HarnessRequest) (wf.HarnessReply, error) {
		harness++
		return wf.HarnessReply{}, temporal.NewNonRetryableApplicationError("bad request", wf.ErrLaunchRefused, nil)
	}, activity.RegisterOptions{Name: wf.ActRunHarness})
	env.ExecuteWorkflow(Run, RunWFInput{Run: wf.RunInput{Key: "o/r/7/fix/1-abc", Repo: "o/r", Profile: wf.ProfileFix, Branch: "agent/x"}, T: testT, Class: "default"})
	var res wf.RunResult
	if err := env.GetWorkflowResult(&res); err != nil {
		t.Fatal(err)
	}
	if res.LaunchError != "bad request" || res.Launched || harness != 1 {
		t.Fatalf("res=%+v harness calls=%d", res, harness)
	}
}

func mergedPR() wf.PRState {
	return wf.PRState{Number: 7, Merged: true, MergeSHA: "m1", Issue: 34}
}

// After the merge the workflow waits for main's runs; green closes the issue and ends in done.
func TestMainGreenIsDone(t *testing.T) {
	f := &fakeGH{read: func(int) wf.PRState { return mergedPR() }}
	f.main = func(n int) wf.MainState {
		if n < 3 {
			return wf.MainState{SHA: "m1", CI: "pending"}
		}
		return wf.MainState{SHA: "m1", CI: "success"}
	}
	env := newEnv(t, f)
	var pv PRView
	env.RegisterDelayedCallback(func() { pv = view(t, env) }, 30*time.Second)
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if pv.Stage != "main" {
		t.Fatalf("stage while waiting: %q", pv.Stage)
	}
	if v := view(t, env); v.Stage != "done" {
		t.Fatalf("stage: %q", v.Stage)
	}
	if len(f.closed) != 1 || f.closed[0] != 34 {
		t.Fatalf("closed issues: %v", f.closed)
	}
}

// No runs within the limit is main-unknown, never done, and the issue stays open.
func TestMainTimeoutIsUnknown(t *testing.T) {
	f := &fakeGH{read: func(int) wf.PRState { return mergedPR() }, main: func(int) wf.MainState { return wf.MainState{SHA: "m1", CI: "none"} }}
	env := newEnv(t, f)
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	v := view(t, env)
	if v.Stage != "main-unknown" || len(v.Reactions) == 0 || len(f.closed) != 0 {
		t.Fatalf("stage=%q reactions=%v closed=%v", v.Stage, v.Reactions, f.closed)
	}
}

// A red main is recorded as main-red and closes nothing.
func TestMainRedIsNotDone(t *testing.T) {
	f := &fakeGH{read: func(int) wf.PRState { return mergedPR() }, main: func(int) wf.MainState { return redMain(mainJob("compile")) }}
	env := newEnv(t, f)
	env.ExecuteWorkflow(PR, prInput())
	if v := view(t, env); v.Stage != "main-red" || len(f.closed) != 0 {
		t.Fatalf("stage=%q closed=%v", v.Stage, f.closed)
	}
}

func blockedPR(n int) wf.PRState {
	st := green("h1")
	st.BlockedAtHead = true
	if n >= 3 {
		st.Merged, st.Open = true, false
	}
	return st
}

// The changes-requested fix run gets the review text in its brief.
func TestChangesRequestedBriefHasReview(t *testing.T) {
	f := &fakeGH{read: blockedPR}
	env := newEnv(t, f)
	env.RegisterActivityWithOptions(func(context.Context, string, int, string) (string, error) {
		return "rename Foo to Bar", nil
	}, activity.RegisterOptions{Name: wf.ActReadReview})
	var brief string
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in RunWFInput) (wf.RunResult, error) {
		if in.Run.Profile == wf.ProfileFix {
			brief = in.Run.Brief
		}
		return wf.RunResult{Launched: true, OK: true}, nil
	})
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(brief, "rename Foo to Bar") {
		t.Fatalf("brief: %q", brief)
	}
}

// A review that cannot be read escalates instead of launching an empty fix.
func TestUnreadableReviewLaunchesNoFix(t *testing.T) {
	for name, fn := range map[string]func(context.Context, string, int, string) (string, error){
		"empty": func(context.Context, string, int, string) (string, error) { return "", nil },
		"error": func(context.Context, string, int, string) (string, error) {
			return "", temporal.NewNonRetryableApplicationError("boom", "x", nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeGH{read: blockedPR}
			env := newEnv(t, f)
			env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: wf.ActReadReview})
			fixes := 0
			env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ any, in RunWFInput) (wf.RunResult, error) {
				fixes++
				return wf.RunResult{Launched: true, OK: true}, nil
			})
			env.ExecuteWorkflow(PR, prInput())
			err := env.GetWorkflowError()
			if err == nil || !strings.Contains(err.Error(), "ReviewUnreadable") || fixes != 0 {
				t.Fatalf("err=%v fixes=%d", err, fixes)
			}
		})
	}
}

// A push to the PR's base runs the local mergeability check and shows its answer; a push to another branch does not.
func TestPushToBaseChecksMergeability(t *testing.T) {
	for _, c := range []struct {
		branch string
		want   int
	}{{"main", 1}, {"other", 0}} {
		t.Run(c.branch, func(t *testing.T) {
			f := &fakeGH{}
			f.read = func(n int) wf.PRState {
				st := green("h1")
				st.CI, st.BaseRef = "pending", "main"
				return st
			}
			env := newEnv(t, f)
			checks := 0
			env.RegisterActivityWithOptions(func(_ context.Context, r wf.MergeCheckRequest) (wf.MergeCheck, error) {
				checks++
				if r.BaseRef != "main" || r.HeadSHA != "h1" {
					t.Errorf("request %+v", r)
				}
				return wf.MergeCheck{Conflict: true, Files: []string{"a.txt"}}, nil
			}, activity.RegisterOptions{Name: wf.ActCheckMergeable})
			var pv PRView
			env.RegisterDelayedCallback(func() {
				env.SignalWorkflow(wf.SigEvent, wf.Event{DeliveryID: "d1", Event: "push", Repo: "o/r", Branch: c.branch})
			}, time.Minute)
			env.RegisterDelayedCallback(func() { pv = view(t, env) }, 2*time.Minute)
			env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 3*time.Minute)
			env.ExecuteWorkflow(PR, prInput())
			if checks != c.want {
				t.Fatalf("checks = %d, want %d", checks, c.want)
			}
			if (pv.Merge != nil) != (c.want == 1) || (c.want == 1 && (!pv.Merge.Conflict || len(pv.Merge.Files) != 1)) {
				t.Fatalf("view merge = %+v", pv.Merge)
			}
		})
	}
}

// The model reviewer's BLOCK is posted as a comment, so GitHub holds no CHANGES_REQUESTED body; the fix brief
// carries the review run's own note instead.
func TestVerdictNoteIsTheFixBrief(t *testing.T) {
	f := &fakeGH{read: func(n int) wf.PRState {
		st := green("h1")
		if n >= 5 {
			st.Merged, st.Open = true, false
		}
		return st
	}}
	env := newEnv(t, f)
	env.RegisterActivityWithOptions(func(context.Context, string, int, string) (string, error) { return "", nil },
		activity.RegisterOptions{Name: wf.ActReadReview})
	env.RegisterActivityWithOptions(func(context.Context, string, int, string, string, string) error { return nil },
		activity.RegisterOptions{Name: wf.ActPostReview})
	var brief string
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in RunWFInput) (wf.RunResult, error) {
		if in.Run.Profile == wf.ProfileFix {
			brief = in.Run.Brief
		}
		return wf.RunResult{Launched: true, OK: true}, nil
	}).After(30 * time.Minute)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow(wf.SigAgent, wf.AgentSignal{Run: view(t, env).Active, Kind: wf.VerdictRequestChanges, Note: "rename Foo to Bar"})
	}, 2*time.Minute)
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(brief, "rename Foo to Bar") {
		t.Fatalf("brief: %q", brief)
	}
}

// reviewEnv is a PR whose review step waits on a run that never ends by itself, with the reconcile activity read
// from rec. Once a review is applied the PR sits in the merge queue a few minutes, then merges.
func reviewEnv(t *testing.T, rec func(n int) wf.ReviewReconcile) (*testsuite.TestWorkflowEnvironment, *fakeGH, *int) {
	f := &fakeGH{read: func(n int) wf.PRState {
		st := green("h1")
		if n >= 3 { // queued for a few minutes, so the workflow outlives the test's late signals
			st.InQueue = true
		}
		if n >= 9 {
			st.Merged, st.Open, st.InQueue = true, false, false
		}
		return st
	}}
	env := newEnv(t, f)
	env.RegisterActivityWithOptions(func(context.Context, string, int, string) (string, error) { return "", nil },
		activity.RegisterOptions{Name: wf.ActReadReview})
	env.RegisterActivityWithOptions(func(context.Context, string, int, string, string, string) error { return nil },
		activity.RegisterOptions{Name: wf.ActPostReview})
	reconciles := 0
	env.RegisterActivityWithOptions(func(context.Context, string, int, string) (wf.ReviewReconcile, error) {
		reconciles++
		return rec(reconciles), nil
	}, activity.RegisterOptions{Name: wf.ActReconcileReview})
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(wf.RunResult{Launched: true, OK: true}, nil).After(10 * time.Hour)
	return env, f, &reconciles
}

func boundedInput() PRInput {
	in := prInput()
	in.T.ReviewWait = 10 * time.Minute
	return in
}

// One review delivered by signal, redelivered, and found by the reconcile advances the PR once.
func TestReviewDeliveredThreeWaysAdvancesOnce(t *testing.T) {
	env, _, reconciles := reviewEnv(t, func(int) wf.ReviewReconcile {
		return wf.ReviewReconcile{Found: true, ReviewID: 9, Verdict: wf.VerdictApprove}
	})
	sig := func() {
		env.SignalWorkflow(wf.SigAgent, wf.AgentSignal{Run: view(t, env).Active, Kind: wf.VerdictApprove, Note: "ok"})
	}
	env.RegisterDelayedCallback(sig, 2*time.Minute) // delivered
	env.RegisterDelayedCallback(sig, 3*time.Minute) // redelivered
	env.RegisterDelayedCallback(sig, 4*time.Minute) // and again
	var pv PRView
	env.RegisterDelayedCallback(func() { pv = view(t, env) }, 5*time.Minute)
	env.ExecuteWorkflow(PR, boundedInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if n := len(pv.Reactions); n != 1 || pv.Runs != 1 || len(pv.Children) != 1 {
		t.Fatalf("expected one advance, reactions=%v runs=%d children=%v", pv.Reactions, pv.Runs, pv.Children)
	}
	if *reconciles != 0 {
		t.Fatalf("the signal arrived before the deadline, reconciles=%d", *reconciles)
	}
}

// A signal that never arrives is recovered by the reconcile at the deadline, and a late signal then changes nothing.
func TestMissedReviewSignalIsReconciled(t *testing.T) {
	env, _, reconciles := reviewEnv(t, func(int) wf.ReviewReconcile {
		return wf.ReviewReconcile{Found: true, ReviewID: 9, Verdict: wf.VerdictApprove}
	})
	var pv PRView
	env.RegisterDelayedCallback(func() { pv = view(t, env) }, 11*time.Minute)
	env.ExecuteWorkflow(PR, boundedInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	if *reconciles != 1 || len(pv.Reactions) != 1 || !strings.Contains(pv.Reactions[0], "ended the review step") {
		t.Fatalf("reconciles=%d reactions=%v", *reconciles, pv.Reactions)
	}
}

// Empty reconciles re-arm with backoff, then escalate with what was seen.
func TestEmptyReconcilesEscalate(t *testing.T) {
	env, _, reconciles := reviewEnv(t, func(int) wf.ReviewReconcile { return wf.ReviewReconcile{Seen: "0 reviews at h1"} })
	var comment string
	comments := 0
	env.RegisterActivityWithOptions(func(_ context.Context, _ string, _ int, body string) error { comment = body; comments++; return nil },
		activity.RegisterOptions{Name: wf.ActComment})
	env.RegisterDelayedCallback(func() { env.CancelWorkflow() }, 5*time.Hour)
	env.ExecuteWorkflow(PR, boundedInput())
	// The stall escalates once and parks; it does not start another review run.
	if *reconciles != maxEmptyReconciles || comments != 1 || !strings.Contains(comment, "0 reviews at h1") {
		t.Fatalf("reconciles=%d comments=%d comment=%q", *reconciles, comments, comment)
	}
}

// A review applied by signal (keyed by run) is found by a later reconcile at the same head, though the
// reconcile knows only the GitHub review id; another head is unaffected.
func TestAppliedAtMatchesSignalKeyedReview(t *testing.T) {
	applied, _ := remember(nil, wf.DedupeKey("review", "run-A", "h1"))
	if !appliedAt(applied, "h1") {
		t.Fatal("a review applied by signal at h1 must be found at h1")
	}
	if appliedAt(applied, "h2") {
		t.Fatal("a review at h1 says nothing about h2")
	}
}
