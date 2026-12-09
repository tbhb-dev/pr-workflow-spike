#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Build a ref of the spike repo and make it the current worker build. Workflows in flight finish on the build they
# started on (worker deployment versioning, Pinned); new ones start on this build.
# Usage: deploy.sh [--from PATH_OR_URL] [--wait-idle SECONDS] REF      (default source: the public repo's origin)
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
export SPIKE_LOCAL_ENV=${SPIKE_LOCAL_ENV:-}; . "$here/env.sh"; . "$here/cutover.sh"
from=${SPIKE_DEPLOY_REMOTE:-https://github.com/$SPIKE_REPO.git}; idle=600
while [ $# -gt 1 ]; do case $1 in --from) from=$2; shift 2 ;; --wait-idle) idle=$2; shift 2 ;; *) break ;; esac; done
ref=${1:?usage: deploy.sh [--from PATH] [--wait-idle SECONDS] REF}
take_lock 1 || { log "another deploy or rollback is running"; exit 1; }

src=$D/src
[ -d "$src/.git" ] || git clone -q --no-checkout "$from" "$src"
git -C "$src" fetch -q "$from" "$ref"
sha=$(git -C "$src" rev-parse FETCH_HEAD); id=b-${sha:0:12}
git -C "$src" checkout -q --detach "$sha"
log "building $id from $ref"
mkdir -p "$B/$id"
(cd "$src/factory/loop-worker" && go build -o "$B/$id/loop-worker" ./cmd/loop-worker)
(cd "$src/factory/spike-cli" && go build -o "$B/$id/spike" .)
# The binary that predates versioning is kept as build "unversioned" the first time.
[ -x "$B/unversioned/loop-worker" ] || { mkdir -p "$B/unversioned"; cp "$S/bin/loop-worker" "$B/unversioned/loop-worker"; }

# Restarting an instance interrupts its activities (they retry on the drainer); wait for a quiet moment, then go anyway.
end=$((SECONDS+idle)); while [ "$(running_runs)" != 0 ] && [ $SECONDS -lt $end ]; do sleep 10; done
[ "$(running_runs)" = 0 ] || log "agent runs still active after ${idle}s; deploying anyway"
cutover "$id"
ln -sfn "$B/$id/loop-worker" "$S/bin/loop-worker.current"; ln -sfn "$B/$id/spike" "$S/bin/spike.current"
