package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestTaskRunRepositoryRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lassie.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}

	run := newTestTaskRun("run-1")
	createdEvent := newTestEvent("event-1", run.ID, "run_created", run.CreatedAt)
	if err := store.CreateTaskRun(ctx, run, createdEvent); err != nil {
		store.Close()
		t.Fatalf("CreateTaskRun() unexpected error: %v", err)
	}

	if err := run.TransitionTo(domain.RunRunning); err != nil {
		t.Fatal(err)
	}
	if err := run.Steps[0].TransitionTo(domain.StepRunning); err != nil {
		t.Fatal(err)
	}
	if err := run.TransitionTo(domain.RunWaitingForUser); err != nil {
		t.Fatal(err)
	}
	if err := run.Steps[0].TransitionTo(domain.StepWaitingForUser); err != nil {
		t.Fatal(err)
	}
	run.Steps[0].Attempts = 2
	waitingEvent := newTestEvent("event-2", run.ID, "run_waiting", run.CreatedAt.Add(time.Minute))
	if err := store.SaveTaskRun(ctx, run, waitingEvent); err != nil {
		store.Close()
		t.Fatalf("SaveTaskRun() unexpected error: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close() unexpected error: %v", err)
	}

	store, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen database: %v", err)
	}
	defer store.Close()

	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun() unexpected error: %v", err)
	}
	if stored.Status != domain.RunWaitingForUser {
		t.Errorf("run status = %q, want waiting_for_user", stored.Status)
	}
	if stored.Task.Input != "Fix the validation error" {
		t.Errorf("task input = %q, want original input", stored.Task.Input)
	}
	if stored.Task.Title != "Fix the validation error" || stored.Task.Slug != "fix-the-validation-error" {
		t.Errorf("task title/slug = %q / %q, want Fix the validation error / fix-the-validation-error", stored.Task.Title, stored.Task.Slug)
	}
	if stored.Project != "demo" {
		t.Errorf("project = %q, want demo", stored.Project)
	}
	if stored.BaseCommit != "abc123def" {
		t.Errorf("base commit = %q, want abc123def", stored.BaseCommit)
	}
	if stored.Metadata["executor"] != "fake" || stored.Metadata["session"] != "abc" {
		t.Errorf("metadata = %v, want the stored executor facts", stored.Metadata)
	}
	if !stored.CreatedAt.Equal(run.CreatedAt) || !stored.Task.CreatedAt.Equal(run.Task.CreatedAt) {
		t.Error("stored timestamps do not match original timestamps")
	}
	if len(stored.Steps) != 1 || stored.Steps[0].Status != domain.StepWaitingForUser || stored.Steps[0].Attempts != 2 {
		t.Errorf("stored steps = %+v, want one waiting step with 2 attempts", stored.Steps)
	}
	if stored.Workflow.Steps[0].Prompt != "Fix {{ task.input }}" {
		t.Errorf("snapshot prompt = %q, want original prompt", stored.Workflow.Steps[0].Prompt)
	}

	events, err := store.TaskRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("TaskRunEvents() unexpected error: %v", err)
	}
	if len(events) != 2 {
		t.Fatalf("len(events) = %d, want 2", len(events))
	}
	if events[0].Type != "run_created" || events[1].Type != "run_waiting" {
		t.Errorf("event order = %q, %q; want run_created, run_waiting", events[0].Type, events[1].Type)
	}
	if string(events[0].Data) != `{"source":"test"}` {
		t.Errorf("event data = %s, want structured source data", events[0].Data)
	}
}

func TestSaveTaskRunRollsBackWhenEventFails(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	run := newTestTaskRun("run-1")
	event := newTestEvent("duplicate-event", run.ID, "run_created", run.CreatedAt)
	if err := store.CreateTaskRun(ctx, run, event); err != nil {
		t.Fatalf("CreateTaskRun() unexpected error: %v", err)
	}
	if err := run.TransitionTo(domain.RunRunning); err != nil {
		t.Fatal(err)
	}

	event.Type = "run_started"
	if err := store.SaveTaskRun(ctx, run, event); err == nil {
		t.Fatal("SaveTaskRun() error = nil, want duplicate event error")
	}

	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun() unexpected error: %v", err)
	}
	if stored.Status != domain.RunQueued {
		t.Errorf("stored status = %q, want queued after rollback", stored.Status)
	}
}

