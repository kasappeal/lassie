# CLI reference

Every `lassie` command and flag. The binary has two halves: a **service** (started by `up`) and a thin **client** — everything else except `doctor` talks to the service over a Unix socket; `doctor` reviews the setup in-process. Filesystem locations are in [configuration](configuration.md); the vocabulary in the [glossary](glossary.md).

```bash
lassie help        # this list, any time (--help and -h work too)
```

## Service lifecycle

### `lassie up [-d]`

Starts the service and the embedded web UI HTTP server on `http://0.0.0.0:8765`. The configuration is validated **before** anything spawns — a broken setup fails here with the exact reason, not in a detached child's log.

- without `-d`: runs in the foreground of this terminal, prints `lassie ui listening on http://0.0.0.0:8765`; Ctrl+C stops it.
- `-d`: spawns the service detached and returns once the socket and web UI listener answer, printing `lassie is up (pid <pid>, socket <socket>)` followed by `lassie ui listening on http://0.0.0.0:8765`.

Refuses to start a second instance. On start, interrupted runs are reconciled: a `running` run with a persisted coordinator session is reattached automatically (`run_reconnected`), and one interrupted before its coordinator session was persisted moves to `waiting_for_user` (`run_recovered`).

### `lassie down`

SIGTERM via the pid file, waits for the drain (bounded — a coordinator finishing its summary turn can never hold the shutdown hostage), removes the socket.

### `lassie reload [--json]`

Reloads `config.yaml`, coordinator `prompt_file` references, and every workflow file under `$XDG_CONFIG_HOME/lassie/workflows/` in the running service without restarting it.

- Without `--json`, prints `reloaded config (<N> projects, <M> workflows, max_parallel_runs: <K>)`.
- With `--json`, prints the raw `POST /v1/reload` response.
- Reloading is all-or-nothing: if any file is invalid, the error is reported (`reload failed: <message>`) and the active configuration remains unchanged.

### `lassie doctor [--json]`

Reviews the whole setup on disk without contacting the service: `config.yaml` (load and validation), coordinator `prompt_file` readability, the workflows directory and every workflow file (including harness references), project allowlists and paths, Git repositories for `worktree: true` projects, configured scripts, executor CLI binaries, `git` when a project may use worktrees, and every referenced harness binary on `PATH`. Each item is a named pass/fail check; every failure is a hard failure.

- Without `--json`, prints one line per check (`ok` or `FAIL`, name, detail) and `<passed> of <total> checks passed` on stdout, even when checks fail.
- With `--json`, prints the report in the `GET /v1/doctor` shape (indented JSON with a trailing newline).
- Exit `0` when every check passes; exit `1` when any check fails, after printing the report (no `lassie:` error line). Usage errors such as `lassie doctor extra` or `lassie doctor --nope` exit `1` with `lassie: usage: lassie doctor [--json]`.
- It runs the checker in-process and opens no socket, so it works with the service down or absent.
- The CLI's `PATH` is the calling shell's `PATH`; a detached service keeps the environment of the shell that ran `lassie up -d`, so the two can disagree. `GET /v1/doctor` shows what the service sees.
- Script checks verify the path exists, is a regular file, and has at least one executable bit (`mode & 0o111`). They do not prove the script can launch (a wrong shebang still passes).
- Every referenced harness profile's `type` binary is checked under every executor, including `fake`; a `fake`-executor setup with a referenced `pi` or `claude` profile still needs that binary on `PATH`.

## Runs

### `lassie run [-w <workflow>] [--project <name>] [--title <title>] [--source <source>] [--file <path>...] [--json] <task input...>`

Submits a task and returns immediately once the run is created.

| Flag | Meaning |
| --- | --- |
| `-w`, `--workflow <name>` | preselect this workflow: the run is still coordinated; the coordinator skips triage |
| `--project <name>` | run against a registered project other than the one containing the working directory (the longest registered path containing the cwd wins by default) |
| `--title <title>` | override the initial concise task title (when omitted, Lassie derives a title and kebab-case slug deterministically from the task input) |
| `--source <source>` | attach an opaque [source](glossary.md) to the run (see below) |
| `--file <path>` | attach a file to the task as an [artifact](glossary.md) (origin `task`); repeat it for several files. The files are uploaded to the service, which keeps a copy, and a missing file fails before anything is submitted |
| `--json` | print the raw API response |

The task input is all remaining words, joined with spaces. Submission creates the run `queued` with its worktree pinned to the committed HEAD; the scheduler claims it as capacity allows.

