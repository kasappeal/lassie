# The collie CLI

The `collie` binary has two halves: a **service** (`serve`, `up`, `down`) that
owns all state, and a **thin client** (`projects`, `workflows`, `run`,
`status`, `events`, `attach`) that talks to it over a Unix socket. The service
is the only process that touches the database, spawns agents, or writes
artifacts; the client only sends requests and prints answers.

## Filesystem locations

Everything derives from the standard XDG directories (see
[configuration](configuration.md) for the config files themselves):

| Content                  | Location                                      |
| ------------------------ | --------------------------------------------- |
| Main configuration       | `$XDG_CONFIG_HOME/collie/config.yaml`         |
| Workflow definitions     | `$XDG_CONFIG_HOME/collie/workflows/<name>.yaml` |
| Database (runs, events)  | `$XDG_DATA_HOME/collie/collie.db`             |
| Run artifacts (results)  | `$XDG_DATA_HOME/collie/artifacts/<run-id>/`   |
| Run worktrees            | `$XDG_DATA_HOME/collie/worktrees/<run-id>/`   |
| Service log              | `$XDG_DATA_HOME/collie/collie.log`            |
| Socket                   | `$XDG_RUNTIME_DIR/collie/collie.sock`         |
| PID file                 | `$XDG_RUNTIME_DIR/collie/collie.pid`          |

On a normal desktop these are `~/.config`, `~/.local/share`, and `/run/user/<uid>`.
Every path changes when you redirect the XDG variables, which is how you get a
completely separate Collie installation for testing.

## Service lifecycle

```bash
collie up          # start the service in the foreground (Ctrl+C stops it)
collie up -d       # start it in the background; exits once the socket answers
collie down        # SIGTERM via the pid file, waits for the drain to finish
```

- `up` refuses to start a second instance (`collie is already running`).
- A clean shutdown waits for in-flight work; runs mid-step settle into a
  well-defined state and are reconciled on the next start (a run that was
  `running` when the service died becomes `waiting_for_user` with a
  `run_recovered` event, never silently lost).
- Logs go to the log file above, both in foreground and background mode.

## Driving runs

```bash
cd /path/to/registered/project
collie run quick-fix "Fix the validation error in the sidebar"
collie status <run-id>
collie events <run-id>
collie attach <run-id> [--takeover]
```

### `collie run <workflow> [task input...]`

Submits a run. Flags:

- `--project <name>` — run against a registered project other than the one
  containing the current directory. By default Collie infers the project from
  the working directory (longest matching registered path wins).
- `--json` — print the raw API response.

The task input is all remaining words joined with spaces and becomes the run's
input, rendered into every step prompt that references `{{ task.input }}`.
Submission validates the project and workflow and creates the run in state
`queued`; the scheduler claims it as capacity allows (`limits.max_parallel_runs`).

### Run states

```text
queued ─▶ running ─▶ succeeded
                 └─▶ failed            (infrastructure errors only)
                 └─▶ waiting_for_user ─▶ running (after resolution, future) 
                     │
                     └─▶ failed / cancelled
```

- `waiting_for_user` is the designed destination for anything ambiguous: the
  agent is blocked, its session is gone, or no valid structured result was
  produced. It never times out into a guess. Use `collie events <run-id>` to
  see the `run_needs_user` reason.
- **Currently there is no command to move a `waiting_for_user` run forward** —
  it stays there until it is resolved by hand or the workflow is re-run. This
  is the main known gap in the client surface.

### `collie attach <run-id>`

Connects your terminal to the run's agent session through Herdr
(`herdr agent attach <agent-name>`). Requires the run's metadata to contain a
session (i.e. `executor: herdr` and a started agent).

- `--takeover` moves the session out of Herdr's window into the calling
  terminal.
- Fails cleanly when the run has no attachable session yet.

### `collie status <run-id>` and `collie events <run-id>`

`status` prints the run header (state, project, workflow) and a per-step table
(step id, state, error or result summary). `events` prints the append-only
event history — the complete, chronological truth of what happened. Both
accept `--json` for the raw API payload.

### `collie projects` and `collie workflows`

List the registered projects (name, path) and the available workflows (name,
description). Both accept `--json`.

## HTTP API (over the Unix socket)

The client above is a thin wrapper; the same API is scriptable:

```bash
curl --unix-socket "$XDG_RUNTIME_DIR/collie/collie.sock" http://localhost/v1/runs
```

```text
GET  /v1/health            service liveness
GET  /v1/projects          registered projects
GET  /v1/workflows         available workflows
POST /v1/runs              {"project", "workflow", "input"} → 201 with the run
GET  /v1/runs/{id}         run header + steps (+ execution metadata)
GET  /v1/runs/{id}/events  the event history
```

Errors surface as HTTP statuses with a JSON message; validation failures
(unknown project or workflow, project already has an active run) are 4xx.