func TestSaveTaskRunUpdatesMetadata(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	run := newTestTaskRun("run-1")
	if err := store.CreateTaskRun(ctx, run, newTestEvent("event-1", run.ID, "run_created", run.CreatedAt)); err != nil {
		t.Fatalf("CreateTaskRun() unexpected error: %v", err)
	}

	run.Metadata = map[string]string{"executor": "herdr", "agent_name": "lassie-run-1"}
	run.Status = domain.RunRunning
	if err := store.SaveTaskRun(ctx, run, newTestEvent("event-2", run.ID, "run_started", run.CreatedAt)); err != nil {
		t.Fatalf("SaveTaskRun() unexpected error: %v", err)
	}

	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun() unexpected error: %v", err)
	}
	if stored.Status != domain.RunRunning || stored.Metadata["agent_name"] != "lassie-run-1" {
		t.Errorf("stored = status %q metadata %v, want running with updated metadata", stored.Status, stored.Metadata)
	}
}

func TestSaveTaskRunReplacesStepsOnReselection(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	run := newTestTaskRun("run-1")
	run.Status = domain.RunRunning
	run.Steps = []domain.StepRun{
		{ID: "step-a", RunID: run.ID, StepID: "first", Status: domain.StepSucceeded},
		{ID: "step-b", RunID: run.ID, StepID: "second", Status: domain.StepFailed, Error: "boom"},
	}
	if err := store.CreateTaskRun(ctx, run, newTestEvent("event-1", run.ID, "run_created", run.CreatedAt)); err != nil {
		t.Fatalf("CreateTaskRun() unexpected error: %v", err)
	}
	if err := store.SaveTaskRun(ctx, run, newTestEvent("event-2", run.ID, "step_failed", run.CreatedAt.Add(time.Minute))); err != nil {
		t.Fatalf("SaveTaskRun(first plan) unexpected error: %v", err)
	}

	run.Steps = []domain.StepRun{
		{ID: "step-a2", RunID: run.ID, StepID: "first", Status: domain.StepPending},
		{ID: "step-b2", RunID: run.ID, StepID: "second", Status: domain.StepPending},
	}
	if err := store.SaveTaskRun(ctx, run, newTestEvent("event-3", run.ID, "workflow_selected", run.CreatedAt.Add(2*time.Minute))); err != nil {
		t.Fatalf("SaveTaskRun(second plan) unexpected error: %v", err)
	}

	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun() unexpected error: %v", err)
	}
	if len(stored.Steps) != len(run.Steps) {
		t.Fatalf("stored steps = %+v, want exactly %+v", stored.Steps, run.Steps)
	}
	for position, step := range run.Steps {
		if stored.Steps[position] != step {
			t.Errorf("stored step %d = %+v, want %+v", position, stored.Steps[position], step)
		}
	}

	var oldRows int
	if err := store.db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM step_runs WHERE id IN ('step-a', 'step-b')",
	).Scan(&oldRows); err != nil {
		t.Fatalf("count old step rows: %v", err)
	}
	if oldRows != 0 {
		t.Errorf("old step rows = %d, want 0", oldRows)
	}

	events, err := store.TaskRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("TaskRunEvents() unexpected error: %v", err)
	}
	if len(events) != 3 {
		t.Errorf("events = %v, want the full history of 3 events kept", events)
	}
}

func TestGetTaskRunNotFound(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	_, err = store.GetTaskRun(ctx, "missing")
	if !errors.Is(err, app.ErrTaskRunNotFound) {
		t.Fatalf("GetTaskRun() error = %v, want ErrTaskRunNotFound", err)
	}
}