Behavior by invocation:

- **Triage** (no `-w`): no workflow at submission; the coordinator spawns in its execution terminal (a Herdr tab under `herdr`, a named terminal under `herdr-core`, the `coordinator` tab of the run's Herdr Desktop space under `herdr-app`, or an Orca terminal under `orca`), is briefed, and triages among the project's allowlist while `lassie run` returns immediately. Step into the session any time: under `herdr` use `lassie attach <run-id> [--takeover]`; under `herdr-core` and `herdr-app`, attach the named terminal directly with `hc attach <agent_name>` (the run's `agent_name` metadata). Orca runs have no attachable session. Under `herdr-app`, the run's `workspace_id` metadata is the Herdr Desktop space id (non-empty when the window was reachable; empty when the run proceeded headless).
- **Source**: `--source` is stored with the run as is. Without `--source`, when `$LASSIE_RUN_ID` is set (inside a coordinator session), the new run inherits the source of that run, so follow-up work the coordinator starts reports to the same place; if that run cannot be read, `lassie run` fails instead of dropping the source. `--source ""` submits with no source and skips inheritance.
- **Preselected** (`-w`): the workflow is fixed by the user at submission; the coordinator still spawns and drives every step, but skips triage — `select-workflow` is rejected because a workflow is already selected. A workflow outside the project allowlist may be preselected, with a warning in the submission response.

### `lassie ps [--project <name>] [--status <status>] [--json]`

Lists runs in reverse creation order (newest first).

| Flag | Meaning |
| --- | --- |
| `--project <name>` | only show runs for this project |
| `--status <status>` | only show runs in this status (`queued`, `running`, `waiting_for_user`, `succeeded`, `failed`, `cancelled`) |
| `--json` | print the raw API response |

Without `--json`, prints one tab-separated line per run: `<id>\t<status>\t<project>\t<workflow>\t<slug>\t<task.title>` (using `-` when a coordinated run has no workflow selected yet).

### `lassie status <run-id> [--json]`

The run header (state, project, workflow, title, slug) and the per-step table (state, error, result summary). Any command accepting `<run-id>` (`status`, `events`, `attach`, `answer`, `message`, `cancel`, `delete`) accepts the full run ID, the task slug (matching the newest run with that slug), or a unique run ID prefix of at least 6 characters.

### `lassie events <run-id> [--json]`

The append-only event history — the complete chronological truth: every transition, spawn, triage decision, report, and human answer, plus user messages to the coordinator, with payloads.

### `lassie attach <run-id> [--takeover]`

- Under the `herdr` executor, `lassie attach` connects your terminal to the run's coordinator session — the latest coordinator, handoff replacements included (step workers are not attach targets); `--takeover` moves the session out of Herdr's window into this terminal.
- Under `herdr-core` and `herdr-app`, `lassie attach` runs `hc attach <agent_name>` (the run's persisted `agent_name` metadata) for the coordinator's terminal; `--takeover` is rejected, since `hc` has no equivalent (detach with `ctrl+\`). Under `herdr-app`, `workspace_id` is the run's Herdr Desktop space id when the window was reachable, and the step tab ids are `pane_id.<step>` when resolved.
- Rejected with a clear error for Orca runs: attach is not supported for Orca (open the run's workspace in Orca instead).
- Fails cleanly when the run has no attachable session yet.

### `lassie answer <run-id> <reply...>`

Delivers your reply to a run in `waiting_for_user`. The project's `setup_script` runs again first, restoring what it prepared in case a restart undid it. The reply travels to the coordinator as a new prompt ("The user answered your question: … — Continue the run"), the run returns to `running`, and a `user_answered` event is recorded. Every run is coordinated, so every waiting run can be resumed this way; a run whose coordinator session was never persisted (e.g. interrupted between start and session creation) is rejected. If the persisted session no longer exists in the executor (the coordinator exited, its tab was closed, or the executor was restarted and lost it), the answer fails with a named error saying the session is gone — the coordinator cannot be prompted again, so cancel the run and submit a new one instead of retrying.

### `lassie message <run-id> <message...>`

Delivers a message to a run's coordinator. For a `running` run it travels to the coordinator session as a new prompt ("The user sent you a message: … — Continue the run"); for a settled run (`succeeded`, `failed`, `cancelled`) the prompt says the run has settled ("The run has settled as … — Answer questions about the finished run from what you already know…"): the coordinator answers questions about the finished run from what it knows, the settled worktree must not be edited, and a request for new work is acted on by the coordinator itself — it submits a new run (`lassie run --project …`) and tells you the new run is queued. For a settled run the project's `setup_script` runs again first, restoring what it prepared in case a restart undid it. In both cases the run state and step states do not change, and a `user_messaged` event is recorded. `queued` and `waiting_for_user` (use `lassie answer`) are rejected with a conflict; a run whose coordinator session was never persisted is rejected as well, and so is a run whose persisted session no longer exists in the executor — a named error saying the session is gone, so the run must be cancelled or deleted as its state allows and resubmitted.

### `lassie cancel <run-id>`

Stops a `queued`, `running`, or `waiting_for_user` run. The state change and a `run_cancelled` event are recorded immediately and capacity is freed; a coordinator still mid-turn observes the cancellation when its supervision reloads the run. Worker sessions it spawned stay open in the execution environment (Herdr tabs, herdr-core terminals, herdr-app tabs, or Orca terminals) for you to close deliberately.

### `lassie delete <run-id>`

Removes a settled run (`succeeded`, `failed`, or `cancelled`) from the ledger along with its step runs, events, task record, Git worktree and `lassie/<run-id>` branch, artifacts directory, and execution container — its Herdr workspace under `herdr`, its Herdr Desktop space under `herdr-app`, or under `orca` its worktree's terminals are closed (`herdr-core` has none) — after running the project's `teardown_script` (best-effort). One `run_deleted` event stays in the ledger, so event stream clients learn about the deletion. Active runs (`queued`, `running`, `waiting_for_user`) are rejected with a conflict — cancel or settle them first.

## Catalog

### `lassie projects [--json]`

Registered projects: name, path, worktree mode.

### `lassie workflows [--json]`

Available workflows: names, sorted, one per line.

## Coordinator control

```bash
lassie coordinator select-workflow --workflow <name> [--title "<concise 3-7 word title>"] [--reason "..."] [--run <id>]
lassie coordinator start-step --step <id> --prompt "<briefing>" [--run <id>]
lassie coordinator wait-step --step <id> [--step <id>...] [--run <id>]
lassie coordinator report-step --step <id> --status succeeded|failed --summary "..." [--rewind-to <step-id>] [--run <id>]
lassie coordinator request-user --question "<what you need>" [--step <id>] [--run <id>]
lassie coordinator add-artifact --file <path> [--file <path>...] [--step <id>] [--run <id>]
```

The coordinator session's own vocabulary, one verb per contract operation (see [architecture](architecture.md) for the contract). Every subcommand accepts `--run <run-id>`; it defaults to `$LASSIE_RUN_ID`, which coordinator sessions carry. Passing `--title` to `select-workflow` updates the run's task title and re-derives its slug, recording both in the `workflow_selected` event, and renames the run's workspace (`herdr`) or Herdr Desktop space (`herdr-app`) to match; `select-workflow` prints the selected workflow's steps with their intents as plain text, marking each step of a parallel group with `(parallel group <id>)`. `wait-step` is a long poll that blocks until the step's agent settles and prints its state, then the end of the worker's screen (its final answer) as plain text; for a command step it blocks until the command has finished and prints `succeeded` or `failed`. With several `--step` flags, `wait-step` returns as soon as the first of those steps settles and prints which one; only `wait-step` accepts more than one `--step`. Reporting `succeeded` with `report-step` closes the step's execution tab under the `herdr` executor and, when the step's tab id was resolved and persisted, under `herdr-app` too, when `close_tabs` is enabled (`herdr-core` leaves finished terminals open; `herdr-app` command steps close their tab on exit code `0`). `report-step --status failed --rewind-to <step-id>` rewinds the run to an earlier (or current) step, bounded by that step's `max_attempts` circuit breaker; inside a parallel group only the report of the group's last open step may rewind, and the target is the group or an earlier step. `add-artifact` uploads files as [artifacts](glossary.md) of the step given by `--step` (which must have started) or, without `--step`, of the run, and prints the added artifacts as JSON; it works in any run state. You normally never type these — but they are the same API, useful for debugging a live run.

## Global flags and conventions

- `help`, `--help`, `-h` print the command list.
- Unknown commands print the error plus a pointer to `lassie help`.
- `--json` prints the API response shape; `lassie doctor --json` prints the report in the `GET /v1/doctor` shape, produced locally.
- Exit code 0 on success; errors go to stderr prefixed with `lassie:`. `lassie doctor` exits `1` on failed checks after printing the report, without a `lassie:` error line.
