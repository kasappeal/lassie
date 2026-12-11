package sqlite

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
)

func TestEventsAfterReturnsAllRunsInCommitOrder(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	first := createTestRun(t, store, "run-1", "event-1")
	createTestRun(t, store, "run-2", "event-2")
	// Created earlier than event-2, committed after it: commit order wins.
	saveTestEvent(t, store, first, "event-3", first.CreatedAt.Add(-time.Hour))

	events, err := store.EventsAfter(ctx, 0, 10)
	if err != nil {
		t.Fatalf("EventsAfter() unexpected error: %v", err)
	}
	if got := eventIDs(events); got != "event-1,event-2,event-3" {
		t.Fatalf("events = %s, want event-1,event-2,event-3", got)
	}
	if events[1].TaskRunID != "run-2" || events[1].Type != "run_created" {
		t.Errorf("event-2 = %+v, want run-2 run_created", events[1])
	}

	after, err := store.EventsAfter(ctx, events[0].Seq, 1)
	if err != nil {
		t.Fatalf("EventsAfter() unexpected error: %v", err)
	}
	if got := eventIDs(after); got != "event-2" {
		t.Errorf("events after first with limit 1 = %s, want event-2", got)
	}

	latest, err := store.LatestEventSeq(ctx)
	if err != nil {
		t.Fatalf("LatestEventSeq() unexpected error: %v", err)
	}
	if latest != events[2].Seq {
		t.Errorf("LatestEventSeq() = %d, want %d", latest, events[2].Seq)
	}
}

func TestEventSeqIsNotReusedAfterDeletingNewestRun(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	createTestRun(t, store, "run-1", "event-1")
	createTestRun(t, store, "run-2", "event-2")
	seen, err := store.LatestEventSeq(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteTaskRun(ctx, "run-2", newTestEvent("event-deleted", "run-2", "run_deleted", time.Now())); err != nil {
		t.Fatalf("DeleteTaskRun() unexpected error: %v", err)
	}
	createTestRun(t, store, "run-3", "event-3")

	events, err := store.EventsAfter(ctx, seen, 10)
	if err != nil {
		t.Fatalf("EventsAfter() unexpected error: %v", err)
	}
	if got := eventIDs(events); got != "event-deleted,event-3" {
		t.Fatalf("events after the deleted run's event = %q, want event-deleted,event-3", got)
	}
}

func TestRunSourceIsStoredAndCopiedOntoEvents(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)

	run := newTestTaskRun("run-1")
	run.Source = "github-personal:kasappeal/lassie#12"
	if err := store.CreateTaskRun(ctx, run, newTestEvent("event-1", run.ID, "run_created", run.CreatedAt)); err != nil {
		t.Fatalf("CreateTaskRun() unexpected error: %v", err)
	}
	createTestRun(t, store, "run-2", "event-2")
	saveTestEvent(t, store, run, "event-3", run.CreatedAt.Add(time.Minute))

	got, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun() unexpected error: %v", err)
	}
	if got.Source != run.Source {
		t.Errorf("run source = %q, want %q", got.Source, run.Source)
	}
	runEvents, err := store.TaskRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("TaskRunEvents() unexpected error: %v", err)
	}
	for _, event := range runEvents {
		if event.Source != run.Source {
			t.Errorf("%s source = %q, want %q", event.ID, event.Source, run.Source)
		}
	}

	if err := store.DeleteTaskRun(ctx, run.ID, newTestEvent("event-4", run.ID, "run_deleted", time.Now())); err != nil {
		t.Fatalf("DeleteTaskRun() unexpected error: %v", err)
	}

	// Replaying from the start still reports the deleted run's source.
	events, err := store.EventsAfter(ctx, 0, 10)
	if err != nil {
		t.Fatalf("EventsAfter() unexpected error: %v", err)
	}
	sources := map[string]string{}
	for _, event := range events {
		sources[event.ID] = event.Source
	}
	want := map[string]string{"event-2": "", "event-4": run.Source}
	if len(sources) != len(want) {
		t.Fatalf("events = %s, want event-2,event-4", eventIDs(events))
	}
	for id, source := range want {
		if sources[id] != source {
			t.Errorf("%s source = %q, want %q", id, sources[id], source)
		}
	}
}

func TestEventsChangedClosesOnCommit(t *testing.T) {
	store := openTestStore(t)

	changed := store.EventsChanged()
	select {
	case <-changed:
		t.Fatal("EventsChanged() closed before any commit")
	default:
	}

	run := createTestRun(t, store, "run-1", "event-1")
	select {
	case <-changed:
	default:
		t.Fatal("EventsChanged() not closed after CreateTaskRun")
	}

	changed = store.EventsChanged()
	saveTestEvent(t, store, run, "event-2", run.CreatedAt)
	select {
	case <-changed:
	default:
		t.Fatal("EventsChanged() not closed after SaveTaskRun")
	}
}

func TestEventSeqMigrationKeepsExistingEvents(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lassie.db")

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	old := &Store{db: db}
	migrations, err := embeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, content_hash BLOB, applied_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := old.applyMigrations(ctx, migrations[:3]); err != nil {
		t.Fatalf("apply migrations 1-3: %v", err)
	}
	for _, statement := range []string{
		"INSERT INTO tasks (id, input, created_at) VALUES ('task-1', 'Fix it', 1)",
		"INSERT INTO task_runs (id, task_id, workflow_snapshot, status, created_at) VALUES ('run-1', 'task-1', '{}', 'queued', 1)",
		"INSERT INTO events (id, task_run_id, type, data, created_at) VALUES ('event-b', 'run-1', 'run_created', CAST('{}' AS BLOB), 2)",
		"INSERT INTO events (id, task_run_id, type, data, created_at) VALUES ('event-a', 'run-1', 'run_started', CAST('{}' AS BLOB), 1)",
	} {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	events, err := store.EventsAfter(ctx, 0, 10)
	if err != nil {
		t.Fatalf("EventsAfter() unexpected error: %v", err)
	}
	if got := eventIDs(events); got != "event-b,event-a" {
		t.Fatalf("migrated events = %s, want insertion order event-b,event-a", got)
	}
	if events[0].Seq != 1 || events[1].Seq != 2 {
		t.Errorf("migrated sequences = %d,%d, want 1,2", events[0].Seq, events[1].Seq)
	}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(context.Background(), filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func createTestRun(t *testing.T, store *Store, runID, eventID string) domain.TaskRun {
	t.Helper()
	run := newTestTaskRun(runID)
	run.Task.ID = "task-" + runID
	for position := range run.Steps {
		run.Steps[position].ID = runID + "-" + run.Steps[position].ID
		run.Steps[position].RunID = runID
	}
	event := newTestEvent(eventID, runID, "run_created", run.CreatedAt)
	if err := store.CreateTaskRun(context.Background(), run, event); err != nil {
		t.Fatalf("CreateTaskRun(%s) unexpected error: %v", runID, err)
	}
	return run
}

func saveTestEvent(t *testing.T, store *Store, run domain.TaskRun, eventID string, createdAt time.Time) {
	t.Helper()
	event := newTestEvent(eventID, run.ID, "run_updated", createdAt)
	if err := store.SaveTaskRun(context.Background(), run, event); err != nil {
		t.Fatalf("SaveTaskRun(%s) unexpected error: %v", eventID, err)
	}
}

func eventIDs(events []domain.Event) string {
	ids := ""
	for position, event := range events {
		if position > 0 {
			ids += ","
		}
		ids += event.ID
	}
	return ids
}
