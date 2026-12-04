# Architecture

How Collie works, layer by layer: what is deterministic, where judgment lives, and why each boundary is where it is. Terms are defined in the [glossary](glossary.md).

## The one-sentence version

Collie is a deterministic control plane that owns state, spawns LLM agents as workers and managers, validates everything they claim, and records everything that happens — so that judgment can be delegated without giving up auditability, crash recovery, or safety.

## Layers

Dependencies point inward only. The domain knows nothing about adapters; adapters know nothing about each other; `cmd` wires them together.

```text
cmd/collie/                 the binary: service lifecycle, thin CLI
internal/
├── domain/                 entities, lifecycle rules, prompt templates
├── app/                    use cases + ports (the contracts adapters fulfill)
├── prompts/                embedded prompt texts (persona, coordinator protocol)
└── adapters/
    ├── config/             global YAML configuration
    ├── workflow/           workflow files, snapshots, the workflow directory
    ├── executor/
    │   ├── fake/           deterministic executor (tests, no external tools)
    │   └── herdr/          real execution: Herdr CLI + pi sessions
    ├── git/                git inspection and run worktrees
    ├── httpapi/            HTTP API and embedded Web UI over a Unix socket and TCP (0.0.0.0:8765)
    └── persistence/sqlite/ repositories, migrations, the event log
```

### Domain (`internal/domain`)

Plain Go, no external libraries. Entities (`TaskRun`, `Workflow`, `Event`, `Config`), the state machines (`validRunTransition`, `validStepTransition`), deterministic task title and slug derivation (`DeriveTaskTitle`, `DeriveTaskSlug`), prompt template rendering, and validation rules. If a state change is illegal, it is illegal here and nowhere else.

### Application (`internal/app`)

Use cases and **ports** — the interfaces adapters fulfill and the app consumes:

- `TaskRunRepository` — persistence, including the atomic `queued → running` compare-and-swap claim and transactional deletion of settled runs.
- `Git` — inspection, worktree creation, and worktree/branch removal on run deletion. A deep module: four methods, a lot of behavior (orphan-branch recovery, reattachment, base-commit pinning, safe teardown).
- `WorkflowSource` — resolve a named workflow into an immutable snapshot; list names.
- `RunExecutor` — runs one run to settlement, returning facts (the scheduler owns transitions).
- `LifecycleHookRunner` — runs a project's `setup_script` before execution and `teardown_script` on terminal settlement (`succeeded`, `failed`, `cancelled`).
- `StepAgentSpawner`, `AgentMessenger`, `StepWatcher`, `StepCommandRunner`, `StepTabCloser` — the coordinator contract's executor side: spawn a worker, deliver a message, wait for a worker, run a deterministic command step, and close a step's execution tab once the step succeeds.
- `BuildBriefing` — the single builder of run facts, shared by the socket API (when it existed) and the executors that inject facts into prompts.

The **coordinator service** (`internal/app/coordinator.go`) implements the contract verbs: every call is validated against the state machine and recorded as exactly one event. Settlements (succeeded, failed, cancelled) happen here, and an `OnSettled` hook (wired to the scheduler in `cmd`) offers freed capacity back to the queue — one of the reactive triggers (alongside submission and `collie reload` raising `max_parallel_runs`); nothing polls.

**Live configuration** (`internal/app/config_source.go`, `internal/app/reload.go`): `ConfigSource` holds the active `domain.Config` for new submissions and catalog reads while pinning an in-memory per-run snapshot when the scheduler claims a run and releasing it on terminal settlement or cancellation. `ConfigReloader` validates `config.yaml`, coordinator prompt files, and all workflow definitions on disk before atomically swapping the active configuration and updating scheduler capacity.

### Adapters

**Herdr executor** (`adapters/executor/herdr`) — the real environment. Two execution paths in one executor:

