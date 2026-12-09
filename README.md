<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# pr-workflow-spike

**This is a design spike, not for real use.** It is a private test repository that mirrors the shape of the
tbhbdev monorepo so the PR workflow design ("loops as Temporal workflows") can be run against real GitHub
pull requests, CI, reviews and a merge queue. Nothing here is a product. Do not depend on it.

The record of the spike (claims, evidence, findings, how to rerun and tear down) is in the tbhb-dev vault:
`Designs/loops-as-temporal-workflows/spikes/pr-workflow/README.md`.

## Layout

| Path | What |
|---|---|
| `factory/slug` | a small Go module with a Bazel library and test |
| `factory/wordcount` | a small Python package with a Bazel library and test |
| `tools/preflight.sh`, `tools/affected-targets.sh` | the fast preflight and the affected-target selection that CI runs |
| `.github/workflows/ci.yml` | CI on `pull_request` and `merge_group`, with one aggregate `conclusion` check |
| `docs/standards` | the few rules the preflight enforces |

CI runs only on the self-hosted runner that carries both `tbhb-dev-ubuntu-24-amd64` and `tbhb-dev-lab`. It
spends no hosted Actions minutes.

## Keep it free of secrets

The repository is private because it mirrors the monorepo's layout. It holds no real secrets and needs none.

## Status: phase 1 is stopped at a gap (2026-12-09)

The repository exists and `main` holds the Go module, the Python package, the Bazel files and the CI scripts.
Three things are **not** in place, and the PR workflow cannot run until they are:

1. **No ruleset.** The admin route refuses a ruleset with a `merge_queue` rule (`protection_weakening`;
   `safe_ruleset_rule` in `factory/cli/src/tbhbdev/admin/policy/ruleset.py` knows only `deletion`, `non_fast_forward`,
   `required_linear_history`, `required_signatures`, `pull_request` and `required_status_checks`). It also refuses a
   `branch_name_pattern` rule for the `agent/` prefix. The sibling private repo `tbhbdev-private` has no `merge_queue`
   rule either, so a private repo can't have one here: the org is on the Team plan, and GitHub offers merge queues on private org repos only with Enterprise Cloud.
2. **No CI workflow.** The admin App gets 403 `Resource not accessible by integration` on `.github/workflows/ci.yml`
   (no `workflows` permission). The file is ready in the vault spike folder, `pending/ci.yml`.
3. **Actions billing unread.** The admin route refuses billing endpoints (`paid_feature`), so the $0 spending limit
   can't be shown. The workflow therefore runs only on the self-hosted runner labels `tbhb-dev-ubuntu-24-amd64` and `tbhb-dev-lab`.

Details and evidence: the vault's `Designs/loops-as-temporal-workflows/spikes/pr-workflow/README.md`.
