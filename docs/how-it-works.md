# How it works

What happens, in order, from the moment you submit a task until the run is settled. The terms are defined in the [glossary](glossary.md); the layers behind them are in the [architecture](architecture.md).

## The pieces

- **The service** (`lassie up`) is one background process. It owns the state, spawns the agents, and answers the CLI, the Web UI, and the [HTTP API](http-api.md).
- **The ledger** is the service's SQLite database: runs, steps, and an append-only event log. Every change of state is written there together with the event that explains it.
- **The coordinator** is a coding agent that acts as the run's manager. Lassie starts one per run. It picks the workflow, briefs the workers, checks their work, and reports each step.
- **Workers** are coding agents that do the work of one step each. They do not report to Lassie; the coordinator does.
- **The executor** is how Lassie starts and watches agents. Today it drives agents inside [Herdr](https://herdr.dev); see [Executors](#executors).
- **The harness** is the coding agent that runs as coordinator and workers. It is [pi](https://github.com/badlogic/pi-mono) or [Claude Code](https://docs.claude.com/en/docs/claude-code); see [Harnesses](#harnesses).

Lassie does the deterministic part: states, limits, retries, records. The coordinator does the judgment part: which plan fits, how to brief, whether the work is really done.

## Life of a run

### 1. You submit a task

```bash
lassie run "Fix the pagination off-by-one"
```

The CLI, the Web UI, and `POST /v1/runs` all do the same thing. Lassie:

- finds the project (from your current directory, or `--project <name>`),
- creates the run's private Git worktree from the project's committed `HEAD` (when the project uses worktrees),
- derives a short title and a slug from your text,
- stores the run as `queued`.

With `-w <workflow>` the workflow is preselected. Without it, the coordinator chooses one later.

### 2. The scheduler starts it

When a slot is free (`limits.max_parallel_runs`), the scheduler claims the run and moves it to `running`. If the project has a `setup_script`, it runs in the run's directory first (and again later, before new input reaches the coordinator; see [configuration](configuration.md#lifecycle-hooks-setup_script-teardown_script)). A non-zero exit fails the run before any agent starts.

The scheduler does not poll. It reacts to a new submission, to a run that settles, and to `lassie reload`.

### 3. The coordinator is briefed

Lassie starts the coordinator session and saves its identifiers before sending anything, so a crash never loses track of it. Then it sends one opening message, the briefing, in three layers:

1. **Protocol**: the exact `lassie coordinator ...` commands for this run, with the run ID already filled in.
2. **Run facts**: the task, the workflow catalog (or the preselected workflow), every step with its intent and state (the steps of a parallel group listed together under the group), the run's [artifacts](glossary.md) with their absolute paths (including the files you attached to the task), and the event history. Everything is in the message; the coordinator does not need to look anything up.
3. **Persona**: Lassie's built-in manager text, or the project's own coordinator from `coordinators:`.

### 4. Triage

If no workflow was preselected, the coordinator chooses one:

```text
lassie coordinator select-workflow --run <id> --workflow bug-fix --reason "..."
```

It can also pass `--title` to refine the run's title. Lassie accepts this once per run, and only for a workflow in the project's allowlist that has a description. It takes an immutable snapshot of the workflow, so later edits to the file never change a running plan.

### 5. The step loop

For each step, in order, the coordinator runs:

| Command | What Lassie does |
| --- | --- |
| `start-step --prompt "<briefing>"` | Starts a fresh worker in the run's worktree, with that step's harness profile, and delivers the coordinator's briefing to it. |
| `wait-step` | Blocks until the worker finishes its turn, then prints its state and the end of its screen (its final answer; screen text, so a long answer may be cut). |
| *(the coordinator inspects the work: reads the diff, runs the checks)* | Nothing. This is the coordinator's judgment. |
| `report-step --status succeeded\|failed --summary "..."` | Writes the step's result, then advances the run. |

At any point, also after the run settled, the coordinator can keep files a worker produced (a plan to review, screenshots, a proof video) as artifacts with `add-artifact --step <step> --file <path>`, or `add-artifact --file <path>` for the run as a whole. Lassie copies them, and you open them from the run in the Web UI.

**Command steps** (a shell command in the workflow, such as `make test`) skip the worker and the judgment. `start-step` runs the command in a visible terminal and the exit code settles the step: `0` succeeds, anything else fails.

#### Parallel groups

A [parallel group](configuration.md#parallel-groups) is a set of steps meant to run at the same time. The coordinator starts every child with `start-step` before it waits on any of them:

- An **agent child** starts its worker and returns at once, as usual.
- A **command child** also returns at once: the command runs on in the background and Lassie settles it from the exit code. `wait-step` on it blocks until the command finishes and prints `succeeded` or `failed`.

The coordinator then waits on all open children at once (`wait-step --step a --step b`), which returns as soon as the first of them settles. It checks and reports that child (agent children only; command children are already settled), then waits again on the children still open. The group settles when its last child settles:

- every child succeeded: the plan moves on to the step after the group;
- any child failed: the group fails. A failed child does not stop its siblings or the run by itself; Lassie waits for all of them first.

A failed group fails the run unless the coordinator rewinds. The rewind goes on the report that settles the group's last child (`report-step --status failed --rewind-to <target>`); an earlier report in the group that asks for a rewind is refused. The target is the group itself (every child runs again) or an earlier step, never a single child. When a command child settles the group last, there is no report to rewind on, so the coordinator should report a failed agent child after the command children have finished.

Lassie applies every change to a run under a per-run lock, on the latest state, so children settling at the same moment never overwrite each other.

### 6. When a step fails

The coordinator has three options:

- **Fail the run**: `report-step --status failed`.
- **Rewind**: `report-step --status failed --rewind-to <step>` sends the plan back to an earlier step (or the same one) to try again. Each step has `max_attempts`. When a rewind reaches that limit, Lassie stops retrying and the run waits for you instead. A rewind to a parallel group checks each child's own `max_attempts`.
- **Ask you**: `request-user --question "..."` moves the run to `waiting_for_user`. You answer with `lassie answer <run> "..."` or from the Web UI, and the coordinator gets your answer as a new message and continues.

### 7. The run settles

The last successful report settles the run as `succeeded`. Then:

- the slot is freed and the next queued run starts,
- the worktree, its `lassie/<run-id>` branch, the step results, the artifacts, and what `setup_script` prepared stay until you remove them with `lassie delete`, which runs the project's `teardown_script`. The coordinator stays reachable for messages until then.

`lassie events <run>` shows the full trail: every transition, spawn, triage decision, report, and answer.

## When things go wrong

- **The coordinator crashes or stops early** without settling the run: Lassie starts a new one and briefs it from the event history, so it continues where the last one stopped. After `max_deaths` failures in a row, the run waits for you.
- **The coordinator is blocked** (it asks a question in its terminal): the run moves to `waiting_for_user`. A blocked worker is reported to the coordinator by `wait-step`, and the coordinator decides what to do.
- **The service restarts**: runs that were `running` and have a persisted coordinator session reconnect automatically with a `run_reconnected` event. Lassie observes the live coordinator session (never resending its briefing), keeps supervising it, and the worker sessions it spawned remain reachable by their saved names. A coordinator that died or stopped early is replaced from the event history as usual. Runs interrupted before any coordinator session was persisted move to `waiting_for_user` with a `run_recovered` event; answer them (`lassie answer` or the Web UI) to continue.
- **A request breaks the rules** (a second triage, a report for a step that never started): Lassie rejects it, and nothing changes.

Anything ambiguous ends in `waiting_for_user`. Lassie never guesses.

## Executors

The executor is the environment Lassie starts and watches agents in. You choose it with `defaults.executor`, which is read once when the service starts:

- `herdr`: real agents in Herdr panes (below).
- `fake`: a deterministic stand-in with no agents, to try the machinery. A step whose input contains "fail" fails.

The executor decides *where* agents run and how they are watched. *Which* agent runs there is the [harness](#harnesses).

### Herdr

[Herdr](https://herdr.dev) runs coding agents in terminal workspaces, tabs, and panes. Lassie drives it only through the `herdr` CLI, so you can watch every step live in Herdr, or step in at any moment.

#### Workspaces and tabs

- **Project workspace**: Lassie looks for the Herdr workspace that has the project's checkout open (`herdr worktree list`) and creates it if it is missing.
- **Run workspace**: each run gets its own workspace, labelled `🐶 <title>`. When the run has a worktree, it is opened as a workspace nested under the project's (`herdr worktree open`). Otherwise it is a plain workspace at the project path. If triage refines the title, the workspace is renamed.
- **Tabs**: the coordinator lives in the run workspace's first tab, named `coordinator`. Each step opens its own tab named after the step (`herdr tab create --no-focus`), so nothing steals your focus.

#### Starting a session

Every session is started in its pane with:

```text
herdr agent start <name> --kind <harness> --pane <pane> -- <launch flags>
```

The launch flags come from the [harness](#harnesses). The coordinator session also gets `LASSIE_RUN_ID`, `LASSIE_SOCKET`, and `LASSIE_BIN` in its environment, so the `lassie coordinator ...` commands it runs reach the service.

With a project `step_script` (for example, to run agents in a sandbox), Lassie types `<step_script> <harness-path> <launch flags>` into the tab instead, waits until Herdr sees the agent ready, and names it with `herdr agent rename`.

#### Prompting and watching

| What | Herdr command |
| --- | --- |
| Brief the coordinator and supervise it | `herdr agent prompt <coordinator> "<briefing>" --wait` |
| Deliver a worker's briefing, or your answer to the coordinator | `herdr agent prompt <agent> "<text>"` (no wait) |
| `wait-step` | `herdr agent wait <worker>`, then `herdr agent read <worker> --source recent-unwrapped --lines 200` |
| Run a command step | `herdr pane run <pane> "<command>; printf 'LASSIE-EXIT:%s' $?"`, then `herdr pane wait-output --regex 'LASSIE-EXIT:(\d+)'` |
| Close a succeeded step's tab (`close_tabs`) | `herdr pane close` |

The coordinator's briefing call returns only when the coordinator's turn ends. Lassie then reloads the run from the ledger:

- settled (`succeeded` or `failed`): done,
- `waiting_for_user`: the coordinator asked for you,
- still `running`: the coordinator stopped early, so Lassie replaces it (see [When things go wrong](#when-things-go-wrong)).

The Herdr agent state drives the rest. A worker that is `done` or `idle` has finished its turn, and the coordinator judges it. A `blocked` coordinator moves the run to `waiting_for_user`. A command step that runs longer than 15 minutes fails.

#### Stepping in

- `lassie attach <run>` attaches your terminal to the coordinator's session.
- `lassie attach <run> --takeover` moves the session out of Herdr's window into your terminal. Herdr still tracks it, so supervision keeps working, and the run keeps going when you detach.
- In the Web UI, the run detail has an `Attach` button for the coordinator and one on each step with a live session. It opens the session as a terminal in the browser (under `herdr`, `herdr-core`, and `herdr-app`). Closing it only detaches; the agent keeps running. What you type goes straight to the agent and is not recorded in the run's history. Under `herdr` only one client can be attached to a session at a time.
- You can also open the run's 🐶 workspace in Herdr and read or type in any tab.

### Unverified against a real T3

The `t3` executor is built against the T3 CLI surface documented from its docs; no `t3` binary was available to test against. Keep these assumptions in mind until they are checked against a real T3:

1. The command surface and flags are exactly `thread start <project> <msg|-> --provider --model --option k=v --title --json`, `thread send <id> <msg> [--wait]`, and `thread show <id> --json`. The minimum `t3` version is unpinned.
2. `thread send --wait` exit codes mean `0` done, `1` failed or stopped, and `2` needs input.
3. `thread start --json` prints the thread id in a form Lassie can parse, and unknown JSON fields are tolerated.
4. `thread show --json` exposes a normalized thread state (including a "needs input" spelling) and messages with a role; the state-spelling table in `client.go` is a guess.
5. T3 provider ids for Pi and Claude are `pi` and `claude`, and `--option effort=<low…max>` is accepted for Claude. Pi has no usable thinking option.
6. T3 has no rename and no close-thread command, so `RenameRunWorkspace` is a no-op, `close_tabs` has no effect, and threads persist after a run is deleted.
7. T3 has no blocking wait assumed: `observe` and `WaitStep` statelessly poll `thread show` every 2 s (a package variable, near zero in tests). A thread settles when it is `NeedsInput` (`blocked`), `Failed` or `Stopped` (`unknown`), or `Idle` with the assistant's message last (`done`); idle with the user's message last keeps polling.
8. The agent process inherits the **T3 server's** environment. The `## Environment` block in the briefing is the only channel for `LASSIE_RUN_ID`, `LASSIE_SOCKET`, `LASSIE_BIN`, `XDG_RUNTIME_DIR`, and `PATH`; whether agents obey it and whether the T3 server reaches Lassie's socket are unverified.
9. T3's default runtime mode may make workers block on permission approvals. Such a thread surfaces as `blocked` and is never auto-answered.

## Harnesses

The harness is the coding agent itself: the program that runs as the coordinator and as every worker. A **harness profile** names one way to launch it. Profiles are declared under `harnesses:` in `config.yaml`, and every `harness:` field (the defaults, `coordinators`, and workflow steps) holds a profile name. Each profile has a `type` (`pi` or `claude`), and optionally a `model`, a `thinking` level, and extra `args`. The type picks a launch adapter that turns the profile's `model` and `thinking` into that agent's own command-line flags. The executor passes those flags through when it starts a session.

```yaml
harnesses:
  pi-deepseek:
    type: pi
    model: opencode-go/deepseek
    thinking: medium
  claude-sonnet:
    type: claude
    model: sonnet
    thinking: low
    args: ["--dangerously-skip-permissions"]

defaults:
  harness: pi-deepseek          # workers
  coordinator:
    harness: claude-sonnet      # coordinators
```

Which profile runs where:

- **Workers**: the step's `harness`, falling back to `defaults.harness`.
- **Coordinator**: the project's entry in `coordinators:` (its `harness`, falling back to `defaults.coordinator.harness`), or `defaults.coordinator.harness` for the built-in persona.

There are no built-in profiles, and the model, thinking level, and args are set only in the profile, never on a step or coordinator. A step that wants a different model names a different profile. An unknown profile name is rejected when the configuration loads (or when a workflow is loaded, reloaded, or saved), and the thinking level is checked against the profile's type, and again in the adapter when the session starts, so a level a harness does not accept never reaches it.

A profile's `args` add extra arguments to the harness's launch command, after Lassie's own flags, for anything Lassie does not manage itself (for example a permission mode). Lassie does not check them.

### pi

[pi](https://github.com/badlogic/pi-mono) is a terminal coding agent, and a harness type (`type: pi`).

| Setting | pi flag | Values |
| --- | --- | --- |
| `model` | `--model` | a pi model pattern, such as `provider/id`; omitted when empty, so pi uses its own default |
| `thinking` | `--thinking` | `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`; omitted when empty |

So a step on a profile with `model: opencode-go/kimi-k3.1-pro` and `thinking: high` starts, under Herdr, as:

```text
herdr agent start <name> --kind pi --pane <pane> -- \
  --model opencode-go/kimi-k3.1-pro --thinking high
```

With `args: ["--foo"]` on that profile, the launch ends with `--thinking high --foo`.

### Claude

[Claude Code](https://docs.claude.com/en/docs/claude-code) is Anthropic's terminal coding agent (`type: claude`). It runs under every executor except `fake`.

| Setting | claude flag | Values |
| --- | --- | --- |
| `model` | `--model` | a Claude model alias, such as `sonnet` or `opus`, or a full model name; omitted when empty, so Claude uses its own default |
| `thinking` | `--effort` | `low`, `medium`, `high`, `xhigh`, `max`; omitted when empty. Claude has no `off` or `minimal` |

So a step on a `type: claude` profile with `model: opus` and `thinking: high` starts, under Herdr, as:

```text
herdr agent start <name> --kind claude --pane <pane> -- \
  --model opus --effort high
```

Under Orca, Lassie types the launch command into the terminal:

```text
claude --model opus --effort high
```

**Trust the project once.** Claude asks "do you trust this folder?" the first time it starts in a repository, and waits there. Lassie cannot answer that prompt, so the session never becomes ready and the run fails at start with an `agent_not_ready` error from Herdr. Under `herdr-core` and `herdr-app`, Lassie sees the agent blocked before its first turn and fails the start with an error that names the prompt; Lassie never answers it. Run `claude` once in the project's main checkout and accept. Claude Code 2.1.63 and later remember the answer for every worktree of that repository, so runs in Lassie's worktrees do not ask again. `--dangerously-skip-permissions` does not skip this prompt.

Unlike pi, Claude asks for permission before it runs commands or edits files, unless its own settings or flags say otherwise. Lassie passes no permission flag, so Claude follows its own settings (`~/.claude/settings.json` and the project's `.claude/settings.json`). When Claude waits for a permission answer, Herdr reports the agent as blocked:

- A blocked coordinator moves the run to `waiting_for_user`. Answer the prompt in its tab, then continue the run with `lassie answer <run-id> <reply>`.
- A blocked worker is reported to the coordinator, which cannot answer it and asks you.

To let Claude work unattended like pi, pass a permission flag through the profile's `args`, for example:

```yaml
harnesses:
  claude-unattended:
    type: claude
    args: ["--dangerously-skip-permissions"]

defaults:
  harness: claude-unattended
  coordinator:
    harness: claude-unattended
```

A narrower choice is `["--permission-mode", "auto"]`, or an allowlist such as `["--allowedTools", "Bash(lassie coordinator:*)"]` so the coordinator can at least run its own `lassie coordinator ...` commands without asking. Skipping permissions is safest inside a sandbox, through [`step_script`](configuration.md#step-script-step_script).
