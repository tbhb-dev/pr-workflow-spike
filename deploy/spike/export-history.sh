#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Export one workflow's history as a golden file for the replay test, with the worker's host name scrubbed.
# Usage: export-history.sh WORKFLOW_ID [OUT_NAME]
set -euo pipefail
id=${1:?workflow id}
name=${2:-$(echo "$id" | sed 's#^[a-z]*/tbhb-dev/pr-workflow-spike/##; s#/#_#g; s#^#'"${id%%/*}"'_#')}
out=$(cd "$(dirname "$0")/../.." && pwd)/factory/loop-worker/internal/workflows/testdata/histories/$name.json
temporal workflow show --address "${TEMPORAL_ADDRESS:-127.0.0.1:7233}" -w "$id" --output json |
  sed -E "s/[0-9]+@$(hostname -s)@/spikehost-worker/g; s/$(hostname -s)/spikehost-a/g" > "$out"
echo "wrote $out"
