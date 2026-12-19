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
| Run step results | `$XDG_DATA_HOME/lassie/artifacts/<run-id>/` |
| Run artifacts | `$XDG_DATA_HOME/lassie/artifacts/<run-id>/files/` |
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
  executor: herdr             # fake | herdr | herdr-core | herdr-app | orca — read once at service start
  harness: pi                 # pi | claude — the workers' harness
  harness_params: []          # extra launch arguments for workers, added after Lassie's flags
  model:                      # fallback model for steps and coordinators
  thinking:                   # fallback thinking level for steps and coordinators
  setup_script:               # optional default setup script (relative to config.yaml or absolute)
  step_script:                # optional default step script (relative to config.yaml or absolute)
  teardown_script:            # optional default teardown script (relative to config.yaml or absolute)
  coordinator:
    harness: pi               # pi | claude — the coordinators' harness (does not follow defaults.harness)
    harness_params: []        # extra launch arguments for coordinators (defaults.harness_params does not apply)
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
- `defaults.executor` — which executor drives runs: `fake` (deterministic, for testing the machinery; a step whose input contains "fail" fails), `herdr` (real agent sessions in the Herdr TUI), `herdr-core` (real pi sessions through herdr-core's `hc` CLI), `herdr-app` (the same `herdr-core` execution plus Herdr Desktop visibility), or `orca` (terminal agent sessions through the Orca CLI; no attach, no `blocked` state; each project is one Orca repo and each worktree run one of its worktrees; the CLI is `orca-ide` on Linux). `herdr-core` uses flat named terminals with no workspaces or tabs, reads status from pi's OSC 7501 reports (`PI_PROGRAM_STATUS=1` is set for agent sessions), and ignores `close_tabs` and workspace naming. `herdr-app` creates one Herdr Desktop space per run named `🐶 <title>` (folder: the run worktree or project path) and one named tab per session (`coordinator`, `<step>`), labels every `hc run` with `herdr.space=<space-id>` (Herdr Desktop opens the session's tab, which Lassie then names), persists the space id as `workspace_id` in run metadata before the first terminal launch, renames the space after triage, and closes the space on `lassie delete`; `close_tabs` closes a step's tab when its tab id was resolved. Any window/CLI failure is logged and the run continues headless exactly like `herdr-core` (no space, no window labels, no tab ids). `herdr-core` and `herdr-app` only run the `pi` harness: a configured `claude` harness is a configuration error, and an agent step with `harness: claude` fails when its session starts. Read **once at service start**; changing it requires a restart.
- `defaults.harness` — the harness of every agent step that sets no `harness`: `pi` (default) or `claude` (`herdr` and `orca` executors). See [harnesses](how-it-works.md#harnesses).
- `defaults.coordinator.harness` — the harness of the built-in persona and of every entry in `coordinators` that sets no `harness`: `pi` (default) or `claude` (`herdr` and `orca` executors). It does not follow `defaults.harness`.
- `defaults.harness_params` — optional list of extra arguments added, unchanged and after Lassie's own flags, to the launch command of every agent step that sets neither `harness` nor `harness_params`. A step that sets `harness` gets only its own `harness_params`, or none. Do not repeat flags Lassie already passes (`--model`, `--thinking`).
- `defaults.coordinator.harness_params` — the same for coordinators: used by the built-in persona and by every entry in `coordinators` that sets neither `harness` nor `harness_params`. It does not inherit `defaults.harness_params`.
- `defaults.model` — fallback model when a step or coordinator declares none.
- `defaults.thinking` — fallback thinking level when a step or coordinator declares none. pi accepts `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`; claude accepts `low`, `medium`, `high`, `xhigh`, `max`. The level a harness would receive must be one it accepts, so `off` here with a claude coordinator that sets no `thinking` is a configuration error. Precedence is step / `coordinators.<id>.thinking` > `defaults.coordinator.thinking` > `defaults.thinking`.
- `defaults.setup_script`, `defaults.step_script`, `defaults.teardown_script` — optional default lifecycle and step scripts inherited by projects that do not declare their own. Relative paths resolve against the directory containing `config.yaml`.
- `defaults.coordinator.close_tabs` — whether to close a step's execution tab once the step succeeds (default `true`). Honored under the `herdr` and `herdr-app` executors (under `herdr-app` only when the step's tab id was resolved and persisted as `pane_id.<step>`; command steps close on exit code `0`). The coordinator's own tab and any failed or waiting step tabs are never closed automatically. Under `herdr-core` it has no effect: finished terminals stay open for inspection.
- `coordinators` — named manager personas. Each entry needs exactly one of `prompt` (inline) or `prompt_file` (relative to the config file); `model`, `thinking`, `max_deaths`, and `close_tabs` are optional and inherit from `defaults.coordinator`. `harness_params` is optional too, but an entry that sets its own `harness` does not inherit it. A project referencing a missing id is a configuration error.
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

Execution timing:

- `setup_script` runs when a claimed run starts executing (`queued → running`), before the coordinator or any step runs. A non-zero exit fails the run immediately (and still invokes `teardown_script` so partial setup resources can be cleaned up).
- `setup_script` runs **again** before Lassie hands the coordinator new input when what it prepared may be gone: before `lassie answer` delivers to a `waiting_for_user` run (a restart may have undone it; a run interrupted before its coordinator session was persisted waits for the user after a restart) and before `lassie message` delivers to a settled run (a restart may have undone it). It must therefore be **safe to run again**: reuse what still exists, restore what is missing. A non-zero exit rejects the answer or message, nothing is delivered, and the run state does not change.
- `teardown_script` runs when the run is deleted (`lassie delete`), and when `setup_script` fails (so partial setup resources can be cleaned up). It does **not** run when a run settles (`succeeded`, `failed`, or `cancelled`) or moves to `waiting_for_user`: the coordinator session stays open after settlement and can be messaged again, and removing what `setup_script` prepared would break the shell of that live session, which a later `setup_script` run cannot repair. What `setup_script` prepared therefore lives until the run is deleted. `teardown_script` must be safe to run when there is nothing left to remove.

A settled run's coordinator tab stays open so its session can be read and messaged, and what `setup_script` prepared stays with it until `lassie delete`. If it is lost anyway (e.g. a restart), a `step_script` that finds its setup gone should say so in plain words rather than pass on a raw error from the tools it relies on. While a run is `running` — including when a run is reattached after a service restart — Lassie does not re-run `setup_script`: what it prepared and was lost without a restart is not restored automatically.

### Step script (`step_script`)

When `step_script` is configured on a project (or inherited from `defaults`), Lassie launches every process of a run through that script: the coordinator session, every agent step, and every command step. The script receives the program to run and its arguments, and must eventually `exec` them (directly, or inside a sandbox or container):

```sh
<step_script> <program> [args...]
# agent session (coordinator or agent step):
<step_script> /path/to/pi --model … --thinking …
# command step:
<step_script> /bin/bash -c '<rendered run command>'
```

- For agent sessions, `$1` is the resolved path to the real harness executable on the host, and `"${@:2}"` are the launch flags (`--model` plus `--thinking` for pi or `--effort` for Claude Code, then any `harness_params`).
- For command steps, the arguments are `/bin/bash -c <command>`; the step's exit code is the script's exit code.
- Lassie types the full command (script, absolute harness path, flags) into the session's terminal, so the shell's own `PATH` setup cannot bypass the script. The script must keep the harness in the foreground of that terminal (`exec "$@"`, or `exec bwrap ... -- "$@"`): the execution environment detects the agent there and Lassie waits up to 60 seconds for it to be ready.
- Environment variables provided to `step_script`:
  - `LASSIE_RUN_ID` — the run ID
  - `LASSIE_ROLE` — `"coordinator"` for the coordinator session, `"worker"` for agent and command steps
  - `LASSIE_STEP_ID` — the step ID (set when `LASSIE_ROLE=worker`)
  - `LASSIE_PROJECT` — the registered project name
  - `LASSIE_PROJECT_PATH` — the project's absolute checkout path
  - `LASSIE_RUN_DIR` — the directory where the session executes (worktree path or project path)
  - `LASSIE_SOCKET` and `LASSIE_BIN` — the Lassie Unix socket and binary path (set when `LASSIE_ROLE=coordinator`)
- [Artifacts](glossary.md) live outside the run directory, under `$XDG_DATA_HOME/lassie/artifacts/<run-id>/files/`, and the coordinator's run facts list them by absolute path. A sandbox that should let agents read them (for example the files a user attached to the task) must make that directory readable. Adding artifacts needs no extra access: `lassie coordinator add-artifact` reads the files inside the sandbox and uploads them over the socket.

### Editing projects from the Web UI and API

Project entries can be edited from the Web UI (`#/projects`) or the HTTP API (`/v1/projects`), described in [http-api.md](http-api.md). Saves edit only the `projects.<name>` mapping in `config.yaml`: comments, formatting, and every unrelated entry (defaults, limits, coordinators, and other projects) are preserved. Scripts are saved exactly as written — relative paths resolve against the project path at load, and an empty/omitted script inherits from `defaults` — and the worktree setting round-trips as `auto` (key omitted), `always` (`true`), or `never` (`false`).

Before writing, the candidate is validated with the same reload rules as below (config validation including coordinator references, plus every allowlist entry naming an existing described workflow), the file is written atomically (temp file + rename, mode preserved), and the service reloads. Changes apply to new submissions only. Deleting a project entry removes only its `config.yaml` mapping; its existing runs stay in the ledger (deleting the last project is rejected because config requires at least one).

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
| `type` | all | `agent` (worker judgment), `command` (deterministic shell step), or `parallel` (a [parallel group](#parallel-groups)) |
| `max_attempts` | agent, command | optional retry ceiling when rewinding to this step (integer `>= 1`, default `1`); reaching it trips the `max_retries` circuit breaker into `waiting_for_user` |
| `prompt` | agent | inline prompt template (exactly one of `prompt` / `prompt_file`) |
| `prompt_file` | agent | relative path to a template file inside the workflow file's directory (absolute paths and paths escaping that directory are rejected) |
| `harness` | agent | optional; `pi` or `claude` (`herdr` and `orca` executors); empty means `defaults.harness` |
| `harness_params` | agent | optional list of extra launch arguments, added after Lassie's flags; replaces `defaults.harness_params`, and setting `harness` drops the inherited ones |
| `model` | agent | model pattern for this step's session, e.g. `provider/id` |
| `thinking` | agent | thinking level: pi accepts `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`; claude accepts `low` to `max` |
| `title` / `message` | approval | reserved (approval not executed yet) |
| `run` | command | shell command to execute; template variables allowed |
| `steps` | parallel | the group's children: at least two agent or command steps |

### Command steps

A `type: command` step runs **no agent**: Lassie opens a fresh shell tab in the run's workspace, submits the rendered command (visible in the terminal as it runs; through the project's [`step_script`](#step-script-step_script) when one is configured), and waits for its exit code — Lassie appends an exit-code sentinel, so success or failure is the shell's own verdict, never a judgment. The command's visible output becomes the step summary — the last lines, plus the earlier `FAIL`/`panic:` lines when it fails, so a long test log still names the failing package; a non-zero exit fails the run (a deterministic step's failure is a real outcome, not an ambiguity to wait on). When `close_tabs` is enabled, a command step's shell tab is closed automatically on exit code `0` under `herdr` and `herdr-app` (under `herdr-app` only when its named `<step>` tab id was resolved), and kept open on a non-zero exit code for inspection; `herdr-core` always leaves the terminal open. Command steps run in coordinated runs too: the coordinator starts them, but Lassie executes and settles them itself — the coordinator neither briefs nor reports them.

A step's agent session is launched with its resolved settings (`model` falls back to `defaults.model`, `thinking` falls back to `defaults.thinking`): every step gets its own worker, launched with that step's settings.

### Parallel groups

A `type: parallel` step is a group of steps that run at the same time:

```yaml
steps:
  - id: implement
    type: agent
    prompt: "Fix: {{ task.input }}"
  - id: verify
    type: parallel
    steps:
      - id: test
        type: command
        run: make test
      - id: review
        type: agent
        max_attempts: 2
        prompt: "Review the change for: {{ task.input }}"
  - id: summarize
    type: agent
    prompt: "Tests: {{ steps.test.summary }} Review: {{ steps.review.summary }}"
```

- A group declares only `id`, `type`, and `steps`. It does no work of its own, so it has no prompt, no summary, and no `max_attempts`; each child keeps its own `max_attempts`.
- Children are `agent` or `command` steps. Groups cannot be nested, and a group needs at least two children.
- Step ids are unique across the whole workflow, group ids and child ids included.
- A child's templates may reference the steps before its group, never its siblings. The steps after the group may reference every child.
- All children work in the same run directory. Parallel children that edit the same files will conflict; keep the edits in one child and let the others read and check.
- The group succeeds when every child succeeds. A failed child does not stop its siblings: the group fails once all children have settled. To retry, rewind to the group (all its children run again) or to an earlier step; a single child is not a rewind target. See [how it works](how-it-works.md#parallel-groups).

### Prompt templates

Templates may reference:

- `{{ task.input }}` — the task text from `lassie run`
- `{{ project.name }}` — the registered project name
- `{{ steps.<id>.summary }}` — the result summary of an earlier step (for a parallel group, of one of its children)

Braces must be balanced; referencing a step that has not run yet (including a sibling in the same parallel group) is a load-time error.

### Snapshots and immutability

When a run is created, Lassie takes an immutable snapshot of the workflow — rendered prompt files included. Editing the file afterwards affects only new runs; a run's history stays reproducible.

## Reloading configuration

`lassie reload` (or `POST /v1/reload`) re-reads `config.yaml` and validates every workflow file in `$XDG_CONFIG_HOME/lassie/workflows/` inside the running service.

- **All-or-nothing validation**: Lassie validates `config.yaml`, checks that every coordinator `prompt_file` can be read, resolves every workflow file (including step `prompt_file` templates), and verifies that every project allowlist entry names an existing workflow with a non-empty `description`. If any check fails, the reload is rejected and the previous configuration stays active.
- **Executor changes require a restart**: `defaults.executor` (including switching to or from `herdr-app`) is bound when the service starts. A reload that changes `defaults.executor` is rejected; run `lassie down && lassie up` to switch executors.
- **New work and capacity**: updated projects, defaults, coordinators, workflow definitions, and `limits.max_parallel_runs` apply immediately to future submissions and future scheduling claims. Raising `max_parallel_runs` immediately claims queued runs up to the new limit; lowering it does not interrupt runs that are already executing.
- **Per-run configuration snapshots**: when the scheduler claims a run (`queued → running`), Lassie pins a snapshot of the active `config.yaml` for that run ID until the run settles (`succeeded`, `failed`, or `cancelled`). While running (or `waiting_for_user`), the run continues to use the project path, coordinator settings, default model/thinking, and lifecycle/harness scripts from the snapshot it started with. Because per-run config snapshots live in service memory (unlike workflow snapshots, which are persisted in the database), a run that was left in `waiting_for_user` across a full service restart will fall back to the newly loaded `config.yaml` when resumed or cancelled after the restart, and a running run reattached at restart pins the configuration loaded at that restart.
- **Saves from the Web UI/API**: project and workflow editor saves run these same reload rules before writing and then reload; if a write succeeds but the reload is rejected, the API returns `500` and the previously active configuration stays unchanged until a later successful reload.
