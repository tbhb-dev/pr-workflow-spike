<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Policy engine evaluation

Round 9 compares Cedar (`cedar-go`) with OPA/Rego (OPA's Go SDK), both embedded in the Go service with no sidecar, on the same four policies. This page covers the shared contract, the Cedar side (issue #66), the Rego side and the comparison (issue #67). The engines are not wired into any workflow yet.

## Layout

| Path | What |
| --- | --- |
| `factory/loop-worker/internal/policy` | `Kind`, `Decision`, `DecisionLog`, `Engine`, a registry (`Register`, `Engines`), and the Cedar engine. |
| `policy/cedar/` | `schema.cedarschema` and one `.cedar` file per policy. The source of truth. |
| `factory/loop-worker/internal/policy/cedar/` | A package-local copy, embedded with `go:embed`. |
| `policy/rego/` | `authz.rego`, `tier.rego`, `merge.rego`, `rerun.rego`, `rerun_data.json` (the class table) and a `*_test.rego` per policy. The source of truth. |
| `factory/loop-worker/internal/policy/rego/` | A package-local copy, embedded the same way; `TestRegoEmbeddedMatchesRepoPolicies` fails when they differ (`cp policy/rego/* factory/loop-worker/internal/policy/rego/`). |
| `policy/testdata/cases.json` | The shared case table: 90 cases, every kind has at least 16 (allow and deny, edge cases). |

**Embed or read a directory: both, embed is the default.** `go:embed` cannot reach `policy/cedar/` from the `loop-worker` module, so `NewCedar()` embeds a package-local copy and `NewCedarFS(fs.FS)` reads any directory. A service binary with no files beside it is the point of "embedded, no sidecar". The cost is a second copy of five files; `TestEmbeddedMatchesRepoPolicies` fails when they differ, so `cp policy/cedar/* factory/loop-worker/internal/policy/cedar/` after every policy edit. The copy path (`.../policy/cedar/*.cedar`) is also a never-tier-0 path.

`TestCasesAgainstEveryEngine` runs every case against every engine registered with `policy.Register`. The Rego engine registers from its own `init`, so all 90 cases run against both (180 subtests).

## Contract

```go
type Decision struct {
    Allow   bool        // authz/merge: allowed; tier: tier 0; rerun: outcome is "rerun"
    Outcome string      // authz/merge "allow"/"deny"; tier "tier0"/"model_review";
                        // rerun "rerun","fix_run","fix_forward","incident","none"
    Reasons []string    // ids of the policies that decided; "default" when none matched
    Log     DecisionLog // engine, kind, input_hash, outcome, reasons, eval_ns
}
```

`input_hash` is the sha256 of the input's JSON encoding (Go sorts map keys). `eval_ns` excludes hashing. A malformed input (wrong type, negative count, bad `source`) is an error, not a deny. Missing keys are the zero value.

### Inputs

Plain JSON-shaped maps. Numbers may be `float64` or ints.

**authz**: `action` (`report_verdict`, `push`, `read_review`; anything else is denied with reason `unknown_action`), `principal` (SPIFFE ID `spiffe://tbhb.dev/<host>/run/<kind>/<run id>`, kind `build`, `fix` or `review`; anything else is denied with reason `invalid_principal`), `run_pr`, `run_branch`, `run_head_sha` (what the run is bound to), `pr`, `branch`, `head_sha` (what it asks to touch).

Note: `internal/runid` today parses `spiffe://tbhb.dev/<host>/run/<run id>` with no kind segment, and keeps the step in its record. The issue's shape has the kind in the ID, so the policy takes that shape; the caller (or `runid`) has to produce it. That is a wiring question for later.

**tier**: `paths` (list of repo-relative paths), `additions`, `deletions`, `labels`.

**merge**: `head_sha`, `ci_conclusion`, `ci_head_sha`, `maker_run_id`, `maker_model`, `review_verdict`, `review_head_sha`, `review_run_id`, `review_model` (empty when no model review ran), `tier0` (bool), `app_approved_head_sha` (empty when the App has not approved).

**rerun**: `class` (`defect`, `check_gap`, `flake_infra`, `base_drift`, `loop`, `unknown`; any other string is treated as unknown), `source` (`rule` or `model`), `confidence` (0..1, only read for `model`), `prior_attempts` (earlier failures of this job on this commit, the current one not counted), `main_same_class` (same-class failures on main), `on_main`.

Rerun reading, where the issue left room: the second failure of a job and commit is `prior_attempts == 1` (`fix_run`), the third is `prior_attempts >= 2` (`incident`); the "across the day" count is whatever the caller counts into `prior_attempts`. A first-time `base_drift` is `prior_attempts == 0` and `main_same_class == 0`; if main already fails the same way, a rerun cannot help and the outcome is `fix_run`. A model confidence is truncated to four decimals (Cedar's `decimal`), so 0.7999 is below 0.8.

## The Cedar side

- Files: `authz.cedar`, `tier.cedar`, `merge.cedar`, `rerun.cedar`, `schema.cedarschema`. Every policy has an `@id`, which becomes the reason.
- Loading validates each policy against the schema (`x/exp/schema/validate`) and refuses to start on any error.
- Cedar answers permit or deny, so the multi-outcome policies are modelled as one action per outcome (`outcome_rerun`, `outcome_fix_run`, ...). The engine asks all five; none permitted falls back to `incident` (`no_policy_matched`), more than one is an error (the policies must be mutually exclusive).
- Cedar has no quantifiers, so "every path is under `docs/`" cannot be written over a set. The engine asks per path (`path_doc`, `path_never`), aggregates in Go, and puts `all_doc_paths`, `any_never_paths`, `lines` and `needs_model_review` into the context of a final `tier0` request. The path rules themselves stay in Cedar; the aggregation does not. A forbid, `tier-never-0`, wins over the permit.
- Policy size (non-blank, non-comment lines): authz 18, tier 36, merge 13, rerun 50, schema 27. Whole files with header and comments: 24, 49, 18, 64 and 40.

### What cedar-go offers for schema validation and analysis

cedar-go v1.9.4 has the evaluator, JSON and text parsers, and a schema parser/resolver. Its README lists "the schema validator" as not included, but `x/exp/schema/validate` (experimental, no semver promise) validates policies, requests and entities against a schema, with strict and permissive modes. This engine uses the policy validator at load, and the request and entity validators in tests (`TestCasesValidateAgainstSchema` pushes every case through them). It has no SMT-based analysis, no policy comparison, no partial evaluation, no formatter, no templates.

### What the typed schema caught

- `context.class in [...]` was a type error: `in` is entity hierarchy, not set membership; the validator rejected it at load (use `[...].contains(...)`). Without the schema this would have evaluated to an error and a deny at run time.
- `TestSchemaRejectsBadPolicies` shows it also rejects an unknown attribute, a string compared with a `Long`, an unknown action, and a principal type the action does not apply to. A missing `@id` is rejected by the loader, not by Cedar.
- It does not catch logic: the overlap below passed the validator.

Not the schema, but the same test sweep found one real policy bug: `flake_infra` with `prior_attempts == 0` and `main_same_class > 0` matched both `rerun` and `fix_run`. The engine's exclusivity check raised it, and the policy was split. It is now a case in the table.

### Can it prove a change only narrows a permission?

No. cedar-go has no analysis package, so there is no equivalent of the Rust SMT `cedar analyze` comparison. What this does instead is a bounded differential test (`TestNarrowingCheck`): run the old and the new policy set over every case input plus every single-field substitution of a value seen in the same kind, and report any input the new set allows that the old one denied. It shows that tightening `lines <= 40` to `20` is not a widening, that loosening it to `80` is, and that dropping the `fix` kind check in `read_review` is. This is evidence over a finite input set, not a proof; a value outside the table is not tried. A real proof would need the Rust tooling (or the Lean models) run out of process in CI.

## Benchmarks

`go test ./internal/policy -run xxx -bench . -benchmem`, Apple M3 Max, Go 1.27.3, one representative case per kind, `Decide` including hashing, entity construction and, for tier and rerun, the several Cedar requests each needs (tier: 2 per path + 1; rerun: 5):

| Policy | ns/op | B/op | allocs/op |
| --- | --- | --- | --- |
| authz | 4345 | 3801 | 64 |
| tier (2 paths) | 7758 | 5737 | 100 |
| merge | 4624 | 4175 | 74 |
| rerun | 6379 | 4311 | 92 |

## Sample decision logs

authz, `review` run reporting a verdict for its own PR and head:

```json
{
  "allow": true,
  "outcome": "allow",
  "reasons": ["authz-report-verdict"],
  "log": {
    "engine": "cedar",
    "kind": "authz",
    "input_hash": "dcaf5d226be0e392a2572ffc098bf3a62d6767d031692d3a1eb4ea04570d5ce9",
    "outcome": "allow",
    "reasons": ["authz-report-verdict"],
    "eval_ns": 12583
  }
}
```

tier, a change to `policy/cedar/authz.cedar` (never tier 0; three policies decided):

```json
{
  "allow": false,
  "outcome": "model_review",
  "reasons": ["tier-never-policy-dir", "tier-never-policy-files", "tier-never-0"],
  "log": {
    "engine": "cedar",
    "kind": "tier",
    "input_hash": "593143b7a118047f9e4507e49e2164d230d3c5212d021ff81f68163fcac0f60d",
    "outcome": "model_review",
    "reasons": ["tier-never-policy-dir", "tier-never-policy-files", "tier-never-0"],
    "eval_ns": 5709
  }
}
```

merge, green CI and a `GO` from a different run and model:

```json
{
  "allow": true,
  "outcome": "allow",
  "reasons": ["merge-model-review-go"],
  "log": {
    "engine": "cedar",
    "kind": "merge",
    "input_hash": "d5ea8d18c27d4f5e24d62a9c0489f9361643ebf609fdf3134c271a5e67fdd1df",
    "outcome": "allow",
    "reasons": ["merge-model-review-go"],
    "eval_ns": 4541
  }
}
```

rerun, the second `flake_infra` failure of a job on a commit:

```json
{
  "allow": false,
  "outcome": "fix_run",
  "reasons": ["fix-run-repeat"],
  "log": {
    "engine": "cedar",
    "kind": "rerun",
    "input_hash": "0f4fea22c80bace25d43949c074c44e326e99e533abfbb66eb20804efbcdbb45",
    "outcome": "fix_run",
    "reasons": ["fix-run-repeat"],
    "eval_ns": 7375
  }
}
```

(`eval_ns` of the first sample includes cold-start cost; the benchmark table is the steady state.)

## The Rego side

`rego.go` is the engine on `github.com/open-policy-agent/opa/v1/rego` (OPA v1.23.2): one `PreparedEvalQuery` per kind, built at load, evaluated in-process with no server, bundle or sidecar. Policies are in `policy/rego/`, one package per file (`authz`, `tier`, `merge`, `rerun`), compiled with `rego.Strict(true)`.

- The Go side normalizes the input with the same typed reader as Cedar, so every key is present with the zero value when missing, and the same malformed inputs are errors (`TestRegoMalformedInputIsAnError`). `source` and `confidence` are checked in Go for rerun.
- authz, tier and merge each define `decision` (`allow`, `outcome`, `reasons`) in Rego. The SPIFFE check, the unknown-action and invalid-principal denials and the aggregation over paths (`every`) are all in the policy; the Cedar engine does them in Go.
- rerun defines `matches`, a set of `{outcome, id}`; Go reduces it as the Cedar engine does (none is `incident`/`no_policy_matched`, two outcomes is an error). Reasons are the ids of the rules that matched, sorted.
- A policy that does not parse or compile fails the load. There is no type check beyond that: a misspelled `input.additons` is undefined, so the rule silently does not match. `rego.Strict` catches unused variables and imports, not unknown fields. (Rego can take JSON schemas for input, `rego.Schemas`, which this spike did not try.)
- Rego has no `or`: a disjunction is several rules (`doc_path`, `tier-never-policy-dir`) or `some x in [...]`. `any([...])` is deprecated and rejected in strict mode.

### Unit tests in Go

The SDK can run `opa test` style tests: `tester.NewRunner().SetStore(...).Run(ctx, modules)` runs every `test_*` rule in the `*_test.rego` files in-process. `TestRegoUnitTests` does that over the embedded files (20 Rego tests, e.g. `with input as`, `with data.rerun.classes as`); no `opa` binary is needed. The shared case table remains the cross-engine test; the Rego tests cover things Cedar cannot express, like swapping the data document.

### Rerun as data

`rerun_data.json` holds `min_confidence` (0.8) and the table `class -> kind` (`defect`, `check_gap` are `deterministic`; `flake_infra` is `flaky`; `base_drift` is `drift`; `loop`). The policy asks for the kind of a class; a class not in the table is an incident. `TestRegoClassTableIsData` loads a different table and the same policy decides differently, with no policy edit; the Rego test does the same with `with data.rerun.classes as ...`.

Better than Cedar's context attributes? For the table and the threshold, yes: Cedar had the class names and `decimal("0.8")` inline in four policies, so adding a class or moving the threshold is an edit to reviewed policy text, and the confidence had to be converted to a four-digit decimal. With data it is a one-line change in a file that can have its own review rule (and a weaker one than policy). Context attributes are still the right place for facts about this one request (`prior_attempts`, `on_main`), and here Rego reads them from `input` the same way. The cost: the table is outside the policy, so a policy reviewer can no longer see the whole rule in one file, and an unvalidated data document is another place for a typo (a wrong kind string just never matches, which here becomes an incident). The table is also easier to get wrong silently than a Cedar schema, where an unknown attribute fails at load.

### Decision log and what else the engine offers

`Decide` emits the same `DecisionLog` as Cedar (`engine: "rego"`). The extras are in the SDK, not in the shared shape:

- `Rego.Explain(ctx, kind, input)` returns the decision and OPA's evaluation trace (`topdown.NewBufferTracer` + `PrettyTrace`): each rule entered, each expression that failed, with the values bound. For a tier decision it shows `startswith(p, "policy/")` succeeding in `data.tier.never` and `endswith(p, ".md")` failing in `doc_path`. Cedar gives only the ids of the policies that decided. The trace is long (about 150 lines for one path), so it is for debugging a decision, not for every log line.
- OPA's own decision logs (`decision_id`, `path`, `input`, `result`, `metrics`, bundle revision, masking and drop rules) belong to the `sdk` package or the server's decision-log plugin, which this spike does not use, because it brings a runtime with plugins and a lifecycle. Nothing in it is sampled below. The prepared query accepts `rego.EvalMetrics` for per-phase timers if wanted.
- No explain exists for the Cedar side beyond the reasons.

Samples, from the same four case inputs as the Cedar samples (`input_hash` matches except tier, where the Cedar sample used a different path). The first call includes cold start; the latencies are in the table below.

```json
{"allow": true, "outcome": "allow", "reasons": ["authz-report-verdict"],
 "log": {"engine": "rego", "kind": "authz", "input_hash": "dcaf5d226be0e392a2572ffc098bf3a62d6767d031692d3a1eb4ea04570d5ce9",
         "outcome": "allow", "reasons": ["authz-report-verdict"], "eval_ns": 471000}}
{"allow": true, "outcome": "tier0", "reasons": ["tier-0"],
 "log": {"engine": "rego", "kind": "tier", "input_hash": "19475620b95721c5883d8ad84e3ad4ee7fb18d031b6c19e50346521ec81f1c7d",
         "outcome": "tier0", "reasons": ["tier-0"], "eval_ns": 89416}}
{"allow": true, "outcome": "allow", "reasons": ["merge-model-review-go"],
 "log": {"engine": "rego", "kind": "merge", "input_hash": "d5ea8d18c27d4f5e24d62a9c0489f9361643ebf609fdf3134c271a5e67fdd1df",
         "outcome": "allow", "reasons": ["merge-model-review-go"], "eval_ns": 30125}}
{"allow": false, "outcome": "fix_run", "reasons": ["fix-run-repeat"],
 "log": {"engine": "rego", "kind": "rerun", "input_hash": "0f4fea22c80bace25d43949c074c44e326e99e533abfbb66eb20804efbcdbb45",
         "outcome": "fix_run", "reasons": ["fix-run-repeat"], "eval_ns": 24042}}
```

Excerpt of `Explain` for a tier request with `policy/rego/authz.rego`:

```
| | Enter data.tier.tier0
| | | Eval every p in __local48__ { data.tier.doc_path(p) }
| | | | | | Eval startswith(p, "docs/")
| | | | | | Fail startswith(p, "docs/")
| | | | | | Eval endswith(p, ".md")
| | | | | | Fail endswith(p, ".md")
| | Fail data.tier.tier0
| | Enter data.tier.never
| | | Eval startswith(p, "policy/")
| | | Exit data.tier.never
```

## Comparison

**Fit per policy.**

| Policy | Better fit | Why |
| --- | --- | --- |
| authz | Cedar, narrowly | Principal, action and resource is Cedar's native shape, `forbid` over `permit` is built in, and the file is short. Rego needs the SPIFFE parse, the unknown-action and principal denials, and the forbid-over-permit order written by hand in `decision`. |
| tier | Rego | Needs "every path is under docs/" and "any path is never". Rego has `every` and `some`; Cedar cannot quantify, so the per-path facts are asked from Go and aggregated there. |
| merge | Tie | Pure boolean conditions over one record. Cedar's `forbid ... unless` and two `permit` policies read about as well as Rego's `ci_green` plus two `permits`. |
| rerun | Rego | Multi-outcome result, and the class table is data. Cedar needs one action per outcome and an exclusivity check in Go. |

**Schema and analysis versus data flexibility.** Cedar has a typed schema that is checked at load (`context.class in [...]` was caught; see above) and every case is validated against it, but cedar-go has no SMT analysis and no proof that a change only narrows; the substitute is a bounded differential test. Rego has no type check on `input` by default, so a misspelled field is a silent non-match (only the case table catches it), and OPA has no equivalent of Cedar's analysis either; its static checks are the compiler's (arity, unsafe variables, undefined functions) and the optional JSON-schema type check. In exchange Rego takes arbitrary data documents, so the rerun table is data, and partial evaluation exists in the SDK (`rego.PartialResult`; not used). Cedar's structure, with entities and a schema, is the more reviewable guarantee; Rego's is the more flexible.

**Evaluation latency.** `go test ./internal/policy -run xxx -bench BothEngines -benchmem -count=5 -cpu 1`, Apple M3 Max, Go 1.27.3, same inputs as the Cedar table above, median of five. `Decide` including input hashing and normalization. The machine was shared with other sessions while these ran, so the spread between runs was wide (the run-to-run range was up to 4x), and the Cedar numbers are higher than in the first table, which was measured on a quieter machine. Read the ratio, not the absolute numbers.

| Policy | Cedar ns/op | Rego ns/op | Cedar B/op | Rego B/op | Cedar allocs | Rego allocs |
| --- | --- | --- | --- | --- | --- | --- |
| authz | 9234 | 36132 | 3792 | 11568 | 64 | 246 |
| tier (2 paths) | 22550 | 109914 | 5728 | 14444 | 100 | 285 |
| merge | 10520 | 90880 | 4168 | 11697 | 74 | 212 |
| rerun | 28284 | 75626 | 4304 | 10222 | 92 | 183 |

Rego is about 3 to 9 times slower and allocates 2 to 3 times as much per decision. Both are tens of microseconds, far below anything a merge decision or a CI failure triage waits on, so latency is not a deciding factor unless a policy ends up in a per-request hot path.

**Testability.** Both are tested by the shared case table. Cedar adds schema validation of every request and the bounded narrowing check. Rego adds unit tests written in Rego itself (`with input as`, `with data as`), runnable in Go through `tester` with no binary, plus the trace for debugging a failing case. Rego tests can mock data; Cedar tests can only vary inputs.

**Readability and review by an agent.** Non-blank, non-comment lines: Cedar 18 / 36 / 13 / 50 (authz / tier / merge / rerun, plus a 27-line schema); Rego 39 / 69 / 25 / 54 (plus a 12-line data file). The Rego files are about twice as long for authz, tier and merge: the decision assembly, the SPIFFE parsing and the absence of `or` cost lines, and it pays that back in tier and rerun where it does work Cedar leaves to Go (aggregation, outcome selection). A Cedar policy is a flat list of `permit`/`forbid` blocks with fixed head and a `when` that is a boolean expression, which is easy for an agent to review and hard to get structurally wrong; the validator rejects what it cannot read. Rego is a programming language with undefined semantics (an undefined expression silently fails the rule), `else` chains, partial sets and `with`, so an agent reviewing a Rego change has to reason about evaluation, and the "typo is a silent non-match" failure is real. Both leave the contract to the Go caller.

**Decision log.** Both emit the same `DecisionLog` with reasons by policy id. Rego adds `Explain` (full trace) and has OPA's decision-log plugin and metrics available in the SDK; Cedar has nothing beyond the ids of the decisive policies.

**Binary size.** The loop-worker does not import `internal/policy` yet, so growth was measured with a small program that calls `policy.Engines()` (`go build`, unstripped, darwin/arm64). Cedar only: 6,252,690 bytes (6.0 MiB). Cedar and Rego: 32,217,586 bytes (30.7 MiB). So Rego adds about 26.0 MB, roughly 5x. For comparison, the current `loop-worker` binary is 42,269,762 bytes, so wiring in Rego would add about 61% to it and Cedar about 15% (loop-worker already links some shared dependencies, so the real increment is probably smaller). The OPA module also pulls about a dozen modules into `go.mod`/`go.sum` (JWX, gqlparser, logrus, glob and others), which matters for supply-chain review and the Bazel `go_deps` pins; this change did not touch `MODULE.bazel`.

### Recommendation

**Pick one engine for now, and make it Cedar for authz and merge, unless the rerun and tier policies are going to keep growing, in which case use Rego for those and accept a split.** Reasons:

1. authz and merge are the policies where a mistake is a security or integrity failure. Cedar's schema, default deny with forbid-over-permit and small readable files fit them better, and the validator catches the class of typo that Rego does not.
2. tier and rerun are where Cedar strains: no quantifiers (Go does the aggregation, so part of the rule lives outside the policy file) and no multi-outcome result (an exclusivity check in Go). They are also the policies with data-like content (the class table, the threshold, the path lists).
3. The cost of a split is real: two engines to learn, two sets of policy files to review, +26 MB and a larger dependency graph. Latency is not part of the argument; both are fast enough.

So: if the service needs only authz and merge gating, Cedar alone is enough and Rego is not worth 26 MB. If tier and rerun are going to be policy that changes weekly (new classes, new path rules), take the split: Cedar for authz and merge, Rego for tier and rerun, one `policy.Engine` interface, which is already how the code is arranged. If one engine is a hard requirement, Rego is the one that can express all four without Go-side workarounds, at the price of weaker static checks.

## Wiring (issue 68)

`policy.Load` builds the split (Cedar for authz and merge, Rego for tier and rerun) and the service refuses to start if it fails. Every decision is one JSON line on stderr and a `policy.decision` span event. `internal/agentapi` asks authz for a verdict, a push (`fix-pushed`, `ready-for-review`) and a fix run's `next` (read_review); `progress`, `needs-human` and other runs' `next` are not policy actions. The PR workflow asks tier (activity `DecideTier`, then `ApproveTier0` as the auto App, no review run) before launching a review, merge (`DecideMerge`) before `MergePR`, and rerun (`DecideRerun`) for main's failed jobs and for merge-group ejections, each behind `workflow.GetVersion` so old histories replay. `decideMain` stays for those replays and as the test oracle. Known gaps: the service does not record which model a run used, so the merge policy sees fixed maker and reviewer labels; the run's launch head and branch are not in the identity record, so authz reads head and branch from the workflow's state.
