-- A run's source is an opaque string set by whoever submitted the run; Lassie
-- stores and returns it but never interprets it. Events carry a copy, so the
-- event stream can report it even after the run row is deleted (run_deleted)
-- and when old events are replayed.
ALTER TABLE task_runs ADD COLUMN source TEXT NOT NULL DEFAULT '';
ALTER TABLE events ADD COLUMN source TEXT NOT NULL DEFAULT '';
