# CLI reference

Every `collie` command and flag. The binary has two halves: a **service** (started by `up`) and a thin **client** — everything else talks to the service over a Unix socket. Filesystem locations are in [configuration](configuration.md); the vocabulary in the [glossary](glossary.md).

```bash
collie help        # this list, any time (--help and -h work too)
```

## Service lifecycle

### `collie up [-d]`

Starts the service and the embedded web UI HTTP server on `http://0.0.0.0:8765`. The configuration is validated **before** anything spawns — a broken setup fails here with the exact reason, not in a detached child's log.

- without `-d`: runs in the foreground of this terminal, prints `collie ui listening on http://0.0.0.0:8765`; Ctrl+C stops it.
- `-d`: spawns the service detached and returns once the socket and web UI listener answer, printing `collie is up (pid <pid>, socket <socket>)` followed by `collie ui listening on http://0.0.0.0:8765`.

Refuses to start a second instance. On start, interrupted runs are reconciled (see `run_recovered` in the event history).

### `collie down`

SIGTERM via the pid file, waits for the drain (bounded — a coordinator finishing its summary turn can never hold the shutdown hostage), removes the socket.

### `collie reload [--json]`

Reloads `config.yaml`, coordinator `prompt_file` references, and every workflow file under `$XDG_CONFIG_HOME/collie/workflows/` in the running service without restarting it.

- Without `--json`, prints `reloaded config (<N> projects, <M> workflows, max_parallel_runs: <K>)`.
- With `--json`, prints the raw `POST /v1/reload` response.
- Reloading is all-or-nothing: if any file is invalid, the error is reported (`reload failed: <message>`) and the active configuration remains unchanged.

## Runs

### `collie run [-w <workflow>] [--project <name>] [--title <title>] [--json] <task input...>`

Submits a task and returns immediately once the run is created.

| Flag | Meaning |
| --- | --- |
| `-w`, `--workflow <name>` | preselect this workflow: the run is still coordinated; the coordinator skips triage |
| `--project <name>` | run against a registered project other than the one containing the working directory (the longest registered path containing the cwd wins by default) |
| `--title <title>` | override the initial concise task title (when omitted, Collie derives a title and kebab-case slug deterministically from the task input) |
| `--json` | print the raw API response |

The task input is all remaining words, joined with spaces. Submission creates the run `queued` with its worktree pinned to the committed HEAD; the scheduler claims it as capacity allows.

Behavior by invocation:

- **Triage** (no `-w`): no workflow at submission; the coordinator spawns in its Herdr tab, is briefed, and triages among the project's allowlist while `collie run` returns immediately. Step into the session any time with `collie attach <run-id> [--takeover]`.
- **Preselected** (`-w`): the workflow is fixed by the user at submission; the coordinator still spawns and drives every step, but skips triage — `select-workflow` is rejected because a workflow is already selected. A workflow outside the project allowlist may be preselected, with a warning in the submission response.

### `collie ps [--project <name>] [--status <status>] [--json]`

Lists runs in reverse creation order (newest first).

| Flag | Meaning |
| --- | --- |
| `--project <name>` | only show runs for this project |
| `--status <status>` | only show runs in this status (`queued`, `running`, `waiting_for_user`, `succeeded`, `failed`, `cancelled`) |
| `--json` | print the raw API response |

Without `--json`, prints one tab-separated line per run: `<id>\t<status>\t<project>\t<workflow>\t<slug>\t<task.title>` (using `-` when a coordinated run has no workflow selected yet).

### `collie status <run-id> [--json]`

The run header (state, project, workflow, title, slug) and the per-step table (state, error, result summary). Any command accepting `<run-id>` (`status`, `events`, `attach`, `answer`, `message`, `cancel`, `delete`) accepts the full run ID, the task slug (matching the newest run with that slug), or a unique run ID prefix of at least 6 characters.

### `collie events <run-id> [--json]`

The append-only event history — the complete chronological truth: every transition, spawn, triage decision, report, and human answer, plus user messages to the coordinator, with payloads.

### `collie attach <run-id> [--takeover]`

Connects your terminal to the run's coordinator session — the latest coordinator, handoff replacements included (step workers are not attach targets).

- `--takeover` moves the session out of Herdr's window into this terminal.
- Fails cleanly when the run has no attachable session yet.

### `collie answer <run-id> <reply...>`

Delivers your reply to a run in `waiting_for_user`. The reply travels to the coordinator as a new prompt ("The user answered your question: … — Continue the run"), the run returns to `running`, and a `user_answered` event is recorded. Every run is coordinated, so every waiting run can be resumed this way; a run whose coordinator session was never persisted (e.g. interrupted between start and session creation) is rejected.

### `collie message <run-id> <message...>`

Delivers a message to a run's coordinator. For a `running` run it travels to the coordinator session as a new prompt ("The user sent you a message: … — Continue the run"); for a settled run (`succeeded`, `failed`, `cancelled`) the prompt says the run has settled ("The run has settled as … — Answer from what you already know…"), so the coordinator answers from what it knows instead of running commands or editing the worktree. In both cases the run state and step states do not change, and a `user_messaged` event is recorded. `queued` and `waiting_for_user` (use `collie answer`) are rejected with a conflict; a run whose coordinator session was never persisted is rejected as well.

### `collie cancel <run-id>`

Stops a `queued`, `running`, or `waiting_for_user` run. The state change and a `run_cancelled` event are recorded immediately and capacity is freed; a coordinator still mid-turn observes the cancellation when its supervision reloads the run. Worker sessions it spawned stay open in Herdr for you to close deliberately.

### `collie delete <run-id>`

Removes a settled run (`succeeded`, `failed`, or `cancelled`) from the ledger along with its step runs, events, task record, Git worktree and `collie/<run-id>` branch, artifacts directory, and Herdr workspace. Active runs (`queued`, `running`, `waiting_for_user`) are rejected with a conflict — cancel or settle them first.

## Catalog

### `collie projects [--json]`

Registered projects: name, path, worktree mode.

### `collie workflows [--json]`

Available workflows: name and description.

## Coordinator control

```bash
collie coordinator select-workflow --workflow <name> [--title "<concise 3-7 word title>"] [--reason "..."] [--run <id>]
collie coordinator start-step --step <id> --prompt "<briefing>" [--run <id>]
collie coordinator wait-step --step <id> [--run <id>]
collie coordinator report-step --step <id> --status succeeded|failed --summary "..." [--rewind-to <step-id>] [--run <id>]
collie coordinator request-user --question "<what you need>" [--step <id>] [--run <id>]
```

The coordinator session's own vocabulary, one verb per contract operation (see [architecture](architecture.md) for the contract). Every subcommand accepts `--run <run-id>`; it defaults to `$COLLIE_RUN_ID`, which coordinator sessions carry. Passing `--title` to `select-workflow` updates the run's task title and re-derives its slug, recording both in the `workflow_selected` event. `wait-step` is a long poll that blocks until the step's agent settles and prints its state. Reporting `succeeded` with `report-step` closes the step's execution tab when `close_tabs` is enabled. `report-step --status failed --rewind-to <step-id>` rewinds the run to an earlier (or current) step, bounded by that step's `max_attempts` circuit breaker. You normally never type these — but they are the same API, useful for debugging a live run.

## Global flags and conventions

- `help`, `--help`, `-h` print the command list.
- Unknown commands print the error plus a pointer to `collie help`.
- `--json` always means "print the raw API response".
- Exit code 0 on success; errors go to stderr prefixed with `collie:`.
