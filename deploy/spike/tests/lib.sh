# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Shared helpers for the scripted tests. Source me. Native mode (processes) unless SPIKE_MODE=compose.
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
. "$here/../native/env.sh"
export PATH="$SPIKE_STATE_DIR/bin:$PATH"
S=$SPIKE_STATE_DIR; cd "$S" || exit 1; EV=$S/evidence; mkdir -p "$EV"
SVC=$here/../native/services.sh; INFRA=$here/../native/infra.sh
GH=${SPIKE_GH_HELPER:?set SPIKE_GH_HELPER (a script: METHOD PATH [JSONFILE]) in SPIKE_LOCAL_ENV}
LW=$S/bin/loop-worker
out=; verdict=FAIL
begin() { out=$EV/$1.txt; : >"$out"; echo "# $1: $2" >>"$out"; echo "# started $(date -u +%FT%TZ)" >>"$out"; }
log() { echo "$*" | tee -a "$out"; }
check() { # check "what" cmd...
  local what=$1; shift
  if "$@"; then log "ok   $what"; else log "FAIL $what"; return 1; fi
}
finish() { log "# result: $1"; echo "$1"; [ "$1" = PASS ]; }
# restart both services with extra env (KEY=VAL ...)
restart_services() {
  # The settings go to the services AND to the probe client: a workflow carries the timeouts it was started with.
  for kv in "$@"; do export "${kv?}"; done
  "$SVC" kill edge || true; "$SVC" kill worker || true; sleep 1
  env "$@" "$SVC" start edge >/dev/null; env "$@" "$SVC" start worker >/dev/null
  wait_workers 2
}
wait_workers() { for _ in $(seq 60); do [ "$(curl -s 127.0.0.1:8090/workers | grep -c 'spikehost-')" -ge "$1" ] && return 0; sleep 1; done; return 1; }
newbranch() { # newbranch NAME -> creates spike/NAME from main through the App
  local m; m=$(python3 "$GH" GET /repos/$SPIKE_REPO/git/ref/heads/main | python3 -c "import json,sys;print(json.load(sys.stdin)['object']['sha'])")
  echo "{\"ref\":\"refs/heads/spike/$1\",\"sha\":\"$m\"}" >"$S/work/br-$1.json"
  python3 "$GH" POST /repos/$SPIKE_REPO/git/refs "$S/work/br-$1.json" >/dev/null
}
delbranch() { python3 "$GH" DELETE /repos/$SPIKE_REPO/git/refs/heads/spike/$1 >/dev/null 2>&1 || true; }
stepdir() { echo "$S/steps/$1/$(echo "$2" | tr '/:' '__' | sed 's/__/__/g')"; }
wait_file() { for _ in $(seq "${2:-90}"); do [ -e "$1" ] && return 0; sleep 1; done; return 1; }