- *Direct path* (`run -w`): one session per settings-group in the run's workspace (the first tab is the first step, later sessions open `<step>` tabs), prompts rendered from the workflow, prompts delivered with `herdr agent prompt --wait` until the agent settles, transcript read for the summary, artifact written server-side (and the step's tab closed on success when `close_tabs` is enabled). Command steps skip sessions entirely: `pane run` in a fresh shell tab with an exit-code sentinel, `pane wait-output` for the verdict (closing the tab on exit code `0` when `close_tabs` is enabled).
- *Coordinated path* (`collie run` with a task): the coordinator drives agent steps through the contract (when `report-step --status succeeded` records a step's success, `StepTabCloser` closes the worker's tab when `close_tabs` is enabled; the coordinator's own tab and failed or waiting step tabs are never closed); command steps are executed and settled by Collie itself — the coordinator starts them but never judges them.
- *Coordinated path* (`collie run` with a task): spawn the coordinator session in the run workspace's first tab (`coordinator`), deliver the briefing (protocol + injected run facts + persona), supervise with a blocking prompt wait. On death or early stop: replace with a handoff briefing, up to `max_deaths`; then `waiting_for_user`.

**Launch adapters** (`harness.go`): one entry per harness kind translating `model`/`thinking` into launch flags (`pi`: `--model`, `--thinking`), passed through `herdr agent start -- ...`. When a project configures `step_script`, the executor does not use `herdr agent start` (it can only type the bare harness name, which the tab's shell resolves through its own `PATH`): it types `step_script <absolute-harness-path> <launch-args...>` into the tab, waits until Herdr detects the agent as ready, and names it with `herdr agent rename`. Command steps go through the same script as `step_script /bin/bash -c <command>`, so every process of a run executes in the same environment.

**Git adapter** (`adapters/git`) — inspection and worktree creation with the safety rules: never reset or check out an existing worktree; reattach read-only; a deleted worktree stays deleted until a human decides.

**HTTP API and embedded Web UI** (`adapters/httpapi`) — REST handlers and the self-contained single-file browser dashboard (`ui.html`, served at `GET /` with zero external runtime dependencies). Prompts and answers submitted from the Web UI's live-formatted composers are sent to `/v1/runs` and `/v1/runs/{id}/answer` as raw Markdown source text.

**SQLite adapter** (`adapters/persistence/sqlite`) — repositories and migrations. Runs, steps, and events live in single transactions: a state change and its event commit together or not at all. Migrations are embedded and content-hashed; a modified migration is an error, because shipped migrations are immutable.

## Life of a coordinated run

```text
collie run "task"
  └─ POST /v1/runs            → run queued (no workflow), worktree created from HEAD
  └─ scheduler claims (CAS)   → running, run_started event
  └─ setup_script (optional)  → runs once in the run directory; non-zero fails the run
  └─ executor, coordinated path:
       spawn coordinator      → run workspace's first tab, session persisted BEFORE any prompt
       briefing prompt        → protocol (concrete commands) + run facts + persona
       coordinator drives:    → select-workflow (triage, snapshot taken, title/slug refined)
                              → start-step  (worker spawned with the step's resolved
                                             model and thinking in a fresh worktree
                                             workspace, `<step>` tab, session persisted, briefing delivered)
                              → wait-step   (long-poll until the worker settles)
                              → report-step (validated, artifact written, state advances
                                             and the step tab is closed when close_tabs is enabled,
                                             or rewinds to an earlier step up to max_attempts)
       supervisor             → reloads the run after each coordinator turn; the
                                ledger is the truth, nothing settles twice
  └─ last report              → succeeded; teardown_script runs; OnSettled offers capacity to the queue
```

Failure paths: a dead coordinator is replaced (handoff from the event log) up to `max_deaths`; a failed step report with `--rewind-to` resets the plan back to the target step (recording `step_rewound`) until the target step's `attempts` reaches `max_attempts`, at which point the deterministic circuit breaker moves the run to `waiting_for_user` (`door: "max_retries"`); infrastructure errors fail the run; agent-level ambiguity waits for the user with a tagged door.

## The division of labor

| Concern | Owner | Why |
| --- | --- | --- |
| State transitions, capacity, recovery, retry circuit breaker (`max_attempts`) | Collie (deterministic) | crash-safe, auditable, no guessing |
| Initial task title and slug derivation, slug / ID-prefix run resolution | Collie (deterministic) | immediate human-readable identifiers without waiting on an LLM |
| Which workflow fits the task (and concise triage title) | coordinator (LLM) | judgment |
| How a worker is briefed | coordinator (LLM) | briefing quality is most of the work |
| Whether work is done | coordinator (LLM), verified against the diff | trust is earned by verification |
| What "done" means | the workflow author (step intents) | intent belongs to the plan |
| Outcome records | Collie (server-side artifacts) | agents never need write privileges |

## Prompt sources

Collie's own prompt texts live in `internal/prompts/*.md`, embedded into the binary at build time: the built-in coordinator persona and the coordinator protocol. Project-level personas come from the `coordinators:` registry (`prompt` or `prompt_file`); a referenced persona replaces the persona layer only — the protocol layer is code-owned and travels with every briefing, never overridable.

## Testing discipline

Two groups, enforced by build tags:

- **Unit tests** (default) run with no external tools. Every adapter keeps its external interaction behind a small interface, and tests feed canned responses — the fakes encode the real CLI's observed contract, which is why the real-herdr end-to-end test exists to keep them honest.
- **Integration tests** (`-tags integration`) talk to real `git`; the Herdr end-to-end test additionally requires `COLLIE_E2E_HERDR=1` and drives real pi sessions: a direct run to `succeeded`, and a coordinated run driven by a real LLM through the whole loop.

`make check` is the minimum bar; `make test` is the full suite.
