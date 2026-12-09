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
