<!-- SPDX-License-Identifier: Apache-2.0 -->
<!-- Copyright Tony Burns -->

# spike

`spike` is the command an agent run calls to report to the loop-worker service and to ask it what comes
next. It speaks HTTP to the service's agent API and nothing else; it never talks to GitHub.

## Commands

```text
spike progress MSG
spike signal ready-for-review|fix-pushed|needs-human [--note TEXT]
spike verdict approve|request-changes --note TEXT
spike next
```

Each write prints `ok`. `spike next` prints one line: what the PR workflow expects of this run now.
A failure prints one line, `error: <code>: <message>`, on stderr. Exit status: 0 success, 1 any other
failure (including usage), 4 missing credentials or a refused token.

## Environment

| Variable | Meaning |
| --- | --- |
| `SPIKE_SERVICE_URL` | Base URL of the agent API, for example `http://127.0.0.1:8091`. |
| `SPIKE_RUN_TOKEN` | Bearer token for this run. |
| `SPIKE_RUN_KEY` | The run key, `<owner>/<repo>/<pr>/<kind>/<n>`. Sent as `X-Spike-Run-Key`. |

## The service side (`factory/loop-worker`)

`loop-worker serve --agent-api [--agent-api-addr 127.0.0.1:8091]` mounts `/agent/v1/*` on its own
listener. It is never on the webhook port, and the listener refuses a non-loopback address.
It needs `SPIKE_AGENT_TOKEN_KEY_FILE`.

| Route | Signal kind sent |
| --- | --- |
| `POST /agent/v1/progress` `{message}` | `progress` |
| `POST /agent/v1/signal` `{kind, note}` | `ready-for-review`, `fix-pushed`, `needs-human` |
| `POST /agent/v1/verdict` `{kind, note}` | `approve`, `request-changes` |
| `GET /agent/v1/next` | none; queries the workflow |

Every write does two things: it signals the PR workflow `pr/<owner>/<repo>/<pr>` (signal name `agent`,
payload `wf.AgentSignal`), and it publishes the same payload on core NATS subject `spike.agent.<kind>`.
The signal is the record: if the NATS publish fails, the call still succeeds and the reply says
`"published": false`. A run key with no PR in it (a build run) gets 422, because there is no PR workflow yet.

The PR workflow only records the last 20 reports in its `state` query; they do not change its control
flow. Waking the workflow on `fix-pushed` or `verdict` is the obvious next step and is not done here.
`next` reads the existing `state` query and maps the stage to a sentence; no new query was added.
The signal handler is behind `workflow.GetVersion`, so histories recorded before it replay.

## Token scope

The token is `hex(HMAC-SHA256(key, run key))`, where `key` is the content of `SPIKE_AGENT_TOKEN_KEY_FILE`
(surrounding whitespace trimmed). The service recomputes it from the run key in the request header and
compares in constant time. A token therefore works for exactly one run key: it names the PR workflow the
run may signal, and a token for run A is refused (401) for run B. The test
`TestScopingAndRouting` in `internal/agentapi` proves this on every route.
Tokens do not expire; they are good for as long as the key is. Rotating the key revokes all of them.
Whoever launches a run mints its token with the key and hands it to the run with `SPIKE_RUN_KEY`.

## Open question: no route from a remote run to the API

Agent runs are launched on remote Linux hosts. The agent API binds loopback on the service's machine, and
only `/github` may use the tunnel. **So no route exists for a remote run to reach the API.** Nothing in
this change adds one. A run on a remote host that calls `spike` gets `error: unreachable`.

Options:

1. **Launcher-side relay.** A small relay on the host that launched the run listens on that host's
   loopback and forwards `/agent/v1/*` to the service over the channel the launcher already uses to
   reach the service. The run's `SPIKE_SERVICE_URL` points at the relay. Tokens pass through
   unchanged, so scoping is still enforced by the service.
2. **A second tunnel path.** Expose `/agent/v1` through the tunnel beside `/github`. This is the
   least code, and the largest change to what the tunnel is trusted with: the API becomes reachable from
   the internet, and the only barrier is the per-run token. It also contradicts the rule that only
   `/github` uses the tunnel.
3. **Signal file.** The CLI writes each report to a file in the run's workspace and the launcher, which
   already watches the run, forwards it. No network from the run, but `next` cannot be answered
   (it needs a reply), and it adds a spool, ordering and de-duplication to the launcher.

**Recommendation: option 1.** It keeps the tunnel unchanged, keeps the API on loopback, keeps the CLI
speaking plain HTTP, and supports `next` because the relay returns the reply. The launcher already holds a
path to the service, so the relay adds a forwarder, not a new trust relationship. Choose option 3 only if
the answer to `next` is not needed on the host; reject option 2.
