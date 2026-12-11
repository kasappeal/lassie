# Configuration

Lassie reads two kinds of YAML: one global `config.yaml` and one file per workflow. Both are validated at service start (`lassie up` pre-flights them, so a broken setup fails in your terminal, not in a detached child's log).

## Filesystem locations

Everything derives from the XDG directories — redirect them and you get a completely separate Lassie installation:

| Content | Location |
| --- | --- |
| Configuration | `$XDG_CONFIG_HOME/lassie/config.yaml` |
| Workflow definitions | `$XDG_CONFIG_HOME/lassie/workflows/<name>.yaml` |
| Coordinator prompts | `$XDG_CONFIG_HOME/lassie/` (referenced by relative `prompt_file`) |
| Database (runs, events) | `$XDG_DATA_HOME/lassie/lassie.db` |
| Run artifacts (results) | `$XDG_DATA_HOME/lassie/artifacts/<run-id>/` |
| Run scratch (shared, writable) | `$XDG_DATA_HOME/lassie/scratch/<run-id>/` |
| Run worktrees | `$XDG_DATA_HOME/lassie/worktrees/<run-id>/` |
| Service log | `$XDG_DATA_HOME/lassie/lassie.log` |
| Socket / pid file | `$XDG_RUNTIME_DIR/lassie/lassie.sock`, `lassie.pid` |

On a normal Linux desktop these are `~/.config`, `~/.local/share`, and `/run/user/<uid>`.

## `config.yaml`

```yaml
version: 1

limits:
  max_parallel_runs: 2        # runs allowed in "running" at once; must be >= 1

defaults:
  executor: herdr             # fake | herdr — read once at service start
  harness: pi                 # the only harness today
  model:                      # fallback model for steps and coordinators
  thinking:                   # fallback thinking level for steps and coordinators
  setup_script:               # optional default setup script (relative to config.yaml or absolute)
  step_script:                # optional default step script (relative to config.yaml or absolute)
  teardown_script:            # optional default teardown script (relative to config.yaml or absolute)
  coordinator:
    harness: pi
    model:                    # built-in persona's model
    thinking:                 # built-in persona's thinking level (overrides defaults.thinking)
    max_deaths: 2             # dead coordinators tolerated before a run waits
    close_tabs: true          # close step tabs when a step succeeds

coordinators:                 # named manager personas (all fields optional
  builder:                    #   unless noted; unset values inherit from
    prompt_file: builder.md   #   defaults.coordinator)
    model: opencode-go/kimi-k3.1-pro
    thinking: high
    max_deaths: 3
    close_tabs: true

projects:
  my-project:
    path: /home/you/Projects/my-project   # required, absolute
    coordinator: builder                  # optional; omit for the built-in persona
    workflows: [quick-fix]                # optional allowlist for triage
    worktree: true                        # optional, see below
    setup_script: .lassie/setup.sh        # optional; relative to project path or absolute
    step_script: .lassie/step.sh          # optional; relative to project path or absolute
    teardown_script: .lassie/teardown.sh  # optional; relative to project path or absolute
```

### Field reference

- `version` — must be `1`.
- `limits.max_parallel_runs` — scheduler capacity. Additional runs wait `queued`. `waiting_for_user` runs hold their slot.
- `defaults.executor` — which executor drives runs: `fake` (deterministic, for testing the machinery; a step whose input contains "fail" fails) or `herdr` (real pi sessions). Read **once at service start**; changing it requires a restart.
- `defaults.harness` — must be `pi`.
- `defaults.model` — fallback model when a step or coordinator declares none.
- `defaults.thinking` — fallback thinking level (`off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`) when a step or coordinator declares none. Precedence is step / `coordinators.<id>.thinking` > `defaults.coordinator.thinking` > `defaults.thinking`.
- `defaults.setup_script`, `defaults.step_script`, `defaults.teardown_script` — optional default lifecycle and step scripts inherited by projects that do not declare their own. Relative paths resolve against the directory containing `config.yaml`.
- `defaults.coordinator.close_tabs` — whether to close a step's execution tab once the step succeeds (default `true`). The coordinator's own tab and any failed or waiting step tabs are never closed automatically.
- `coordinators` — named manager personas. Each entry needs exactly one of `prompt` (inline) or `prompt_file` (relative to the config file); `model`, `thinking`, `max_deaths`, and `close_tabs` are optional and inherit from `defaults.coordinator`. A project referencing a missing id is a configuration error.
- `projects.<name>.workflows` — the **allowlist**: what this project's coordinator may triage among. Every allowlisted workflow must declare a `description`. Omit the list and the coordinator may choose any registered workflow.
- `projects.<name>.setup_script`, `projects.<name>.step_script`, `projects.<name>.teardown_script` — optional per-project overrides for the run lifecycle and step scripts. Unset fields inherit from `defaults`; relative paths resolve against `projects.<name>.path`.
- `projects.<name>.worktree` — where a run executes:

| Setting | Git repository | Non-git directory |
| --- | --- | --- |
| unset | own worktree | runs directly in the path |
| `false` | runs directly in the path | runs directly in the path |
| `true` | own worktree | submission **fails** |

Worktree guarantees: created from the project's committed HEAD at submission (`base_commit`); Lassie never resets or checks out an existing worktree; reattachment after a crash is read-only; recreating a deleted worktree is a human decision. Uncommitted changes are never included.

### Lifecycle hooks (`setup_script`, `teardown_script`)

When configured on a project (or inherited from `defaults`), Lassie executes the lifecycle scripts with the run directory as working directory and the following environment variables:

- `LASSIE_RUN_ID` — the run ID
- `LASSIE_PROJECT` — the registered project name
- `LASSIE_PROJECT_PATH` — the project's absolute checkout path
- `LASSIE_RUN_DIR` — the directory where the run executes (the run's worktree path when using worktrees, or `LASSIE_PROJECT_PATH` otherwise)
- `LASSIE_RUN_SCRATCH` — the run's scratch directory (`$XDG_DATA_HOME/lassie/scratch/<run-id>`), created by Lassie before `setup_script`

Execution timing:

- `setup_script` runs **once** when a claimed run starts executing (`queued → running`), before the coordinator or any step runs. A non-zero exit fails the run immediately (and still invokes `teardown_script` so partial setup resources can be cleaned up).
- `teardown_script` runs **once** when a started run settles to a terminal state (`succeeded`, `failed`, or `cancelled`). Moving to `waiting_for_user` does **not** run `teardown_script`, because the run and its sessions remain live for `lassie attach` and `lassie answer`; cancelling a run that is still `queued` (and never ran `setup_script`) also skips `teardown_script`.

A settled run's coordinator tab stays open so its session can be read, but everything `teardown_script` removed is gone. A `step_script` session that routed shell commands into a container has nothing left to route them into: the coordinator protocol tells the coordinator to answer questions about a settled run instead of running commands or editing its worktree, and a step script whose sandbox is gone should say so rather than report the sandbox runtime's own error.

### Step script (`step_script`)

When `step_script` is configured on a project (or inherited from `defaults`), Lassie launches every process of a run through that script: the coordinator session, every agent step, and every command step. The script receives the program to run and its arguments, and must eventually `exec` them (directly, or inside a sandbox or container):

```sh
<step_script> <program> [args...]
# agent session (coordinator or agent step):
<step_script> /path/to/pi --model … --thinking …
# command step:
<step_script> /bin/bash -c '<rendered run command>'
```

- For agent sessions, `$1` is the resolved path to the real harness executable on the host, and `"${@:2}"` are the launch flags (`--model`, `--thinking`).
- For command steps, the arguments are `/bin/bash -c <command>`; the step's exit code is the script's exit code.
- Lassie types the full command (script, absolute harness path, flags) into the session's terminal, so the shell's own `PATH` setup cannot bypass the script. The script must keep the harness in the foreground of that terminal (`exec "$@"`, or `exec bwrap ... -- "$@"`): Herdr detects the agent there and Lassie waits up to 60 seconds for it to be ready.
- Environment variables provided to `step_script`:
  - `LASSIE_RUN_ID` — the run ID
  - `LASSIE_ROLE` — `"coordinator"` for the coordinator session, `"worker"` for agent and command steps
  - `LASSIE_STEP_ID` — the step ID (set when `LASSIE_ROLE=worker`)
  - `LASSIE_PROJECT` — the registered project name
  - `LASSIE_PROJECT_PATH` — the project's absolute checkout path
  - `LASSIE_RUN_DIR` — the directory where the session executes (worktree path or project path)
  - `LASSIE_RUN_SCRATCH` — the run's scratch directory (see [Scratch directory](#scratch-directory))
  - `LASSIE_SOCKET` and `LASSIE_BIN` — the Lassie Unix socket and binary path (set when `LASSIE_ROLE=coordinator`)

### Scratch directory

Every started run gets one scratch directory, `$XDG_DATA_HOME/lassie/scratch/<run-id>/`, created by Lassie before `setup_script` and removed with the run on `lassie delete`. It is the run's shared writable place: it survives step sessions, session restarts, and `waiting_for_user`, and every session and command of the run receives its path as `LASSIE_RUN_SCRATCH`.

Use it when the harness and the shell commands it runs do not share a filesystem. A `step_script` that runs the harness in one sandbox and routes commands into a container sees two different `/tmp` directories, so a file one side writes is invisible to the other, and both disappear with the session. The scratch directory is on the host: mount it at the same absolute path in every place the run touches (the harness sandbox and the container), and pass `LASSIE_RUN_SCRATCH` through to the container. The scratch directory's *contents* are the agents' business; Lassie only owns the directory's lifetime.

## Workflow files

One file per workflow; the file name is the workflow name used by `lassie run -w <name>` and shown to the coordinator during triage.

```yaml
version: 1
name: quick-fix
description: 'Fix a small, well-understood problem with one focused change and a verification pass.'

steps:
  - id: implement
    type: agent
    prompt: |
      Fix the following problem: {{ task.input }}
```

### The description is load-bearing

`description` is what the coordinator triages on. Write it for an LLM choosing between plans, not for humans scanning a list — say what kind of task the workflow is for and what it does. Allowlisted workflows without a description are rejected at triage.

### Step fields

| Field | Applies to | Meaning |
| --- | --- | --- |
| `id` | all | unique step id, referenced by later prompts |
| `type` | all | `agent` (worker judgment) or `command` (deterministic shell step) |
| `max_attempts` | all | optional retry ceiling when rewinding to this step (integer `>= 1`, default `1`); reaching it trips the `max_retries` circuit breaker into `waiting_for_user` |
| `prompt` | agent | inline prompt template (exactly one of `prompt` / `prompt_file`) |
| `prompt_file` | agent | relative path to a template file next to the workflow file |
| `harness` | agent | optional; only `pi` (or empty) today |
| `model` | agent | model pattern for this step's session, e.g. `provider/id` |
| `thinking` | agent | thinking level: `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max` |
| `title` / `message` | approval | reserved (approval not executed yet) |
| `run` | command | shell command to execute; template variables allowed |

### Command steps

A `type: command` step runs **no agent**: Lassie opens a fresh shell tab in the run's workspace, submits the rendered command (visible in the terminal as it runs; through the project's [`step_script`](#step-script-step_script) when one is configured), and waits for its exit code — Lassie appends an exit-code sentinel, so success or failure is the shell's own verdict, never a judgment. The command's visible output becomes the step summary — the last lines, plus the earlier `FAIL`/`panic:` lines when it fails, so a long test log still names the failing package; a non-zero exit fails the run (a deterministic step's failure is a real outcome, not an ambiguity to wait on). When `close_tabs` is enabled, a command step's shell tab is closed automatically on exit code `0`, and kept open on a non-zero exit code for inspection. Command steps run in coordinated runs too: the coordinator starts them, but Lassie executes and settles them itself — the coordinator neither briefs nor reports them.

A step's agent session is launched with its resolved settings (`model` falls back to `defaults.model`, `thinking` falls back to `defaults.thinking`): every step gets its own worker, launched with that step's settings.

### Prompt templates

Templates may reference:

- `{{ task.input }}` — the task text from `lassie run`
- `{{ project.name }}` — the registered project name
- `{{ steps.<id>.summary }}` — the result summary of an earlier step

Braces must be balanced; referencing a step that has not run yet is a load-time error.

### Snapshots and immutability

When a run is created, Lassie takes an immutable snapshot of the workflow — rendered prompt files included. Editing the file afterwards affects only new runs; a run's history stays reproducible.

## Reloading configuration

`lassie reload` (or `POST /v1/reload`) re-reads `config.yaml` and validates every workflow file in `$XDG_CONFIG_HOME/lassie/workflows/` inside the running service.

- **All-or-nothing validation**: Lassie validates `config.yaml`, checks that every coordinator `prompt_file` can be read, resolves every workflow file (including step `prompt_file` templates), and verifies that every project allowlist entry names an existing workflow with a non-empty `description`. If any check fails, the reload is rejected and the previous configuration stays active.
- **Executor changes require a restart**: `defaults.executor` is bound when the service starts. A reload that changes `defaults.executor` is rejected; run `lassie down && lassie up` to switch executors.
- **New work and capacity**: updated projects, defaults, coordinators, workflow definitions, and `limits.max_parallel_runs` apply immediately to future submissions and future scheduling claims. Raising `max_parallel_runs` immediately claims queued runs up to the new limit; lowering it does not interrupt runs that are already executing.
- **Per-run configuration snapshots**: when the scheduler claims a run (`queued → running`), Lassie pins a snapshot of the active `config.yaml` for that run ID until the run settles (`succeeded`, `failed`, or `cancelled`). While running (or `waiting_for_user`), the run continues to use the project path, coordinator settings, default model/thinking, and lifecycle/harness scripts from the snapshot it started with. Because per-run config snapshots live in service memory (unlike workflow snapshots, which are persisted in the database), a run that was left in `waiting_for_user` across a full service restart will fall back to the newly loaded `config.yaml` when resumed or cancelled after the restart.
