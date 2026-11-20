# CLI reference

Every `collie` command and flag. The binary has two halves: a **service** (`serve`, started for you by `up`) and a thin **client** — everything else talks to the service over a Unix socket. Filesystem locations are in [configuration](configuration.md); the vocabulary in the [glossary](glossary.md).

```bash
collie help        # this list, any time (--help and -h work too)
```

## Service lifecycle

### `collie up [-d]`

Starts the service. The configuration is validated **before** anything spawns — a broken setup fails here with the exact reason, not in a detached child's log.

- without `-d`: runs in the foreground of this terminal; Ctrl+C stops it.
- `-d`: spawns the service detached and returns once the socket answers.

Refuses to start a second instance. On start, interrupted runs are reconciled (see `run_recovered` in the event history).

### `collie down`

SIGTERM via the pid file, waits for the drain (bounded — a coordinator finishing its summary turn can never hold the shutdown hostage), removes the socket.

### `collie serve`

Internal: the foreground service process `up` spawns. Not meant to be called directly.

## Runs

### `collie run [-w <workflow>] [--project <name>] [--detach] [--json] <task input...>`

Submits a task and (for coordinated runs) takes the coordinator session over into your terminal.

| Flag | Meaning |
| --- | --- |
| `-w`, `--workflow <name>` | run this workflow directly, step by step, without a coordinator |
| `--project <name>` | run against a registered project other than the one containing the working directory (the longest registered path containing the cwd wins by default) |
| `--detach` | submit and return; the coordinator keeps running in its Herdr tab |
| `--json` | print the raw API response |

The task input is all remaining words, joined with spaces. Submission creates the run `queued` with its worktree pinned to the committed HEAD; the scheduler claims it as capacity allows.

Behavior by invocation:

- **Coordinated** (no `-w`): no workflow at submission; the coordinator spawns, is briefed, and triages among the project's allowlist. The CLI waits for the coordinator session and **takes it over into this terminal** — watch the manager work live; detach any time and the run continues (re-attach with `collie attach`). A workflow outside the project allowlist cannot be triaged; direct runs may still use it with a warning.
- **Direct** (`-w`): the workflow is known immediately; no coordinator. The run executes step by step; each step's agent is prompted directly and its own words become the step summary.

### `collie status <run-id> [--json]`

The run header (state, project, workflow) and the per-step table (state, error, result summary), plus the run's execution metadata (session identifiers, settings).

### `collie events <run-id> [--json]`

The append-only event history — the complete chronological truth: every transition, spawn, triage decision, report, and human answer, with payloads.

### `collie attach <run-id> [--takeover]`

Connects your terminal to the run's current agent session (for coordinated runs: the coordinator, always the latest session after splits).

- `--takeover` moves the session out of Herdr's window into this terminal.
- Fails cleanly when the run has no attachable session yet.

### `collie answer <run-id> <reply...>`

Delivers your reply to a **coordinated** run in `waiting_for_user`. The reply travels to the coordinator as a new prompt ("The user answered your question: … — Continue the run"), the run returns to `running`, and a `user_answered` event is recorded. Direct runs cannot be resumed this way (their executor has returned); the remedy is a new run.

### `collie cancel <run-id>`

Stops a `queued`, `running`, or `waiting_for_user` run. The state change and a `run_cancelled` event are recorded immediately and capacity is freed; a coordinator still mid-turn observes the cancellation when its supervision reloads the run. Worker sessions it spawned stay open in Herdr for you to close deliberately.

## Catalog

### `collie projects [--json]`

Registered projects: name, path, worktree mode.

### `collie workflows [--json]`

Available workflows: name and description.

## Coordinator control

```bash
collie coordinator select-workflow --workflow <name> [--reason "..."] [--run <id>]
collie coordinator start-step --step <id> --prompt "<briefing>" [--run <id>]
collie coordinator wait-step --step <id> [--run <id>]
collie coordinator report-step --step <id> --status succeeded|failed --summary "..." [--run <id>]
collie coordinator request-user --question "<what you need>" [--step <id>] [--run <id>]
```

The coordinator session's own vocabulary, one verb per contract operation (see [architecture](architecture.md) for the contract). Every subcommand accepts `--run <run-id>`; it defaults to `$COLLIE_RUN_ID`, which coordinator sessions carry. `wait-step` is a long poll that blocks until the step's agent settles and prints its state. You normally never type these — but they are the same API, useful for debugging a live run.

## Global flags and conventions

- `help`, `--help`, `-h` print the command list.
- Unknown commands print the error plus a pointer to `collie help`.
- `--json` always means "print the raw API response".
- Exit code 0 on success; errors go to stderr prefixed with `collie:`.
