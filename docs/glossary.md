# Glossary

Lassie's vocabulary, one term at a time. These names appear in the CLI, the API, the configuration, and the event log — the glossary is the contract between them.

## The factory

**Lassie** — the control plane: a background service plus a thin CLI. It owns state, enforces the rules, and drives agents; it never does the engineering work itself.

**Service** — the single background process (started by `lassie up`) that owns the database, spawns sessions, and answers the CLI and API. Only the service touches state.

**Ledger** — the SQLite state plus the append-only event history. Every transition, spawn, report, and human answer is an event; the ledger is the only complete record of what happened and why.

**Event stream** — the live feed of every run's ledger events (`GET /v1/events/stream`, Server-Sent Events), in commit order. Each event carries a **sequence number** assigned when it is stored and never reused, so a client that reconnects with the last sequence it saw gets everything it missed. Deleting a run removes its history but leaves one `run_deleted` event, so deletions reach clients too. Each event also carries its run's **source**, so a client can route it without looking the run up. It is how external tools react to runs without polling.

**Reconnect** — on service start, reattaching to a `running` run's persisted coordinator session by observing it (never re-prompting it), recorded as a `run_reconnected` event. The coordinator's live worker sessions stay addressable through their persisted names. A run interrupted before a coordinator session was persisted moves to `waiting_for_user` and records `run_recovered` instead.

**Executor port** — the interface between Lassie and the outside world of agent environments. One implementation per environment; today: Herdr, herdr-core, herdr-app, Orca, and T3 Code. Swapping environments changes this layer and nothing else.

**Environment** — the tool Lassie drives agents through (Herdr, herdr-core, herdr-app, Orca, or T3 Code today). Selected once at service start via `defaults.executor`.

**Harness** — the agent itself: `pi` or `claude`, the profile's `type`. A **launch adapter** per harness type translates settings like model and thinking level into that harness's own launch flags.

