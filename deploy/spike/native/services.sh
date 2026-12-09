#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Usage: services.sh start|stop|kill NAME   (NAME: edge | worker)   |  services.sh status
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); . "$here/env.sh"
S=$SPIKE_STATE_DIR; BIN=$S/bin/loop-worker; mkdir -p "$S/run" "$S/logs"
args() {
  case $1 in
  edge) echo "--instance edge --host spikehost-a --class default --max-runs 3 --webhook --nats --worker --ui --agent-api --webhook-addr 127.0.0.1:47650 --ui-addr 127.0.0.1:8090" ;;
  worker) echo "--instance worker --host spikehost-b --class default --worker" ;;
  esac
}
alive() { [ -s "$S/run/$1.pid" ] && kill -0 "$(cat "$S/run/$1.pid")" 2>/dev/null; }
case "${1:-}" in
start)
  alive "$2" && { echo "$2 already up"; exit 0; }
  # shellcheck disable=SC2046
  nohup "$BIN" serve $(args "$2") >>"$S/logs/$2.log" 2>&1 &
  echo $! >"$S/run/$2.pid"; echo "$2 up pid $!" ;;
stop) alive "$2" && kill -TERM "$(cat "$S/run/$2.pid")"; rm -f "$S/run/$2.pid" ;;
kill) alive "$2" && kill -KILL "$(cat "$S/run/$2.pid")"; rm -f "$S/run/$2.pid" ;;
status) for n in edge worker; do alive $n && echo "$n up pid $(cat "$S/run/$n.pid")" || echo "$n down"; done ;;
*) echo "usage: services.sh start|stop|kill NAME | status" >&2; exit 2 ;;
esac
