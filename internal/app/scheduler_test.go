package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kasappeal/Collie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

func TestRunSchedulerProcessQueued(t *testing.T) {
	ctx := context.Background()

	runSequence := 0
	newRun := func(store *sqlite.Store, runID, project, baseCommit, input string) {
		t.Helper()
		runSequence++

		run := domain.TaskRun{
			ID:         runID,
			BaseCommit: baseCommit,
			Task: domain.Task{
				ID:        runID + "-task",
				Input:     input,
				CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
			},
			Project: project,
			Workflow: domain.WorkflowSnapshot{
				Version: 1,
				Name:    "quick-fix",
				Steps: []domain.WorkflowStep{
					{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
				},
			},
			Status:    domain.RunQueued,
			CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC).Add(time.Duration(runSequence) * time.Minute),
			Steps: []domain.StepRun{
				{ID: runID + "-step", RunID: runID, StepID: "implement", Status: domain.StepPending},
			},
		}
		event := domain.Event{
			ID:        runID + "-event",
			TaskRunID: runID,
			Type:      "run_created",
			Data:      []byte(`{}`),
			CreatedAt: run.CreatedAt,
		}
		if err := store.CreateTaskRun(ctx, run, event); err != nil {
			t.Fatalf("create queued run %q: %v", runID, err)
		}
	}

	t.Run("honors the capacity limit and settles the queue", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		newRun(store, "run-1", "demo", "", "one")
		newRun(store, "run-2", "demo", "", "two")
		newRun(store, "run-3", "demo", "", "three")

		executor := &gateExecutor{}
		executor.gate("run-1")
		scheduler := app.NewRunScheduler(store, executor, schedulerConfig(1),
			filepath.Join(dir, "worktrees"), endlessIDs("event"))
		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() unexpected error: %v", err)
		}

		waitUntil(t, "one running one queued", func() bool {
			active := activeStatuses(t, store)
			return active["run-1"] == domain.RunRunning && active["run-2"] == domain.RunQueued
		})

		executor.releaseAll()
		scheduler.Wait()

		for _, runID := range []string{"run-1", "run-2", "run-3"} {
			run, err := store.GetTaskRun(ctx, runID)
			if err != nil {
				t.Fatalf("GetTaskRun(%q) unexpected error: %v", runID, err)
			}
			if run.Status != domain.RunSucceeded {
				t.Errorf("run %q status = %q (step error %q), want succeeded", runID, run.Status, run.Steps[0].Error)
			}
		}
	})

	t.Run("starts queue work one slot after another and settles in order", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		newRun(store, "run-1", "demo", "", "one")

		executor := &gateExecutor{}
		scheduler := app.NewRunScheduler(store, executor, schedulerConfig(2),
			filepath.Join(dir, "worktrees"), endlessIDs("event"))
		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() unexpected error: %v", err)
		}
		scheduler.Wait()
	})

	t.Run("records failure when the executor fails", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		newRun(store, "run-1", "demo", "", "fail please")

		executor := &gateExecutor{failInputs: map[string]bool{"fail please": true}}
		scheduler := app.NewRunScheduler(store, executor, schedulerConfig(2),
			filepath.Join(dir, "worktrees"), endlessIDs("event"))
		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() unexpected error: %v", err)
		}
		scheduler.Wait()

		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun() unexpected error: %v", err)
		}
		if run.Status != domain.RunFailed {
			t.Errorf("run status = %q, want failed", run.Status)
		}
		if run.CompletedAt == nil {
			t.Error("CompletedAt = nil, want settlement time")
		}
		if run.Steps[0].Status != domain.StepFailed {
			t.Errorf("step status = %q, want failed", run.Steps[0].Status)
		}
		if run.Steps[0].Error != "fake failure for step implement" {
			t.Errorf("step error = %q, want the executor message", run.Steps[0].Error)
		}

		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents() unexpected error: %v", err)
		}
		var types []string
		for _, event := range events {
			types = append(types, event.Type)
		}
		if !strings.Contains(strings.Join(types, " "), "run_started run_failed") {
			t.Errorf("event order = [%s], want run_started then run_failed", strings.Join(types, ", "))
		}
	})

	t.Run("waits for the user when the executor asks and holds the slot", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		newRun(store, "run-wait", "demo", "", "please wait for me")
		newRun(store, "run-behind", "demo", "", "behind")

		executor := &gateExecutor{}
		scheduler := app.NewRunScheduler(store, executor, schedulerConfig(1),
			filepath.Join(dir, "worktrees"), endlessIDs("event"))
		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() unexpected error: %v", err)
		}
		scheduler.Wait()

		waiting, err := store.GetTaskRun(ctx, "run-wait")
		if err != nil {
			t.Fatalf("GetTaskRun(run-wait): %v", err)
		}
		if waiting.Status != domain.RunWaitingForUser {
			t.Errorf("run status = %q, want waiting_for_user", waiting.Status)
		}
		if waiting.Steps[0].Status != domain.StepWaitingForUser {
			t.Errorf("step status = %q, want waiting_for_user", waiting.Steps[0].Status)
		}
		if waiting.CompletedAt != nil {
			t.Error("CompletedAt set although the run is waiting")
		}

		// The waiting run keeps its capacity slot, so the queued run waits.
		behind, err := store.GetTaskRun(ctx, "run-behind")
		if err != nil {
			t.Fatalf("GetTaskRun(run-behind): %v", err)
		}
		if behind.Status != domain.RunQueued {
			t.Errorf("queued run status = %q, want queued behind the waiting run", behind.Status)
		}

		events, err := store.TaskRunEvents(ctx, "run-wait")
		if err != nil {
			t.Fatalf("TaskRunEvents: %v", err)
		}
		var payload app.RunNeedsUserEvent
		if err := json.Unmarshal(events[len(events)-1].Data, &payload); err != nil {
			t.Fatalf("decode run_needs_user payload: %v", err)
		}
		if events[len(events)-1].Type != "run_needs_user" || payload.AgentName != "collie-run-wait" {
			t.Errorf("last event = %q payload %+v, want run_needs_user naming the agent", events[len(events)-1].Type, payload)
		}
	})

	t.Run("derives the run dir from the worktree or the project path", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		newRun(store, "run-worktree", "demo", "abc123def", "one")
		newRun(store, "run-direct", "plain", "", "two")

		executor := &gateExecutor{}
		projects := schedulerConfig(2)
		projects.Projects["plain"] = domain.Project{Name: "plain", Path: "/plain-path"}
		scheduler := app.NewRunScheduler(store, executor, projects,
			filepath.Join(dir, "worktrees"), endlessIDs("event"))
		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() unexpected error: %v", err)
		}
		scheduler.Wait()

		runDirs := map[string]string{}
		for _, call := range executor.calls {
			runDirs[call.runID] = call.runDir
		}
		if runDirs["run-worktree"] != filepath.Join(dir, "worktrees", "run-worktree") {
			t.Errorf("worktree run dir = %q, want the derived path", runDirs["run-worktree"])
		}
		if runDirs["run-direct"] != "/plain-path" {
			t.Errorf("direct run dir = %q, want the project path", runDirs["run-direct"])
		}
	})
}

