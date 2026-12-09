# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns

# Print the test targets that a change can affect, one per line, or the word ALL.
# Usage: tools/affected-targets.sh BASE_SHA
set -euo pipefail
base=${1:?base sha}
all=0
pkgs=()
while IFS= read -r f; do
  case $f in
    MODULE.bazel|.bazelrc|.bazelversion|go.work|BUILD.bazel|.github/*|tools/*|mise.toml) all=1; break ;;
  esac
  d=$(dirname "$f")
  while [[ $d != . && ! -f $d/BUILD.bazel ]]; do d=$(dirname "$d"); done
  if [[ $d == . ]]; then continue; fi
  pkgs+=("//$d:all")
done < <(git diff --name-only "$base" HEAD)

if ((all)); then echo ALL; exit 0; fi
((${#pkgs[@]})) || exit 0
set_expr=$(printf '%s ' "${pkgs[@]}")
bazelisk query --output=label "kind('.*_test', rdeps(//..., set($set_expr)))" 2>/dev/null | sort -u
