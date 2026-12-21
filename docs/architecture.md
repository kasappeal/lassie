# Architecture

How Lassie works, layer by layer: what is deterministic, where judgment lives, and why each boundary is where it is. Terms are defined in the [glossary](glossary.md).

## The one-sentence version

Lassie is a deterministic control plane that owns state, spawns LLM agents as workers and managers, validates everything they claim, and records everything that happens — so that judgment can be delegated without giving up auditability, crash recovery, or safety.

## Layers

Dependencies point inward only. The domain knows nothing about adapters; adapters know nothing about each other; `cmd` wires them together.

```text
cmd/lassie/                 the binary: service lifecycle, thin CLI
internal/
├── domain/                 entities, lifecycle rules, prompt templates
├── app/                    use cases + ports (the contracts adapters fulfill)
├── prompts/                embedded prompt texts (persona, coordinator protocol)
└── adapters/
    ├── config/             global YAML configuration
    ├── workflow/           workflow files, snapshots, the workflow directory
    ├── executor/
    │   ├── fake/           deterministic executor (tests, no external tools)
    │   ├── herdr/          real execution: Herdr CLI + agent sessions
    │   ├── herdrcore/      real execution: herdr-core hc CLI + pi or claude sessions (+ optional Herdr Desktop window client)
    │   ├── herdrapp/       composition: herdrcore + Herdr Desktop (herdr-app) spaces/tabs
    │   ├── orca/           real execution: Orca CLI + terminal agent sessions
    │   └── t3/             real execution: T3 Code CLI + threads (client seam + fake in tests)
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
- `SessionAttacher` — the command that attaches a terminal to a live session by name (`herdr agent attach <name>` under `herdr`, `hc attach <name>` under `herdr-core` and `herdr-app`; `ErrAttachUnsupported` under `orca` and `t3`). The HTTP adapter runs it in the terminal bridge for the Web UI; the `fake` executor has none.
- `WorkflowSource` — resolve a named workflow into an immutable snapshot; list names.
- `WorkflowStore` — file-truth workflow catalog and editor operations: catalog/get entries with content-hash revision, create/update/delete files. `WorkflowEditor` (`internal/app/workflow_editor.go`) is the save use case on top of it: it derives allowing projects, merges config-context diagnostics, blocks allowlisted deletes, pre-checks allowlisted descriptions, and triggers the same `Reloader` as `POST /v1/reload` after every successful write. `httpapi` depends on the editor and never touches workflow files itself.
- `ProjectStore` — file-truth project catalog and editor operations over `config.yaml`: catalog/get entries with content-hash revision, create/update/delete only the `projects.<name>` node while preserving comments, formatting, and unrelated entries; the config adapter validates candidate bytes with the reload rules and writes atomically. `ProjectEditor` (`internal/app/project_editor.go`) adds inherited defaults, allowlist details, diagnostics, and active-run counts (via `ActiveRunCounter`, counting `queued`/`running`/`waiting_for_user`), pre-checks candidate fields, coordinator references, and allowlist workflows, and triggers the same `Reloader` after every write; `httpapi` depends on the editor and never edits `config.yaml` itself.
- `RunExecutor` — runs one run to settlement, returning facts (the scheduler owns transitions).
- `LifecycleHookRunner` — runs a project's `setup_script` before execution and again before an answer or a settled-run message (restoring what it prepared), and `teardown_script` on delete (and when `setup_script` itself fails). Settling or cancelling a run does not run `teardown_script`: the coordinator session outlives settlement and must keep its shell for later messages.
- `StepAgentSpawner`, `AgentMessenger`, `StepWatcher`, `StepCommandRunner`, `StepTabCloser` — the coordinator contract's executor side: spawn a worker, deliver a message, wait for a worker, run a deterministic command step, and close a step's execution tab once the step succeeds. A `StepWatcher` that also implements the optional `StepOutputReader` hands the worker's last output to `wait-step`; the port names no tool, so an executor other than Herdr implements it its own way (or not at all).
- `RunArtifacts` — the run's visible [artifacts](glossary.md), read from its ledger events (`run_created` for task artifacts, `artifact_added` for the coordinator's); a step shows only its latest attempt, and the same origin, step, and name replaces the earlier artifact. Files are stored under `artifacts/<run-id>/files/` and never overwritten on disk.
- `BuildBriefing` — the single builder of run facts, shared by the socket API (when it existed) and the executors that inject facts into prompts.

The **coordinator service** (`internal/app/coordinator.go`) implements the contract verbs: every call is validated against the state machine and recorded as exactly one event. Settlements (succeeded, failed, cancelled) happen here, and an `OnSettled` hook (wired to the scheduler in `cmd`) offers freed capacity back to the queue — one of the reactive triggers (alongside submission and `lassie reload` raising `max_parallel_runs`); nothing polls.

**Live configuration** (`internal/app/config_source.go`, `internal/app/reload.go`): `ConfigSource` holds the active `domain.Config` for new submissions and catalog reads while pinning an in-memory per-run snapshot when the scheduler claims a run and releasing it on terminal settlement or cancellation. `ConfigReloader` validates `config.yaml`, coordinator prompt files, and all workflow definitions on disk before atomically swapping the active configuration and updating scheduler capacity.

### Adapters

**Herdr executor** (`adapters/executor/herdr`) — the real environment. Every run is coordinated: spawn the coordinator session in the run workspace's first tab (`coordinator`), deliver the briefing (protocol + injected run facts + persona), and supervise with a blocking prompt wait. After a restart, a persisted coordinator session is observed with a wait instead, so the live agent is never prompted twice; worker waits use the persisted session names too. On death or early stop: replace with a handoff briefing, up to `max_deaths`; then `waiting_for_user`. The coordinator drives agent steps through the contract (when `report-step --status succeeded` records a step's success, `StepTabCloser` closes the worker's tab when `close_tabs` is enabled; the coordinator's own tab and failed or waiting step tabs are never closed); command steps are executed and settled by Lassie itself — the coordinator starts them but never judges them.

**herdr-core executor** (`adapters/executor/herdrcore`) — the same coordinated-run behavior hosted by herdr-core named terminals: spawn and reuse the coordinator terminal (`hc run --bg`), deliver the briefing and await each turn (`hc send --wait`), observe a persisted coordinator after a restart with `hc wait` instead of re-prompting it, observe steps (`hc wait`), and settle from the status words hc reports (pi's OSC 7501 reports, with `PI_PROGRAM_STATUS=1` set on both launch paths; hc reads Claude Code natively; readiness is polled with `hc get` until reported). Without a window client (`herdr-core`), there are no workspaces (`WorkspaceID` is empty, terminal names are session identifiers), the optional workspace/tab interfaces are no-ops so `close_tabs` and workspace naming have no effect, and command steps run as terminal programs and take their exit code from the wait result instead of a shell sentinel.

**herdr-app executor** (`adapters/executor/herdrapp`) — composes `herdrcore` with an optional `WindowClient` over the `herdr-app` CLI. With a reachable Herdr Desktop window it creates one space per run (`🐶 <title>`, folder = run worktree or project path), persists the space id as `workspace_id` before launching any terminal, closes the auto-created shell tab best-effort when its id is known, and launches every `hc run` with only `herdr.space=<space-id>`, so Herdr Desktop opens a tab holding just that terminal, then resolves the tab via `herdr-app ls` with a bounded retry and renames it (`coordinator` or `<step>`). It never pre-creates tabs with `tab.new`: that tab would hold its own shell, and the agent would open as a split beside it. It implements the workspace namer/closer ports via `space.rename`/`space.close` (with `confirmed true`) and `close_tabs` via `tab.close` when a step's tab id was resolved and persisted as `pane_id.<step>` (command steps close their own tab on exit `0`). Every window call is best-effort: any error is logged and the run continues headless exactly like `herdr-core` (no space, no labels, no tab ids).

**Orca executor** (`adapters/executor/orca`) — a second real environment driving runs through the Orca CLI. Runs are terminal-agent sessions: Lassie creates an Orca terminal and types a launch command with shell-quoted environment prefixes (never `orca agent launch`), using `step_script <absolute harness path> <launch args>` when configured or bare `<harness> <launch args>` otherwise. The CLI binary is `orca-ide` on Linux (where `orca` is the GNOME screen reader) and `orca`, then `orca-ide`, elsewhere. Each project is one Orca repo (`repo add` at the project path, falling back to `--kind folder` for a non-Git path), registered the first time a run's directory is unknown to Orca; a worktree run is an external Orca worktree of that repo, and a run without a worktree uses the project checkout. Everything is addressed through a `path:` selector. Honest reductions: a fresh run worktree (Orca still names it automatically) makes the repo list external worktrees (`repo set --external-worktree-visibility show`, which also shows the project's other non-Orca worktrees) and gets the display name `🐶 <title>` (best-effort), refined on `RenameRunWorkspace`; closing a deleted worktree run's workspace bulk-closes its terminals and leaves the worktree to the git adapter; there is no attach (Orca runs have no attachable session); there is no `blocked` state (a coordinator that asks for input instead of settling flows through the handoff path and surfaces as `waiting_for_user` with door `manager`); command-step exit detection is client-side, via an appended `LASSIE-EXIT:<code>` sentinel printed on its own line and trusted only as the last non-empty line of the accumulated output across cursor-paged terminal reads; whether Orca's `terminal send --text` delivers embedded newlines as one paste is unverified against a live CLI; with `--json`, a failed Orca command prints its error as a JSON envelope (`{"error":{"code":…}}`) on standard output and leaves standard error empty, so a failure is classified by that code (a wait chunk that ends with code `timeout` is an unsatisfied wait, not an error); the `exited`/`missing` wait statuses and the terminal-gone markers other than `selector_not_found` are assumptions from the CLI docs until checked against a live CLI; and `StepOutput` returns the terminal's current screen frame, not a transcript.

**T3 executor** (`adapters/executor/t3`) — a third real environment driving runs through the T3 Code CLI against a locally running T3 server. A `Client` seam wraps `t3 thread start/send/show`; all T3 output formats, exit-code meanings, and state spellings stay in `client.go`, and tests use a hand-written fake `Client` with no subprocess. Each session is one T3 thread whose opaque id is persisted as `agent_name` (and `pane_id`), titled `🐶 <title> · coordinator` or `🐶 <title> · <step>`. A thread cannot exist without a message, so Lassie first sends a short bootstrap, persists the thread id (and `coordinator_attempt`) plus the `execution_started` or `coordinator_replaced` event, waits for the bootstrap turn to settle as a readiness barrier, and only then sends the briefing or step prompt. Waiting is stateless polling of `thread show` every 2 s; a thread is settled when it is `NeedsInput` (`blocked`), `Failed`/`Stopped` (`unknown`), or `Idle` with the assistant's message last (`done`). A blocked coordinator reports `waiting_for_user` through door `agent`; a dead or stopped coordinator is replaced with an attempt-based event id and handoff briefing up to `max_deaths`. Because T3 threads inherit the T3 server's environment and `thread start` has no env flag, the coordinator briefing and worker bootstrap start with an `## Environment` block telling the agent to export `LASSIE_RUN_ID`, `LASSIE_SOCKET`, `LASSIE_BIN`, `XDG_RUNTIME_DIR`, and `PATH` before calling `lassie`; values are shell-quoted when they hold anything beyond plain path characters (step ids are free-form workflow text). Everything read from T3's output is untrusted: thread ids must not start with `-` or hold whitespace or control characters, failure details are capped at 4 KB, a command's output over 8 MiB is an error, a project path from `thread show` is never remembered as the message-file directory, and every T3 call except a waited `send --wait` times out after 2 minutes. It implements `RunExecutor`, `StepAgentSpawner`, `AgentMessenger`, `StepWatcher`, `StepOutputReader`, `RunWorkspaceNamer` (a no-op; T3 has no rename), `SessionAttacher` (returning `ErrAttachUnsupported`), and `StepCommandRunner` (command steps run as local `/bin/bash -c` subprocesses in the run directory, not T3 threads: not visible in a terminal, not wrapped by `step_script`, judged by exit code, and a 15-minute timeout kills the process group). It omits `RunWorkspaceCloser` and `StepTabCloser`: T3 has no close-thread command, so threads stay in T3 after a run is deleted and `close_tabs` has no effect. Step output is the last assistant message, keeping the tail up to 16 KB, with a failure-detail prefix on failed or stopped threads.

