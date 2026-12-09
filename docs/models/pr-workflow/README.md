<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# PR workflow: intake and main step

Property records for the PR workflow spike, in the shape the Go testing standard asks for (`go-testing-001`): each record names its kind, its assumptions, a reachable witness, and the check that can falsify it. The scope is the intake (an issue becomes one Build and one PR), the PR parent (CI, fix, review, merge), and the main step after the merge. The TLA+ model covers all three. The Go tests cover the PR parent only, because the PR parent is the one part of the workflow whose behavior a generated sequence can drive.

## Checks

| Check | What it is | Where |
| --- | --- | --- |
| TLA+ model | `PRWorkflow`, 4 run slots, up to 3 heads, 12 configurations | `specs/tla/`, run by the `//docs/models/pr-workflow:pr_workflow_*_test` targets |
| Generated sequences | `rapid` drives the real PR workflow in the Temporal test environment and compares it with a small Go model after every event (`go-testing-006`) | `factory/loop-worker/internal/workflows/prop_test.go` |
| Replay | The real PR histories in `testdata/histories` replay through the real workflow and through the same model (`go-testing-010`) | `factory/loop-worker/internal/workflows/replay_model_test.go` |

The Go model is `prmodel_test.go`. The comparison harness and the observer interceptor are `observer_test.go`. The workflow has no pure transition function (it is imperative code over activities and child workflows), so the observer reads the state through the workflow's own query handler and records the effects the workflow issues. See `C-standard-applied.md` in the formal-verification evaluation for why.

## Property records

Common assumptions for every record: one issue, one PR, bounded heads and runs as in the configuration named; GitHub reads are atomic; an activity either returns or fails; the run slots are single use.

### P1. One Build and one PR per issue

- Kind: safety.
- Assumptions: two `Ready` deliveries for the same issue may arrive at once; the Build id is `reject-duplicate`.
- Statement: at most one Intake execution reaches a Build per issue (`UniqueIntake`), at most one Build runs (`UniqueBuild`), at most one `pr/<n>` execution is live (`UniquePR`), and at most one PR opens per issue (`OnePRPerIssue`).
- Witness: two `Ready` deliveries both read "no Build" before either starts one. `design_safety.cfg` reaches the state; the seeded runs `bug_race.cfg` and `bug_reuse.cfg` leave it through the forbidden outcome.
- Check: `design_safety` holds. `bug_race` violates `UniqueIntake`. `bug_reuse` violates `UniqueBuild`.
- Not covered by Go tests: the Intake workflow runs against several other workflows and is outside the PR-parent harness.

### P2. A merge needs a verdict of GO from the review bound to the head

- Kind: safety.
- Assumptions: one identity authors and posts, so GitHub never counts the approval (F22); a verdict signal carries the run key of the run that sent it.
- Statement: the workflow issues a merge only after a GO verdict from the run bound to the active review step, judged at the current head (`MergeNeedsGO`). A verdict from another run, or for another head, never counts.
- Witness: a stale review run sends GO while a newer review is active. `bug_f22.cfg` reaches it. In the Go test, the generator sends a verdict that names another run's key (`stale`) and a verdict from the bound run, and the test fails if either kind never occurs in a run.
- Check: `design_safety` and `design_cap_safety` hold. `bug_f22` violates `MergeNeedsGO`. `bug_f22_app` (the one-identity app, no verdict gate) violates `PRTerminates`. In Go, `TestPropPRWorkflowAgreesWithModel`, with `TestCompareDetectsSeededModelBugs` showing that a model that accepts any run's verdict ("verdict-any-run") is told apart from the workflow.

### P3. A fix counts only if the agent launched

- Kind: safety.
- Assumptions: a run can end with `Launched=false` (the agent never started) or with a launch refusal; the fix limit is 2 in the design and 3 in the spike (F16, recorded in `FixLimit`).
- Statement: the fix count equals the number of fix runs that launched (`FixCountsLaunched`), and the limit is reachable (`FixLimitIsReal`, so the check cannot hold because the limit is unreachable).
- Witness: a fix run returns `Launched=false`. `bug_f17.cfg` reaches it. In Go, `an unlaunched run, not a spent round` is a required witness, and the ending `FixLimit` is required too.
- Check: `design_safety` holds. `bug_f17` violates `FixCountsLaunched`. In Go, the comparison covers fixes, reviews, quota events and unlaunched runs in the projected state after every event.

