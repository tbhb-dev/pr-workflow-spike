<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# pr-workflow-spike

**This is a design spike, not for real use.** It is a public test repository that mirrors the shape of the
tbhbdev monorepo so a pull-request workflow design can be run against real GitHub pull requests, CI, reviews and a
merge queue. Nothing here is a product. Do not depend on it, fork it or send it changes.

## Layout

| Path | What |
|---|---|
| `factory/slug` | a small Go module with a Bazel library and test |
| `factory/wordcount` | a small Python package with a Bazel library and test |
| `tools/preflight.sh`, `tools/affected-targets.sh` | the fast preflight and the affected-target selection that CI runs |
| `.github/workflows/ci.yml` | CI on `pull_request` and `merge_group`, with one aggregate `conclusion` check (not yet added) |
| `docs/standards` | the few rules the preflight enforces |

## Rules on main

A ruleset on `main` has a merge queue, one approving review, merge commits only and the required check
`conclusion` (from GitHub Actions). It has no bypass actors. The workflow that produces `conclusion` must run on both
`pull_request` and `merge_group` and name its aggregate job `conclusion`, or the queue never clears.

## Keep it free of secrets

The repository is public. It holds no secrets and no private content, and needs none. Add none.
