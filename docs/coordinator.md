# The coordinator contract

This document defines how a **coordinator** — a coding-agent harness instance
that manages one run — talks to Collie. It is the design artifact for
Milestone 5; the implementation must match it or update it. It intentionally
says nothing about Herdr: everything here is defined against Collie's own
ports, so the execution environment can change under it.

## Roles

```text
Collie        the control plane: state machine, ledger, environment, spawning
Coordinator   one harness instance per run; the engineering manager
Step agent    a harness instance spawned to perform one step's work
User          the developer, via the CLI
```

`collie run "<prompt>"` (no `-w`) creates a run with **no workflow** and
spawns a coordinator. The coordinator selects the workflow (triage), drives
each step, and reports outcomes. `collie run -w <workflow> "<prompt>"` skips
the coordinator and executes the workflow directly (today's path).

## The briefing

When Collie spawns a coordinator it delivers one prompt composed of three
layers:

1. **Protocol** — code-owned, never overridable. The collie CLI commands,
   already written with the concrete binary path and run id, when each is
   legal, the result semantics, and the escalation rule ("when in doubt, ask
   the user; never invent a step outcome").
2. **Run facts** — injected directly into the prompt: task input, project,
   the workflow catalog (id + description), each step's status, intent and
   summary, and the event history. Nothing is fetched through the
   environment: a coordinator pane carries no required env vars.
3. **Persona** — the coordinator prompt: Collie's built-in default (an
   embedded file in `internal/prompts`), or the prompt of the coordinator
   the project references. This layer is fully replaceable; it must not
   restate protocol mechanics (those live in layer 1).

## Socket vocabulary

All calls are HTTP over the Unix socket (`curl --unix-socket …`). Every call
is validated against the state machine and recorded as an event; an illegal
call is a 4xx, never a silent pass. The run stays `running` while the
coordinator works.

The triage catalog (id + description per allowlisted workflow, or every
registered workflow when the project declares no allowlist) ships inside the
briefing prompt; there is no catalog call to make.

### `POST /v1/runs/{id}/workflow` — `{"workflow": "...", "reason": "..."}`

Triage. Legal exactly once per run, only while no workflow is selected.
Validates the workflow exists and is in the project's allowlist. Takes the
immutable workflow snapshot, records `workflow_selected` with the reason,
and moves the run's plan into place. The coordinator may not change it
afterwards — re-triage is a new run.

### `POST /v1/runs/{id}/steps/{step}/start`

Collie prepares the step environment (worktree already exists per run; later:
containers) and spawns the step agent through the executor port. Returns the
session identifiers (agent name, workspace, pane) so the coordinator can
monitor and, if needed, point the user to the pane. Records `step_started`.
Legal only while the run is `running` and the step is `pending`.

Script/command steps (Milestone 6) will run by Collie itself and return their
output instead of a session.

### `GET /v1/runs/{id}/steps/{step}/wait`

Long-poll: blocks until the step's agent settles through the executor port
and returns `{"step": "...", "state": "done|idle|blocked|unknown"}`. This is
how the coordinator monitors a worker without ever touching the execution
environment directly.

### `POST /v1/runs/{id}/steps/{step}/report` — `{"status": "succeeded"|"failed", "summary": "..."}`

The step outcome, judged by the coordinator from the step agent's work.
Collie validates it (step started, run running), persists it as the step's
result artifact (`artifacts/<run-id>/result-<step>.json` — the durable file
contract survives; only the writing moved server-side), records
`step_reported`, and advances the state machine: last step → `succeeded`,
failed → `failed`, otherwise the next step becomes `pending`. The
coordinator does **not** write result files itself.

Step agents never touch the filesystem for results. In direct (non-coordinated)
execution the executor's prompt carries the outcome protocol: the agent ends
its final message with a `COLLIE-RESULT: succeeded|failed` line, the executor
reads the transcript tail through the executor port, validates it, and writes
the result artifact server-side — the durable file contract survives, only the
writing moved off the agent.

A step with `review: true` requires an extra round trip: the coordinator
must first `POST .../review` with its assessment; the run goes to
`waiting_for_user` with the assessment attached, and the user's answer
(see below) completes the report. *(Milestone 6 — listed here so the
vocabulary stays stable.)*

### `POST /v1/runs/{id}/user-request` — `{"question": "...", "step": "..."?}`

The manager-detected `blocked` door: the coordinator read trouble in an
agent's words. The run goes to `waiting_for_user` with a `run_needs_user`
event carrying the question and which door it came from. The other door is
infrastructure-reported (`blocked` agent state from the executor port) and
lands in the same state, tagged differently in the event.

### `POST /v1/runs/{id}/answer` — `{"answer": "..."}`

The user's reply (CLI: `collie answer <run-id> "<answer>"`). Records
`user_answered`, returns the run to `running`, and Collie delivers the
answer to the coordinator as a new prompt through the executor port —
resume is prompt delivery, so the coordinator needs no polling and no
open socket.

## State machine interaction

The coordinator never transitions the run directly; every transition is
Collie validating a legal call. From the coordinator's perspective the run
is a loop:

```text
brief → select workflow → (start step → monitor agent → report) × N → done
                     ↘ user-request → (run waits) → answer resumes
```

## Coordinator failure

- `collie run` takes the coordinator session over into the user's terminal.
  Herdr keeps tracking a taken-over session by name (verified: `agent get`,
  `agent wait`, and the supervision prompt all work while attached, and the
  association survives the attach process dying), so supervision and
  replacement are unaffected. A taken-over root pane counts as occupied:
  replacements open a tab, never a second coordinator.
- The executor port reports the coordinator's agent state. A coordinator
  that dies or goes `unknown` past its timeout is **replaced**: Collie
  spawns a fresh coordinator whose briefing is the same three layers, with
  layer 3 enriched from the ledger (steps done, results reported, last
  events) — handoff from the event log, no memory transfer. Each replacement
  records `coordinator_replaced`.
- After `max_deaths` consecutive dead coordinators (coordinator-level
  setting, inheriting from `defaults.coordinator`), the run goes to
  `waiting_for_user` with the diagnosis. Default N: 2.
- Service restart mid-coordination: reconcile drafts the run the same way
  step runs are reconciled today; the run is `running` with persisted
  coordinator session metadata (under the plain `agent_name` key, so
  `collie attach` reaches the coordinator), so the new service can reattach
  or replace.
- Settlements performed by socket handlers (report on the last step, or a
  reported failure) are already in the ledger when the executor's
  supervision returns; the scheduler reloads the run after `Execute` and
  never settles an already-settled run twice.

## Event vocabulary additions

`coordinator_spawned`, `coordinator_replaced`, `workflow_selected`,
`step_reported`, `user_requested`, `user_answered`. Every socket call above
maps to exactly one event with its payload — the ledger remains the only
complete history.

## Milestone 5 slice

In: briefing (3 layers), briefing/catalog calls, workflow select (triage),
step start/report over the socket, user-request/answer with resume-by-prompt,
coordinator replacement with `max_deaths`, `-w` direct path with the
out-of-allowlist warning.
Out: `review: true` flow, script/command steps, prepare/finalize stages,
container environments, MCP/tools exposure of the protocol.
