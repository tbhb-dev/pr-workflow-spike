#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Test 1: kill a worker mid-activity; the workflow resumes on the other worker.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
begin t1 "kill a worker mid-activity; the workflow resumes on the other worker"
restart_services SPIKE_T_RUN_STS=25s SPIKE_T_HEARTBEAT_TIMEOUT=15s SPIKE_T_CLAIM_STS=15s || { log "services did not start"; finish FAIL; exit 1; }
b=t1-$RANDOM; newbranch "$b"; key=t1-$b
"$LW" probe --key "$key" --branch "spike/$b" --prefer spikehost-b --sleep 40s --wait=false | tee -a "$out"
pidfile="$S/steps/spikehost-b/$(echo "$key" | tr '/' '_')/pid"
check "step started on spikehost-b" wait_file "$pidfile" 60 || { finish FAIL; exit 1; }
"$SVC" kill worker; log "killed worker (spikehost-b) at $(date -u +%T) while its step ran"
res=$(timeout 240 "$LW" probe --key "$key" --branch "spike/$b" --prefer spikehost-b --sleep 40s 2>&1 | tail -n1); log "result: $res"
r=0
check "run finished OK" grep -q '"OK":true' <<<"$res" || r=1
check "finished on spikehost-a (the other worker)" grep -q '"Host":"spikehost-a"' <<<"$res" || r=1
check "host loss was recorded" grep -q '"HostLosses":[1-9]' <<<"$res" || r=1
"$SVC" start worker >/dev/null; delbranch "$b"
[ $r = 0 ] && finish PASS || finish FAIL