func TestListTaskRunsReverseCreationOrder(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	empty, err := store.ListTaskRuns(ctx)
	if err != nil {
		t.Fatalf("ListTaskRuns() empty unexpected error: %v", err)
	}
	if len(empty) != 0 {
		t.Fatalf("len(ListTaskRuns()) = %d, want 0", len(empty))
	}

	baseTime := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	run1 := newTestTaskRun("run-1")
	run1.Task.ID = "task-1"
	run1.CreatedAt = baseTime
	run1.Steps = []domain.StepRun{
		{ID: "step-run-1", RunID: "run-1", StepID: "implement", Status: domain.StepPending},
	}

	run2 := newTestTaskRun("run-2")
	run2.Task.ID = "task-2"
	run2.CreatedAt = baseTime.Add(time.Minute)
	run2.Steps = []domain.StepRun{
		{ID: "step-run-2", RunID: "run-2", StepID: "implement", Status: domain.StepRunning},
	}

	run3 := newTestTaskRun("run-3")
	run3.Task.ID = "task-3"
	run3.CreatedAt = baseTime.Add(time.Minute)
	run3.Steps = []domain.StepRun{
		{ID: "step-run-3", RunID: "run-3", StepID: "implement", Status: domain.StepSucceeded},
	}

	for index, run := range []domain.TaskRun{run1, run2, run3} {
		event := newTestEvent("event-"+run.ID, run.ID, "run_created", run.CreatedAt.Add(time.Duration(index)*time.Second))
		if err := store.CreateTaskRun(ctx, run, event); err != nil {
			t.Fatalf("CreateTaskRun(%s) unexpected error: %v", run.ID, err)
		}
	}

	listed, err := store.ListTaskRuns(ctx)
	if err != nil {
		t.Fatalf("ListTaskRuns() unexpected error: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("len(ListTaskRuns()) = %d, want 3", len(listed))
	}
	wantIDs := []string{"run-3", "run-2", "run-1"}
	for i, wantID := range wantIDs {
		if listed[i].ID != wantID {
			t.Errorf("listed[%d].ID = %q, want %q", i, listed[i].ID, wantID)
		}
		if len(listed[i].Steps) != 1 || listed[i].Steps[0].RunID != wantID {
			t.Errorf("listed[%d].Steps = %+v, want 1 step for %q", i, listed[i].Steps, wantID)
		}
	}
}

func TestBackfillAndLoadEmptyTitleAndSlug(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lassie.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}

	run := newTestTaskRun("run-legacy-123456")
	run.Task.Input = "Fix the count of changes: it only shows changed programs\nand misses total"
	if err := store.CreateTaskRun(ctx, run, newTestEvent("event-1", run.ID, "run_created", run.CreatedAt)); err != nil {
		store.Close()
		t.Fatalf("CreateTaskRun(): %v", err)
	}

	// Simulate a row created before migration 003 with empty title and slug.
	if _, err := store.db.ExecContext(ctx, "UPDATE tasks SET title = '', slug = '' WHERE id = ?", run.Task.ID); err != nil {
		store.Close()
		t.Fatalf("clear title and slug: %v", err)
	}

	// Verify scanTaskRunRow derives Title and Slug dynamically on load even before reopen backfill.
	loadedBeforeReopen, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		store.Close()
		t.Fatalf("GetTaskRun() before reopen: %v", err)
	}
	if loadedBeforeReopen.Task.Title != "Fix the count of changes" || loadedBeforeReopen.Task.Slug != "fix-the-count-of-changes" {
		store.Close()
		t.Fatalf("loadedBeforeReopen title/slug = %q / %q, want derived values", loadedBeforeReopen.Task.Title, loadedBeforeReopen.Task.Slug)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}

	// Reopening runs backfillTaskTitlesAndSlugs so slug queries match historical runs too.
	store, err = Open(ctx, path)
	if err != nil {
		t.Fatalf("reopen Open(): %v", err)
	}
	defer store.Close()

	bySlug, err := store.GetTaskRun(ctx, "fix-the-count-of-changes")
	if err != nil {
		t.Fatalf("GetTaskRun(slug) after reopen backfill: %v", err)
	}
	if bySlug.ID != run.ID {
		t.Errorf("GetTaskRun(slug).ID = %q, want %q", bySlug.ID, run.ID)
	}
}