### P4. A terminated run frees its cap reservation and host lease

- Kind: safety, stated as a temporal property ("always: a terminated run holds nothing"), so TLC reports it as a property, not an invariant.
- Assumptions: an operator can terminate up to `MaxTerm` runs; the cap and the lease are separate holders (F24).
- Statement: no terminated run holds a cap reservation or a host lease (`TerminatedFrees`).
- Witness: terminate a run that holds both. `bug_f24.cfg` reaches it.
- Check: `design_cap_safety` holds. `bug_f24` violates `TerminatedFrees` (as a temporal property, exit code 13). Model only: the run child is mocked in the Go tests.

### P5. The PR workflow ends

- Kind: liveness, unbounded.
- Assumptions: weak fairness of every workflow step and of activity completion; a PR that GitHub never merges or closes ends by a limit or a timeout (CI wait, queue wait, fix limit, review limit, base-merge limit).
- Statement: every PR execution reaches `merged` or `failed` (`PRTerminates`).
- Witness: `design_liveness.cfg` reaches both ends. In Go, the required endings are `""` (merged), `FixLimit`, `ReviewLimit`, `CITimeout`, `StuckInQueue` and the launch refusal.
- Check: `design_liveness` holds. `bug_f22_app` violates `PRTerminates`. In Go, a bounded form: the generated sequence's workflow ends, with the terminal error type the model predicts, or the model fails the comparison. The unbounded form is the model's alone (`go-testing-004`).

### P6. The main step does not revert, and reruns only flakes

- Kind: safety (`NoAutoRevert`, `RerunOnlyFlakes`) and liveness (`RedMainResolves`, `RedMainEndsByFix`).
- Assumptions: a failure class is `flake` or `det`; only flake-capable classes may rerun; a red main ends by a merged fix or an incident.
- Statement: no automatic revert occurs; a rerun never targets a deterministic failure; a red main resolves.
- Witness: `design_main.cfg` starts from the just-merged state and reaches a red main. `bug_revert.cfg` and `bug_rerun_all.cfg` reach the forbidden outcomes.
- Check: `design_main` holds (depth 10, 114 distinct states, pinned in `BUILD.bazel`). `bug_revert` violates `NoAutoRevert`. `bug_rerun_all` violates `RerunOnlyFlakes`. The main step is model only: the spike has no workflow for it.

## Seeded configurations

Each seeded bug reproduces its counterexample, as the `pr-loop` model does for `bot_bug` and `no_ack`. The `.cfg` header states the bug and the expected result, and the Bazel test fails when a seeded bug stops producing it.

| Configuration | Bug | Expected |
| --- | --- | --- |
| `bug_f17` | A run that never launched counts as a fix | `FixCountsLaunched` violated |
| `bug_f22` | A verdict counts from any run | `MergeNeedsGO` violated |
| `bug_f22_app` | One identity authors and reviews, so the approval never counts | `PRTerminates` violated |
| `bug_f24` | A terminated run keeps its cap and lease | `TerminatedFrees` violated |
| `bug_race` | Two `Ready` deliveries race between a read and a start | `UniqueIntake` violated |
| `bug_reuse` | The Build id allows duplicates | `UniqueBuild` violated |
| `bug_revert` | The main step reverts automatically | `NoAutoRevert` violated |
| `bug_rerun_all` | The main step reruns every failure class | `RerunOnlyFlakes` violated |

## Limits

- TLA+ checks one issue and one PR within the bounds of each configuration (3 or 4 run slots, 2 or 3 heads). The results hold within those bounds.
- The Go model is a second description of the PR parent written by the same author as the spec. Agreement shows the code matches the model, not that either matches the intent.
- The generated reads are independent samples of PR state, so a sequence can show a PR that GitHub would never show (a head that returns to an earlier value). The comparison still holds for them, because the workflow and the model both see only the reads.
- The replay compares real histories that predate this model. They cover a small part of the model's states: `pr_21` is the one history with agent runs.
- Time is virtual in both tests (the Temporal test environment and the replayer), so the timeouts hold in model time, not wall time.
