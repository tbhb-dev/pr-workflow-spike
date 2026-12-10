// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/workflow"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/classify"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/policy"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/triage"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

func mainJob(class classify.Class) wf.MainJob {
	return wf.MainJob{JobClass: wf.JobClass{JobID: 5, Job: "go", Class: string(class), Rerunnable: class.Rerunnable()}, RunID: 9}
}

func redMain(j wf.MainJob) wf.MainState {
	return wf.MainState{SHA: "m1", Prev: "m0", CI: "failure", Jobs: []wf.MainJob{j}}
}

// mergedRun runs the PR workflow to a merge with main's CI given by f.main, and returns what the activities saw.
func mergedRun(t *testing.T, f *fakeGH) (reruns int, comments []string, runs int, pv PRView) {
	t.Helper()
	f.read = func(int) wf.PRState {
		st := green("h1")
		st.Merged, st.Open = true, false
		return st
	}
	env := newEnv(t, f)
	env.RegisterActivityWithOptions(func(context.Context, string, int64) error { reruns++; return nil },
		activity.RegisterOptions{Name: wf.ActRerunCI})
	env.RegisterActivityWithOptions(func(_ context.Context, _ string, _ int, body string) error {
		comments = append(comments, body)
		return nil
	}, activity.RegisterOptions{Name: wf.ActComment})
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(workflow.Context, RunWFInput) (wf.RunResult, error) {
		runs++
		return wf.RunResult{}, nil
	})
	env.ExecuteWorkflow(PR, prInput())
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	return reruns, comments, runs, view(t, env)
}

// An infrastructure red reruns once; a second red on the same commit does not rerun again.
func TestInfraClassRerunsExactlyOnce(t *testing.T) {
	f := &fakeGH{main: func(int) wf.MainState { return redMain(mainJob(classify.RunnerLost)) }}
	reruns, _, runs, pv := mergedRun(t, f)
	if reruns != 1 || f.mn != 2 || runs != 0 {
		t.Fatalf("reruns=%d reads=%d runs=%d", reruns, f.mn, runs)
	}
	if pv.Stage != "main-red" || len(pv.Main) != 2 || pv.Main[0].Decision != "rerun" || pv.Main[0].Class != "runner_lost" || pv.Main[1].Decision != "fix" { // the spent rerun: the policy says fix_run (the old table said none)
		t.Fatalf("stage %q decisions %+v", pv.Stage, pv.Main)
	}
}

func TestInfraRerunThenGreen(t *testing.T) {
	f := &fakeGH{main: func(n int) wf.MainState {
		if n == 1 {
			return redMain(mainJob(classify.Network))
		}
		return wf.MainState{SHA: "m1", CI: "success"}
	}}
	reruns, _, _, pv := mergedRun(t, f)
	if reruns != 1 || pv.Stage != "done" || pv.MainSHA != "m1" {
		t.Fatalf("reruns=%d stage=%q sha=%q", reruns, pv.Stage, pv.MainSHA)
	}
}

func TestDeterministicAndUnknownNeverRerun(t *testing.T) {
	for _, c := range []classify.Class{classify.Compile, classify.Lint, classify.TestAssertion, classify.GeneratedDrift, classify.SizeLimit, classify.Unknown} {
		t.Run(string(c), func(t *testing.T) {
			f := &fakeGH{main: func(int) wf.MainState { return redMain(mainJob(c)) }}
			reruns, _, _, pv := mergedRun(t, f)
			if reruns != 0 || len(pv.Main) != 1 || pv.Main[0].Decision != "fix" || pv.Main[0].Class != string(c) || pv.Stage != "main-red" {
				t.Fatalf("reruns=%d stage=%q decisions %+v", reruns, pv.Stage, pv.Main)
			}
		})
	}
}

// A job whose own history on main shows it flaking is rerun once even when its class is not infrastructure.
func TestFlakyJobRerunsOnce(t *testing.T) {
	j := mainJob(classify.TestAssertion)
	j.Flaky = true
	f := &fakeGH{main: func(int) wf.MainState { return redMain(j) }}
	reruns, _, _, pv := mergedRun(t, f)
	if reruns != 1 || pv.Main[0].Decision != "rerun" || !strings.Contains(pv.Main[0].Reason, "flaking") {
		t.Fatalf("reruns=%d decisions %+v", reruns, pv.Main)
	}
}

// The same job red on the commit before the merge is not the PR's doing: incident comment, no rerun, no fix run.
func TestPrevCommitRedAttachesToIncident(t *testing.T) {
	j := mainJob(classify.Compile)
	j.PrevRed = true
	f := &fakeGH{main: func(int) wf.MainState { return redMain(j) }}
	reruns, comments, runs, pv := mergedRun(t, f)
	if reruns != 0 || runs != 0 || pv.Stage != "main-broken" {
		t.Fatalf("reruns=%d runs=%d stage=%q", reruns, runs, pv.Stage)
	}
	if len(comments) != 1 || !strings.Contains(comments[0], "main-broken") || !strings.Contains(comments[0], "m0") {
		t.Fatalf("comments %q", comments)
	}
	if len(pv.Main) != 1 || pv.Main[0].Decision != "attach" {
		t.Fatalf("decisions %+v", pv.Main)
	}
}

// The old decision function is the oracle: for every class, attribution, flaky history and spent rerun, the
// real rerun policy agrees with it on whether the job is attached, rerun, or left for a fix. (A spent rerun was
// "none" and is now "fix_run"; both mean no rerun and a fix, so they are one bucket here.)
func TestRerunPolicyAgreesWithDecideMain(t *testing.T) {
	pol, err := policy.Load(nil)
	if err != nil {
		t.Fatal(err)
	}
	bucket := func(d string) string {
		if d == "none" {
			return "fix"
		}
		return d
	}
	classes := []classify.Class{classify.RunnerLost, classify.Network, classify.CacheIO, classify.GitHub5xx, classify.Timeout,
		classify.Compile, classify.Lint, classify.TestAssertion, classify.GeneratedDrift, classify.SizeLimit, classify.Unknown}
	for _, c := range classes {
		for _, prevRed := range []bool{false, true} {
			for _, flaky := range []bool{false, true} {
				for _, reran := range []bool{false, true} {
					j := mainJob(c)
					j.PrevRed, j.Flaky = prevRed, flaky
					name := fmt.Sprintf("%s/prevRed=%t/flaky=%t/reran=%t", c, prevRed, flaky, reran)
					want, _ := decideMain(j, reran)
					var got string
					if prevRed {
						got, _ = mainDecision(j, wf.PolicyResult{})
					} else {
						class := string(triage.RerunClassOf(c))
						if flaky {
							class = "flake_infra"
						}
						prior := 0
						if reran {
							prior = 1
						}
						d, err := pol.Decide(context.Background(), policy.KindRerun,
							triage.Result{Class: triage.Class(class), Source: triage.SourceRule, Confidence: 1}.RerunInput(true, prior, 0))
						if err != nil {
							t.Fatal(name, err)
						}
						got, _ = mainDecision(j, wf.PolicyResult{Allow: d.Allow, Outcome: d.Outcome, Reason: "x"})
					}
					if bucket(got) != bucket(want) {
						t.Errorf("%s: policy %q, oracle %q", name, got, want)
					}
				}
			}
		}
	}
}
