<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# pr-workflow-spike

**This is a design spike, not for real use.** It is a public test repository that mirrors the shape of a larger
monorepo (Bazel, a `factory/` module layout, a CI workflow with a merge queue) so a design for running the
pull-request workflow as Temporal workflows can be exercised against real GitHub pull requests, CI, reviews and a
merge queue. Nothing here is a product. Do not depend on it, and do not open pull requests against it.

It is public so that GitHub Actions minutes are free. Everything in it is Apache-2.0 and holds no secrets.

## Layout

| Path | What |
|---|---|
| `factory/slug` | a small Go module with a Bazel library and test |
| `factory/wordcount` | a small Python package with a Bazel library and test |
| `tools/preflight.sh`, `tools/affected-targets.sh` | the fast preflight and the affected-target selection that CI runs |
| `.github/workflows/ci.yml` | CI on `pull_request` and `merge_group`, with one aggregate `conclusion` check |
| `docs/standards` | the few rules the preflight enforces |

CI runs on GitHub-hosted runners only. Never add a self-hosted runner label to a public repository's workflow.

## Rules for this repository

- `main` is protected by a ruleset: a merge queue, the `conclusion` check, and one approving review.
- Branches opened by automation use the `agent/` prefix. The preflight refuses an `agent/` branch that edits
  `.github/`, `tools/` or the Bazel and toolchain pins.
- No hostnames, internal paths, private repository names or tokens belong here. A secret scan and a name check
  run before every push.
