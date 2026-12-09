// SPDX-License-Identifier: Apache-2.0
// Copyright Tony Burns

package workflows

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/interceptor"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"
	"pgregory.net/rapid"

	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/config"
	"github.com/tbhb-dev/pr-workflow-spike/factory/loop-worker/internal/wf"
)

// Property records: docs/models/pr-workflow/README.md, records PR-1 to PR-6 (go-testing-001). The generated
// sequences below are the checks for PR-1 (merge only after an approval at the head), PR-2 (fixes count launched
// runs), PR-3 (verdicts bind to the review run), PR-4 (the limits end the workflow) and PR-5 (a PR that is merged
// or closed ends the workflow): the production workflow and the Go model must agree on every event.

// propT shortens the CI and queue waits so the timeouts are reachable in a short sequence.
func propT() config.Timeouts {
	t := testT
	t.CIWait, t.InQueue = 5*time.Minute, 5*time.Minute
	return t
}

type runScript struct {
	out     wf.RunResult
	err     bool
	verdict string // "", or the kind an agent reports 2 minutes into a review run
	stale   bool   // the verdict names another run's key
}

type scenario struct {
	reads  []wf.PRState
	runs   []runScript
	refuse []bool // the merge activity refuses (non-retryable) on the nth call
}

func genState() *rapid.Generator[wf.PRState] {
	return rapid.Custom(func(t *rapid.T) wf.PRState {
		st := wf.PRState{Number: 7, Open: true, HeadRef: "agent/x"}
		st.HeadSHA = rapid.SampledFrom([]string{"h1", "h1", "h1", "h2", "h3"}).Draw(t, "head")
		st.CI = rapid.SampledFrom([]string{"none", "pending", "pending", "failure", "failure", "success", "success", "success", "success"}).Draw(t, "ci")
		st.MergeableState = rapid.SampledFrom([]string{"clean", "clean", "clean", "clean", "clean", "clean", "dirty", "behind", "blocked"}).Draw(t, "mergeable")
		st.ApprovedAtHead = rapid.IntRange(0, 9).Draw(t, "approved") < 2
		st.BlockedAtHead = rapid.IntRange(0, 9).Draw(t, "blocked") < 1
		st.InQueue = rapid.IntRange(0, 19).Draw(t, "queue") < 1
		if st.CI == "failure" {
			st.FailedSummary = "bazel: failure"
		}
		return st
	})
}

func genScript() *rapid.Generator[runScript] {
	return rapid.Custom(func(t *rapid.T) runScript {
		var s runScript
		switch rapid.IntRange(0, 19).Draw(t, "kind") {
		case 0, 1:
			s.out = wf.RunResult{Launched: false}
		case 2:
			s.out = wf.RunResult{LaunchError: "request refused"}
		case 3, 4:
			s.out = wf.RunResult{Launched: true, Quota: true}
		case 5:
			s.err = true
		case 6, 7, 8:
			s.out = wf.RunResult{Launched: true, OK: false}
		default:
			s.out = wf.RunResult{Launched: true, OK: true, Ended: true}
		}
		s.verdict = rapid.SampledFrom([]string{"", "", "", wf.VerdictApprove, wf.VerdictApprove, wf.VerdictRequestChanges}).Draw(t, "verdict")
		s.stale = rapid.IntRange(0, 3).Draw(t, "stale") == 0
		return s
	})
}

func genScenario() *rapid.Generator[scenario] {
	return rapid.Custom(func(t *rapid.T) scenario {
		// Half the sequences repeat one state, so a persistent failure or an unmerged green PR can reach the limits.
		var reads []wf.PRState
		if rapid.Bool().Draw(t, "persistent") {
			st := genState().Draw(t, "state")
			reads = make([]wf.PRState, rapid.IntRange(8, 40).Draw(t, "len"))
			for i := range reads {
				reads[i] = st
			}
		} else {
			reads = rapid.SliceOfN(genState(), 1, 30).Draw(t, "reads")
		}
		return scenario{
			reads:  reads,
			runs:   rapid.SliceOfN(genScript(), 1, 12).Draw(t, "runs"),
			refuse: rapid.SliceOfN(rapid.Bool(), 1, 4).Draw(t, "refuse"),
		}
	})
}

