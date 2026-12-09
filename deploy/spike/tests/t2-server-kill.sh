#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Test 2: kill the dev server; state survives the restart.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
begin t2 "kill the dev server; state survives the restart"
restart_services SPIKE_T_RUN_STS=120s SPIKE_T_HEARTBEAT_TIMEOUT=60s || { finish FAIL; exit 1; }
b=t2-$RANDOM; newbranch "$b"; key=t2-$b
"$LW" probe --key "$key" --branch "spike/$b" --prefer spikehost-a --sleep 45s --wait=false | tee -a "$out"
runid=$(grep -o 'run [0-9a-f-]*' "$out" | tail -n1 | cut -d' ' -f2)
check "step started" wait_file "$S/steps/spikehost-a/$(echo "$key" | tr '/' '_')/pid" 60 || { finish FAIL; exit 1; }
kill -KILL "$(cat "$S/run/temporal.pid")"; rm -f "$S/run/temporal.pid"; log "killed the dev server (SIGKILL) at $(date -u +%T)"
sleep 8; "$INFRA" up; for _ in $(seq 60); do temporal workflow list --limit 1 >/dev/null 2>&1 && break; sleep 1; done
log "server back at $(date -u +%T)"
res=$(timeout 240 "$LW" probe --key "$key" --branch "spike/$b" --prefer spikehost-a --sleep 45s 2>&1 | tail -n1); log "result: $res"
desc=$(temporal workflow describe --workflow-id "probe/$key" 2>&1 | grep -E "RunId|Status" | tr -s ' ' | tr '\n' ' '); log "describe: $desc"
r=0
check "the run finished OK" grep -q '"OK":true' <<<"$res" || r=1
check "same run id as before the kill" grep -q "$runid" <<<"$desc" || r=1
check "workflow Completed" grep -qi completed <<<"$desc" || r=1
delbranch "$b"; [ $r = 0 ] && finish PASS || finish FAIL
