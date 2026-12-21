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

harnesses:                    # required: named harness profiles, no built-in ones
  pi-deepseek:
    type: pi                  # pi | claude — selects the launch adapter
    model: opencode-go/deepseek   # optional
    thinking: medium              # optional
    args: []                      # optional extra launch arguments, added after Lassie's flags
  claude-sonnet:
    type: claude
    model: sonnet
    thinking: low
    args: ['--dangerously-skip-permissions']

defaults:
  executor: herdr             # fake | herdr | herdr-core | herdr-app | orca | t3 — read once at service start
  harness: pi-deepseek        # profile name — the workers' harness
  setup_script:               # optional default setup script (relative to config.yaml or absolute)
  step_script:                # optional default step script (relative to config.yaml or absolute)
  teardown_script:            # optional default teardown script (relative to config.yaml or absolute)
  coordinator:
    harness: claude-sonnet    # profile name — the coordinators' harness (required; does not follow defaults.harness)
    max_deaths: 2             # dead coordinators tolerated before a run waits
    close_tabs: true          # close step tabs when a step succeeds
  chat:
    harness: pi-explore       # optional profile name — the Web UI's chat terminal

coordinators:                 # named manager personas (all fields optional
  builder:                    #   unless noted; unset values inherit from
    prompt_file: builder.md   #   defaults.coordinator)
    harness: claude-sonnet    # profile name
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
- `defaults.executor` — which executor drives runs: `fake` (deterministic, for testing the machinery; a step whose input contains "fail" fails), `herdr` (real agent sessions in the Herdr TUI), `herdr-core` (real pi or Claude Code sessions through herdr-core's `hc` CLI), `herdr-app` (the same `herdr-core` execution plus Herdr Desktop visibility), `orca` (terminal agent sessions through the Orca CLI; no attach, no `blocked` state; each project is one Orca repo and each worktree run one of its worktrees; the CLI is `orca-ide` on Linux), or `t3` (threads through the T3 Code CLI against a locally running T3 server; remote T3 servers are out of scope; no attach, no workspace or thread closing, `blocked` supported, command steps run as local subprocesses, and `close_tabs` has no effect). The minimum `t3` version is unpinned; see [Unverified against a real T3](how-it-works.md#unverified-against-a-real-t3) for the assumptions that have not been checked against a real T3. `herdr-core` uses flat named terminals with no workspaces or tabs, reads the agent's status from hc (pi reports it itself, `PI_PROGRAM_STATUS=1` is set for agent sessions; hc reads Claude Code natively), and ignores `close_tabs` and workspace naming. `herdr-app` creates one Herdr Desktop space per run named `🐶 <title>` (folder: the run worktree or project path) and one named tab per session (`coordinator`, `<step>`), labels every `hc run` with `herdr.space=<space-id>` (Herdr Desktop opens the session's tab, which Lassie then names), persists the space id as `workspace_id` in run metadata before the first terminal launch, renames the space after triage, and closes the space on `lassie delete`; `close_tabs` closes a step's tab when its tab id was resolved. Any window/CLI failure is logged and the run continues headless exactly like `herdr-core` (no space, no window labels, no tab ids). Read **once at service start**; changing it requires a restart.
- `harnesses` — **required**: a map of harness profile names to profiles. There are no built-in profiles, and a config without `harnesses` is a configuration error. Each profile has a `type` (`pi` or `claude`, selects the launch adapter; both run under every executor), and optional `model`, `thinking`, and `args`. `model` becomes `--model`; `thinking` becomes `--thinking` for pi or `--effort` for claude, and must be a level the type accepts (pi: `off`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`; claude: `low`, `medium`, `high`, `xhigh`, `max`); `args` are extra launch arguments added unchanged after Lassie's flags, so do not repeat `--model` or `--thinking`. See [harnesses](how-it-works.md#harnesses). Under `t3`, `type` selects the T3 provider (`pi` or `claude`), `model` is passed verbatim as T3's own model slug (not a Lassie alias), Claude `thinking` becomes `--option effort=<level>`, Pi `thinking` is a configuration error (`pi thinking is not supported under the t3 executor`), and `args` are rejected for every profile a run can launch (`harness profile "<name>": args are terminal flags and are not supported under the t3 executor (T3 owns the agent's permissions and tools)`). The chat profile (`defaults.chat.harness`) is excluded from the `args` limit because chat is a direct child of the service and ignores the executor.
- `defaults.harness` — **required**: the profile of every agent step that sets no `harness`. An unknown profile name is a configuration error.
- `defaults.coordinator.harness` — **required**: the profile of the built-in persona and of every entry in `coordinators` that sets no `harness`. It does not follow `defaults.harness`.
- `defaults.setup_script`, `defaults.step_script`, `defaults.teardown_script` — optional default lifecycle and step scripts inherited by projects that do not declare their own. Relative paths resolve against the directory containing `config.yaml`. Under `t3`, a non-empty resolved `step_script` on any project is a configuration error naming the project (`project "<name>": step_script is not supported under the t3 executor`); `setup_script` and `teardown_script` are unaffected.
- `defaults.coordinator.close_tabs` — whether to close a step's execution tab once the step succeeds (default `true`). Honored under the `herdr` and `herdr-app` executors (under `herdr-app` only when the step's tab id was resolved and persisted as `pane_id.<step>`; command steps close on exit code `0`). The coordinator's own tab and any failed or waiting step tabs are never closed automatically. Under `herdr-core` and `t3` it has no effect: finished terminals and T3 threads stay open for inspection.
- `defaults.chat.harness` — optional: the profile the Web UI's [chat](glossary.md) runs. Without it the `Chat` button opens a terminal that reports chat is not configured. Chat runs the harness in the project's checkout, not a worktree, and nothing stops it from editing files unless the profile's `args` do (for pi, `args: ["--tools", "read,grep,find,ls"]` makes it read-only). There is no per-project override. Chat is a direct child of the service, so it works under every executor (including `t3`), even for a `type: claude` profile under `herdr-core`. The project's `step_script` is not used. A pi chat discovers the project's `.agents/skills` from its working folder; Claude Code does not read `.agents/skills`. Every chat can use the `lassie` CLI, with no setting to turn it off: Lassie starts the harness with `--append-system-prompt` (both `pi` and `claude` accept it) carrying instructions to inspect runs freely and to submit one (`lassie run`) only after the user confirms it, so do not repeat that flag in the profile's `args`. The chat's environment is the service's, with `PATH` prefixed by the directory of the running `lassie` binary (so `lassie` resolves even when the service was started with a minimal `PATH`), `LASSIE_BIN` set to the binary's path, and `LASSIE_RUN_ID` removed: a chat is not a run, so `lassie run` from a chat does not inherit a source. The CLI finds the service through the same XDG environment as in any shell. The confirmation is an instruction to the agent, not a gate: a chat agent with a shell could already reach the service's socket or the Web UI's unauthenticated HTTP port, and the `PATH` change only makes the CLI easy to find; to stop a chat from submitting runs, remove its shell tool through the profile's `args`, which also makes the chat unable to use `lassie` (pi's `--tools read,grep,find,ls` is such a profile).
- `coordinators` — named manager personas. Each entry needs exactly one of `prompt` (inline) or `prompt_file` (relative to the config file); `harness` (a profile name), `max_deaths`, and `close_tabs` are optional and inherit from `defaults.coordinator`. A project referencing a missing id is a configuration error.
- `projects.<name>.workflows` — the **allowlist**: what this project's coordinator may triage among. Every allowlisted workflow must declare a `description`. Omit the list and the coordinator may choose any registered workflow.
- `projects.<name>.setup_script`, `projects.<name>.step_script`, `projects.<name>.teardown_script` — optional per-project overrides for the run lifecycle and step scripts. Unset fields inherit from `defaults`; relative paths resolve against `projects.<name>.path`. Under `t3`, a non-empty resolved `step_script` is a configuration error naming the project.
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

Under the `t3` executor, `step_script` is not supported: configuring one (directly or inherited from `defaults`) is a configuration error naming the project, because T3 launches its own agent threads and a wrapper would be silently skipped. `setup_script` and `teardown_script` still work.

When `step_script` is configured on a project (or inherited from `defaults`), Lassie launches every process of a run through that script: the coordinator session, every agent step, and every command step. The script receives the program to run and its arguments, and must eventually `exec` them (directly, or inside a sandbox or container):

```sh
<step_script> <program> [args...]
# agent session (coordinator or agent step):
<step_script> /path/to/pi --model … --thinking …
# command step:
<step_script> /bin/bash -c '<rendered run command>'
```

- For agent sessions, `$1` is the resolved path to the real harness executable on the host, and `"${@:2}"` are the launch flags (`--model` plus `--thinking` for pi or `--effort` for Claude Code, then the profile's `args`).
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

Project entries can be edited from the Web UI (`#/settings/projects`) or the HTTP API (`/v1/projects`), described in [http-api.md](http-api.md). Saves edit only the `projects.<name>` mapping in `config.yaml`: comments, formatting, and every unrelated entry (defaults, limits, coordinators, and other projects) are preserved. Scripts are saved exactly as written — relative paths resolve against the project path at load, and an empty/omitted script inherits from `defaults` — and the worktree setting round-trips as `auto` (key omitted), `always` (`true`), or `never` (`false`).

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
| `harness` | agent | optional harness profile name from `harnesses`; empty means `defaults.harness`. An unknown name rejects the workflow when the configuration is loaded or reloaded. `model`, `thinking`, and extra arguments live in the profile, not on the step |
| `title` / `message` | approval | reserved (approval not executed yet) |
| `run` | command | shell command to execute; template variables allowed |
| `steps` | parallel | the group's children: at least two agent or command steps |

### Command steps

A `type: command` step runs **no agent**: Lassie opens a fresh shell tab in the run's workspace, submits the rendered command (visible in the terminal as it runs; through the project's [`step_script`](#step-script-step_script) when one is configured), and waits for its exit code — Lassie appends an exit-code sentinel, so success or failure is the shell's own verdict, never a judgment. The command's visible output becomes the step summary — the last lines, plus the earlier `FAIL`/`panic:` lines when it fails, so a long test log still names the failing package; a non-zero exit fails the run (a deterministic step's failure is a real outcome, not an ambiguity to wait on). When `close_tabs` is enabled, a command step's shell tab is closed automatically on exit code `0` under `herdr` and `herdr-app` (under `herdr-app` only when its named `<step>` tab id was resolved), and kept open on a non-zero exit code for inspection; `herdr-core` always leaves the terminal open. Command steps run in coordinated runs too: the coordinator starts them, but Lassie executes and settles them itself — the coordinator neither briefs nor reports them.

Under the `t3` executor, a command step has no T3 thread or terminal: Lassie runs `/bin/bash -c <rendered command>` as a local subprocess of the service in the run directory, with the service environment plus `LASSIE_RUN_ID` and `LASSIE_STEP_ID`. Its combined stdout and stderr are captured (nothing is visible in a terminal), it is not wrapped by `step_script` (which is rejected under `t3`), it is judged by its exit code, and the summary keeps the same tail plus `FAIL`/`panic:` lines or `command exited N with no output`. A 15-minute timeout kills the command's process group and fails the step. Only the last 1 MiB of its output is kept in memory.

A step's agent session is launched with its harness profile (the step's `harness`, or `defaults.harness`): every step gets its own worker, launched with that profile.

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
- **Per-run configuration snapshots**: when the scheduler claims a run (`queued → running`), Lassie pins a snapshot of the active `config.yaml` for that run ID until the run settles (`succeeded`, `failed`, or `cancelled`). While running (or `waiting_for_user`), the run continues to use the project path, coordinator settings, harness profiles, and lifecycle/harness scripts from the snapshot it started with. Because per-run config snapshots live in service memory (unlike workflow snapshots, which are persisted in the database), a run that was left in `waiting_for_user` across a full service restart will fall back to the newly loaded `config.yaml` when resumed or cancelled after the restart, and a running run reattached at restart pins the configuration loaded at that restart.
- **Saves from the Web UI/API**: project and workflow editor saves run these same reload rules before writing and then reload; if a write succeeds but the reload is rejected, the API returns `500` and the previously active configuration stays unchanged until a later successful reload.
