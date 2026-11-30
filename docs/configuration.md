# Configuration

Collie reads two kinds of YAML: one global `config.yaml` and one file per workflow. Both are validated at service start (`collie up` pre-flights them, so a broken setup fails in your terminal, not in a detached child's log).

## Filesystem locations

Everything derives from the XDG directories — redirect them and you get a completely separate Collie installation:

| Content | Location |
| --- | --- |
| Configuration | `$XDG_CONFIG_HOME/collie/config.yaml` |
| Workflow definitions | `$XDG_CONFIG_HOME/collie/workflows/<name>.yaml` |
| Coordinator prompts | `$XDG_CONFIG_HOME/collie/` (referenced by relative `prompt_file`) |
| Database (runs, events) | `$XDG_DATA_HOME/collie/collie.db` |
| Run artifacts (results) | `$XDG_DATA_HOME/collie/artifacts/<run-id>/` |
| Run worktrees | `$XDG_DATA_HOME/collie/worktrees/<run-id>/` |
| Service log | `$XDG_DATA_HOME/collie/collie.log` |
| Socket / pid file | `$XDG_RUNTIME_DIR/collie/collie.sock`, `collie.pid` |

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
  harness_script:             # optional default harness launch script (relative to config.yaml or absolute)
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
    setup_script: .collie/setup.sh        # optional; relative to project path or absolute
    harness_script: .collie/harness.sh    # optional; relative to project path or absolute
    teardown_script: .collie/teardown.sh  # optional; relative to project path or absolute
```

### Field reference

- `version` — must be `1`.
- `limits.max_parallel_runs` — scheduler capacity. Additional runs wait `queued`. `waiting_for_user` runs hold their slot.
- `defaults.executor` — which executor drives runs: `fake` (deterministic, for testing the machinery; a step whose input contains "fail" fails) or `herdr` (real pi sessions). Read **once at service start**; changing it requires a restart.
- `defaults.harness` — must be `pi`.
- `defaults.model` — fallback model when a step or coordinator declares none.
- `defaults.thinking` — fallback thinking level (`off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`) when a step or coordinator declares none. Precedence is step / `coordinators.<id>.thinking` > `defaults.coordinator.thinking` > `defaults.thinking`.
- `defaults.setup_script`, `defaults.harness_script`, `defaults.teardown_script` — optional default lifecycle and harness launch scripts inherited by projects that do not declare their own. Relative paths resolve against the directory containing `config.yaml`.
- `defaults.coordinator.close_tabs` — whether to close a step's execution tab once the step succeeds (default `true`). The coordinator's own tab and any failed or waiting step tabs are never closed automatically.
- `coordinators` — named manager personas. Each entry needs exactly one of `prompt` (inline) or `prompt_file` (relative to the config file); `model`, `thinking`, `max_deaths`, and `close_tabs` are optional and inherit from `defaults.coordinator`. A project referencing a missing id is a configuration error.
- `projects.<name>.workflows` — the **allowlist**: what this project's coordinator may triage among. Every allowlisted workflow must declare a `description`. Omit the list and the coordinator may choose any registered workflow.
- `projects.<name>.setup_script`, `projects.<name>.harness_script`, `projects.<name>.teardown_script` — optional per-project overrides for the run lifecycle and harness launch scripts. Unset fields inherit from `defaults`; relative paths resolve against `projects.<name>.path`.
- `projects.<name>.worktree` — where a run executes:

| Setting | Git repository | Non-git directory |
| --- | --- | --- |
| unset | own worktree | runs directly in the path |
| `false` | runs directly in the path | runs directly in the path |
| `true` | own worktree | submission **fails** |

Worktree guarantees: created from the project's committed HEAD at submission (`base_commit`); Collie never resets or checks out an existing worktree; reattachment after a crash is read-only; recreating a deleted worktree is a human decision. Uncommitted changes are never included.

### Lifecycle hooks (`setup_script`, `teardown_script`)

When configured on a project (or inherited from `defaults`), Collie executes the lifecycle scripts with the run directory as working directory and the following environment variables:

- `COLLIE_RUN_ID` — the run ID
- `COLLIE_PROJECT` — the registered project name
- `COLLIE_PROJECT_PATH` — the project's absolute checkout path
- `COLLIE_RUN_DIR` — the directory where the run executes (the run's worktree path when using worktrees, or `COLLIE_PROJECT_PATH` otherwise)

Execution timing:

- `setup_script` runs **once** when a claimed run starts executing (`queued → running`), before the coordinator or any step runs. A non-zero exit fails the run immediately (and still invokes `teardown_script` so partial setup resources can be cleaned up).
- `teardown_script` runs **once** when a started run settles to a terminal state (`succeeded`, `failed`, or `cancelled`). Moving to `waiting_for_user` does **not** run `teardown_script`, because the run and its sessions remain live for `collie attach` and `collie answer`; cancelling a run that is still `queued` (and never ran `setup_script`) also skips `teardown_script`.

### Harness launch script (`harness_script`)

When `harness_script` is configured on a project (or inherited from `defaults`), Collie launches every agent session (both the coordinator and step workers) through that script:

```sh
<harness_script> <real-harness-executable> [launch-flags...]
```

- `$1` is the resolved path to the real harness executable on the host (e.g. `/path/to/pi`), and `"${@:2}"` are the step or coordinator launch flags (`--model`, `--thinking`).
- `PATH` inside `harness_script` is automatically restored to the service's original `PATH` (without Collie's internal shim directory), so `exec "$@"` or `exec bwrap ... -- "$@"` never recurses.
- Environment variables provided to `harness_script`:
  - `COLLIE_RUN_ID` — the run ID
  - `COLLIE_ROLE` — `"coordinator"` for the coordinator session, `"worker"` for step agent sessions
  - `COLLIE_STEP_ID` — the step ID (set when `COLLIE_ROLE=worker` in a coordinated run)
  - `COLLIE_PROJECT` — the registered project name
  - `COLLIE_PROJECT_PATH` — the project's absolute checkout path
  - `COLLIE_RUN_DIR` — the directory where the session executes (worktree path or project path)
  - `COLLIE_SOCKET` and `COLLIE_BIN` — the Collie Unix socket and binary path (set when `COLLIE_ROLE=coordinator`)

## Workflow files

One file per workflow; the file name is the workflow name used by `collie run -w <name>` and shown to the coordinator during triage.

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

A `type: command` step runs **no agent**: Collie opens a fresh shell tab in the run's workspace, submits the rendered command (visible in the terminal as it runs), and waits for its exit code — Collie appends an exit-code sentinel, so success or failure is the shell's own verdict, never a judgment. The command's visible output becomes the step summary — the last lines, plus the earlier `FAIL`/`panic:` lines when it fails, so a long test log still names the failing package; a non-zero exit fails the run (a deterministic step's failure is a real outcome, not an ambiguity to wait on). When `close_tabs` is enabled, a command step's shell tab is closed automatically on exit code `0`, and kept open on a non-zero exit code for inspection. Command steps run in coordinated runs too: the coordinator starts them, but Collie executes and settles them itself — the coordinator neither briefs nor reports them.

A step's agent session is launched with its resolved settings (`model` falls back to `defaults.model`, `thinking` falls back to `defaults.thinking`), in both direct and coordinated runs. In a direct run, when a later step changes the settings, the run **splits** into a fresh session — a running session cannot be retuned remotely, and the split is honest about that. A coordinated run needs no split: every step already gets its own worker, launched with that step's settings.

### Prompt templates

Templates may reference:

- `{{ task.input }}` — the task text from `collie run`
- `{{ project.name }}` — the registered project name
- `{{ steps.<id>.summary }}` — the result summary of an earlier step

Braces must be balanced; referencing a step that has not run yet is a load-time error.

### Snapshots and immutability

When a run is created, Collie takes an immutable snapshot of the workflow — rendered prompt files included. Editing the file afterwards affects only new runs; a run's history stays reproducible.

## Reloading configuration

`collie reload` (or `POST /v1/reload`) re-reads `config.yaml` and validates every workflow file in `$XDG_CONFIG_HOME/collie/workflows/` inside the running service.

- **All-or-nothing validation**: Collie validates `config.yaml`, checks that every coordinator `prompt_file` can be read, resolves every workflow file (including step `prompt_file` templates), and verifies that every project allowlist entry names an existing workflow with a non-empty `description`. If any check fails, the reload is rejected and the previous configuration stays active.
- **Executor changes require a restart**: `defaults.executor` is bound when the service starts. A reload that changes `defaults.executor` is rejected; run `collie down && collie up` to switch executors.
- **New work and capacity**: updated projects, defaults, coordinators, workflow definitions, and `limits.max_parallel_runs` apply immediately to future submissions and future scheduling claims. Raising `max_parallel_runs` immediately claims queued runs up to the new limit; lowering it does not interrupt runs that are already executing.
- **Per-run configuration snapshots**: when the scheduler claims a run (`queued → running`), Collie pins a snapshot of the active `config.yaml` for that run ID until the run settles (`succeeded`, `failed`, or `cancelled`). While running (or `waiting_for_user`), the run continues to use the project path, coordinator settings, default model/thinking, and lifecycle/harness scripts from the snapshot it started with. Because per-run config snapshots live in service memory (unlike workflow snapshots, which are persisted in the database), a run that was left in `waiting_for_user` across a full service restart will fall back to the newly loaded `config.yaml` when resumed or cancelled after the restart.
