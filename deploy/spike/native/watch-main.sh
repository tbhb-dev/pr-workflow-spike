#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Self-deploy: when main moves to a commit whose required `conclusion` check is green, deploy it. Runs outside the
# service, so a broken service cannot stop its own redeploy or rollback. "Main is green" means the merge queue's
# `conclusion` check run on the commit that main now points at (ci.yml has no push trigger; the merge group's commit
# is the one main gets). Stop with `touch $SPIKE_STATE_DIR/deploy/pause` (rollback.sh does this).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
export SPIKE_LOCAL_ENV=${SPIKE_LOCAL_ENV:-}; . "$here/env.sh"; . "$here/cutover.sh"
poll=${SPIKE_WATCH_POLL:-30}
while :; do
  if [ ! -e "$D/pause" ]; then
    sha=$(git ls-remote "https://github.com/$SPIKE_REPO.git" refs/heads/main | cut -f1)
    cur=$(cat "$D/current" 2>/dev/null || true)
    if [ -n "$sha" ] && [ "b-${sha:0:12}" != "$cur" ] && [ "b-${sha:0:12}" != "$(cat "$D/failed" 2>/dev/null || true)" ]; then
      concl=$("$(ls "$S/bin/loop-worker.current" 2>/dev/null || echo "$S/bin/loop-worker")" gh GET "/repos/$SPIKE_REPO/commits/$sha/check-runs" 2>/dev/null |
        python3 -c 'import json,sys;print(next((c["conclusion"] for c in json.load(sys.stdin)["check_runs"] if c["name"]=="conclusion"),""))' 2>/dev/null || true)
      if [ "$concl" = success ]; then
        log "main $sha is green; deploying"
        "$here/deploy.sh" "$sha" || { log "deploy of $sha failed"; echo "b-${sha:0:12}" >"$D/failed"; }
      fi
    fi
  fi
  sleep "$poll"
done