func TestRunSchedulerReconcile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := openTestStore(t, dir)

	run := domain.TaskRun{
		ID: "run-interrupted",
		Task: domain.Task{
			ID:        "task-interrupted",
			Input:     "interrupted work",
			CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
		},
		Project: "demo",
		Workflow: domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
		},
		Status:    domain.RunRunning,
		CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
	}
	if err := store.CreateTaskRun(ctx, run, domain.Event{
		ID: "event-1", TaskRunID: run.ID, Type: "run_created",
		Data: []byte(`{}`), CreatedAt: run.CreatedAt,
	}); err != nil {
		t.Fatalf("create interrupted run: %v", err)
	}

	scheduler := app.NewRunScheduler(store, &gateExecutor{}, schedulerConfig(2),
		filepath.Join(dir, "worktrees"), endlessIDs("recovered"))
	if err := scheduler.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile() unexpected error: %v", err)
	}

	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun() unexpected error: %v", err)
	}
	if stored.Status != domain.RunWaitingForUser {
		t.Errorf("run status = %q, want waiting_for_user", stored.Status)
	}

	events, err := store.TaskRunEvents(ctx, run.ID)
	if err != nil {
		t.Fatalf("TaskRunEvents() unexpected error: %v", err)
	}
	if events[len(events)-1].Type != "run_recovered" {
		t.Errorf("last event = %q, want run_recovered", events[len(events)-1].Type)
	}
	var payload app.RunRecoveredEvent
	if err := json.Unmarshal(events[len(events)-1].Data, &payload); err != nil {
		t.Fatalf("decode recovered payload: %v", err)
	}
	if payload.Reason != "restart_interrupted" {
		t.Errorf("recovery reason = %q, want restart_interrupted", payload.Reason)
	}
}

