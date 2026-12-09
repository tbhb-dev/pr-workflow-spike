#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Test 6: kill the service mid-stream; JetStream redelivers; no event is missed or applied twice.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
begin t6 "kill the service between routing and ack; JetStream redelivers, nothing missed, nothing doubled"
restart_services SPIKE_HANDLER_DELAY=10s || { finish FAIL; exit 1; }
run=$RANDOM; r=0; sha=$(printf '%040d' "$run")
ids=(t6-$run-a t6-$run-b t6-$run-c t6-$run-d)
for id in "${ids[@]}"; do
  printf '{"ref":"refs/heads/main","after":"%s","repository":{"full_name":"%s"}}' "$sha" "$SPIKE_REPO" >"$S/work/$id.json"
  "$LW" send --event push --id "$id" --file "$S/work/$id.json" | tee -a "$out" >/dev/null
done
"$LW" send --event push --id "${ids[1]}" --file "$S/work/${ids[1]}.json" >/dev/null && log "sent ${ids[1]} a second time (GitHub redelivery): 202/200 expected, JetStream drops it"
check "first event routed" bash -c "for _ in \$(seq 60); do grep -q 'action=.*delivery=${ids[0]}\|delivery=${ids[0]} .*action' '$S/logs/edge.log' && exit 0; sleep 1; done; exit 1" || r=1
"$SVC" kill edge; log "killed the service (SIGKILL) at $(date -u +%T) after routing ${ids[0]}, before its ack"
sleep 2; env SPIKE_HANDLER_DELAY=0s "$SVC" start edge >/dev/null; wait_workers 2
log "service restarted at $(date -u +%T)"
for _ in $(seq 120); do
  n=0; for id in "${ids[@]}"; do [ "$("$LW" applied --delivery "$id" 2>/dev/null | tail -n1)" -ge 1 ] && n=$((n+1)); done
  [ $n = ${#ids[@]} ] && break; sleep 2
done
for id in "${ids[@]}"; do
  c=$("$LW" applied --delivery "$id" | tail -n1); log "applied keys for $id: $c"
  [ "$c" = 1 ] || { log "FAIL $id applied $c times"; r=1; }
done
d=$(grep -h "delivery=${ids[0]}" "$S/logs/edge.log" | grep -o 'deliveries=[0-9]*' | tr '\n' ' '); log "handler runs for ${ids[0]}: $d"
grep -q 'deliveries=2' <<<"$d" && log "ok   ${ids[0]} was redelivered (NumDeliver 2)" || { log "FAIL no redelivery seen for ${ids[0]}"; r=1; }
dup=$(grep -h "delivery=${ids[1]}" "$S/logs/edge.log" | grep -c 'action='); log "handler runs for the duplicate-sent ${ids[1]}: $dup"
[ $r = 0 ] && finish PASS || finish FAIL
