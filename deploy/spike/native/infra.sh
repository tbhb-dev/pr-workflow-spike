#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
#
# Native fallback for deploy/spike/compose.yaml: the same NATS and Temporal, run as plain processes.
# Usage: infra.sh up|down|status   (SPIKE_STATE_DIR names the state folder)
set -euo pipefail
S=${SPIKE_STATE_DIR:?set SPIKE_STATE_DIR}
mkdir -p "$S"/{nats,temporal,logs,run}
cd "$S"  # the mise shims (temporal, nats-server) resolve their version from $S/mise.toml
case "${1:-}" in
up)
  if ! [ -s "$S/run/nats.pid" ] || ! kill -0 "$(cat "$S/run/nats.pid")" 2>/dev/null; then
    nohup nats-server -js -sd "$S/nats" -a 127.0.0.1 -p 4222 >>"$S/logs/nats.log" 2>&1 &
    echo $! >"$S/run/nats.pid"
  fi
  if ! [ -s "$S/run/temporal.pid" ] || ! kill -0 "$(cat "$S/run/temporal.pid")" 2>/dev/null; then
    nohup temporal server start-dev --db-filename "$S/temporal/temporal.db" --ip 127.0.0.1 --port 7233 --ui-port 8233 \
      --log-level warn >>"$S/logs/temporal.log" 2>&1 &
    echo $! >"$S/run/temporal.pid"
  fi
  ;;
down)
  for n in temporal nats; do
    [ -s "$S/run/$n.pid" ] && kill "$(cat "$S/run/$n.pid")" 2>/dev/null || true
    rm -f "$S/run/$n.pid"
  done
  ;;
status)
  for n in nats temporal; do
    if [ -s "$S/run/$n.pid" ] && kill -0 "$(cat "$S/run/$n.pid")" 2>/dev/null; then echo "$n up pid $(cat "$S/run/$n.pid")"; else echo "$n down"; fi
  done
  ;;
*) echo "usage: infra.sh up|down|status" >&2; exit 2 ;;
esac
