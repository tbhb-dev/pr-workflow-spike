<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# FAQ

This FAQ answers common questions about how agents work on branches in this spike.

## Why do agent branches start with `agent/`?

The prefix tells the preflight check that an agent made the branch, so it can apply the stricter rules that agents must follow.

## Which files may an agent edit?

An agent may edit the package named by its issue and nothing else. It never edits the workflow files, the tools, or the Bazel and mise pins.

## Who publishes the branch?

The agent only commits on its branch. The service pushes it and opens the pull request, so the agent never does either.