func TestSaveTaskRunUpdatesTitleAndSlug(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	run := newTestTaskRun("run-triage-1")
	if err := store.CreateTaskRun(ctx, run, newTestEvent("event-1", run.ID, "run_created", run.CreatedAt)); err != nil {
		t.Fatalf("CreateTaskRun(): %v", err)
	}

	run.Task.Title = "Validate user email address"
	run.Task.Slug = domain.DeriveTaskSlug(run.Task.Title)
	if err := store.SaveTaskRun(ctx, run, newTestEvent("event-2", run.ID, "workflow_selected", run.CreatedAt)); err != nil {
		t.Fatalf("SaveTaskRun(): %v", err)
	}

	stored, err := store.GetTaskRun(ctx, "validate-user-email-address")
	if err != nil {
		t.Fatalf("GetTaskRun(updated slug): %v", err)
	}
	if stored.ID != run.ID || stored.Task.Title != "Validate user email address" || stored.Task.Slug != "validate-user-email-address" {
		t.Errorf("stored = %+v, want updated title and slug", stored.Task)
	}
}

func TestGetTaskRunFlexibleLookup(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	baseTime := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

	run1 := newTestTaskRun("01937b40-aaaa-7000-8000-000000000001")
	run1.Task.ID = "task-1"
	run1.Task.Title = "Fix pagination bug"
	run1.Task.Slug = "fix-pagination-bug"
	run1.CreatedAt = baseTime
	run1.Steps = []domain.StepRun{
		{ID: "step-run-1", RunID: run1.ID, StepID: "implement", Status: domain.StepPending},
	}

	run2 := newTestTaskRun("01937b40-bbbb-7000-8000-000000000002")
	run2.Task.ID = "task-2"
	run2.Task.Title = "Fix pagination bug"
	run2.Task.Slug = "fix-pagination-bug"
	run2.CreatedAt = baseTime.Add(time.Minute)
	run2.Steps = []domain.StepRun{
		{ID: "step-run-2", RunID: run2.ID, StepID: "implement", Status: domain.StepPending},
	}

	run3 := newTestTaskRun("99887766-cccc-7000-8000-000000000003")
	run3.Task.ID = "task-3"
	run3.Task.Title = "Add SQLite migration"
	run3.Task.Slug = "add-sqlite-migration"
	run3.CreatedAt = baseTime.Add(2 * time.Minute)
	run3.Steps = []domain.StepRun{
		{ID: "step-run-3", RunID: run3.ID, StepID: "implement", Status: domain.StepPending},
	}

	for _, r := range []domain.TaskRun{run1, run2, run3} {
		if err := store.CreateTaskRun(ctx, r, newTestEvent("ev-"+r.ID, r.ID, "run_created", r.CreatedAt)); err != nil {
			t.Fatalf("CreateTaskRun(%s): %v", r.ID, err)
		}
	}

	// 1. Exact ID match
	got, err := store.GetTaskRun(ctx, run1.ID)
	if err != nil || got.ID != run1.ID {
		t.Fatalf("GetTaskRun(exact ID) = %q, %v; want %q", got.ID, err, run1.ID)
	}

	// 2. Exact slug match returns the newest run when multiple runs share a slug
	got, err = store.GetTaskRun(ctx, "fix-pagination-bug")
	if err != nil || got.ID != run2.ID {
		t.Fatalf("GetTaskRun(shared slug) = %q, %v; want newest run %q", got.ID, err, run2.ID)
	}

	// 3. Unique ID prefix (>= 6 chars)
	got, err = store.GetTaskRun(ctx, "998877")
	if err != nil || got.ID != run3.ID {
		t.Fatalf("GetTaskRun(unique 6-char prefix) = %q, %v; want %q", got.ID, err, run3.ID)
	}
	got, err = store.GetTaskRun(ctx, "01937b40-aaaa")
	if err != nil || got.ID != run1.ID {
		t.Fatalf("GetTaskRun(unique longer prefix) = %q, %v; want %q", got.ID, err, run1.ID)
	}

	// 4. Ambiguous prefix (matches both run1 and run2) returns ErrTaskRunNotFound
	if _, err := store.GetTaskRun(ctx, "01937b40-"); !errors.Is(err, app.ErrTaskRunNotFound) {
		t.Errorf("GetTaskRun(ambiguous prefix) error = %v, want ErrTaskRunNotFound", err)
	}

	// 5. Prefix shorter than 6 chars returns ErrTaskRunNotFound
	if _, err := store.GetTaskRun(ctx, "99887"); !errors.Is(err, app.ErrTaskRunNotFound) {
		t.Errorf("GetTaskRun(5-char prefix) error = %v, want ErrTaskRunNotFound", err)
	}
}

