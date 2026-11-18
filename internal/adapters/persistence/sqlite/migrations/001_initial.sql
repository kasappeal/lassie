CREATE TABLE tasks (
    id TEXT PRIMARY KEY,
    input TEXT NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE TABLE task_runs (
    id TEXT PRIMARY KEY,
    task_id TEXT NOT NULL REFERENCES tasks(id),
    workflow_snapshot BLOB NOT NULL,
    project TEXT NOT NULL DEFAULT '',
    base_commit TEXT NOT NULL DEFAULT '',
    -- Execution metadata is executor-written state, so it stays a generic
    -- JSON blob: the control plane never interprets the keys.
    execution_metadata BLOB NOT NULL DEFAULT '{}',
    status TEXT NOT NULL,
    current_step INTEGER NOT NULL DEFAULT 0,
    created_at INTEGER NOT NULL,
    completed_at INTEGER
);

CREATE TABLE step_runs (
    id TEXT PRIMARY KEY,
    task_run_id TEXT NOT NULL REFERENCES task_runs(id),
    position INTEGER NOT NULL,
    step_id TEXT NOT NULL,
    status TEXT NOT NULL,
    result_summary TEXT NOT NULL DEFAULT '',
    error TEXT NOT NULL DEFAULT ''
);

CREATE INDEX step_runs_task_run_position
    ON step_runs(task_run_id, position);

CREATE TABLE events (
    id TEXT PRIMARY KEY,
    task_run_id TEXT NOT NULL REFERENCES task_runs(id),
    type TEXT NOT NULL,
    data BLOB NOT NULL,
    created_at INTEGER NOT NULL
);

CREATE INDEX events_task_run_created
    ON events(task_run_id, created_at);
