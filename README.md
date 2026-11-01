# Collie

Collie is a developer-focused, self-hosted software factory control plane. Its goal is to let each developer define workflows while keeping their preferred agent harness and interactive tools.

The project is in early development. The background service, CLI, API, git worktrees, and Herdr/pi execution are not implemented yet.

## Development setup

Install a Go version compatible with `go.mod`. No additional development tools are required.

Download the module dependencies:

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

## Configuration example

The configuration adapter supports global configuration like this:

```yaml
version: 1

limits:
  max_parallel_runs: 2

defaults:
  harness: pi
  executor: herdr

projects:
  collie:
    path: /home/kas/Projects/Collie
  no-git:
    path: /home/kas/Projects/no-git
    worktree: false
```

Project paths must be absolute. If omitted, `max_parallel_runs` defaults to `2`, the harness to `pi`, and the executor to `herdr`.

The optional `worktree` setting controls where a run executes: runs get their own git worktree from the project's committed `HEAD` unless it is disabled. When the setting is not declared (the default), projects that are git repositories use worktrees and projects without git run directly in their path; Collie never resets or checks out an existing worktree, so manual changes by the developer are never overwritten.

## Workflow example

```yaml
version: 1
name: planned-change

steps:
  - id: plan
    type: agent
    prompt_file: prompts/plan.md
    model: opencode-go/kimi-k3.1-pro

  - id: approve-plan
    type: approval
    title: Approve implementation plan
    message: "{{ steps.plan.summary }}"

  - id: implement
    type: agent
    prompt: |
      Implement this task:
      {{ task.input }}

      Approved plan:
      {{ steps.plan.summary }}
```

A `prompt_file` is relative to its workflow file. Agent steps must define exactly one of `prompt` or `prompt_file`.

A snapshot resolves prompt files when a task run is created. Editing source files afterward affects new runs, not existing snapshots.

## Project layout

```text
cmd/collie/                       Executable and dependency wiring (planned)
internal/
├── domain/                       Core entities and lifecycle rules
├── app/                          Use cases, ports, and integration tests
└── adapters/
    ├── config/                   Global YAML configuration
    ├── workflow/                 YAML workflows and prompt snapshots
    └── persistence/sqlite/       SQLite repositories and migrations
```

Dependencies point inward. Domain code does not depend on adapters or external libraries.

See [CONTRIBUTING.md](CONTRIBUTING.md) for architecture, Go conventions, and verification requirements.
