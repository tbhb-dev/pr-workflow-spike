#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Test 4: a host refuses a slot under high pressure; the run falls back to the class queue.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
begin t4 "a host refuses a slot under pressure; the run falls back to the class queue after schedule-to-start"
restart_services SPIKE_T_CLAIM_STS=15s SPIKE_T_RUN_STS=60s || { finish FAIL; exit 1; }
b=t4-$RANDOM; newbranch "$b"; r=0
echo 1000 >"$S/hosts/spikehost-a/pressure-override"; log "pressure override on spikehost-a set to 1000"
sleep 8
log "workers: $(curl -s 127.0.0.1:8090/workers | sed 's/<[^>]*>/ /g' | tr -s ' \n' ' ' | grep -o 'spikehost-a[^s]*' | head -c 300)"
t0=$(date +%s); res=$("$LW" probe --key "t4-$b" --branch "spike/$b" --prefer spikehost-a --sleep 2s | tail -n1); t1=$(date +%s)
log "result after $((t1-t0))s: $res"
rm -f "$S/hosts/spikehost-a/pressure-override"
check "claim went through the class queue" grep -q '"ClaimedBy":"class queue"' <<<"$res" || r=1
check "the other host (spikehost-b) ran it" grep -q '"Host":"spikehost-b"' <<<"$res" || r=1
check "it waited out the schedule-to-start timeout (>=15s)" test $((t1-t0)) -ge 15 || r=1
delbranch "$b"; [ $r = 0 ] && finish PASS || finish FAIL
