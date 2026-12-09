#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# THE ESCAPE HATCH. A merged change broke the service that would fix it? Run this by hand on the host:
#   deploy/spike/native/rollback.sh            # pin the previous build (what `deploy/previous` names) and restart
#   deploy/spike/native/rollback.sh b-0123abcd # pin a named build (ls $SPIKE_STATE_DIR/builds)
# It restarts the edge and worker from that build's binary, makes the build the deployment's current version, and turns
# the broken build into a drainer. It needs only this folder, the binaries in builds/ and the temporal CLI; it does not
# build, fetch, or ask the service. Stop the self-deploy watcher first so it doesn't redeploy the bad main:
#   touch $SPIKE_STATE_DIR/deploy/pause
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
export SPIKE_LOCAL_ENV=${SPIKE_LOCAL_ENV:-}; . "$here/env.sh"; . "$here/cutover.sh"
touch "$D/pause"; log "rollback: self-deploy paused (rm $D/pause to resume)"
target=${1:-$(cat "$D/previous" 2>/dev/null || true)}
[ -n "$target" ] || { echo "no previous build recorded and none named" >&2; exit 1; }
take_lock 60 || { log "could not take the deploy lock"; exit 1; }
cutover "$target"
