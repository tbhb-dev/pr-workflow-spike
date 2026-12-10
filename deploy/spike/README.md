<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Spike deployment

Spike only. One compose file runs five services from one image: `nats`, `temporal` (dev server),
`edge` (webhook + NATS consumer + worker + UI), `worker` (worker only) and `tunnel` (cloudflared).

## Bring it up

```sh
cd deploy/spike
cp .env.example .env            # fill in every placeholder
set -a; . ./.env; set +a
envsubst '${TUNNEL_ID} ${TUNNEL_HOSTNAME}' < cloudflared/config.yml.tmpl > cloudflared/config.yml
docker compose --env-file .env up --build
```

- Webhook: reachable only through the tunnel, path `/github` on `${TUNNEL_HOSTNAME}`; port 8080 has no host port.
- UI: <http://127.0.0.1:8090/> on the host loopback; also served read-only (GET and HEAD only) on `${TUNNEL_HOSTNAME}` for every path except `/github`.
- Temporal: `127.0.0.1:7233`, UI `http://127.0.0.1:8233/`.
- Check the file without a daemon: `docker compose -f compose.yaml --env-file .env.example config`
  (needs `cloudflared/config.yml` rendered, or the bind mount path is simply not checked).

## Kill tests

```sh
docker compose --env-file .env kill edge      # then: docker compose --env-file .env up -d
docker compose --env-file .env kill worker    # then: up -d
docker compose --env-file .env kill temporal  # then: up -d
docker compose --env-file .env kill nats      # then: up -d
```

Watch `/workers`, `/events` and the Temporal UI while each service is down and after it returns.

## Tunnel cut-over

The host's launchd tunnel connector and the container connector serve the same tunnel. Stop the host
connector only after the container connector is serving `/github` (a test delivery shows as received
on `/deliveries`). Never stop it first.

## Changing workflow code

Workflows in flight replay their history on every worker restart, so workflow code must stay deterministic and a
change must not alter the order of commands (activity, timer, child, signal, side-effect calls) that existing
histories already recorded. CI enforces what it can:

- `workflowcheck` runs over `internal/workflows` and `internal/wf` (job `go`). It flags map iteration, `time.Now`,
  goroutines and the like. Fix a finding; do not add an ignore comment without a reason.
- `TestReplayGoldenHistories` replays every file in `internal/workflows/testdata/histories` against the current
  code. A change that breaks a golden history fails its own PR before merge. Add a history for a new path with
  `deploy/spike/export-history.sh WORKFLOW_ID`, which scrubs the worker's host name.
- Iterate maps in sorted key order wherever the loop body can issue a command.

The rule for a change that alters command order for histories that may still be open: either wrap it in
`workflow.GetVersion` (keep both branches until no old history is open), or ship it as a new build id under worker
versioning so open workflows finish on the old build (see "Build ids and deploy"). Replay tests catch the first
kind of break only for the histories in the repo, so a new kind of workflow path needs a new golden history.

## Bounded waits

Every wait in workflow code has a deadline whose expiry does something. At expiry the workflow runs a reconcile
activity that reads the source of truth. If the source shows the event happened, the workflow proceeds as if the
signal had arrived; if not, it re-arms with doubled length, and after 3 empty reconciles it escalates (a PR comment
saying what was seen). Events carry a dedupe key, `event:sourceID@headSHA` (`wf.DedupeKey`); the workflow keeps the
applied keys and ignores repeats, so a review delivered by signal, redelivered, and found by a reconcile advances the PR once.
`TestEveryWaitHasATimer` fails on a workflow function that waits with no timer; the functions it still lists as
`unbounded` are the gaps below. Deadlines are sized from each wait's expected p95 and set in `config.Timeouts`
(`SPIKE_T_<NAME>`).

