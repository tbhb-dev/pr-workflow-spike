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
- UI: <http://127.0.0.1:8090/>, published on the host loopback only and not routed through the tunnel.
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