// witnesses records which behaviours the generated sequences reached, so a safety check cannot pass without
// ever entering the state it guards (go-testing-002).
var (
	witMu sync.Mutex
	wit   = map[string]int{}
)

func witness(name string) {
	witMu.Lock()
	wit[name]++
	witMu.Unlock()
}

// execute runs the real PR workflow in the test environment against a scenario and returns the observer's log
// and the outcome of each run child, in start order.
func execute(sc scenario) ([]obsItem, func(string) (childOutcome, bool), error) {
	var s testsuite.WorkflowTestSuite
	env := s.NewTestWorkflowEnvironment()
	env.SetTestTimeout(5 * time.Minute)
	rec := &recorder{}
	var mu sync.Mutex
	assigned := map[string]runScript{} // run key -> script
	started := 0
	obs := &observer{rec: rec}
	obs.onChild = func(id string, profile wf.Profile) {
		mu.Lock()
		sc1 := sc.runs[started%len(sc.runs)]
		started++
		assigned[runKey(id)] = sc1
		mu.Unlock()
		if profile == wf.ProfileReview && sc1.verdict != "" {
			run := runKey(id)
			if sc1.stale {
				run += "/stale"
				witness("a verdict signal naming another run's key")
			}
			env.RegisterDelayedCallback(func() {
				env.SignalWorkflow(wf.SigAgent, wf.AgentSignal{Run: run, Kind: sc1.verdict, Note: "n"})
			}, 2*time.Minute)
		}
	}
	env.SetWorkerOptions(worker.Options{Interceptors: []interceptor.WorkerInterceptor{obs}})

	var reads, merges int
	env.RegisterWorkflow(PR)
	env.RegisterWorkflow(Run)
	env.RegisterActivityWithOptions(func(context.Context, string, int) (wf.PRState, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if reads > len(sc.reads) {
			return wf.PRState{Number: 7, Merged: true, HeadSHA: "h1"}, nil
		}
		return sc.reads[reads-1], nil
	}, activity.RegisterOptions{Name: wf.ActReadPR})
	env.RegisterActivityWithOptions(func(context.Context, string, string) error { return nil }, activity.RegisterOptions{Name: wf.ActRecordApply})
	env.RegisterActivityWithOptions(func(context.Context, string, int, string) error { return nil }, activity.RegisterOptions{Name: wf.ActComment})
	env.RegisterActivityWithOptions(func(context.Context, string, int, string, string, string) error { return nil }, activity.RegisterOptions{Name: wf.ActPostReview})
	env.RegisterActivityWithOptions(func(context.Context, string, int, string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		merges++
		if sc.refuse[(merges-1)%len(sc.refuse)] {
			return "", temporal.NewNonRetryableApplicationError("refused", "NonRetryable", errors.New("refused"))
		}
		return "enqueued", nil
	}, activity.RegisterOptions{Name: wf.ActMergePR})
	// The mock has the real child signature; a wrong one makes the env swallow a panic and the mock never runs.
	env.OnWorkflow(Run, mock.Anything, mock.Anything).Return(func(_ workflow.Context, in RunWFInput) (wf.RunResult, error) {
		mu.Lock()
		sc1 := assigned[in.Run.Key]
		mu.Unlock()
		if sc1.err {
			return wf.RunResult{}, errors.New("child failed")
		}
		return sc1.out, nil
	}).After(time.Hour)

	in := prInput()
	in.T = propT()
	env.ExecuteWorkflow(PR, in)
	oracle := func(id string) (childOutcome, bool) {
		mu.Lock()
		defer mu.Unlock()
		sc1, ok := assigned[runKey(id)]
		if !ok {
			return childOutcome{}, false
		}
		res := sc1.out
		return childOutcome{res: res, err: sc1.err}, true
	}
	return rec.log(), oracle, nil
}

