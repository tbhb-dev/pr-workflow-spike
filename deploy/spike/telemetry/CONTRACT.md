<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Telemetry contract (round 8)

OTLP/HTTP to `127.0.0.1:4318` (collector, localhost only). Files land under `$SPIKE_STATE_DIR/otel/`:
`traces/*.jsonl`, `metrics/*.jsonl`, `logs/*.jsonl` (the collector file exporter's OTLP-JSON lines, rotated).
Resource: `service.name=loop-worker`, `service.instance.id=<--instance>`, `spike.build=<build id>`. No host or process detectors.

## Correlation keys (every span and every log record)

`spike.repo`, `spike.issue`, `spike.pr`, `spike.workflow_id`, `spike.run_id`, `spike.head_sha` (empty or 0 when not yet known).

## Lifecycle events (OTel log records, body `lifecycle`, attribute `event.name=lifecycle`)

Attributes: the correlation keys plus `stage`, `at_ms` (workflow.Now, unix ms, from the workflow's own history), `tier`, `kind`.
`stage` is one of: `ready`, `admitted`, `pr_open`, `first_verdict`, `merged`, `main_green`, `done`, `failed`, `fixforward_start`, `fixforward_green`.
`tier` is `model` (every spike PR is model-built; the spike has no tier 0 PR). `kind` is `build` or `main-fix`.

## Metrics (delta temporality, OTLP-JSON)

| name | type | labels |
| --- | --- | --- |
| `spike_stage_seconds` | histogram, unit s, bounds 5 15 30 60 120 300 600 900 1800 3600 7200 | `repo`, `tier`, `kind`, `stage_pair` in `ready_to_pr_open`, `pr_open_to_first_verdict`, `verdict_to_merged`, `merged_to_main_green`, `ready_to_done`, `review_verdict`, `fixforward_to_green` |
| `spike_launch_total` | counter | `repo`, `result` = `started`, `refused`, `failed` |
| `spike_verdict_total` | counter | `repo`, `verdict` = `GO`, `BLOCK`, `none` |
| `spike_duplicate_start_total` | counter | `repo`, `kind` (workflow type). **Not emitted yet**: a repeated start is an idempotent no-op in the router, so the SLI reports "no data" |
| `spike_lease_leak_total` | counter | `repo` (a lease or cap slot freed by the sweep, i.e. leaked) |
| `spike_webhook_total` | counter | `event`, `action` |
| `spike_route_total` | counter | `result` = `started`, `signaled`, `dropped`, `error` |
| `spike_intake_admitted_total` | counter | `repo` |
| `spike_merge_total` | counter | `repo`, `result` = `merged`, `closed` |
| `spike_pr_failed_total` | counter | `repo`, `reason` (the PR workflow's deferred failure path) |
| `spike_main_step_total` | counter | `repo`, `result` = `green`, `red` (stage `main-red` or `main-broken`), `timeout` (not emitted yet), `unknown` |
| `spike_identity_call_total` | counter | `call`, `status` |

Labels never carry an issue or PR number. Temporal SDK metrics (`temporal_*`) come from the SDK's metrics handler.

## Spans

Temporal tracing interceptor: client calls, workflow run, activities, signals, timers. Own spans: `webhook.receive`, `route`, `intake.admit`, `launch`, `agent.api.<call>` (as the run identity), `review.verdict`, `merge`, `main.step`.
Not created yet: `intake.admit`, `review.verdict`, `cli.<cmd>` (spike-cli only forwards `traceparent`), and the `fixforward_*` stages and `fixforward_to_green` (fix-forward is not built).
One trace per event-driven step; agent runs get their own trace linked to the launching step by a span link; `traceparent` goes into the run's env.