**Launch adapters** (`harness.go`): one entry per harness type translating a harness profile's `model`/`thinking` into launch flags (`pi`: `--model`, `--thinking`; `claude`: `--model`, `--effort`), passed through `herdr agent start --kind <harness> -- ...` under Herdr and typed into the terminal as a launch command under Orca. Under Herdr, the harness name is both Herdr's agent kind and the executable name; the `herdr-core` and `herdr-app` executors have the same `pi` and `claude` adapters and run the harness executable directly (`hc run`); a harness without an adapter fails at launch instead of starting pi. If hc reports the agent blocked before its first turn (Claude's folder trust prompt), the start fails with a clear error. The profile's `args` are appended unchanged after those flags; the adapter does not interpret them. When a project configures `step_script`, the Herdr executor does not use `herdr agent start` (it can only type the bare harness name, which the tab's shell resolves through its own `PATH`): it types `step_script <absolute-harness-path> <launch-args...>` into the tab, waits until Herdr detects the agent as ready, and names it with `herdr agent rename`. The Orca executor types the same script wrapper with the absolute harness path into its terminal and waits for readiness. Command steps go through the same script as `step_script /bin/bash -c <command>`, so every process of a run executes in the same environment.

The herdr-core executor duplicates the launch-flag language (and appends profile `args` the same way), terminal naming, and command-summary helpers inside its own package rather than importing the herdr adapter; adapters do not depend on each other. `herdrcore` owns the `WindowClient` interface and never imports `herdrapp`; `herdrapp` depends on `herdrcore` only to compose the executor and implement that interface over the `herdr-app` CLI.

**Git adapter** (`adapters/git`) — inspection and worktree creation with the safety rules: never reset or check out an existing worktree; reattach read-only; a deleted worktree stays deleted until a human decides.

**HTTP API and embedded Web UI** (`adapters/httpapi`) — REST handlers and the embedded static browser dashboard under `adapters/httpapi/ui/` — `index.html`, `styles.css`, and native ES modules grouped by concern with `main.js` as the entry — served by the Go binary at `GET /` and `GET /ui/{file}`, with no framework, npm, build step, or external runtime dependency. The chat terminal is a generic WebSocket-to-PTY bridge (`terminal.go`, knowing nothing about runs) plus a thin handler that resolves the chat command with `app.ChatCommand` (the `defaults.chat.harness` profile through the executors' launch adapter, run in the project path as a direct child of the service, with the embedded chat instructions from `internal/prompts` appended to its system prompt and an environment that guarantees the `lassie` CLI resolves, so the chat agent can inspect runs and, once the user confirms, submit them (the confirmation is only an instruction in the prompt, not a gate: the chat is a shell in the user's account and could always reach the service's socket); `app.ChatCommand` assembles argv, directory, and environment, and the bridge only receives them) and, for attaching to a run's sessions, the executor's `SessionAttacher` command; xterm.js is vendored and embedded under `vendor/xterm` and served from `/assets/xterm/` (`ui/chat.js` mounts the terminals). Prompts, answers, and messages submitted from the Web UI's live-formatted composers are sent to `/v1/runs`, `/v1/runs/{id}/answer`, and `/v1/runs/{id}/message` as raw Markdown source text; the drawer's message composer serves a `running` run and a `succeeded` or `cancelled` run that still has a coordinator session, while a `failed` run gets a re-run prompt composer that submits its edited prompt to `/v1/runs` as a new run, copying its task artifacts. Files dropped or pasted into the new-run modal are submitted with the task as a multipart form, run cards show their artifact count, and the drawer lists the run's artifacts with links to open or download them from `/v1/runs/{id}/artifacts/{artifact}`. The drawer's Step Pipeline Graph annotates each step with the time spent on it, derived client-side from the run's event log, and shows the run's total elapsed time as a live counter while the run is not in a final state. UI tests read the embedded files and run extracted functions under `node`, and the module-load test imports the real module graph under a DOM stub.

**SQLite adapter** (`adapters/persistence/sqlite`) — repositories and migrations. Runs, steps, and events live in single transactions: a state change and its event commit together or not at all. Every event gets a never-reused sequence number (`AUTOINCREMENT`) in commit order and a copy of its run's source (read from the run row in the same transaction, so it outlives a deleted run), and each commit wakes the event stream's waiters, so `GET /v1/events/stream` reads new events from the ledger instead of polling it. Migrations are embedded and content-hashed; a modified migration is an error, because shipped migrations are immutable.

## Life of a coordinated run

```text
lassie run "task"
  └─ POST /v1/runs            → run queued (no workflow), worktree created from HEAD
  └─ scheduler claims (CAS)   → running, run_started event
  └─ setup_script (optional)  → runs once in the run directory; non-zero fails the run
  └─ executor, coordinated path:
       spawn coordinator      → run workspace's first tab, session persisted BEFORE any prompt
       briefing prompt        → protocol (concrete commands) + run facts + persona
       coordinator drives:    → select-workflow (triage, snapshot taken, title/slug refined;
                                             skipped when the workflow was preselected with -w)
                              → start-step  (worker spawned with the step's resolved
                                             harness profile in a fresh worktree
                                             workspace, `<step>` tab, session persisted, briefing delivered)
                              → wait-step   (long-poll until the worker settles)
                              → report-step (validated, step result written, state advances
                                             and the step tab is closed when close_tabs is enabled,
                                             or rewinds to an earlier step up to max_attempts)
       supervisor             → reloads the run after each coordinator turn; the
                                ledger is the truth, nothing settles twice
  └─ last report              → succeeded; OnSettled offers capacity to the queue
                                (teardown_script waits for lassie delete)
```

Failure paths: a dead coordinator is replaced (handoff from the event log) up to `max_deaths`; a failed step report with `--rewind-to` resets the plan back to the target step (recording `step_rewound`) until the target step's `attempts` reaches `max_attempts`, at which point the deterministic circuit breaker moves the run to `waiting_for_user` (`door: "max_retries"`); infrastructure errors fail the run; agent-level ambiguity waits for the user with a tagged door. On service restart, running runs with a persisted coordinator session reconnect automatically (`run_reconnected`, observing the live session) while runs interrupted before a session was persisted wait (`run_recovered`, reason `restart_interrupted`).

## The division of labor

| Concern | Owner | Why |
| --- | --- | --- |
| State transitions, capacity, recovery, retry circuit breaker (`max_attempts`) | Lassie (deterministic) | crash-safe, auditable, no guessing |
| Initial task title and slug derivation, slug / ID-prefix run resolution | Lassie (deterministic) | immediate human-readable identifiers without waiting on an LLM |
| Which workflow fits the task (and concise triage title) | coordinator (LLM) | judgment |
| How a worker is briefed | coordinator (LLM) | briefing quality is most of the work |
| Whether work is done | coordinator (LLM), verified against the diff | trust is earned by verification |
| What "done" means | the workflow author (step intents) | intent belongs to the plan |
| Outcome records | Lassie (server-side step results) | agents never need write privileges |
| Which files are worth keeping (artifacts) | coordinator (LLM); Lassie stores the copies | judgment, without giving agents write access to the artifacts directory |

## Prompt sources

Lassie's own prompt texts live in `internal/prompts/*.md`, embedded into the binary at build time: the built-in coordinator persona and the coordinator protocol. Project-level personas come from the `coordinators:` registry (`prompt` or `prompt_file`); a referenced persona replaces the persona layer only — the protocol layer is code-owned and travels with every briefing, never overridable.

## Testing discipline

Two groups, enforced by build tags:

- **Unit tests** (default) run with no external tools. Every adapter keeps its external interaction behind a small interface, and tests feed canned responses — the fakes encode the real CLI's observed contract, which is why the real-herdr end-to-end test exists to keep them honest.
- **Integration tests** (`-tags integration`) talk to real `git`; the Herdr end-to-end test additionally requires `LASSIE_E2E_HERDR=1` and drives real pi sessions: preselected `-w` runs driven by a real LLM through the coordinator loop, and a triaged run driven through the same loop. The herdr-core end-to-end test requires `LASSIE_E2E_HERDCORE=1` and an `hc` binary on `PATH`, isolates its own core with `HC_SESSION` and scratch XDG directories, and skips when `hc` is unavailable. The herdr-app end-to-end test requires `LASSIE_E2E_HERDRAPP=1`, `herdr-app` with a running window, and `hc`, verifies the run's space and tabs in `herdr-app ls`, and closes only the space(s) the test created. The Orca executor is covered by unit tests with a fake `CommandRunner`; there is no live Orca integration test yet. The T3 executor is covered by unit tests with a fake `Client` (and real `/bin/bash` for local command steps); because no `t3` binary is available, there is no T3 integration test yet.

`make check` is the minimum bar; `make test` is the full suite.
