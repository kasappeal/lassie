# Collie

Collie is a developer-focused, self-hosted software factory control plane. Each developer defines workflows while keeping their preferred agent harness: Collie orchestrates tasks, runs, and execution, and drives coding agents through the interactive tools you already use (pi through Herdr today).

## How it works

- A background service owns all state: SQLite for tasks, runs, steps, and an append-only event history.
- Developers talk to it with a thin CLI over a Unix socket.
- Every submitted run executes in the project checkout (optionally its own git worktree) through a pluggable executor.
- Today's executors: `fake` (deterministic, for testing the machinery) and `herdr` (one Herdr tab with one pi session per run).

## Usage

Build the binary and point it at a scratch environment (the script is a local development helper and is not part of the repository):

```bash
eval "$(bash scripts/collie-env.sh /tmp/collie-env /path/to/your/git/project)"
```

Manually, the same effect is: `go build -o <dir>/collie ./cmd/collie`, then export `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, and `XDG_RUNTIME_DIR` pointing at your development roots, and put the binary's directory on `PATH`.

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

`$XDG_CONFIG_HOME/collie/workflows/<name>.yaml`, the file name being the workflow name:

```yaml
version: 1
name: quick-fix

steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
```

Prompts may reference `{{ task.input }}`, `{{ project.name }}`, and `{{ steps.<id>.summary }}` for previous steps. `prompt_file` is supported and resolved when the run is created (the run keeps an immutable snapshot; later edits only affect new runs). Approval steps and per-step `model` fields are reserved for the next milestone.

### Driving runs

```bash
collie up -d                                   # start the service (up stays in the foreground)
collie projects                                # registered projects
collie workflows                               # available workflows
cd <registered-project> && collie run quick-fix "Fix the validation error"
collie status <run-id>                         # queued → running → succeeded/failed/waiting_for_user
collie events <run-id>                         # full event history
collie attach <run-id> [--takeover]            # step into the run's agent session
collie down                                    # SIGTERM via pidfile, waits for the drain
```

With `executor: herdr`, submitting a run creates a workspace named `collie/<project>` in Herdr (found by label or created), a tab labeled `collie: <run-id>` running pi, and persists the session identifiers before the first prompt is ever sent — so a crash never loses the ability to attach, and prompts are never replayed. Runs that get blocked, lose their agent, or produce no valid structured result wait for the user (`waiting_for_user` with a `run_needs_user` event) instead of failing; only infrastructure failures fail runs.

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
├── app/                             Use cases, ports (submission, scheduler)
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
