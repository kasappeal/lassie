package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

func TestTaskRunRepositoryRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "collie.db")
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
	store, err := Open(ctx, filepath.Join(t.TempDir(), "collie.db"))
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
	store, err := Open(ctx, filepath.Join(t.TempDir(), "collie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	run := newTestTaskRun("run-1")
	if err := store.CreateTaskRun(ctx, run, newTestEvent("event-1", run.ID, "run_created", run.CreatedAt)); err != nil {
		t.Fatalf("CreateTaskRun() unexpected error: %v", err)
	}

	run.Metadata = map[string]string{"executor": "herdr", "agent_name": "collie-run-1"}
	run.Status = domain.RunRunning
	if err := store.SaveTaskRun(ctx, run, newTestEvent("event-2", run.ID, "run_started", run.CreatedAt)); err != nil {
		t.Fatalf("SaveTaskRun() unexpected error: %v", err)
	}

	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun() unexpected error: %v", err)
	}
	if stored.Status != domain.RunRunning || stored.Metadata["agent_name"] != "collie-run-1" {
		t.Errorf("stored = status %q metadata %v, want running with updated metadata", stored.Status, stored.Metadata)
	}
}

func TestGetTaskRunNotFound(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "collie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	_, err = store.GetTaskRun(ctx, "missing")
	if !errors.Is(err, app.ErrTaskRunNotFound) {
		t.Fatalf("GetTaskRun() error = %v, want ErrTaskRunNotFound", err)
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
