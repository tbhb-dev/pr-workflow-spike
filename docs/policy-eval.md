<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Policy engine evaluation

Round 9 compares Cedar (`cedar-go`) with OPA/Rego (OPA's Go SDK), both embedded in the Go service with no sidecar, on the same four policies. This page covers the shared contract and the Cedar side (issue #66). Rego is part 2, against the same contract and the same case table. The engine is not wired into any workflow yet.

## Layout

| Path | What |
| --- | --- |
| `factory/loop-worker/internal/policy` | `Kind`, `Decision`, `DecisionLog`, `Engine`, a registry (`Register`, `Engines`), and the Cedar engine. |
| `policy/cedar/` | `schema.cedarschema` and one `.cedar` file per policy. The source of truth. |
| `factory/loop-worker/internal/policy/cedar/` | A package-local copy, embedded with `go:embed`. |
| `policy/testdata/cases.json` | The shared case table: 90 cases, every kind has at least 16 (allow and deny, edge cases). |

**Embed or read a directory: both, embed is the default.** `go:embed` cannot reach `policy/cedar/` from the `loop-worker` module, so `NewCedar()` embeds a package-local copy and `NewCedarFS(fs.FS)` reads any directory. A service binary with no files beside it is the point of "embedded, no sidecar". The cost is a second copy of five files; `TestEmbeddedMatchesRepoPolicies` fails when they differ, so `cp policy/cedar/* factory/loop-worker/internal/policy/cedar/` after every policy edit. The copy path (`.../policy/cedar/*.cedar`) is also a never-tier-0 path.

`TestCasesAgainstEveryEngine` runs every case against every engine registered with `policy.Register`. Rego registers from its own `init` in part 2.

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
