-- The event stream resumes from the last sequence a client saw. A plain rowid
-- is reused when the newest rows are deleted (lassie delete), so a resuming
-- client could skip a new event; AUTOINCREMENT never hands out a number twice.
-- task_run_id has no foreign key: a deleted run leaves its run_deleted event
-- behind, so stream clients that reconnect still learn about the deletion.
CREATE TABLE events_seq (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    task_run_id TEXT NOT NULL,
    type TEXT NOT NULL,
    data BLOB NOT NULL,
    created_at INTEGER NOT NULL
);

INSERT INTO events_seq (id, task_run_id, type, data, created_at)
    SELECT id, task_run_id, type, data, created_at FROM events ORDER BY rowid;

DROP TABLE events;

ALTER TABLE events_seq RENAME TO events;

CREATE INDEX events_task_run_created
    ON events(task_run_id, created_at);