func TestDeleteTaskRun(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	run1 := newTestTaskRun("run-1")
	run1.Task.ID = "task-1"
	run1.Steps = []domain.StepRun{
		{ID: "step-run-1", RunID: "run-1", StepID: "implement", Status: domain.StepSucceeded},
	}
	if err := store.CreateTaskRun(ctx, run1, newTestEvent("event-1", run1.ID, "run_created", run1.CreatedAt)); err != nil {
		t.Fatalf("CreateTaskRun(run-1): %v", err)
	}
	run1.Status = domain.RunSucceeded
	if err := store.SaveTaskRun(ctx, run1, newTestEvent("event-2", run1.ID, "run_succeeded", run1.CreatedAt.Add(time.Minute))); err != nil {
		t.Fatalf("SaveTaskRun(run-1): %v", err)
	}

	run2 := newTestTaskRun("run-2")
	run2.Task.ID = "task-2"
	run2.Steps = []domain.StepRun{
		{ID: "step-run-2", RunID: "run-2", StepID: "implement", Status: domain.StepPending},
	}
	if err := store.CreateTaskRun(ctx, run2, newTestEvent("event-3", run2.ID, "run_created", run2.CreatedAt)); err != nil {
		t.Fatalf("CreateTaskRun(run-2): %v", err)
	}

	deleted := newTestEvent("event-4", "run-1", "run_deleted", run1.CreatedAt.Add(2*time.Minute))
	if err := store.DeleteTaskRun(ctx, "run-1", deleted); err != nil {
		t.Fatalf("DeleteTaskRun(run-1) unexpected error: %v", err)
	}

	if _, err := store.GetTaskRun(ctx, "run-1"); !errors.Is(err, app.ErrTaskRunNotFound) {
		t.Errorf("GetTaskRun(run-1) after delete error = %v, want ErrTaskRunNotFound", err)
	}
	events, err := store.TaskRunEvents(ctx, "run-1")
	if err != nil {
		t.Fatalf("TaskRunEvents(run-1): %v", err)
	}
	// Only the deletion event outlives the run, for event stream clients.
	if len(events) != 1 || events[0].ID != "event-4" || events[0].Type != "run_deleted" {
		t.Errorf("events for deleted run = %+v, want only the run_deleted event", events)
	}

	for _, table := range []struct {
		query string
		arg   any
	}{
		{"SELECT COUNT(*) FROM tasks WHERE id = ?", "task-1"},
		{"SELECT COUNT(*) FROM task_runs WHERE id = ?", "run-1"},
		{"SELECT COUNT(*) FROM step_runs WHERE task_run_id = ?", "run-1"},
		{"SELECT COUNT(*) FROM events WHERE task_run_id = ? AND type != 'run_deleted'", "run-1"},
	} {
		var count int
		if err := store.db.QueryRowContext(ctx, table.query, table.arg).Scan(&count); err != nil {
			t.Fatalf("query %q: %v", table.query, err)
		}
		if count != 0 {
			t.Errorf("query %q count = %d, want 0", table.query, count)
		}
	}

	// Unrelated run-2 remains intact.
	if _, err := store.GetTaskRun(ctx, "run-2"); err != nil {
		t.Errorf("GetTaskRun(run-2) unexpected error: %v", err)
	}

	// Deleting a missing run returns ErrTaskRunNotFound.
	if err := store.DeleteTaskRun(ctx, "run-1", newTestEvent("event-5", "run-1", "run_deleted", run1.CreatedAt)); !errors.Is(err, app.ErrTaskRunNotFound) {
		t.Errorf("DeleteTaskRun(missing) error = %v, want ErrTaskRunNotFound", err)
	}
}

