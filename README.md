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
