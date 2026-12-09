# SPDX-License-Identifier: Apache-2.0
# Copyright Tony Burns
# Source me. Values here are names of local files and ids that are public on the App's page; no secrets.
# The App key is not on disk: serve reads it from 1Password Connect at startup (SPIKE_APP_OP_REF, set in SPIKE_LOCAL_ENV).
# Names of this machine (agent hosts, a tmux pane) live in a file that is not in the repo: SPIKE_LOCAL_ENV.
[ -n "${SPIKE_LOCAL_ENV:-}" ] && . "$SPIKE_LOCAL_ENV"
export SPIKE_STATE_DIR=${SPIKE_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/pr-workflow-spike}
export SPIKE_WEBHOOK_SECRET_FILE=$SPIKE_STATE_DIR/secrets/webhook.secret
export SPIKE_GITHUB_APP_ID=6137721
export SPIKE_GITHUB_INSTALLATION_ID=190959502
export SPIKE_REPO=tbhb-dev/pr-workflow-spike
export SPIKE_AGENT_HOSTS=${SPIKE_AGENT_HOSTS:?set SPIKE_AGENT_HOSTS (comma-separated Linux agent hosts) in SPIKE_LOCAL_ENV}
export SPIKE_T_CLAIM_STS=${SPIKE_T_CLAIM_STS:-20s}
export SPIKE_T_RAMP=${SPIKE_T_RAMP:-0s}
export SPIKE_T_REFUSAL=${SPIKE_T_REFUSAL:-30s}
export SPIKE_T_HEARTBEAT_TIMEOUT=${SPIKE_T_HEARTBEAT_TIMEOUT:-30s}
export SPIKE_MAX_RUNS=${SPIKE_MAX_RUNS:-2}
export SPIKE_PRESSURE_MAX=${SPIKE_PRESSURE_MAX:-100}
export TEMPORAL_ADDRESS=127.0.0.1:7233
export NATS_URL=nats://127.0.0.1:4222
export TMUX_PANE=${TMUX_PANE:-}