// gateExecutor blocks settled runs behind a gate so tests can observe
// capacity usage deterministically, then unlocks them together. A task input
// containing "fail" fails the execution.
type gateExecutor struct {
	mu         sync.Mutex
	holds      map[string]chan struct{}
	calls      []gateCall
	failInputs map[string]bool
}

type gateCall struct {
	runID  string
	runDir string
}

func (e *gateExecutor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	e.mu.Lock()
	e.calls = append(e.calls, gateCall{runID: run.ID, runDir: runDir})
	hold, ok := e.holds[run.ID]
	e.mu.Unlock()

	if ok {
		<-hold
	}
	if e.failInputs[run.Task.Input] {
		return app.ExecutionOutcome{}, errors.New("fake failure for step implement")
	}
	if strings.Contains(run.Task.Input, "wait") {
		return app.ExecutionOutcome{NeedsUser: &app.NeedsUser{
			Reason:    "agent blocked",
			AgentName: "collie-" + run.ID,
		}}, nil
	}

	outcome := app.ExecutionOutcome{}
	for _, step := range run.Workflow.Steps {
		outcome.Steps = append(outcome.Steps, app.StepOutcome{
			StepID:  step.ID,
			Summary: fmt.Sprintf("finished step %s", step.ID),
		})
	}
	return outcome, nil
}

// gate installs a hold for the next started run so tests can observe
// in-progress state before releasing it.
func (e *gateExecutor) gate(runID string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.holds == nil {
		e.holds = map[string]chan struct{}{}
	}
	e.holds[runID] = make(chan struct{})
}

func (e *gateExecutor) releaseAll() {
	e.mu.Lock()
	holds := e.holds
	e.holds = map[string]chan struct{}{}
	e.mu.Unlock()
	for _, hold := range holds {
		close(hold)
	}
}

func (e *gateExecutor) recordedCalls() []gateCall {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]gateCall(nil), e.calls...)
}

func schedulerConfig(maxParallelRuns int) domain.Config {
	return domain.Config{
		Version: 1,
		Limits:  domain.Limits{MaxParallelRuns: maxParallelRuns},
		Projects: map[string]domain.Project{
			"demo": {Name: "demo", Path: "/demo-path"},
		},
	}
}

func activeStatuses(t *testing.T, store *sqlite.Store) map[string]domain.RunStatus {
	t.Helper()

	statuses := map[string]domain.RunStatus{}
	for _, status := range []domain.RunStatus{domain.RunQueued, domain.RunRunning} {
		runs, err := store.ListTaskRunsByStatus(context.Background(), status)
		if err != nil {
			t.Fatalf("ListTaskRunsByStatus(%q) unexpected error: %v", status, err)
		}
		for _, run := range runs {
			statuses[run.ID] = run.Status
		}
	}
	return statuses
}

// endlessIDs mints unique identifiers for events only.
func endlessIDs(prefix string) func() string {
	count := 0
	return func() string {
		count++
		return fmt.Sprintf("%s-%d", prefix, count)
	}
}

func waitUntil(t *testing.T, label string, done func() bool) {
	t.Helper()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if done() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("condition %q was not met in time", label)
}
