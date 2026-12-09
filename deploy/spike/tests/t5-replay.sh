#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Test 5: replay is deterministic across a worker restart.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
begin t5 "replay is deterministic across a worker restart"
restart_services SPIKE_T_RUN_STS=120s SPIKE_T_HEARTBEAT_TIMEOUT=60s || { finish FAIL; exit 1; }
b=t5-$RANDOM; newbranch "$b"; key=t5-$b; r=0
"$LW" probe --key "$key" --branch "spike/$b" --prefer spikehost-a --sleep 30s --wait=false | tee -a "$out"
check "step started" wait_file "$S/steps/spikehost-a/$(echo "$key" | tr '/' '_')/pid" 60 || { finish FAIL; exit 1; }
"$SVC" stop edge; "$SVC" stop worker; sleep 2; log "both services stopped mid-run"
"$SVC" start edge >/dev/null; "$SVC" start worker >/dev/null; wait_workers 2; log "both services restarted"
res=$(timeout 240 "$LW" probe --key "$key" --branch "spike/$b" --prefer spikehost-a --sleep 30s 2>&1 | tail -n1); log "result: $res"
check "run finished OK after the restart" grep -q '"OK":true' <<<"$res" || r=1
for id in "probe/$key" "run/$key" ; do
  o=$("$LW" replay --id "$id" 2>&1 | tail -n1); log "$o"
  check "replay of $id matches its history" grep -q 'replay ok' <<<"$o" || r=1
done
for id in $(temporal workflow list --query 'WorkflowType="PR" OR WorkflowType="Build"' --limit 20 -o json 2>/dev/null | python3 -c 'import json,sys
d=json.load(sys.stdin)
for w in d if isinstance(d,list) else []: print(w["execution"]["workflowId"] if "execution" in w else w.get("workflowId",""))' | head -n 5); do
  o=$("$LW" replay --id "$id" 2>&1 | tail -n1); log "$o"; grep -q 'replay ok' <<<"$o" || r=1
done
delbranch "$b"; [ $r = 0 ] && finish PASS || finish FAIL
