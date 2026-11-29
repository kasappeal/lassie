# Collie

**A self-hosted software factory for developers who already have a favorite coding agent.**

Collie turns your terminal into an engineering department: describe a task, and a **coordinator** — a coding-agent session acting as the engineering manager — picks the right plan from your workflow library, briefs worker agents to do the work in isolated git worktrees, verifies what they produced, and reports back. You can watch it happen in Herdr, step into any session from your terminal when you want to, and integrate the results when you're satisfied.

You keep the agents you already use. Collie is the manager, the ledger, and the floor plan.

```bash
collie run "Fix the count of changes: it only shows the number of programs
that changed, not the total number of changes detected"
```

That single command submits the run and returns immediately while an engineering manager spawns in Herdr to read the task, choose a workflow, and delegate — and `collie attach <run-id> [--takeover]` lets you step into the session any time.

## Why

Coding agents are brilliant workers and terrible employees: they forget the plan, skip verification, and never file a report. Collie gives them an employer:

- **A workflow library you author** — each workflow declares its steps and their intent. The coordinator triages your task against the descriptions and picks the right plan.
- **Isolation by default** — every run happens in its own git worktree created from the project's committed HEAD. Your checkout is never touched; integrating a run's result is always your decision.
- **A ledger that never lies** — every decision, spawn, report, and human answer is an event in an append-only history. Ask any run "what happened and why" and read the answer.
- **Judgment where it belongs** — the LLM coordinator decides *how* to brief and whether work is done; deterministic Collie code owns the state machine, the capacity limits, and the crash recovery. A coordinator that dies is replaced by one briefed from the ledger — the event log is the manager's memory.
- **No special privileges for agents** — workers never write report files or run privileged commands; Collie reads their own final words from the session transcript and writes the durable record itself. Guardrailed harnesses work exactly like unrestricted ones.
- **Human in the loop, only when needed** — when a coordinator is blocked or wants a decision, the run waits for you. `collie attach` drops you into any session; `collie answer` resumes the run with your reply.

## How it works

```
                    ┌──────────────────────────── Collie (the employer) ────────────────────────────┐
 user ──collie run──▶  ledger (state machine + events)   floor (worktrees, workspaces, sessions)     │
                    │         ▲ validate & log                    ▲                                  │
                    │         │                                   │                                  │
                    │  ┌──────┴──────── coordinator ───────────────┴──────┐                          │
                    │  │  (a harness instance, one per run)               │                          │
                    │  │  triage → brief → wait → verify → report         │                          │
                    │  └───────────────────────────────────────────────────┘                          │
                    │         ▲ spawns & watches workers through                                       │
                    │         │ the executor port                                                      │
                    │  ┌──────┴───────────────────────────┐                                            │
                    │  │ executor per environment:        │   ← swap Herdr for anything else here      │
                    │  │   Herdr + pi (today)             │                                            │
                    │  └──────────────────────────────────┘                                            │
                    └───────────────────────────────────────────────────────────────────────────────────┘
```

- A background **service** owns all state (SQLite: runs, steps, events) and talks to agents through an **executor port**. Today's executor drives [Herdr](https://herdr.dev) and [pi](https://github.com/badlogic/pi-mono); the port is the seam for other environments.
- A thin **CLI** over a Unix socket is the only interface you touch: `collie run`, `ps`, `status`, `events`, `attach`, `answer`, `cancel`, `delete` — plus the embedded web UI served on `http://0.0.0.0:8765` while the service is up.
- **Per-step model and thinking level** are part of the workflow schema; sessions are launched with the right harness flags and split cleanly when a step needs a different model.

## Quick start

Requirements: a Linux machine, Go (the version in [`go.mod`](go.mod)), `git`, and [Herdr](https://herdr.dev) with [pi](https://github.com/badlogic/pi-mono) for real execution.

```bash
# build and install
go build -o ~/.local/bin/collie ./cmd/collie

# describe your factory: projects, defaults, workflow allowlists
mkdir -p ~/.config/collie/workflows
cat > ~/.config/collie/config.yaml <<'EOF'
version: 1

limits:
  max_parallel_runs: 2

defaults:
  executor: herdr

projects:
  my-project:
    path: /home/you/Projects/my-project
    workflows: [quick-fix]
EOF

# your first workflow: one focused worker, then a verification pass
cat > ~/.config/collie/workflows/quick-fix.yaml <<'EOF'
version: 1
name: quick-fix
description: 'Fix a small, well-understood problem with one focused change and a verification pass.'
steps:
  - id: implement
    type: agent
    prompt: |
      Fix the following problem: {{ task.input }}
EOF

# start the factory
collie up -d

# submit a task to the manager
cd /home/you/Projects/my-project
collie run "Fix the off-by-one in the pagination"
```

`collie run` submits the task and returns immediately while the coordinator works under the service's supervision in its Herdr tab. Step into the session any time with `collie attach <run-id> [--takeover]`.

## The command surface

```bash
collie run [-w <workflow>] [--title <title>] <task input...>
                                             # coordinated by default; -w is the direct escape hatch
collie runs [--project <name>] [--status <status>] [--json]
                                             # list runs, newest first
collie status <run-id|slug>                  # state, title, slug, steps, metadata
collie events <run-id|slug>                  # the full decision trail
collie attach <run-id|slug> [--takeover]     # step into any session
collie answer <run-id|slug> <reply...>       # resume a run that waits for you
collie cancel <run-id|slug>                  # stop a run
collie up [-d]                               # start the factory (and web UI on http://0.0.0.0:8765)
collie down                                  # shut the factory (bounded drain, nothing hangs)
collie help                                  # everything, with flags
```

## Status

Collie is young, single-user, and local-first. It is already driving real changes on real projects — including, recursively, its own — but expect rough edges, and expect the workflow authoring surface to grow. The [docs](docs/) are the source of truth for how it behaves today:

- [Glossary](docs/glossary.md) — the vocabulary
- [Architecture](docs/architecture.md) — how it works, layer by layer
- [Configuration](docs/configuration.md) — projects, coordinators, workflows
- [CLI reference](docs/cli.md) — every command and flag
- [HTTP API](docs/http-api.md) — the socket API the CLI and coordinators use

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md) for the architecture rules, Go conventions, and the test discipline (unit tests by default, real-tool integration tests behind a build tag). The test suite is the contract: `make check`.