func newTestTaskRun(id string) domain.TaskRun {
	createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	return domain.TaskRun{
		ID: id,
		Task: domain.Task{
			ID:        "task-1",
			Input:     "Fix the validation error",
			CreatedAt: createdAt,
		},
		Project:    "demo",
		BaseCommit: "abc123def",
		Metadata:   map[string]string{"executor": "fake", "session": "abc"},
		Workflow: domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
			},
		},
		Status:    domain.RunQueued,
		CreatedAt: createdAt,
		Steps: []domain.StepRun{
			{ID: "step-run-1", RunID: id, StepID: "implement", Status: domain.StepPending},
		},
	}
}

func newTestEvent(id, runID, eventType string, createdAt time.Time) domain.Event {
	return domain.Event{
		ID:        id,
		TaskRunID: runID,
		Type:      eventType,
		Data:      []byte(`{"source":"test"}`),
		CreatedAt: createdAt,
	}
}

func TestCountActiveRunsByProject(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	cases := []struct {
		id      string
		project string
		status  domain.RunStatus
	}{
		{id: "queued-demo", project: "demo", status: domain.RunQueued},
		{id: "running-demo", project: "demo", status: domain.RunRunning},
		{id: "waiting-demo", project: "demo", status: domain.RunWaitingForUser},
		{id: "succeeded-demo", project: "demo", status: domain.RunSucceeded},
		{id: "failed-demo", project: "demo", status: domain.RunFailed},
		{id: "cancelled-demo", project: "demo", status: domain.RunCancelled},
		{id: "queued-other", project: "other", status: domain.RunQueued},
	}
	for index, tc := range cases {
		run := newTestTaskRun(tc.id)
		run.Project = tc.project
		run.Status = tc.status
		run.Task.ID = "task-" + tc.id
		run.Steps = []domain.StepRun{{ID: "step-" + tc.id, RunID: tc.id, StepID: "implement", Status: domain.StepPending}}
		event := newTestEvent("event-"+tc.id, tc.id, "run_created", run.CreatedAt.Add(time.Duration(index)*time.Second))
		if err := store.CreateTaskRun(ctx, run, event); err != nil {
			t.Fatalf("CreateTaskRun(%s): %v", tc.id, err)
		}
	}

	count, err := store.CountActiveRunsByProject(ctx, "demo")
	if err != nil {
		t.Fatalf("CountActiveRunsByProject(demo) error: %v", err)
	}
	if count != 3 {
		t.Errorf("CountActiveRunsByProject(demo) = %d, want 3 (queued, running, waiting)", count)
	}
	count, err = store.CountActiveRunsByProject(ctx, "other")
	if err != nil {
		t.Fatalf("CountActiveRunsByProject(other) error: %v", err)
	}
	if count != 1 {
		t.Errorf("CountActiveRunsByProject(other) = %d, want 1", count)
	}
	count, err = store.CountActiveRunsByProject(ctx, "missing")
	if err != nil {
		t.Fatalf("CountActiveRunsByProject(missing) error: %v", err)
	}
	if count != 0 {
		t.Errorf("CountActiveRunsByProject(missing) = %d, want 0", count)
	}
}
