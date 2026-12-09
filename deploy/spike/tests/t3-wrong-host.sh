#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Test 3: an activity sent to the "wrong" host. 3a: the design as written. 3b: the branch-keyed rebuild.
set -uo pipefail; . "$(dirname "$0")/lib.sh"
begin t3 "wrong host: lease_expired as designed (3a); workspace rebuilt from the branch (3b)"
restart_services SPIKE_T_RUN_STS=60s || { finish FAIL; exit 1; }
b=t3-$RANDOM; newbranch "$b"; r=0
res=$("$LW" probe --kind wrong-host --key "t3a-$b" --branch "spike/$b" --prefer spikehost-a 2>&1 | tail -n1); log "3a: $res"
check "3a: the run activity on the wrong host failed with lease_expired" grep -q 'lease_expired' <<<"$res" || r=1
p1=$("$LW" probe --key "t3b1-$b" --branch "spike/$b" --prefer spikehost-a --sleep 1s | tail -n1); log "3b step 1 (host a): $p1"
p2=$("$LW" probe --key "t3b2-$b" --branch "spike/$b" --prefer spikehost-b --sleep 1s | tail -n1); log "3b step 2 (host b): $p2"
p3=$("$LW" probe --key "t3b3-$b" --branch "spike/$b" --prefer spikehost-a --sleep 1s | tail -n1); log "3b step 3 (host a again): $p3"
check "3b: host a built the workspace from the branch" grep -q '"Host":"spikehost-a".*"Rebuilt":true' <<<"$p1" || r=1
check "3b: host b rebuilt it from the branch, with no PR open" grep -q '"Host":"spikehost-b".*"Rebuilt":true' <<<"$p2" || r=1
check "3b: host a kept its workspace" grep -q '"Host":"spikehost-a".*"Rebuilt":false' <<<"$p3" || r=1
check "no PR exists for the branch" test "$(python3 "$GH" GET "/repos/$SPIKE_REPO/pulls?state=all&head=${SPIKE_REPO%%/*}:spike/$b" | python3 -c 'import json,sys;print(len(json.load(sys.stdin)))')" = 0 || r=1
delbranch "$b"; [ $r = 0 ] && finish PASS || finish FAIL
