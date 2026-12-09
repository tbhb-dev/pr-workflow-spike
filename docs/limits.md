<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Limits

This page describes the run timeout and the concurrency cap that apply to
the spike's continuous integration.

## Run timeout

Every job in the CI workflow has a timeout. The preflight job and the last
job are each stopped after 5 minutes. The Bazel job is stopped after 20
minutes. A job that runs past its limit is cancelled and counts as failed.

Individual tests have their own timeouts too. Bazel allows a short test 60
seconds, a moderate test 300 seconds, a long test 900 seconds and an eternal
test 3600 seconds.

## Concurrency cap

The workflow allows one run at a time for each workflow, event type and
git ref. A new run in the same group waits for the current one. For pull
request events, a newer run cancels the one in progress, so only the latest
push to a branch is tested. For other events, runs are never cancelled.
