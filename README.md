# Collie

Collie is a developer-focused, self-hosted software factory control plane. Each developer defines workflows while keeping their preferred agent harness: Collie orchestrates tasks, runs, and execution, and drives coding agents through the interactive tools you already use (pi through Herdr today).

## How it works

- A background service owns all state: SQLite for tasks, runs, steps, and an append-only event history.
- Developers talk to it with a thin CLI over a Unix socket.
- `collie run "<task>"` spawns a **coordinator** — a coding-agent session that acts as the engineering manager: it picks the workflow (triage), spawns a worker agent per step in its own git worktree, verifies the work, and reports the outcome. Collie owns the state machine and the ledger; the coordinator owns judgment. Every decision lands in the event log.
- `collie run -w <workflow> "<task>"` executes a workflow directly, step by step, without a coordinator.
- Execution runs through a pluggable executor per environment: `fake` (deterministic, for testing the machinery) and `herdr` (real pi sessions today; the port keeps the door open for other environments).
- Agents never need filesystem permissions for reporting: the executor reads each agent's transcript through the environment's CLI — the agent's own final words are the step summary, and the durable `result-<step>.json` artifact is written by Collie.

## Usage

Build the binary and point it at a scratch environment (the script is a local development helper and is not part of the repository):

```bash
eval "$(bash scripts/collie-env.sh /tmp/collie-env /path/to/your/git/project)"
```

Manually, the same effect is: `go build -o <dir>/collie ./cmd/collie`, then export `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, and `XDG_RUNTIME_DIR` pointing at your development roots, and put the binary's directory on `PATH`.

Full reference documentation lives in [docs/configuration.md](docs/configuration.md) (config files and workflows) and [docs/cli.md](docs/cli.md) (CLI and HTTP API).

### Configuration

`$XDG_CONFIG_HOME/collie/config.yaml` (the scaffolding script creates a template):

```yaml
version: 1

limits:
  max_parallel_runs: 2

defaults:
  executor: herdr   # fake | herdr; fake is the default until you opt in

projects:
  programaselectorales.es:
    path: /home/kas/Projects/programaselectorales.es
```

Project paths must be absolute. The optional `worktree` setting controls where a run executes: unset means automatic (git repositories run in their own worktree, projects without git run directly in their path), `false` runs directly in the path, `true` requires a git repository. Collie never resets or checks out an existing worktree, so manual changes are never overwritten.

### Workflows

`$XDG_CONFIG_HOME/collie/workflows/<name>.yaml`, the file name being the workflow name. The `description` is load-bearing: it is what the coordinator triages on, so write it for an LLM choosing between plans:

```yaml
version: 1
name: quick-fix

steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
```

Prompts may reference `{{ task.input }}`, `{{ project.name }}`, and `{{ steps.<id>.summary }}` for previous steps. `prompt_file` is supported and resolved when the run is created (the run keeps an immutable snapshot; later edits only affect new runs). In coordinated runs the coordinator sees each step's rendered prompt and adapts it into the worker briefing. Per-step `model`, review gates, command steps, and approvals are the next milestone.

### Driving runs

```bash
collie up -d                                   # start the service (up stays in the foreground)
collie projects                                # registered projects
collie workflows                               # available workflows
cd <registered-project> && collie run "Fix the validation error"    # coordinated: the manager triages
collie run -w quick-fix "Fix the validation error"                  # direct: skip the manager
collie status <run-id>                         # queued → running → succeeded/failed/waiting_for_user/cancelled
collie events <run-id>                         # full event history — the coordinator's decision trail
collie attach <run-id> [--takeover]            # step into the run's agent session
collie answer <run-id> "Approach B"            # resume a waiting coordinated run
collie cancel <run-id>                         # stop a queued, running, or waiting run
collie down                                    # SIGTERM via pidfile, bounded drain
```

A coordinated run: the coordinator loads its briefing (task, workflow catalog with descriptions, step intents, event history — all injected into its prompt), selects the workflow, spawns a worker per step, waits, verifies the diff, and reports. If it dies or stalls, a fresh coordinator is briefed from the event history (a handoff, capped by `max_deaths`); when it needs you, the run waits and `collie answer` continues it. See [docs/coordinator.md](docs/coordinator.md) for the full contract.

With `executor: herdr`, submitting a run creates (or finds) a Herdr workspace named `collie/<project>`: the coordinator works in the workspace's first tab, each worker gets its own tab, and the session identifiers are persisted before the first prompt is ever sent — so a crash never loses the ability to attach, and prompts are never replayed. Ambiguity (a blocked agent, an empty transcript) sends the run to `waiting_for_user` with a tagged `run_needs_user` event instead of a guess; only infrastructure failures fail runs.

## Development setup

Install a Go version compatible with `go.mod` and `git` on the `PATH`. Download the module dependencies:

```bash
go mod download
```

## Run tests

The test suite is split in two groups.

**Unit tests** are the default. They have no external software requirements beyond Go and the module dependencies. Adapters keep their external interaction behind a small interface, so unit tests provide canned responses instead of invoking the real tool:

```bash
go test ./...
```

**Integration tests** are guarded by the `//go:build integration` tag and talk to real external software. The git adapter tests, for example, run real `git` commands in temporary repositories, so they require `git` on the `PATH`:

```bash
go test -tags integration ./...
```

Run both groups:

```bash
go test ./... && go test -tags integration ./...
```

Other useful variations:

```bash
go test ./... -v                                            # individual test names and output
go test ./... -count=1                                     # bypass the test cache
go test ./internal/adapters/config                        # one package
go test ./internal/app -run TestMilestoneOneWorkflowToPersistentRun -v   # one test
go vet ./...                                              # static checks
go vet -tags integration ./...                            # static checks including integration files
```

Tests that use `t.TempDir()` store their files in unique temporary directories. Go removes those directories automatically after each test, so no manual cleanup is required.

## Make shortcuts

These targets are optional shortcuts for the plain Go commands:

```bash
make unit-tests        # go test ./...
make integration-tests # go test -tags integration ./...
make test              # unit-tests then integration-tests
make check             # go vet ./... && go test ./...
```

## Project layout

```text
cmd/collie/                          collie binary: service lifecycle and thin client
internal/
├── domain/                          Core entities, lifecycle rules, prompt rendering
├── app/                             Use cases, ports (submission, scheduler, coordinator control)
├── prompts/                         Embedded prompt texts (persona, protocols)
└── adapters/
    ├── config/                      Global YAML configuration
    ├── workflow/                    YAML workflows, snapshots, workflow directory
    ├── executor/
    │   ├── fake/                    Deterministic fake executor
    │   └── herdr/                   Herdr CLI client and pi executor
    ├── git/                         Git inspection and run worktrees
    ├── httpapi/                     HTTP API over a Unix socket
    └── persistence/sqlite/          SQLite repositories and migrations
```

Dependencies point inward. Domain code does not depend on adapters or external libraries.

See [CONTRIBUTING.md](CONTRIBUTING.md) for architecture, Go conventions, and verification requirements.