**Chat** — a live conversation with a harness about a project, opened from the Web UI before launching a run, so you can explore and shape the work first. It is a real terminal in the browser running the `defaults.chat.harness` profile in the project's checkout (not a worktree), as a direct child of the service. It is not a run: it has no workflow, no coordinator, and no ledger events, and it is not persisted: closing the terminal kills the process. What the agent may change is up to the profile's `args` (for example pi's `--tools read,grep,find,ls` for read-only). A chat's agent can use the `lassie` CLI from its shell to inspect runs and, after the user confirms, submit new ones for the project; the runs it submits are ordinary runs with no parent. A chat agent is told this in a system prompt, so the confirmation is an instruction to the agent, not a gate: the profile's `args` are the only enforcement.

**Harness profile** — a named way to launch an agent, declared under `harnesses:` in `config.yaml`: a `type` (`pi` or `claude`, which selects the launch adapter), plus optional `model`, `thinking`, and `args`. `args` is a list of extra arguments for flags Lassie does not manage, such as a permission mode; Lassie passes them unchanged after its own flags. Every `harness:` field in the configuration and in workflow steps holds a profile name, and there are no built-in profiles. A profile is the only place `model`, `thinking`, and `args` are set. Under `t3`, `type` selects the T3 provider, `model` is a T3 model slug, Claude `thinking` becomes `--option effort=<level>`, and Pi `thinking` plus `args` are rejected for every run-launched profile (chat excluded).

**`setup_script`** — an optional user script run when a run starts executing in its run directory, before the coordinator or any step runs, and again before an answer or a settled-run message reaches the coordinator (so it must be safe to run again). Configured in `defaults.setup_script` (relative to `config.yaml` or absolute) and optionally overridden per project in `projects.<name>.setup_script` (relative to `projects.<name>.path` or absolute).

**`step_script`** — an optional user script that wraps every process Lassie launches for a run: the coordinator session, every agent step, and every command step (despite the name, the coordinator goes through it too). It receives the program and its arguments and runs them, e.g. inside a sandbox (`bwrap`, `podman`, `devcontainer`). Configured in `defaults.step_script` and optionally overridden in `projects.<name>.step_script`. Under the `t3` executor a non-empty resolved `step_script` is a configuration error naming the project.

**`teardown_script`** — an optional user script run when the run is deleted (`lassie delete`), and when `setup_script` fails. It does not run when a run settles (`succeeded`, `failed`, `cancelled`), because the coordinator session outlives settlement and may be messaged again. Configured in `defaults.teardown_script` and optionally overridden in `projects.<name>.teardown_script`.

## Work

**Project** — a registered directory (`projects.<name>` in config.yaml) with an absolute path. Runs execute inside it — or in a worktree of it.

**Workflow** — a named, versioned plan (`workflows/<name>.yaml`): ordered steps, each with an intent. Described for triage by its `description`.

**Workflow revision** — the lowercase hex SHA-256 hash of a workflow file's raw bytes, returned by workflow reads and echoed on update. It is an opaque optimistic-concurrency token: an update whose revision does not match the file on disk is rejected with `409` and leaves the file untouched. `modified` (file mtime) is display-only and never used for conflict detection.

**Allowing project** — every registered project whose [allowlist](#allowlist) (`projects.<name>.workflows`) contains the workflow's name. Allowlisted workflows must exist with a non-empty `description` and readable step `prompt_file`s; deletion is blocked while any project allows the workflow.

**Step** — one unit of a workflow. `agent` steps are done by a coding agent (judged by the coordinator); `command` steps are deterministic shell commands run by Lassie itself in a visible terminal (except under `t3`, where they run as local subprocesses not visible in a terminal), settled by their exit code; `approval` steps are declared but not yet executed.

**Parallel group** — a `type: parallel` step that holds two or more agent or command steps (its **children**) meant to run at the same time. The group succeeds when all its children succeed; it has no prompt or summary of its own, and each child keeps its own `max_attempts`. A failed child fails the group only once all its siblings have settled.

**Task** — the text the developer submits with `lassie run` (`task.input`, rendered into step prompts as `{{ task.input }}`), paired with a concise human-readable **title** (`task.title`, up to 60 characters) and a lowercase kebab-case **slug** (`task.slug`, up to 40 characters). Lassie derives the initial title and slug deterministically from the task input (unless `--title` is passed on submission), and the coordinator can refine both during workflow triage.

**Run** — one execution of a task through a workflow: the primary object with an ID (addressable in the CLI and API by exact ID, task slug, or a unique ID prefix of at least 6 characters), states (`queued → running → succeeded | failed | cancelled`, with `waiting_for_user` as a holding state), steps, and an event history. Settled runs (`succeeded`, `failed`, `cancelled`) and their worktrees, artifacts, and workspaces can be removed with `lassie delete`.

**Source** — an optional opaque string attached to a run at submission (`source` in `POST /v1/runs`, `lassie run --source`), such as `github-personal:kasappeal/lassie#12`. Lassie stores it, returns it on the run, filters by it (`GET /v1/runs?source=`), and copies it onto every event of the run, but never interprets it: it tells an outside tool where the run came from so it can send the run's events back there. Empty means no source. A run started with `lassie run` from inside a coordinator session (`$LASSIE_RUN_ID` set) inherits that run's source unless `--source` is passed.

**Snapshot** — the immutable copy of a workflow taken when a run is created (including prompt files, persisted with the run), and the in-memory copy of `config.yaml` pinned for a run when the scheduler claims it until it reaches a terminal state. Later edits and `lassie reload` calls affect only new work.

**Coordinated run** — a run whose steps are driven by a coordinator. Submitted with just a task, it starts with no workflow and the coordinator triages among the project's allowlist; submitted with `-w <workflow>`, it starts with that workflow preselected and the coordinator skips triage.

## The coordinator

**Coordinator** — a harness instance acting as engineering manager for one run. It triages the workflow, spawns and briefs workers, waits on them, verifies their work, and reports step outcomes. Judgment is its job; the state machine stays Lassie's.

**Worker / step agent** — a harness instance spawned for one step's work, briefed by the coordinator.

**Persona** — the coordinator's manager text: Lassie's built-in default (embedded in the binary) or a named entry from the `coordinators:` registry referenced by the project.

**Briefing** — the coordinator's opening prompt: protocol (the CLI contract, with the run id already substituted; the binary is invoked as `lassie` from PATH), run facts (task, catalog, step intents and states, event history — injected directly, nothing fetched), and the persona.

**Triage** — the coordinator's choice of workflow (and optionally a concise 3–7 word task title and derived slug), recorded as a `workflow_selected` event with its reason, title, and slug. Allowed once, only within the project's allowlist, only for workflows that have a description.

**Rewind** — moving a coordinated run back to an earlier step (or the current step) when a step report fails (`--status failed --rewind-to <step>`). Lassie resets the target step and every step through the failed step back to `pending`, increments each rewound step's attempt counter, and records a `step_rewound` event. The target may be a parallel group (all its children run again) but not a single child; inside a group, only the report of the last open child may rewind, and the rewind resets the whole group.

**`max_attempts` (circuit breaker)** — the deterministic retry ceiling on a workflow step (defaults to `1`). When a rewind increments the target step's `attempts` to at least `max_attempts` (for a parallel group target: any child's own `attempts` to its own `max_attempts`), Lassie trips the circuit breaker: instead of rewinding blindly or failing the run, it moves the run to `waiting_for_user` (`door: "max_retries"`) with the steps reset to `pending` at the target step so the coordinator can resume after the user answers.

**Handoff** — what happens when a coordinator dies or stops early: a fresh coordinator is spawned and briefed from the event history ("your predecessor ended; continue where it says"). After `max_deaths` consecutive failures the run waits for the user.

**Takeover** — `lassie attach --takeover` moving a Herdr-run session out of Herdr's window into the calling terminal. Herdr keeps tracking the session, so supervision and replacement are unaffected; detaching leaves the run running. Herdr-only: Orca and T3 runs have no attachable session.

**User message** — a message the user sends to a run's persisted coordinator session (`lassie message`, `POST /v1/runs/{id}/message`), for a `running` run and for a settled one (`succeeded`, `failed`, `cancelled`). Prompt delivery only: the run state does not change and a `user_messaged` event is recorded. The settled framing tells the coordinator to answer questions about the finished run from what it already knows, without editing the settled worktree — a request for new work is handled by the coordinator itself, which submits a new run (`lassie run`) and tells the user it is queued. Distinct from an *answer*, which resumes a `waiting_for_user` run.

## Where agents live

**Space** — under the `herdr-app` executor, one Herdr Desktop space per run, named `🐶 <title>` (the explicit or coordinator-refined task title, falling back to a title derived from the task input, then the run ID) with its folder set to the run worktree or project path and no focus stealing. The space id is persisted in run metadata as `workspace_id` before the first terminal launches, so it is non-empty when the desktop window was reachable; triage refinements rename the space, and deleting a run closes it (ending its terminals). If `herdr-app` is unavailable or any window call fails, the run continues headless like `herdr-core` with no space, labels, or tab ids.

**Tab** — under the `herdr` and `herdr-app` executors, a named session container: `coordinator` for the coordinator (and replacements), `<step>` for a step worker and `<step>` for a command step. Under `herdr`, tabs live in the run's workspace; under `herdr-app`, tabs live in the run's Herdr Desktop space, and the coordinator launches into its own named tab (an auto-created shell tab is closed best-effort when its id is known). Under `herdr-core`, terminals are flat named sessions with no tabs.

**Workspace** — under the `herdr` executor, a Herdr workspace. Each project has one at its checkout, labelled with the project key (`lassie`); Lassie finds it through Herdr's worktree source (Herdr resolves the repository, so a renamed workspace is still found) and creates it when it is not open. Each run has its own workspace, labelled `🐶 <title>` (the human-readable task title, falling back to a title derived from the task input, then the run ID): a worktree workspace nested under the project's workspace when the run has a worktree, otherwise a plain workspace at the project path. Triage may refine the title, and the coordinator service renames the workspace to match. Tabs are short: `coordinator` for the coordinator, `<step>` for step workers and command steps. Under `herdr-core`, terminals are a flat named namespace: there are no workspaces or tabs, and the workspace identifier is empty. Under `herdr-app`, the run's container is a Herdr Desktop Space (see above), whose id is stored in the same `workspace_id` metadata key; a run does not get a Herdr workspace.

**Root pane** — under the `herdr` executor, the first tab's pane of a run workspace, renamed to the session that uses it: `coordinator`. Every later session opens its own tab. When the first tab is occupied (a coordinator replacement) or has been closed, the new session opens a tab instead. `herdr-core` and `herdr-app` have no root pane: every session is its own named `hc` terminal, and `herdr-app` gives each one its own named tab in the run's space.

**Orca workspace** — under the `orca` executor, each project is one Orca repo at its path (`repo add`, as a folder when the path is not a Git repository), registered on first use and reused by every run, like a Herdr project workspace. A run with a worktree is an Orca worktree of that repo: Lassie's git worktree, which Orca sees as external, so Lassie sets the repo to list external worktrees (`repo set --external-worktree-visibility show`) and names the worktree `🐶 <title>` when Orca still names it automatically, refining it on rename (`worktree set --display-name`). A run without a worktree uses the project checkout itself and keeps its name. Everything is addressed by `path:`. Deleting a worktree run closes its terminals; the git adapter removes the worktree and Orca drops it. Under Linux the CLI is `orca-ide` (`orca` there is the GNOME screen reader); elsewhere `orca`, then `orca-ide`. Terminals are short: `coordinator` for the coordinator, `<step>` for step workers and command steps. Orca terminal handles are the session identity, and Orca sessions are not attachable (open the workspace in Orca instead).

**T3 thread** — under the `t3` executor, each session is one T3 thread, identified by its opaque thread id (persisted in run metadata as `agent_name`, and as `agent_name.<step>` for a step worker). A thread runs in the run directory as its T3 project, needs a locally running T3 server (`t3 serve` or `t3 service install`), and is titled `🐶 <title> · coordinator` or `🐶 <title> · <step>`. T3 threads are created with a short bootstrap message before the session id is persisted, then briefed with a separate send. T3 has no rename or close-thread command, so earlier threads keep their original title and threads persist after a run is deleted (`close_tabs` has no effect). T3 threads are not attachable; open the thread in T3 instead.

**Session** — one agent instance (a harness process, pi or claude, in a Herdr pane under `herdr`; a pi or claude program in a named terminal under `herdr-core` and `herdr-app`, shown in a named tab under `herdr-app`; a T3 thread under `t3`), identified by a name (the thread id under `t3`). Sessions persist their identifiers in run metadata before the first prompt (under `t3` after a short bootstrap creates the thread), so a crash never loses the ability to reattach. Every step runs in its own worker session, launched with that step's harness profile; the coordinator's and each step's live session is attachable under `herdr`, `herdr-core`, and `herdr-app`; under `orca` the terminal handle is the session identity, and under both `orca` and `t3` sessions are not attachable. The executor clears a session's name when the agent exits, is released, or is replaced; a *gone session* can never be prompted again, so answers and messages to it fail with a named `agent session no longer exists` error instead of raw executor output, and the run must be cancelled and resubmitted rather than retried.

**Attach** — connecting your terminal to a session (`lassie attach`). Under the `herdr` executor, optionally with takeover (moving it out of Herdr's window); under `herdr-core` and `herdr-app`, `hc attach` (takeover is rejected); rejected with a clear error under `orca` and `t3`. The Web UI attaches too, as a terminal in the browser opened from the run detail (an `Attach` button on the coordinator and on each step with a live session), under `herdr`, `herdr-core`, and `herdr-app`. Closing it only detaches the client; the agent keeps running. Typing is allowed and goes straight to the agent, so unlike `lassie message` or an answer it is not recorded as a `user_messaged` event in the ledger. Under `herdr`, a session takes one attached client at a time: a second attach (another browser terminal, or `lassie attach`) fails with Herdr's "already has an attached client" message, while `hc attach` allows several viewers. The Web UI and `lassie attach` use the same attach command per executor.

## Web UI

**Settings** — the hash-routed Web UI page opened from the header gear (`#/settings/projects`), with five tabs in fixed order: Projects, Workflows, UI, Terminal, and Keybindings. Legacy `#/projects…` and `#/workflows…` hashes, bare `#/settings`, and unknown settings routes redirect to their canonical Settings hash. The keyboard shortcuts tab is inline, and `Close` (not Escape) leaves Settings; unsaved editors in the Projects and Workflows tabs guard navigation with a discard confirmation.

**Terminal preferences** — browser-local xterm.js settings for the Web UI's chat and attach terminals, stored in `localStorage` under `lassie.terminal.*` (keys `lassie.terminal.fontSize`, `lassie.terminal.lineHeight`, `lassie.terminal.fontFamily`, `lassie.terminal.cursorStyle`, `lassie.terminal.cursorBlink`, and `lassie.terminal.scrollback`) and edited in the Settings Terminal tab. They are not server configuration, so each browser has its own. When a key is unset or invalid the default applies: font size `13`, line height `1`, font family `ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`, cursor style `block`, cursor blink on, and scrollback `1000`.

## Rules and records

**Worktree** — a run's private checkout (`~/.local/share/lassie/worktrees/<run-id>/`), created from the project's committed HEAD (`base_commit`) at submission. Lassie never resets or checks out an existing worktree; recreating a deleted one is a human decision.

**Step result** — the durable record of a step's outcome: `artifacts/<run-id>/result-<step>.json`, written by Lassie. Agent-step results come from the coordinator's `report-step`; command-step results from the command's output. Never written by agents. Not to be confused with an *artifact*.

**Artifact** — a file attached to a run and kept by Lassie under `artifacts/<run-id>/files/`, opened from the run in the Web UI and listed with its path in the coordinator's run facts. Its **origin** says who attached it: `task` (the user, when submitting the run: `lassie run --file`, or dropped or pasted into the Web UI's new-run composer), `step` (the coordinator, for one step: a plan to review, screenshots, a proof video), or `run` (the coordinator, for the run as a whole). Only the coordinator adds `step` and `run` artifacts (`lassie coordinator add-artifact`), at any time, also after the run settled; Lassie copies the files, so agents never write into the artifacts directory. A step shows only the artifacts of its latest attempt, and adding a file with the same origin, step, and name replaces the earlier one; replaced and older files stay on disk, for debugging, until `lassie delete`. Each addition is recorded in the ledger (`run_created` for task artifacts, `artifact_added` for the coordinator's). Submitting a failed run again from the Web UI copies its task artifacts to the new run. Distinct from a *step result*, and from *attach* (connecting a terminal to a session).

**`waiting_for_user`** — the designed holding state for anything ambiguous: a blocked agent, a dead coordinator past its budget. Never a guess.

**Door** — where a wait came from, tagged in the `run_needs_user` event: `manager` (the coordinator asked), `agent` (the environment reported blocked; Herdr and T3, since Orca never reports blocked), or `max_retries` (a step rewind reached the target step's `max_attempts` circuit breaker).

**`max_deaths`** — how many consecutively dead coordinators a run tolerates before waiting for the user. Coordinator-level setting, inheriting from the defaults.

**`close_tabs`** — under the `herdr`, `herdr-app`, and `orca` executors, whether a step's execution tab is closed automatically once the step succeeds (defaults to `true`). Coordinator-level setting, inheriting from `defaults.coordinator`. Cleanup is best-effort: the coordinator's own tab and any failed or waiting step tabs stay open for inspection. Under `herdr-app`, a step tab is closed only when its id was resolved and persisted as `pane_id.<step>`, and a command step's tab closes on exit code `0`. Under `orca` it closes the step's terminal. Under `herdr-core` and `t3` it has no effect: finished terminals and T3 threads stay open for inspection.

**Allowlist** — the workflows a project's coordinator may triage among (`projects.<name>.workflows`). Preselected `-w` runs may use any registered workflow, with a warning when outside the list. Projects whose allowlist contains a workflow are its **allowing projects**.
