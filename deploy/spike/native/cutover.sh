#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Shared by deploy.sh and rollback.sh; source it, do not run it. Needs env.sh sourced (SPIKE_STATE_DIR) and the
# `temporal` CLI. A build lives in $S/builds/<build id>/{loop-worker,spike}. The edge (webhook, NATS, UI, agent API,
# worker for the first host) and the worker (second host) run as the current build; the processes of the build they
# replace keep polling, worker-only ("drainers"), so workflows pinned to that build finish on it.
S=$SPIKE_STATE_DIR; D=$S/deploy; B=$S/builds
DEPLOYMENT=${SPIKE_DEPLOYMENT:-spike-loop}
TADDR=${TEMPORAL_ADDRESS:-127.0.0.1:7233}
mkdir -p "$D" "$B" "$S/run" "$S/logs"

tcli() { (cd "$S" && temporal --address "$TADDR" "$@"); }  # the mise shim resolves its version from $S/mise.toml
# take_lock WAIT_SECONDS: mkdir is the portable lock (no flock on macOS); a stale lock names a dead pid and is stolen.
take_lock() {
  for _ in $(seq "$1"); do
    if mkdir "$D/lock.d" 2>/dev/null; then echo $$ >"$D/lock.d/pid"; trap 'rm -rf "$D/lock.d"' EXIT; return 0; fi
    kill -0 "$(cat "$D/lock.d/pid" 2>/dev/null || echo 0)" 2>/dev/null || rm -rf "$D/lock.d"
    sleep 1
  done
  return 1
}
log() { echo "$(date -u +%FT%TZ) deploy: $*" | tee -a "$S/logs/deploy.log"; }
alive_pid() { [ -s "$1" ] && kill -0 "$(cat "$1")" 2>/dev/null; }
stop_pid() { # file: TERM, then KILL after 20 s
  alive_pid "$1" || { rm -f "$1"; return 0; }
  local p; p=$(cat "$1"); kill -TERM "$p" 2>/dev/null || true
  for _ in $(seq 40); do kill -0 "$p" 2>/dev/null || break; sleep 0.5; done
  kill -KILL "$p" 2>/dev/null || true; rm -f "$1"
}
bin_of() { # build id -> binary ("" or "unversioned" is the binary that predates versioning)
  if [ -z "$1" ] || [ "$1" = unversioned ]; then echo "$S/builds/unversioned/loop-worker"; else echo "$B/$1/loop-worker"; fi
}
inst_args() { # instance -> serve arguments (the same as services.sh)
  case $1 in
  edge) echo "--instance edge --host spikehost-a --class default --max-runs 3 --webhook --nats --worker --ui --agent-api --webhook-addr 127.0.0.1:47650 --ui-addr 127.0.0.1:8090" ;;
  worker) echo "--instance worker --host spikehost-b --class default --worker" ;;
  esac
}
start_full() { # instance build-id
  local id=$2 bid=$2; [ "$id" = unversioned ] && bid=""
  # shellcheck disable=SC2046
  SPIKE_BUILD_ID=$bid nohup "$(bin_of "$id")" serve $(inst_args "$1") >>"$S/logs/$1.log" 2>&1 &
  echo $! >"$S/run/$1.pid"; log "started $1 on build $id pid $!"
}
start_drainer() { # instance build-id: worker-only, same host, so pinned workflows keep their pollers
  local inst=$1 id=$2 bid=$2; [ "$id" = unversioned ] && bid=""
  local host; host=$(inst_args "$inst" | sed -E 's/.*--host ([^ ]+).*/\1/')
  SPIKE_BUILD_ID=$bid nohup "$(bin_of "$id")" serve --instance "drain-$inst-$id" --host "$host" --class default --worker \
    >>"$S/logs/drain-$inst-$id.log" 2>&1 &
  echo $! >"$S/run/drain-$inst-$id.pid"; log "drainer for $inst on build $id pid $!"
}
wait_pollers() { # build id: the main workflow task queue lists pollers for it (unversioned workers have no version to describe)
  [ "$1" = unversioned ] && { sleep 5; return 0; }
  for _ in $(seq 40); do
    tcli worker deployment describe-version --deployment-name "$DEPLOYMENT" --build-id "$1" 2>/dev/null | grep -qE '^[[:space:]]+loops[[:space:]]+workflow' && return 0
    sleep 1
  done
  return 1
}
running_runs() { tcli workflow list --query 'ExecutionStatus="Running" AND WorkflowId STARTS_WITH "run/"' 2>/dev/null | tail -n +2 | grep -c . || true; }

# cutover NEW_ID: make NEW_ID the current build. Used for a deploy and, with the previous id, for a rollback.
cutover() {
  local new=$1 old; old=$(cat "$D/current" 2>/dev/null || echo unversioned)
  [ -x "$(bin_of "$new")" ] || { log "no binary for build $new"; return 1; }
  # A drainer already running for NEW (a rollback target) is replaced by the full instances below.
  for i in edge worker; do stop_pid "$S/run/drain-$i-$new.pid"; done
  if [ "$old" = "$new" ]; then log "build $new is already current; restarting"; fi
  for i in edge worker; do
    if [ "$old" != "$new" ] && alive_pid "$S/run/$i.pid"; then
      # worker-only copy of the old build takes over its pinned work; the edge's listeners (ports) are freed first
      stop_pid "$S/run/$i.pid"; start_drainer "$i" "$old"
    else stop_pid "$S/run/$i.pid"; fi
    start_full "$i" "$new"
  done
  if ! wait_pollers "$new"; then
    log "build $new never registered pollers; restoring $old (nothing was made current)"
    for i in edge worker; do stop_pid "$S/run/$i.pid"; stop_pid "$S/run/drain-$i-$old.pid"; start_full "$i" "$old"; done
    return 1
  fi
  # "unversioned" is not a build id: going back to the pre-versioning binary sets the deployment's current to unversioned.
  local target=(--build-id "$new"); [ "$new" = unversioned ] && target=(--unversioned)
  tcli worker deployment set-current-version --deployment-name "$DEPLOYMENT" "${target[@]}" --yes >>"$S/logs/deploy.log" 2>&1 ||
    { log "set-current-version $new failed: $new is running as edge and worker, $old is a drainer, deploy/current still says $old; rerun rollback.sh or deploy.sh"; return 1; }
  [ "$old" != "$new" ] && echo "$old" >"$D/previous"
  echo "$new" >"$D/current"
  log "current build is now $new (previous $old)"
  if [ "$old" = unversioned ]; then
    # Singletons that started unversioned would stay on the pre-versioning binary; they restart on demand
    # (signal-with-start / ensure) on the new build, as at the round 6 deploy.
    for w in "cap/$SPIKE_REPO" "admit/$SPIKE_REPO" "repo/$SPIKE_REPO"; do
      tcli workflow terminate -w "$w" --reason "first versioned deploy: restart on build $new" >/dev/null 2>&1 || true
    done
    log "terminated the unversioned singletons (cap, admit, repo router); they restart on demand"
  fi
}
