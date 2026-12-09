#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
#
# Native file-backed OpenTelemetry Collector (contrib). Same config as the compose `otelcol` service.
# Usage: otel.sh install|start|stop|status   (SPIKE_STATE_DIR names the state folder; exports land in $SPIKE_STATE_DIR/otel)
set -euo pipefail
S=${SPIKE_STATE_DIR:?set SPIKE_STATE_DIR}
V=${OTELCOL_VERSION:-0.166.0}
here=$(cd "$(dirname "$0")" && pwd)
O=$S/otel; mkdir -p "$O"/{bin,traces,metrics,logs} "$S/run" "$S/logs"
alive() { [ -s "$S/run/otelcol.pid" ] && kill -0 "$(cat "$S/run/otelcol.pid")" 2>/dev/null; }
case "${1:-}" in
install)
  [ -x "$O/bin/otelcol-contrib" ] && { echo "already installed"; exit 0; }
  arch=$(uname -m); [ "$arch" = x86_64 ] && arch=amd64
  os=$(uname -s | tr A-Z a-z); f=otelcol-contrib_${V}_${os}_${arch}.tar.gz
  b=https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v$V
  d=$(mktemp -d); (cd "$d" && curl -fsSL -O "$b/$f" -O "$b/$f.sha256" && echo "$(cut -d' ' -f1 "$f.sha256")  $f" | shasum -a 256 -c - \
    && tar -xzf "$f" -C "$O/bin" otelcol-contrib); rm -rf "$d" ;;
start)
  alive && { echo "otelcol already up"; exit 0; }
  SPIKE_OTEL_DIR=$O nohup "$O/bin/otelcol-contrib" --config "$here/../telemetry/otelcol.yaml" >>"$O/otelcol.log" 2>&1 &
  echo $! >"$S/run/otelcol.pid"; echo "otelcol up pid $!" ;;
stop) alive && kill -TERM "$(cat "$S/run/otelcol.pid")"; rm -f "$S/run/otelcol.pid" ;;  # SIGTERM flushes the batch
status) alive && echo "otelcol up pid $(cat "$S/run/otelcol.pid")" || echo "otelcol down" ;;
*) echo "usage: otel.sh install|start|stop|status" >&2; exit 2 ;;
esac
