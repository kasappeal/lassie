<p align="center">
<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/branding/lassie-logo-negative.svg">
  <img alt="Lassie" src="assets/branding/lassie-logo.svg" width="420">
</picture>
</p>

**A self-hosted workflow coordinator for developers who already have a favorite coding agent.**

Lassie turns your terminal into an engineering department: describe a task, and a **coordinator** — a coding-agent session acting as the engineering manager — picks the right plan from your workflow library, briefs worker agents to do the work in isolated git worktrees, verifies what they produced, and reports back. You can watch it happen in Herdr, step into any session from your terminal when you want to, and integrate the results when you're satisfied.

You keep the agents you already use. Lassie is the manager, the ledger, and the floor plan.

```bash
lassie run "Fix the count of changes: it only shows the number of programs
that changed, not the total number of changes detected"
```

That single command submits the run and returns immediately while an engineering manager spawns in Herdr to read the task, choose a workflow, and delegate — and `lassie attach <run-id> [--takeover]` lets you step into the session any time.

## Why

Coding agents are brilliant workers and terrible employees: they forget the plan, skip verification, and never file a report. Lassie gives them an employer:

- **A workflow library you author** — each workflow declares its steps and their intent. The coordinator triages your task against the descriptions and picks the right plan.
- **Isolation by default** — every run happens in its own git worktree created from the project's committed HEAD. Your checkout is never touched; integrating a run's result is always your decision.
- **A ledger that never lies** — every decision, spawn, report, and human answer is an event in an append-only history. Ask any run "what happened and why" and read the answer.
- **Judgment where it belongs** — the LLM coordinator decides *how* to brief and whether work is done; deterministic Lassie code owns the state machine, the capacity limits, and the crash recovery. A coordinator that dies is replaced by one briefed from the ledger — the event log is the manager's memory.
- **Human in the loop, only when needed** — when a coordinator is blocked or wants a decision, the run waits for you. `lassie attach` drops you into any session; `lassie answer` resumes the run with your reply.

## How it works

```mermaid
%%{init: {"flowchart": {"wrappingWidth": 400}}}%%
flowchart TB
    user(["You"])
    subgraph lassie["Lassie"]
        ledger["<b>Ledger</b><br/>state machine + events"]
        coordinator["<b>Coordinator</b>, one per run<br/>triage → brief → wait → verify → report"]
        floor["<b>Floor</b><br/>worktrees, workspaces, sessions"]
        executor["<b>Executor port</b><br/>Herdr, Orca, T3 Code + pi/claude"]
    end
    workers(["Worker agents"])

    user -- "lassie run" --> ledger
    ledger <-- "validate and log" --> coordinator
    coordinator --> floor
    coordinator -- "spawns and watches" --> executor
    executor --> workers
```

- A background **service** owns all state (SQLite: runs, steps, events) and talks to agents through an **executor port**. Today it drives [Herdr](https://herdr.dev), herdr-core/herdr-app, Orca, or T3 Code, with [pi](https://github.com/badlogic/pi-mono) or Claude Code as the harness; the port is the seam for other environments.
- A thin **CLI** over a Unix socket is the only interface you touch: `lassie run`, `ps`, `status`, `events`, `attach`, `answer`, `cancel`, `delete` — plus the embedded web UI served on `http://0.0.0.0:8765` while the service is up.
- **Harness profiles** name how an agent is launched (harness type, model, thinking level, extra arguments); any step can pick one, and every step gets its own worker session launched with its profile.

The full walkthrough, from submission to settlement and including executors (Herdr, Orca, T3 Code) and harnesses (pi, Claude), is in [How it works](docs/how-it-works.md).

## Quick start

Requirements: a Linux machine, Go (the version in [`go.mod`](go.mod)), `git`, and [Herdr](https://herdr.dev) with [pi](https://github.com/badlogic/pi-mono) for real execution.

```bash
# build and install
make install

# describe your setup: projects, defaults, workflow allowlists
mkdir -p ~/.config/lassie/workflows
cat > ~/.config/lassie/config.yaml <<'EOF'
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
cat > ~/.config/lassie/workflows/quick-fix.yaml <<'EOF'
version: 1
name: quick-fix
description: 'Fix a small, well-understood problem with one focused change and a verification pass.'
steps:
  - id: implement
    type: agent
    prompt: |
      Fix the following problem: {{ task.input }}
EOF

# start Lassie
lassie up -d

# submit a task to the manager
cd /home/you/Projects/my-project
lassie run "Fix the off-by-one in the pagination"
```

`lassie run` submits the task and returns immediately while the coordinator works under the service's supervision in its Herdr tab. Step into the session any time with `lassie attach <run-id> [--takeover]`.

## The command surface

```bash
lassie run [-w <workflow>] [--title <title>] <task input...>
                                             # every run is coordinated; -w preselects the workflow (no triage)
lassie runs [--project <name>] [--status <status>] [--json]
                                             # list runs, newest first
lassie status <run-id|slug>                  # state, title, slug, steps, metadata
lassie events <run-id|slug>                  # the full decision trail
lassie attach <run-id|slug> [--takeover]     # step into any session
lassie answer <run-id|slug> <reply...>       # resume a run that waits for you
lassie cancel <run-id|slug>                  # stop a run
lassie up [-d]                               # start Lassie (and web UI on http://0.0.0.0:8765)
lassie down                                  # stop Lassie (bounded drain, nothing hangs)
lassie help                                  # everything, with flags
```

## Status

Lassie is young, single-user, and local-first. It is already driving real changes on real projects — including, recursively, its own — but expect rough edges, and expect the workflow authoring surface to grow. The [docs](docs/) are the source of truth for how it behaves today:

- [Glossary](docs/glossary.md) — the vocabulary
- [How it works](docs/how-it-works.md) — a run from submission to settlement, executors and harnesses
- [Architecture](docs/architecture.md) — how it works, layer by layer
- [Configuration](docs/configuration.md) — projects, coordinators, workflows
- [CLI reference](docs/cli.md) — every command and flag
- [HTTP API](docs/http-api.md) — the socket API the CLI and coordinators use

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md) for the architecture rules, Go conventions, and the test discipline (unit tests by default, real-tool integration tests behind a build tag). The test suite is the contract: `make check`.