| Wait | Signal | Source of truth | Reconcile reader | Deadline |
| --- | --- | --- | --- | --- |
| PR sleeps between reads (CI, queue, fixes) | `event` (webhook delivery) | GitHub PR state, check runs, merge queue | `ReadPR` on every wake | `Reconcile`, 15 min |
| Review step (`runReview`) | `agent` verdict (approve, request-changes) | GitHub reviews at the head SHA | `ReconcileReview` | `ReviewWait`, 30 min, doubled per empty read, 3 reads |
| Run child (`runChild`, `Build`, `Probe`) | none (child result) | Temporal heartbeats of the agent run | none yet (gap) | `RunDeadline`, 90 min, inside the child only |
| Intake admission and build (`Intake`) | `admitted`, `intake_cancel` | GitHub issue labels | none yet (gap) | none yet (gap) |
| Repo router and cap singletons (`Router`, `Cap`) | `event`, `release_slot` | webhook feed; lease table | `Cap` sweep timer; none for `Router` | by design unbounded |

## Build ids and deploy (native stack)

Workers use Temporal worker deployment versioning (SDK `DeploymentOptions`, deployment `spike-loop`, build id
`b-<first 12 of the commit sha>`, set by `SPIKE_BUILD_ID`). Workflows default to **Pinned**: one in flight finishes on the
build it started on, and a new one starts on the deployment's current version. `Cap`, `Admission` and `Router` never
finish, so they are **AutoUpgrade** and move to the current build at their next task. The build id is in the spike UI
(`build …` in the nav bar, `Version` on the Workers page) and, per workflow, in the Temporal UI.

```sh
native/deploy.sh REF                  # build REF, start the edge and worker on it, make it current
native/watch-main.sh                  # self-deploy: when main's `conclusion` check is green on a new main, run deploy.sh
native/rollback.sh [BUILD_ID]         # the escape hatch, below
```

Builds live in `$SPIKE_STATE_DIR/builds/<id>/`; `deploy/current` and `deploy/previous` name the build ids. A deploy
restarts the edge and worker on the new binary and keeps the old binary running worker-only (a *drainer*, pid files
`run/drain-*`) so pinned workflows keep their pollers. Reap a drainer once `temporal worker deployment describe-version`
says the build is `drained`. The first versioned deploy also terminates the cap, admit and repo-router singletons so they
restart on the new build. "Main is green" is the merge queue's `conclusion` check run on the commit main points at, since
`ci.yml` has no `push` trigger.

### Escape hatch: roll back to the previous build

A merged change can break the service that would fix it (the webhook, the worker, the UI). On the host:

```sh
cd deploy/spike && SPIKE_LOCAL_ENV=… native/rollback.sh        # or: native/rollback.sh b-<sha12>
```

It pauses the watcher (`deploy/pause`), restarts the edge and worker from the previous build's binary in `builds/`, makes
that build current, and demotes the broken build to a drainer. It needs only the state folder, the binaries and the
`temporal` CLI. Afterwards: fix main (revert is a human choice), then `rm $SPIKE_STATE_DIR/deploy/pause`. Workflows
pinned to the broken build keep running on its drainer; terminate them by hand if the build is unusable.

## Telemetry (round 8)

A file-backed OpenTelemetry Collector (contrib, pinned 0.166.0) receives OTLP on `127.0.0.1:4317/4318` and writes traces, metrics and logs as JSON lines, rotated (20 MB, 7 days, 10 backups), to `$SPIKE_STATE_DIR/otel/{traces,metrics,logs}/`. No other exporter and nothing beyond localhost. Contract: [telemetry/CONTRACT.md](telemetry/CONTRACT.md).

- Native: `native/otel.sh install|start|stop|status` (the release binary and its checksum come from the collector's GitHub release; `install` is the one network step). Stop with SIGTERM so the batch flushes.
- Compose: the `otelcol` service, named volume `otel-data` (`/data`), ports published on the host loopback only; `edge` and `worker` export to `http://otelcol:4318`. Validated with `docker compose config` only; not brought up.
- Exports carry host-identifying attributes; they never go in the repo.