// check runs one scenario and returns the first disagreement between the workflow and the model.
func check(sc scenario, seed string) (string, []obsItem) {
	log, oracle, err := execute(sc)
	if err != nil {
		return err.Error(), log
	}
	m := newPRModel(true, propT())
	m.seed = seed
	d := compare(m, log, oracle)
	// compare stops at a quota park, which the model does not follow further: count both kinds.
	if m.unmodeled {
		witness("compared up to a quota park")
	} else {
		witness("compared to the end")
	}
	return d, log
}

func recordWitnesses(log []obsItem) {
	for _, it := range log {
		switch it.kind {
		case "effect":
			switch {
			case strings.HasPrefix(it.effect, "merge:"):
				witness("merge activity issued")
			case strings.HasPrefix(it.effect, "postreview:"):
				witness("a verdict from the bound run ended a review")
			case it.effect == "comment":
				witness("a comment posted")
			}
		case "start":
			witness("run " + runLabelKind(it.id))
		case "end":
			witness("ended " + fmt.Sprintf("%q", it.term))
			if it.view.QuotaEvents > 0 {
				witness("a quota event, not a spent review")
			}
			if it.view.Unlaunched > 0 {
				witness("an unlaunched run, not a spent round")
			}
		case "signal":
			witness("an agent signal arrived")
		}
	}
}

func runLabelKind(id string) string {
	l := runLabel(id)
	for i := range l {
		if l[i] == '/' {
			return l[:i]
		}
	}
	return l
}

// TestPropPRWorkflowAgreesWithModel: the production PR workflow and the Go model agree on the effects and the
// projected state after every event of a generated sequence (go-testing-006, records PR-1 to PR-5).
func TestPropPRWorkflowAgreesWithModel(t *testing.T) {
	witMu.Lock()
	wit = map[string]int{} // each run stands alone, so -count=N cannot borrow another run's witnesses
	witMu.Unlock()
	// A green PR that never gets an approval spends every review round: the generator reaches ReviewLimit
	// rarely, so one fixed sequence guarantees the witness (go-testing-002) and is checked like the rest.
	green1 := wf.PRState{Number: 7, Open: true, HeadSHA: "h1", HeadRef: "agent/x", CI: "success", MergeableState: "clean"}
	fixed := scenario{reads: make([]wf.PRState, 40), runs: []runScript{{out: wf.RunResult{Launched: true, OK: true, Ended: true}}}, refuse: []bool{false}}
	for i := range fixed.reads {
		fixed.reads[i] = green1
	}
	if diff, log := check(fixed, ""); diff != "" {
		t.Fatalf("fixed review-limit sequence: %s", diff)
	} else {
		recordWitnesses(log)
	}
	rapid.Check(t, func(rt *rapid.T) {
		sc := genScenario().Draw(rt, "scenario")
		diff, log := check(sc, "")
		recordWitnesses(log)
		if diff != "" {
			rt.Fatalf("workflow and model disagree: %s", diff)
		}
	})
	// go-testing-002: the generator must have entered the states the properties guard.
	for _, w := range []string{
		"merge activity issued",
		"a verdict from the bound run ended a review",
		"a quota event, not a spent review",
		"an unlaunched run, not a spent round",
		"run base", "run fix", "run review",
		"an agent signal arrived",
		"a verdict signal naming another run's key",
		"compared to the end",
		`ended "FixLimit"`,
		`ended "ReviewLimit"`,
		`ended "CITimeout"`,
		`ended "StuckInQueue"`,
		`ended "` + wf.ErrLaunchRefused + `"`,
		`ended ""`,
	} {
		if wit[w] == 0 {
			t.Errorf("witness never reached by the generator: %s (reached: %v)", w, wit)
		}
	}
}

// TestCompareDetectsSeededModelBugs shows the comparison is not vacuous: a model with one rule broken (F17, F22)
// disagrees with the production workflow on some generated sequence.
func TestCompareDetectsSeededModelBugs(t *testing.T) {
	for _, seed := range []string{"unlaunched-counts", "verdict-any-run"} {
		found := false
		for i := 0; i < 300 && !found; i++ {
			sc := genScenario().Example(i)
			if d, _ := check(sc, seed); d != "" {
				found = true
			}
		}
		if !found {
			t.Errorf("seeded model bug %q was not detected in 300 sequences", seed)
		}
	}
}
