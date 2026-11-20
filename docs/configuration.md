# Configuration

Collie reads two kinds of YAML: one global `config.yaml` and one file per
workflow. Both are validated at service start; a malformed file stops the
service rather than producing a half-configured control plane.

## Global configuration

`$XDG_CONFIG_HOME/collie/config.yaml`:

```yaml
version: 1

limits:
  max_parallel_runs: 2    # how many runs may be in "running" at once

defaults:
  executor: fake          # fake | herdr
  harness: pi             # agent harness, only pi exists today
  model:                  # default model hint (not consumed by executors yet)

projects:
  my-project:
    path: /home/you/Projects/my-project   # must be absolute
    worktree: true                        # optional, see below
```

### Field reference

- `version` — must be `1`.
- `limits.max_parallel_runs` — capacity of the run scheduler; must be ≥ 1.
  Additional submitted runs wait in `queued`.
- `defaults.executor` — which executor drives runs. Read **once at service
  startup**: changing it requires a restart, never mid-run.
  - `fake` — deterministic executor for testing the machinery without any
    external tool. A step whose task input contains the word `fail` fails;
    anything else succeeds and writes a canned result artifact.
  - `herdr` — real execution: one Herdr workspace per project
    (`collie/<project>`, found by label or created), one tab per run, one pi
    session inside it.
- `defaults.harness` — must be `pi` (the only harness the executors implement).
- `defaults.model` — accepted but not yet consumed by any executor.
- `projects` — at least one project is required; each needs an absolute
  `path`. The map key is the project name used on the CLI and API.

### Project worktree setting

`worktree` controls *where* a run executes:

| Setting    | Git repository                    | Non-git directory         |
| ---------- | --------------------------------- | ------------------------- |
| unset      | own worktree                      | run directly in the path  |
| `false`    | run directly in the path          | run directly in the path  |
| `true`     | own worktree                      | submission **fails**      |

Worktree guarantees: each run gets a fresh worktree at
`$XDG_DATA_HOME/collie/worktrees/<run-id>/` created from the project's
`HEAD` at submission time (`base_commit`). Collie never resets, checks out,
or touches an existing worktree — if a worktree already exists for a run id,
the run reattaches to it read-only, and recreating a deleted one requires a
human decision. The commit is fixed at creation; later commits in the main
checkout do not affect a running run.

## Workflow files

One file per workflow at `$XDG_CONFIG_HOME/collie/workflows/<name>.yaml`;
the file name is the workflow name used by `collie run <workflow>`.

```yaml
version: 1
name: quick-fix
description: Small fixes driven by one agent

steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
```

### Step fields

| Field         | Applies to | Meaning                                                            |
| ------------- | ---------- | ------------------------------------------------------------------ |
| `id`          | all        | Unique step identifier, referenced in templates                    |
| `type`        | all        | `agent` today; `approval` and `command` validate but are not executed by any executor yet |
| `prompt`      | agent      | Inline prompt template (exactly one of `prompt` / `prompt_file`)   |
| `prompt_file` | agent      | Relative path to a template file next to the workflow file         |
| `title`       | approval   | Title shown to the user (approval not executed yet)                |
| `message`     | approval   | Message template shown to the user (approval not executed yet)     |
| `run`         | command    | Command to execute (command not executed yet)                      |
| `harness`     | agent      | Optional; only `pi` (or empty) is accepted                         |
| `model`       | agent      | Optional; accepted but not consumed yet                            |

### Prompt templates

Templates may reference:

- `{{ task.input }}` — the task text passed to `collie run`
- `{{ project.name }}` — the registered project name
- `{{ steps.<id>.summary }}` — the result summary of an earlier step

Braces must be balanced; an unterminated `{{` is a validation error. Referencing
a step that has not run yet is also rejected at load time.

### Snapshots and immutability

When a run is created, Collie takes an immutable **snapshot** of the workflow:
the rendered file set (including `prompt_file` contents) is stored with the
run. Editing the workflow file afterwards affects only *new* runs — a running
or queued run keeps executing the version it was submitted with. This also
makes a run's history reproducible: the snapshot shows exactly what the
agents were asked.
