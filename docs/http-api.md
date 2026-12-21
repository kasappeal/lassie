# HTTP API

The CLI is a thin client; everything it does is a call to this API, and the coordinator sessions drive the same verbs.

The API URL is `http://localhost:8765/v1`, served by the running service next to the [Web UI](#get-) (the listener binds `0.0.0.0:8765`, without authentication):

```bash
curl http://localhost:8765/v1/health
```

The same endpoints are also served on the Unix socket `$XDG_RUNTIME_DIR/lassie/lassie.sock`, which is what the CLI and coordinator sessions use:

```bash
curl --unix-socket "$XDG_RUNTIME_DIR/lassie/lassie.sock" http://localhost/v1/health
```

Endpoint paths below are relative to the service root (`/v1/...`).

Responses are JSON. Errors carry a message; contract violations map to 404 (missing), 409 (illegal state), 400 (malformed), 500 (infrastructure).

## Run lifecycle

### `POST /v1/runs`

Submit a run.

```json
{"project": "my-project", "workflow": "", "title": "Fix pagination off-by-one", "input": "Fix the pagination", "source": "github-personal:kasappeal/lassie#12"}
```

- `workflow` empty (or omitted): a **coordinated** run — no workflow at submission, the coordinator triages.
- `workflow` set: the workflow is **preselected** — the run is still coordinated; the coordinator skips triage. The workflow must exist; outside the project allowlist this only produces a warning (returned in the response).
- `input` is required: a missing or empty `input` returns `400`.
- `title` empty (or omitted): Lassie deterministically derives `task.title` (first clause/line, max 60 characters) and `task.slug` (lowercase kebab-case, max 40 characters) from `input`.
- `source` optional: an opaque [source](glossary.md) string stored with the run as is and returned on the run object as `source` (omitted when empty). Lassie never interprets it.
- `artifacts_from` optional: the ID of another run whose task [artifacts](glossary.md) are copied to the new run (the Web UI's re-run of a failed run sends it). An unknown run returns `404` before any worktree is created.

To attach files to the task, send the same fields as a `multipart/form-data` form instead of JSON, with each file as a `file` part:

```bash
curl --unix-socket "$XDG_RUNTIME_DIR/lassie/lassie.sock" http://localhost/v1/runs \
  -F project=my-project -F input="Fix the layout bug in this screenshot" -F file=@bug.png
```

Each file becomes a task artifact (origin `task`), recorded in the `run_created` event; files with the same name in one request get distinct names (`bug.png`, `bug-2.png`). There is no size limit: parts larger than 32 MB are buffered in temporary files on disk, never in memory.

`201` with the run (id, state, task with `id`, `title`, `slug`, `input`, steps, artifacts, warnings) · `404` unknown project, workflow, or `artifacts_from` run · `409` the project already has an active run (path-running projects allow one run at a time).

### `GET /v1/runs`

List runs in reverse creation order (newest first) as a JSON array of run objects (`[]` when none match).

Optional query parameters:

- `?project=<name>` — filter runs by project name.
- `?status=<status>` — filter runs by status.
- `?source=<source>` — only runs whose `source` equals this value exactly.

Filters combine: a run must match all of them.

### `GET /v1/runs/{id}`

Run header (id, state, `attachable` (`true` when the executor supports [attaching a terminal](#get-v1runsidterminalsteptstepcolsnrowsn), omitted otherwise), project, base commit, `source` (omitted when empty), timestamps, task with `id`, `title`, `slug`, `input`), steps with states and summaries, the run's visible `artifacts` (same shape as [`GET /v1/runs/{id}/artifacts`](#get-v1runsidartifacts); `[]` when none; also on every run of `GET /v1/runs`), execution metadata (executor, workspace and session identifiers; the workspace identifier `workspace_id` is empty under `herdr-core` and absent under `t3`, is the Herdr Desktop space id under `herdr-app` when the window was reachable (non-empty), and step tab ids are persisted as `pane_id.<step>` only when resolved). Each step's `group` is the id of the parallel group the step belongs to, omitted for steps outside a group — the same value the [workflow endpoint](#post-v1runsidworkflow) returns for `steps[].group`. Every `/v1/runs/{id}...` endpoint resolves `{id}` by exact run ID first, then exact task slug (returning the newest run with that slug), or a unique run ID prefix of at least 6 characters.

### `GET /v1/runs/{id}/events`

The append-only event history, ordered: every transition, spawn, triage decision, report, and human answer, plus the user messages delivered to the coordinator, with JSON payloads. Each event carries its run's `source` (omitted when the run has none).

### `GET /v1/runs/{id}/artifacts`

The run's visible [artifacts](glossary.md), in the order they were first added, as a JSON array:

```json
[{"id": "01a2…", "origin": "step", "step": "plan", "attempt": 1, "name": "plan.md", "size": 2048, "content_type": "text/markdown; charset=utf-8", "created_at": "2026-10-30T12:00:00Z"}]
```

- `origin` is `task` (attached at submission), `step` (added by the coordinator for `step`, in its `attempt`, counted from 1), or `run` (added by the coordinator for the whole run).
- A step lists only the artifacts of its latest attempt; a later artifact with the same origin, step, and name replaces the earlier one in place. Replaced files stay on disk until the run is deleted, but are no longer listed or served.

`200` · `404` unknown run.

### `GET /v1/runs/{id}/artifacts/{artifact}`

The content of one visible artifact, with `Content-Disposition: inline` (or `attachment` with `?download=1`) and the original file name. Range requests are supported, so videos can seek. Every response carries `Content-Security-Policy: sandbox` and `X-Content-Type-Options: nosniff`, and any `text/*` file (HTML included) is served as `text/plain; charset=utf-8`, so an uploaded file never runs scripts in the Web UI's origin.

`200` · `404` unknown run, or an artifact that does not exist or was replaced.

### `GET /v1/events/stream`

The [event stream](glossary.md): every run's ledger events as [Server-Sent Events](https://html.spec.whatwg.org/multipage/server-sent-events.html) (`text/event-stream`), in the order they were committed. Each message's `id` is the event's sequence number and its `data` is one event in the same shape as `GET /v1/runs/{id}/events`:

```text
id: 42
data: {"id":"01a2…","task_run_id":"01a2…","type":"run_succeeded","source":"github-personal:kasappeal/lassie#12","data":{…},"created_at":"2026-10-30T12:00:00Z"}
```

- `source` is the run's [source](glossary.md), omitted when the run has none. It is copied onto each event when the event is stored, so replayed events and the `run_deleted` event of a deleted run carry it too.
- Without a `Last-Event-ID` header the stream starts at the newest event: only events committed after the connection opened are sent.
- With `Last-Event-ID: <seq>` (sent automatically by a reconnecting browser `EventSource`), every event after that sequence is replayed first, then live events follow. Sequence numbers are never reused, so nothing is skipped. A deleted run's history is gone, but its `run_deleted` event is still replayed.
- The stream starts with a `: connected` comment, so every browser reports the connection open right away (Firefox otherwise waits for the first event).
- A `: keepalive` comment is sent every 15 seconds while nothing happens.
- The stream ends when the service shuts down; clients reconnect with their last `id`.

`400` when `Last-Event-ID` is not a sequence number · `503` when the stream is not wired on the server.

### `POST /v1/runs/{id}/cancel`

Stop a `queued`, `running`, or `waiting_for_user` run. Records `run_cancelled`, frees capacity; a coordinator mid-turn observes it on its next reload. `409` when the run is already settled.

### `DELETE /v1/runs/{id}`

Remove a settled run (`succeeded`, `failed`, or `cancelled`) from the ledger along with its step runs, events, task record, Git worktree and `lassie/<run-id>` branch, artifacts directory, and execution container when the executor has one — its Herdr workspace under `herdr`, its Herdr Desktop space under `herdr-app`, or under `orca` its worktree's terminals are closed (`herdr-core` has none; `t3` has no close-thread command, so its threads stay in T3) — after running the project's `teardown_script` (best-effort). One `run_deleted` event stays in the ledger, so [event stream](#get-v1eventsstream) clients learn about the deletion even after reconnecting. Returns `200` with `{"status": "deleted"}` · `404` when the run does not exist · `409` when the run is not in a settled state (`queued`, `running`, or `waiting_for_user`).

## Coordinator contract

One verb per contract operation (see [architecture](architecture.md) for the full contract). Each is validated against the state machine and recorded as exactly one event; an illegal call never silently passes.

### `POST /v1/runs/{id}/workflow`

Triage — exactly once per run, only while `running`, only within the project allowlist, only for workflows that have a description.

```json
{"workflow": "quick-fix", "title": "Fix display bug", "reason": "single-file display bug"}
```

Takes the immutable workflow snapshot, creates the step plan, optionally updates `task.title` and re-derives `task.slug` when `title` is non-empty, and records `workflow_selected` with the workflow, reason, title, and slug. Returns `{"status": "selected", "workflow": "...", "steps": [{"id": "...", "intent": "...", "group": "..."}]}`: each step's rendered intent, which a triaging coordinator never saw in its first briefing. `group` is the id of the parallel group the step belongs to, omitted for steps outside a group.

### `POST /v1/runs/{id}/steps/{step}/start`

Spawn the step's worker agent and deliver the coordinator's briefing to it.

```json
{"prompt": "your briefing for the worker"}
```

The state moves first (saved before the session exists — a crash leaves a reconcilable run, not a lost one), the session identifiers are persisted, then the briefing is delivered. Returns `{"kind": "agent", "session": {...}}`. `409` when the step is not pending.

For a **command step** the same call executes and settles the step itself — no worker, no briefing: Lassie runs the command in a fresh shell tab under the terminal executors, the exit code decides, and the response is `{"kind": "command", "exit_code": 0, "summary": "..."}` with the run already advanced (or failed). Under the `t3` executor a command step is a local `/bin/bash -c` subprocess of the service in the run directory (with the service environment plus `LASSIE_RUN_ID` and `LASSIE_STEP_ID`), not visible in any T3 thread or terminal and not wrapped by `step_script`; it is still judged by its exit code, its combined output becomes the summary, and a 15-minute timeout kills its process group. When `close_tabs` is enabled for the project's coordinator under the `herdr` executor or `herdr-app` (under `herdr-app` when its resolved tab id is known), the command step's shell tab is closed on exit code `0` (and kept open on a non-zero exit code for inspection); `herdr-core` always leaves the terminal open, and `t3` has no tab to close. The coordinator neither waits for nor reports command steps.

A **command step inside a parallel group** does not block: the response comes back at once with `"background": true`, the command runs on, and Lassie settles the step when it exits. The coordinator learns the outcome with `wait`.

### `GET /v1/runs/{id}/steps/{step}/wait`

Long-poll: blocks until the step's agent settles, returns `{"step": "...", "state": "done|idle|blocked|unknown", "output": "..."}`. `output` is the end of the worker's screen — its final answer — when the executor can read it (omitted otherwise); a failed read gives `(worker output unavailable: <reason>)` instead of failing the wait. The coordinator monitors workers through this — never through the environment directly. For a command step, it blocks until the command has finished and returns the step status as the state (`succeeded` or `failed`), with no `output`.

### `GET /v1/runs/{id}/wait?step=<step>&step=<step>`

Long-poll on several steps at once: blocks until the **first** of the listed steps settles and returns its outcome, in the same shape as the single-step wait (`step` names the one that settled). The waits on the other steps are cancelled. A step that has already settled returns at once, so list only the steps still open. `400` without any `step` parameter · `404` when a listed step does not exist (checked before any wait starts).

### `POST /v1/runs/{id}/steps/{step}/report`

The coordinator's judgment of a finished step.

```json
{"status": "succeeded", "summary": "what happened", "rewind_to": ""}
```

Only `succeeded` and `failed` are accepted; `rewind_to` is optional and valid only when `status` is `"failed"` (it must name the current step or an earlier step in the workflow). The step result is written **before** any state change. When `status` is `"succeeded"`, Lassie closes the step's execution tab (best-effort) under the `herdr` executor, and under `herdr-app` when the step's tab id was resolved and persisted, if `close_tabs` is enabled for the project's coordinator (`herdr-core` and `t3` leave finished terminals/threads open). Without `rewind_to`, a failed step fails the run; with `rewind_to`, Lassie increments `attempts` and resets status back to `pending` for every step from `rewind_to` through the failed step, and either records `step_rewound` (when the target step's `attempts < max_attempts`) or trips the deterministic circuit breaker into `waiting_for_user` with `run_needs_user` (`door: "max_retries"`) when the target step's `attempts >= max_attempts`. The last succeeding report settles the run as `succeeded` and frees capacity.

For a child of a parallel group, a report never settles the run by itself: Lassie waits until every child of the group has settled, then a failed child fails the run (or the report rewinds). `rewind_to` is accepted only on the report of the group's last open child, rewinds the whole group, and may name the group or an earlier step, never a single child. For a group target, the circuit breaker checks each child's own `max_attempts`.

`400` for an invalid `rewind_to` target; `409` when the step never started or was already reported.

### `POST /v1/runs/{id}/artifacts`

Add [artifacts](glossary.md) (CLI: `lassie coordinator add-artifact`). A `multipart/form-data` form with one `file` part per file and an optional `step` field:

- with `step`: the files belong to that step's current attempt (origin `step`); the step must exist and must not be `pending` (it has started its current attempt).
- without `step`: the files belong to the run (origin `run`).

Accepted in any run state, also after the run settled. Lassie stores the files under `artifacts/<run-id>/files/` (a file never overwrites another on disk) and records one `artifact_added` event listing them.

`201` with the added artifacts (same shape as `GET /v1/runs/{id}/artifacts`) · `400` not a multipart form, or no `file` part · `404` unknown run or step · `409` the step is `pending`.

### `POST /v1/runs/{id}/user-request`

The manager-detected wait: the coordinator needs the human.

```json
{"question": "which approach?", "step": "implement"}
```

Run → `waiting_for_user` with a `run_needs_user` event tagged `door: "manager"`.

### `POST /v1/runs/{id}/answer`

The user's reply (CLI: `lassie answer`).

```json
{"answer": "Approach B"}
```

The project's `setup_script` runs again first, restoring what it prepared in case a restart undid it; then the answer is delivered to the coordinator session as a new prompt **before** the state changes — a failed `setup_script` or delivery leaves the run waiting for a retry. On success: `user_answered`, run → `running`. Every run is coordinated; a run without a persisted coordinator session is rejected. A run whose coordinator session no longer exists in the executor (the agent exited, was closed, or the executor lost it) is rejected with a named server error saying so, without any raw executor output — the session cannot be prompted again, so the run must be cancelled and resubmitted rather than retried.

### `POST /v1/runs/{id}/message`

A message to a run's coordinator (CLI: `lassie message`).

```json
{"message": "Skip the retry, rewind instead"}
```

Delivered to the coordinator session as a new prompt, exactly like typed input; the run state and step states do not change, and a `user_messaged` event is recorded. `running` runs get the mid-run framing ("The user sent you a message: … — Continue the run"); settled runs (`succeeded`, `failed`, `cancelled`) get the settled framing ("The run has settled as … — Answer questions about the finished run from what you already know…"), which tells the coordinator to answer questions about the finished run from what it knows without editing the settled worktree; a request for new work is acted on by the coordinator itself, which submits a new run (`lassie run --project …`) and tells the user it is queued. For a settled run the project's `setup_script` runs again first, restoring what it prepared in case a restart undid it; if it fails, nothing is delivered. The run must have a persisted coordinator session. `200` with `{"status": "delivered"}` · `400` for an empty message · `404` for an unknown run · `409` for `queued` and `waiting_for_user` (the latter uses `/answer`). A run without a persisted coordinator session is rejected with a server error, like `/answer`; so is a run whose coordinator session no longer exists in the executor — a named server error, again without raw executor output.

## Unrelated queries

### `GET /v1/health`

`{"status": "ok"}` — liveness for `lassie up -d` and monitoring.

### `POST /v1/reload`

Reload `config.yaml`, coordinator `prompt_file` references, and every workflow file on disk in the running service.

```json
{
  "status": "reloaded",
  "max_parallel_runs": 2,
  "projects": ["my-project"],
  "workflows": ["quick-fix"]
}
```

`200` with the reload summary (sorted project and workflow names, active `max_parallel_runs`) · `400` when `config.yaml`, any coordinator `prompt_file`, any workflow file or step `prompt_file`, any project allowlist entry, or an unsupported `defaults.executor` change fails validation (with `{"error": "..."}`, leaving the previous configuration active) · `503` when reload is not wired on the server.

### `GET /v1/harnesses`

The harness profiles from `config.yaml`, sorted by name, and the default profile. Always `200`.

```json
{
  "default": "pi-deepseek",
  "harnesses": [
    {"name": "pi-deepseek", "type": "pi", "model": "opencode-go/deepseek", "thinking": "medium"}
  ]
}
```

`default` is `defaults.harness`; `model` and `thinking` are omitted when the profile sets none. `args` are not exposed. The Web UI's workflow editor uses this list for a step's harness dropdown.

### `GET /v1/projects`

Registered projects, sorted by name. Without a project editor wired, the response keeps the board's existing shape: `[{"name", "path", "worktree"}]` (resolved mode: `auto`, `always`, or `never`), still `200` — this endpoint never returns `503`.

When the project editor is wired, the same endpoint is extended additively with file-truth fields from `config.yaml`:

```json
[
  {
    "name": "my-project",
    "path": "/home/me/Projects/my-project",
    "worktree": "auto",
    "coordinator": "",
    "allowlist": ["quick-fix"],
    "valid": true,
    "diagnostics": [],
    "active_runs": 1,
    "revision": "<64-char lowercase hex sha256 of config.yaml bytes>",
    "config_path": "/home/me/.config/lassie/config.yaml"
  }
]
```

- `coordinator` is the name as written; empty means the built-in persona.
- `allowlist` is the list of allowlisted workflow names (may be empty).
- `valid` reports `config.yaml` validity for this entry; `diagnostics` carries config errors, an inaccessible project path, and allowlist references missing from the workflow catalog or lacking a description.
- `active_runs` counts runs for the project in `queued`, `running`, or `waiting_for_user`.
- `revision` is the content hash of `config.yaml` raw bytes (lowercase hex SHA-256); `config_path` is the path of that file.

### `GET /v1/projects/{name}`

Project detail for editing: raw file values plus derived defaults and diagnostics:

```json
{
  "name": "my-project",
  "path": "/home/me/Projects/my-project",
  "worktree": "auto",
  "coordinator": "",
  "allowlist": ["quick-fix"],
  "setup_script": ".lassie/setup.sh",
  "step_script": "",
  "teardown_script": "",
  "inherited_defaults": {
    "setup_script": "/abs/default-setup.sh",
    "step_script": "/abs/default-step.sh",
    "teardown_script": "/abs/default-teardown.sh",
    "coordinator": "",
    "worktree": "auto"
  },
  "allowlist_details": [{"name": "quick-fix", "description": "Fix a bug"}],
  "valid": true,
  "diagnostics": [],
  "active_runs": 1,
  "revision": "<64-char lowercase hex sha256 of config.yaml bytes>",
  "modified": "2026-10-30T12:00:00Z",
  "config_path": "/home/me/.config/lassie/config.yaml"
}
```

- Script fields are the raw values written in the file (empty means inherit); `inherited_defaults` shows the config defaults the UI uses as placeholders.
- `allowlist_details` lists each allowlisted workflow with its catalog description (empty when missing/undescribed); `diagnostics` repeats the path and allowlist problems.

`200` · `404` unknown project · `503` when project editing is not wired (`project editing is not enabled`).

### `POST /v1/projects`

Create a project entry in `config.yaml` from `{name, path, worktree, coordinator, allowlist, setup_script, step_script, teardown_script}`. There is no revision on create.

- `name` rules: non-empty, no leading/trailing whitespace, and no `/`.
- `path` must be absolute.
- `worktree` is `auto` (omit the key in the file), `always` (`true`), or `never` (`false`); omitted defaults to `auto`.
- `coordinator` empty selects the built-in persona; otherwise it must exist in `coordinators`.
- `allowlist` entries must be non-empty, unique, and name existing workflows with a non-empty `description`.
- Scripts are saved exactly as written (relative paths are allowed; they resolve against the project path at load); empty/omitted inherits the defaults.

Before writing, the candidate is validated with the same rules as [`POST /v1/reload`](#post-v1reload) plus the project field rules; only the `projects.<name>` node is added to `config.yaml`, preserving comments, formatting, and unrelated entries, then the file is written atomically (temp file + rename, mode preserved) and the same reload runs. A new project is appended last under `projects:` (creating the `projects` key when missing).

`201` with the detail shape · `400` validation failure with the field payload below, invalid body, or invalid worktree value · `409` a project with that name already exists · `413` request body exceeds 1 MiB · `503` project editing is not wired (`project editing is not enabled`) or no reloader is wired (`config reload is not enabled`). If the post-write reload rejects the new state, the response is `500` stating that the config entry was written but reload rejected it; the file stays on disk and the previously active configuration remains unchanged until a later successful reload.

### `PUT /v1/projects/{name}`

Update an existing project from the same fields as `POST`, plus a required `revision`. The body must not contain a `name` different from the URL (rename attempts return `400` plain `{"error": "project name cannot be changed on update"}`); a missing `revision` returns `400` plain `{"error": "revision is required"}`.

Validation, node edit (in place, preserving key order, comments, and unrelated entries), atomic write, and reload follow the same pipeline as `POST`.

`200` with the detail shape · `400` malformed JSON, missing revision, changed name, invalid worktree, or validation failure with the field payload · `404` unknown project · `409` stale revision: `{"error": "project "<name>" was modified since it was read"}` with `config.yaml` left byte-identical · `413` request body exceeds 1 MiB · `503` when unwired.

### `DELETE /v1/projects/{name}`

Delete one project entry from `config.yaml`. A `revision` is required, either as `?revision=<sha256>` or in a JSON body `{"revision": "..."}`. The edit removes only the `projects.<name>` mapping; comments, formatting, and every other entry survive. Deleting does not remove the project's runs from the ledger — existing runs stay viewable. Deleting the last remaining project is rejected by config validation because `config.yaml` requires at least one project, and the file stays untouched.

`204` on success · `400` missing revision or validation failure (for example the last project) with the field payload · `404` unknown project · `409` stale revision (`project "<name>" was modified since it was read`) · `413` request body exceeds 1 MiB · `503` when project editing or reload is not wired · `500` when the entry was removed but the reload rejected the new state.

`revision` is an opaque optimistic-concurrency token: the lowercase hex SHA-256 of `config.yaml` raw bytes. `modified` is the file mtime (RFC3339) for display only and is never used for conflict detection; a stale update or delete leaves the file byte-identical.

### Project field validation errors

Project validation failures return `400` with field-level detail whose paths are under `projects.<name>`:

```json
{
  "error": "project validation failed",
  "fields": [
    {
      "field": "projects.my-project.path",
      "message": "project \"my-project\": path must be absolute, got \"relative/path\""
    }
  ]
}
```

Field paths use `projects.<name>.name`, `.path`, `.worktree`, `.coordinator`, `.workflows[<i>]`, `.setup_script`, `.step_script`, `.teardown_script`; config-level failures such as deleting the last project use the field path `projects` (or `projects.<name>` for a whole-project failure). Non-validation `400`s (malformed JSON, missing revision, renamed project on `PUT`) keep the plain `{"error": "..."}` shape.

### `GET /v1/workflows`

Catalog of workflow files on disk (`<configDir>/workflows/<name>.yaml`), sorted by name. **Breaking change:** this endpoint used to return a bare array of workflow names; it now returns catalog objects:

```json
[
  {
    "name": "quick-fix",
    "description": "Fix a bug",
    "step_summary": "lint → fix (2 in parallel) → verify",
    "valid": true,
    "diagnostics": [],
    "allowing_projects": ["my-project"],
    "revision": "<64-char lowercase hex sha256 of file bytes>",
    "modified": "2026-10-30T12:00:00Z",
    "path": "/home/me/.config/lassie/workflows/quick-fix.yaml"
  }
]
```

- Files that fail to load are still listed with `valid: false`, `step_summary: ""`, and the load error in `diagnostics`.
- `diagnostics` also carries config-context problems for allowlisted workflows: a missing `description` or an unreadable step `prompt_file`.
- `allowing_projects` lists every registered project whose allowlist contains the workflow's name.
- `revision` is the content hash (lowercase hex SHA-256 of the file's raw bytes), an opaque optimistic-concurrency token that changes whenever the bytes change. `modified` is the file mtime (RFC3339) for display only and is never used for conflict detection.
- `503` when workflow editing is not wired on the server.

### `GET /v1/workflows/{name}`

Full definition of one workflow: the catalog fields above plus `steps`, an array of schema-shaped step objects (`id`, `type`, `harness`, `prompt`, `prompt_file`, `title`, `message`, `run`, `max_attempts`, and nested `steps` for parallel group children); `max_attempts` is omitted when it is the default `1`. `harness` is a harness profile name from `config.yaml` (empty means `defaults.harness`); a name that is not a configured profile is rejected on create and update with a `steps` field error. A file that cannot be loaded returns `200` with `valid: false`, `diagnostics: [<load error>]`, and `steps: []`. Unknown name: `404`. `prompt_file` is path-only everywhere: it is validated as an existing readable file relative to the workflow file's directory and confined to it (absolute paths and `..` escapes are rejected), and its content is never read or edited through the API.

### `POST /v1/workflows`

Create a workflow from `{name, description, steps}` (step objects use the same schema field names as the detail response; there is no `version` field — the server always writes `version: 1`).

The candidate is validated with the same rules as `lassie reload` before anything is written: workflow validation rules, readable `prompt_file` paths confined to the workflow directory, and a non-empty `description` when the workflow name is allowlisted by any project (returned as a field error on `description`). Files are written atomically (temp file + rename), then the same reload as [`POST /v1/reload`](#post-v1reload) runs.

`201` with the detail shape · `400` invalid name, malformed JSON, or validation failure with the field payload below · `409` a workflow with that name already exists · `413` request body exceeds 1 MiB · `503` workflow editing is not wired (`workflow editing is not enabled`) or no reloader is wired (`config reload is not enabled`). If the post-write reload rejects the new state (for example a concurrent disk edit), the response is `500` stating that the file was written but reload rejected it; the file stays on disk and the previously active configuration remains unchanged until a later successful reload.

### `PUT /v1/workflows/{name}`

Update a workflow from `{revision, description, steps}`. The body must not contain `name` (the path is the workflow name; rename attempts return `400` plain `{"error": ...}`), and `revision` is required (`400` if missing). Validation and atomic write/reload follow the same pipeline as `POST`.

`200` with the detail shape · `400` malformed JSON, missing revision, `name` present, or validation failure with the field payload · `404` unknown workflow · `409` stale revision: `{"error": "workflow \"<name>\" was modified since it was read"}` with the file left byte-identical · `413` request body exceeds 1 MiB · `503` when unwired.

### `DELETE /v1/workflows/{name}`

Delete a workflow file. Deletion takes no revision and does not reload. `204` on success · `404` unknown workflow · `409` when any project allowlists it — `{"error": "workflow \"<name>\" is allowlisted by projects: <a, b>"}` with the project names sorted (checked before existence) · `503` when workflow editing is not wired.

### Workflow field validation errors

Validation failures return `400` with field-level detail so clients can point at the offending field or step:

```json
{
  "error": "workflow validation failed",
  "fields": [
    {
      "field": "steps[1].prompt",
      "message": "step \"lint\": exactly one of prompt or prompt_file is required"
    }
  ]
}
```

`field`/`message` are always present and every violation is returned, in rule-walk order. Field paths are top-level `name`, `description`, `version`, or `steps`; a step field is `steps[<i>].<yaml-field>`; a parallel child field is `steps[<i>].steps[<j>].<yaml-field>`; rules about a step as a whole (for example fields on a parallel group) use the bare step path `steps[<i>]`. Non-validation `400`s (malformed JSON, missing revision, `name` supplied on `PUT`, invalid workflow name) keep the plain `{"error": "..."}` shape.

### `GET /`

Embedded Web UI (an HTML shell plus the static `.css` and `.js` module assets below) (`text/html; charset=utf-8`; the terminal emulator for chat is served separately from `/assets/xterm/`). Provides a chat-bubble button in the header that opens a browser terminal at `#/chat/<project>` running the harness from `defaults.chat.harness` in that project: straight away when the board is filtered to a project, otherwise after choosing one in a modal with a search field; the header's `Close` button closes it (see [`GET /v1/chat/terminal`](#get-v1chatterminalprojectnamecolsnrowsn); leaving the page or `Close` ends the process, and nothing is saved). The run detail has an `Attach` button for the coordinator and one on each step with a live session, opening [that session as a terminal](#get-v1runsidterminalsteptstepcolsnrowsn). Also provides a 5-column Kanban board (`Queued`, `Running`, `Waiting for user`, `Succeeded`, and `Failed / Cancelled` grouping both `failed` and `cancelled` runs), a gear button in the header that opens the Settings page (see Settings below), a dark/light theme switch persisted in `localStorage` (defaulting to dark), a `Swim lanes` toggle (persisted in `localStorage` as `lassie.swimLanes`, defaulting to off) that regroups the board into one horizontal lane per project spanning all five columns, ordered alphabetically by project name, each lane headed by the project name — with runs of only one project on the board (e.g. while the project filter is set) the board renders flat as usual — new-run submission modal, in-app toast and browser desktop notifications when a run enters `waiting_for_user`, and a run detail modal (its top badges show the run's `source` when it has one) with a step pipeline graph (parallel-group children drawn as stacked parallel branches labelled with the group id, everything else as one linear node chain), inline answering (and quick resume for `run_recovered` runs) based on the latest wait event after any `user_answered` event, an icon-only cancel button (using the `Failed / Cancelled` column header's cross-in-circle icon) for active runs (`queued`, `running`, or `waiting_for_user`) and an icon-only delete button for settled runs, with both cancelling and deleting using an in-app `YES` / `NO` confirmation modal (`y` confirms, `n` or `Escape` cancels), except `c` in the open run-detail modal, which cancels an active run directly without confirmation, plus an events log timeline. Each run card's footer carries a step progress bar whose fill is the percentage of the task done, computed as the share of steps with status `succeeded` out of all steps of the run (`running`, `waiting_for_user`, `pending`, `failed`, and `cancelled` steps count toward the denominator but not the numerator, so a failed or cancelled run shows a partial fill), labelled `N of M steps done (P%)` via its accessible name and tooltip; runs with no steps yet (e.g. queued runs before step creation) show a `no steps yet` label instead of a bar. A run with [artifacts](glossary.md) shows a paperclip chip with their count among the card's badges (accessible name `N artifacts`). The new-run modal has an attachment area below the prompt: files dropped anywhere on the modal (the area is highlighted while files are dragged over it), pasted into the prompt (for example a screenshot), or picked with its `browse` button are listed as removable chips with their name and size, kept when the modal closes, and submitted with the task as a `multipart/form-data` request (JSON when there are none); they are cleared after a successful submission. The run detail modal lists the run's artifacts in an `Artifacts` section below the step pipeline graph, grouped by origin (`Attached to the task`, `Step <id> · attempt <n>`, `Run`), each with an image thumbnail (or its file extension), name, size, and type; the name opens the file in a new tab (text as plain text) and a download button saves it. The inline answer/message composer sits below the step pipeline graph except for `waiting_for_user` runs, where it stays above the graph as the primary action. A `failed` run renders a re-run prompt composer in that position instead of the message composer: it is prefilled with the run's original task input, submits the edited prompt to `POST /v1/runs` as a new run of the same project (with `workflow` only when the failed run has one, and `artifacts_from` set to the failed run when it has task artifacts, which the form says are copied to the new run), keeps the draft when the request fails, and clears the draft, toasts the new run's short ID, refreshes, and opens the new run on success. The run-drawer composers (`#waiting-answer-input`, `#running-message-input`, and `#failed-rerun-input`) start at a compact 2–3 line height and auto-grow with their content up to `40vh` before scrolling, while the new-run composer (`#new-run-input`) keeps a bounded tall height (`max(120px, 40vh)`). All four render live inline Markdown highlighting as the user types (`**bold**`, `*bold*`, `_italic_`, `*italic*`, `` `code` ``, ` ```fenced code blocks``` `, `> blockquote`, `[text](url)`, and plain URLs) while submitting raw Markdown text, use Slack keyboard semantics (`Enter` or `Ctrl+Enter` / `⌘+Enter` submits when not in IME composition, `Shift+Enter` or `Alt+Enter` inserts a newline, and `Enter` is a no-op with `preventDefault()` when the submit/send button is disabled), and disable submit actions when empty/whitespace-only or while a request is in flight. The five Kanban columns share the full board width when the viewport allows and keep a 265px minimum width each, with the board scrolling horizontally when they overflow. The board is live without polling: it subscribes to [`GET /v1/events/stream`](#get-v1eventsstream) and refreshes from the API on page load (without waiting for the stream), on every ledger event (a burst of events costs one refresh), and on every (re)connect, so changes made while it was disconnected are picked up; the header's sync indicator shows `Offline` while the stream is down. Served automatically by the running service on `http://0.0.0.0:8765` when started via `collie up`.

Header: the Lassie logo and breadcrumbs sit on the left — `Lassie › Settings` on the Settings pages and `Lassie › Chat › <project>` in chat, with `Lassie` linking to `#/` — and, on the board, the right-side tools are, in order: the live sync indicator, the waiting-for-user indicator, the project selector, the gear (Settings), the chat button, and the new-run button. Header controls are 32px high. Board search sits in a toolbar above the board columns inside the board page, so board re-renders never replace the input and it keeps focus and value. A `Close` button is shown only off the board (Settings and Chat); closing Settings with unsaved edits asks for confirmation, and closing Chat ends the terminal process.

Hash routes: `#/` (the board, default), the Settings page at `#/settings/projects` (project catalog), `#/settings/projects/<name>` (one project's editor), `#/settings/workflows` (workflow catalog), `#/settings/workflows/<name>` (one workflow's editor), `#/settings/ui` (UI tab), `#/settings/terminal` (Terminal tab), and `#/settings/keybindings` (Keybindings tab), plus `#/chat/<project>` for the chat terminal. The UI renders the route on load and on `hashchange`, so deep links, refresh, and Back/Forward work; the brand link goes to `#/`. Legacy `#/projects…` and `#/workflows…` links are rewritten with `history.replaceState` to their Settings equivalents (`#/settings/projects…`, `#/settings/workflows…`), while bare `#/settings`, `#/settings/`, and unknown settings routes redirect to `#/settings/projects`; the rewrite happens before the dirty-edit guard, adds no history entry, and Back is not trapped. The Settings page has a tab strip in fixed order — Projects, Workflows, UI, Terminal, Keybindings — with `aria-current="page"` on the active tab. On Settings pages and in chat the header tools and board page are hidden and `Close` is shown instead; Projects and Workflows keep their page title row with a page-level search input.

Settings: the Projects and Workflows tabs embed the existing catalog and editor pages unchanged (search, New, save/delete, dirty-edit guard, and `Ctrl+S`/`Cmd+S`). The UI tab has the desktop alerts toggle (hidden, row and all, when the browser has no Notification API), the swim lanes toggle, and the theme switch, all with their existing `localStorage` keys. The Terminal tab edits browser-local terminal preferences stored in `localStorage` (not server configuration, so each browser has its own): font size (`lassie.terminal.fontSize`, integer 8–32, default 13), line height (`lassie.terminal.lineHeight`, 1–2 with step 0.05 and two decimals, default 1), font family (`lassie.terminal.fontFamily`, non-empty font-family list up to 200 characters made of letters, digits, spaces, and the characters `, ' " . _ -` with balanced quotes (the terminal writes it into a stylesheet, so anything else falls back to the default), default `ui-monospace, SFMono-Regular, Menlo, Consolas, monospace`), cursor style (`lassie.terminal.cursorStyle`, `block` / `underline` / `bar`, default `block`), cursor blink (`lassie.terminal.cursorBlink`, `on` / `off`, default on), and scrollback (`lassie.terminal.scrollback`, integer 0–100000, default 1000). Invalid or missing values fall back to the defaults and numeric values are clamped; the normalised value is written back into the control. A `Reset to defaults` button removes the six keys and restores the defaults. The controls commit on change for the text and number inputs, on input for the cursor select, and on click for the blink toggle; they apply to terminals mounted afterwards and update open terminals live (including terminals open in another browser tab, via the `storage` event). See [Terminal preferences](glossary.md#web-ui). The Keybindings tab lists the board keyboard shortcuts inline, with an intro line saying they work on the board view only. Settings tabs do not trigger board shortcuts.

The Workflows list page shows each workflow's name, description, step summary, allowing projects, validity/diagnostics, and modified time, with page search and a `New Workflow` action. The detail page edits the description and a vertical step pipeline (parallel groups render as containers with their children) with per-step add, insert, move up/down, duplicate, and delete; a right-side panel edits the selected step: agent steps have id, inline prompt in a live-formatted Markdown composer or a relative `prompt_file`, harness profile (a dropdown of the profiles from [`GET /v1/harnesses`](#get-v1harnesses), with "default" for `defaults.harness`), and max attempts; the harness is dropped when the step becomes another type; command steps have id, run, and max attempts; approval steps have id, title, message, and max attempts; parallel groups edit id and children only (no prompt or max attempts). Inline validation mirrors the server rules (duplicate ids, template references, parallel group size/nesting/group-only fields, missing prompt/`prompt_file`, thinking/model constraints) as advisory only; saves still call the API, which re-validates and returns the field payload mapped onto the offending fields/steps. Saves state `Changes apply to new runs only`, and a successful save/delete shows a toast and triggers the server reload on save; a stale `409` on save refetches the workflow detail so the editor picks up the latest revision for the next save. Deletes and discards go through the `YES`/`NO` confirmation modal, `Ctrl+S`/`Cmd+S` saves on workflow pages, and unsaved edits guard both in-app navigation and `beforeunload`. A workflow can be duplicated as a new workflow (`POST /v1/workflows` with a new name). Workflow pages do not live-update from the event stream.

The Projects list page shows each project's name, path, worktree mode (`Auto`/`Always`/`Never`), coordinator (registered name or `Built-in`), allowlist count, active run count, and validity/diagnostics indicator, with page search matching name/path/coordinator and a `New Project` action opening a YES/NO-style name modal (name validation mirrors the server: non-empty, trimmed, no `/`, no duplicate; duplicate checks the loaded list). The detail page edits the project form: name (editable only on create; after `POST` it navigates to `#/settings/projects/<name>`), path, worktree tri-state select, coordinator select (`Built-in` plus registered coordinators from the configured projects), allowlist multi-select listing workflows with descriptions, and setup/step/teardown script inputs whose placeholders show the inherited defaults from the detail payload (empty means inherit); it also shows the `config.yaml` path, the diagnostics panel, and a hidden revision field. Unknown or descriptionless allowlist entries show an advisory warning that the server will reject them; actual save errors from the `400` field payload map onto the fields. Saves state `Changes apply to new submissions only.`, `Ctrl+S`/`Cmd+S` saves, edits set a dirty flag, and unsaved changes guard both in-app navigation and `beforeunload`; a stale `409` on save (or delete) refetches the detail for a fresh revision, and a successful save shows a toast and refreshes the catalog. Deletes go through the `YES`/`NO` confirmation modal with the warning that existing runs remain in the ledger; project pages have no script execution/testing control and do not live-update from the event stream.

Keyboard shortcuts on the board (suppressed during IME composition, when `Ctrl`/`Meta`/`Alt` are held except for `Escape`, while typing in inputs, for every key typed in a terminal, on every Settings and Chat route, or while the cancel-run confirmation modal, delete-run confirmation modal, chat-project modal, new-run modal, run-detail modal, project name modal, project confirmation modal, workflow name modal, or workflow confirmation modal is open — except `c`, `d`, and `x`, which also work inside the open run-detail modal as described below; `Ctrl+S`/`Cmd+S` saves the open workflow or project on the Settings Projects and Workflows tabs):

- `/` — focus the search input.
- `n` — open the new-run modal (`Ctrl+Enter` / `Cmd+Enter` submits).
- `p` / `Shift+P` — roll the project filter to the next or previous project (alphabetical order, "All projects" first; wraps at both ends; applies the filter immediately and persists it in `localStorage`).
- `j` / `ArrowDown`, `k` / `ArrowUp` — move card focus down or up within the current column, clamped at the top and bottom edges (starts at row 0 of the first non-empty column when no card is focused).
- `h` / `ArrowLeft`, `l` / `ArrowRight` — move card focus to the previous or next non-empty column (skipping empty columns), clamping the target row to `min(currentRow, targetCol.length - 1)` and clamping at the first and last non-empty columns.
- `d` — open the delete-run confirmation modal (`YES` / `NO`) for the focused settled card, or for the open run-detail modal when its run is settled (`succeeded`, `failed`, or `cancelled`); when the open run-detail modal's run is active (`queued`, `running`, or `waiting_for_user`), `d` opens the cancel-run confirmation modal instead. Inside the modal, `y` confirms deletion and `n` or `Escape` cancels and restores focus (to the drawer delete button when the run-detail modal remains open, otherwise to the focused card).
- `c` — while the run detail modal is open for an active run (`queued`, `running`, or `waiting_for_user`), cancel it directly without confirmation (`POST /v1/runs/{id}/cancel`, then a toast and refresh); no-op for settled runs and on the board.
- `x` — confirm cancel-or-delete: for the open run-detail modal or the focused board card, an active run opens the cancel-run confirmation modal (`YES` / `NO`) and a settled run opens the delete-run confirmation modal; a missing run is a no-op. The run's state is read fresh from the current runs list at keypress time. Inside the cancel modal, `y` confirms cancellation and `n` or `Escape` cancels and restores focus to the cancel button.
- `Space` / `Enter` — open the focused run's detail modal.
- `Escape` — in order: close the cancel-run confirmation modal; close the delete-run confirmation modal; close the chat-project modal; close the new-run modal; close the workflow confirmation modal; close the workflow name modal; close the project confirmation modal; close the project name modal; close the run detail modal and restore focus to the focused card if still visible; blur the active search/form input; blur the focused card and clear card focus. Escape never navigates on Settings or Chat; `Close` is the only exit.

### `GET /v1/chat/terminal?project=<name>&cols=<n>&rows=<n>`

A WebSocket carrying a real terminal for a [chat](glossary.md): Lassie starts the `defaults.chat.harness` profile's harness (the launch adapter's `--model`, `--thinking`/`--effort`, `--append-system-prompt` with the chat instructions, then the profile's `args`) in the named project's checkout (its `path`, not a worktree), in a PTY, as a direct child of the service. This works under any executor (including `t3`) and does not go through Herdr, Orca, T3, or the project's `step_script`.

- The process environment is the service's, with `PATH` prefixed by the directory of the running `lassie` binary, `LASSIE_BIN` set to its path, `LASSIE_RUN_ID` removed, and `TERM=xterm-256color`. The chat instructions tell the agent it may use the `lassie` CLI to inspect runs and, only after the user confirms, to submit one. That confirmation is an instruction in the agent's system prompt, not something the API enforces; see [`defaults.chat.harness`](configuration.md#field-reference).

- Binary frames carry the terminal's input (client to server) and output (server to client).
- A text frame `{"type":"resize","cols":N,"rows":N}` resizes the terminal. `cols` and `rows` in the query set the initial size (default 80x24).
- Closing the socket kills the process and everything it started; the server closes the socket when the process exits.
- Chats are not persisted and write no ledger events. There is no limit on open chats and no idle timeout.
- Failures happen after the upgrade and arrive as the close reason (status `1008`), because a browser cannot read the body of a failed WebSocket handshake: chat is not configured (`defaults.chat.harness` is unset), the project is unknown, or the harness cannot be launched.
- The WebSocket handshake checks that the `Origin` matches the `Host`. Like the rest of the API, the endpoint has no authentication.

### `GET /v1/runs/{id}/terminal?step=<step>&cols=<n>&rows=<n>`

A WebSocket attached to one of the run's live agent sessions: the coordinator (no `step`), or the worker of step `<step>`. Lassie runs the executor's attach command in a PTY (`herdr agent attach <session>` under `herdr`, `hc attach <session>` under `herdr-core` and `herdr-app`), using the session name from run metadata (`agent_name`, or `agent_name.<step>`). Under `orca` and `t3` there is no attach command. The frames are the same as for [chat](#get-v1chatterminalprojectnamecolsnrowsn).

- Closing the socket only kills the attach client: the agent keeps running. Verified for both `herdr agent attach` and `hc attach`.
- Typing is allowed and goes straight to the agent. It is not recorded as a `user_messaged` event; use `POST /v1/runs/{id}/message` or `/answer` when the ledger should record it.
- `hc attach` allows several viewers on one session. `herdr agent attach` allows one attached client per session: a second one gets Herdr's "already has an attached client" error as its terminal output and the socket closes.
- Failures arrive as the close reason (status `1008`): the executor does not support attach (`orca`, `t3`, `fake`), the run does not exist, or the coordinator or step has no live session (the session name is cleared when the agent exits).
- A run response has `"attachable": true` when the executor supports this; it is omitted under `orca`, `t3`, and `fake`, and the Web UI shows its `Attach` buttons only when it is true.

### `GET /assets/xterm/{file}`

The vendored [xterm.js](https://xtermjs.org) terminal emulator (MIT) that the Web UI's chat and attach terminals use, so the UI needs no CDN: `xterm.js`, `addon-fit.js`, and `xterm.css`. Any other file is `404`. The terminal font, cursor, line height, and scrollback come from the Terminal tab preferences.

### `GET /ui/{file}`

Serves the dashboard's embedded `.css` / `.js` assets (`text/css; charset=utf-8`, `text/javascript; charset=utf-8`, `nosniff`, `no-cache`). Any other name, `index.html`, or a directory returns `404`. It is an implementation detail of `GET /`, not a stable API for clients.

### `GET /favicon.svg`

Serves the Lassie brand mark as the favicon (`image/svg+xml`, the mark from `assets/branding/lassie-mark.svg` without its C2PA metadata block). Used by the Web UI's `<link rel="icon">` and top-left brand link.
