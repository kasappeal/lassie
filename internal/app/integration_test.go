package app_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	config "github.com/kasappeal/lassie/internal/adapters/config"
	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	workflow "github.com/kasappeal/lassie/internal/adapters/workflow"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestMilestoneOneWorkflowToPersistentRun(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	projectPath := filepath.Join(directory, "project")
	workflowPath := filepath.Join(directory, "workflows", "quick-fix.yaml")
	promptPath := filepath.Join(directory, "workflows", "prompts", "implement.md")
	copyFixture(t, "testdata/workflows/quick-fix.yaml", workflowPath)
	copyFixture(t, "testdata/workflows/prompts/implement.md", promptPath)

	configPath := filepath.Join(directory, "config.yaml")
	configContent := fmt.Sprintf(`
version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 3
defaults:
  harness: pi
  coordinator:
    harness: pi
projects:
  lassie:
    path: %q
`, projectPath)
	if err := os.WriteFile(configPath, []byte(configContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	loadedConfig, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if loadedConfig.Projects["lassie"].Path != projectPath {
		t.Fatalf("project path = %q, want %q", loadedConfig.Projects["lassie"].Path, projectPath)
	}

	snapshot, err := workflow.Snapshot(workflowPath)
	if err != nil {
		t.Fatalf("snapshot workflow: %v", err)
	}
	run := newIntegrationRun(snapshot)

	databasePath := filepath.Join(directory, "state", "lassie.db")
	store, err := sqlite.Open(ctx, databasePath)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	createdEvent := integrationEvent("event-1", run.ID, "run_created", run.CreatedAt)
	if err := store.CreateTaskRun(ctx, run, createdEvent); err != nil {
		store.Close()
		t.Fatalf("create task run: %v", err)
	}

	if err := run.TransitionTo(domain.RunRunning); err != nil {
		t.Fatal(err)
	}
	if err := run.Steps[0].TransitionTo(domain.StepRunning); err != nil {
		t.Fatal(err)
	}
	startedEvent := integrationEvent("event-2", run.ID, "execution_started", run.CreatedAt.Add(time.Second))
	if err := store.SaveTaskRun(ctx, run, startedEvent); err != nil {
		store.Close()
		t.Fatalf("save started run: %v", err)
	}

	if err := run.TransitionTo(domain.RunWaitingForUser); err != nil {
		t.Fatal(err)
	}
	if err := run.Steps[0].TransitionTo(domain.StepWaitingForUser); err != nil {
		t.Fatal(err)
	}
	waitingEvent := integrationEvent("event-3", run.ID, "execution_waiting", run.CreatedAt.Add(2*time.Second))
	if err := store.SaveTaskRun(ctx, run, waitingEvent); err != nil {
		store.Close()
		t.Fatalf("save waiting run: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}

	if err := os.WriteFile(promptPath, []byte("Changed after the run was created.\n"), 0o600); err != nil {
		t.Fatalf("edit source prompt: %v", err)
	}

	store, err = sqlite.Open(ctx, databasePath)
	if err != nil {
		t.Fatalf("reopen database: %v", err)
	}
	defer store.Close()

	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("get task run: %v", err)
	}
	if stored.Status != domain.RunWaitingForUser {
		t.Errorf("status = %q, want waiting_for_user", stored.Status)
	}
	if stored.Task.Input != "Fix the validation error" {
		t.Errorf("task input = %q, want original input", stored.Task.Input)
	}
	if stored.Workflow.Steps[0].Prompt != snapshot.Steps[0].Prompt {
		t.Error("stored prompt changed after editing the source prompt file")
	}
	if stored.Steps[0].Status != domain.StepWaitingForUser {
		t.Errorf("step status = %q, want waiting_for_user", stored.Steps[0].Status)
	}

	events, err := store.TaskRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("get events: %v", err)
	}
	if len(events) != 3 {
		t.Fatalf("len(events) = %d, want 3", len(events))
	}
	for position, want := range []string{"run_created", "execution_started", "execution_waiting"} {
		if events[position].Type != want {
			t.Errorf("event %d = %q, want %q", position, events[position].Type, want)
		}
	}
}

func newIntegrationRun(snapshot domain.WorkflowSnapshot) domain.TaskRun {
	createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	run := domain.TaskRun{
		ID: "run-integration",
		Task: domain.Task{
			ID:        "task-integration",
			Input:     "Fix the validation error",
			CreatedAt: createdAt,
		},
		Workflow:  snapshot,
		Status:    domain.RunQueued,
		CreatedAt: createdAt,
	}
	for _, step := range snapshot.Steps {
		run.Steps = append(run.Steps, domain.StepRun{
			ID:     "step-run-" + step.ID,
			RunID:  run.ID,
			StepID: step.ID,
			Status: domain.StepPending,
		})
	}
	return run
}

func integrationEvent(id, runID, eventType string, createdAt time.Time) domain.Event {
	return domain.Event{
		ID:        id,
		TaskRunID: runID,
		Type:      eventType,
		Data:      []byte(`{"source":"integration_test"}`),
		CreatedAt: createdAt,
	}
}

func copyFixture(t *testing.T, source, destination string) {
	t.Helper()

	content, err := os.ReadFile(source)
	if err != nil {
		t.Fatalf("read fixture %q: %v", source, err)
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
		t.Fatalf("create fixture destination: %v", err)
	}
	if err := os.WriteFile(destination, content, 0o600); err != nil {
		t.Fatalf("copy fixture %q: %v", source, err)
	}
}
