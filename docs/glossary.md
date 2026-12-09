<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# Glossary

This glossary defines the key terms used across the project so everyone reads them the same way.

## Queue

A queue is an ordered list of pending work items. Items are added at the
back and taken from the front, so the oldest item is handled first.

## Run

A run is one attempt to process a single work item from start to finish.
Each run has its own inputs and its own outcome, and a failed run does not
change the record of any other run.

## Verdict

A verdict is the final judgment recorded when a run ends. It states
whether the run passed or failed, and it is the value that later steps
read when they decide what to do next.
