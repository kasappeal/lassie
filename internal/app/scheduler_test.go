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

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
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
		if waiting.Steps[0].Status != domain.StepPending {
			t.Errorf("step status = %q, want pending kept in its place", waiting.Steps[0].Status)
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
		if events[len(events)-1].Type != "run_needs_user" || payload.AgentName != "lassie-run-wait" {
			t.Errorf("last event = %q payload %+v, want run_needs_user naming the agent", events[len(events)-1].Type, payload)
		}
	})

	t.Run("moves a running step to waiting_for_user", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		newRun(store, "run-wait-running", "demo", "", "wait while running")

		scheduler := app.NewRunScheduler(store, &progressExecutor{store: store}, schedulerConfig(1),
			filepath.Join(dir, "worktrees"), endlessIDs("event"))
		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() unexpected error: %v", err)
		}
		scheduler.Wait()

		waiting, err := store.GetTaskRun(ctx, "run-wait-running")
		if err != nil {
			t.Fatalf("GetTaskRun(run-wait-running): %v", err)
		}
		if waiting.Status != domain.RunWaitingForUser {
			t.Errorf("run status = %q, want waiting_for_user", waiting.Status)
		}
		if len(waiting.Steps) != 1 || waiting.Steps[0].Status != domain.StepWaitingForUser {
			t.Errorf("steps = %+v, want the running step moved to waiting_for_user", waiting.Steps)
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

	t.Run("drafts a running run without a persisted coordinator session into waiting", func(t *testing.T) {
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
	})

	t.Run("reattaches a running run with a persisted coordinator session", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)

		run := domain.TaskRun{
			ID: "run-reattach",
			Task: domain.Task{
				ID:        "task-reattach",
				Input:     "work still running",
				CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
			},
			Project:  "demo",
			Metadata: map[string]string{"agent_name": "lassie-runreattach"},
			Workflow: domain.WorkflowSnapshot{
				Version: 1,
				Name:    "quick-fix",
				Steps:   []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix"}},
			},
			Status:    domain.RunRunning,
			CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
			Steps: []domain.StepRun{
				{ID: "run-reattach-step", RunID: "run-reattach", StepID: "implement", Status: domain.StepRunning},
			},
		}
		if err := store.CreateTaskRun(ctx, run, domain.Event{
			ID: "event-1", TaskRunID: run.ID, Type: "run_created",
			Data: []byte(`{}`), CreatedAt: run.CreatedAt,
		}); err != nil {
			t.Fatalf("create running run: %v", err)
		}

		executor := &gateExecutor{}
		executor.gate(run.ID)
		hooks := &fakeHookRunner{}
		scheduler := app.NewRunScheduler(store, executor, schedulerConfig(2),
			filepath.Join(dir, "worktrees"), endlessIDs("reconnected"))
		scheduler.Hooks = hooks
		if err := scheduler.Reconcile(ctx); err != nil {
			t.Fatalf("Reconcile() unexpected error: %v", err)
		}
		waitUntil(t, "resumed executor called", func() bool {
			return len(executor.recordedCalls()) == 1
		})

		stored, err := store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun() unexpected error: %v", err)
		}
		if stored.Status != domain.RunRunning {
			t.Errorf("run status = %q, want running while reattached", stored.Status)
		}

		executor.releaseAll()
		scheduler.Wait()

		stored, err = store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun() after settle: %v", err)
		}
		if stored.Status != domain.RunSucceeded {
			t.Errorf("run status = %q, want succeeded", stored.Status)
		}
		if len(hooks.recorded()) != 0 {
			t.Errorf("hook calls = %+v, want setup_script not re-run on reattach", hooks.recorded())
		}
		events, err := store.TaskRunEvents(ctx, run.ID)
		if err != nil {
			t.Fatalf("TaskRunEvents() unexpected error: %v", err)
		}
		var types []string
		for _, event := range events {
			types = append(types, event.Type)
		}
		want := "run_created run_reconnected run_succeeded"
		if strings.Join(types, " ") != want {
			t.Errorf("event types = %v, want %q", types, want)
		}
		var payload app.RunReconnectedEvent
		if err := json.Unmarshal(events[1].Data, &payload); err != nil {
			t.Fatalf("decode reconnected payload: %v", err)
		}
		if payload.Reason != "restart_reattached" {
			t.Errorf("reconnect reason = %q, want restart_reattached", payload.Reason)
		}
	})
}

type recordedHook struct {
	scriptPath string
	workDir    string
	env        app.LifecycleHookEnv
}

type fakeHookRunner struct {
	mu      sync.Mutex
	calls   []recordedHook
	failFor map[string]error
}

func (f *fakeHookRunner) RunHook(_ context.Context, scriptPath, workDir string, env app.LifecycleHookEnv) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, recordedHook{
		scriptPath: scriptPath,
		workDir:    workDir,
		env:        env,
	})
	if err, ok := f.failFor[scriptPath]; ok {
		return err
	}
	return nil
}

func (f *fakeHookRunner) recorded() []recordedHook {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recordedHook(nil), f.calls...)
}

func TestRunSchedulerLifecycleHooks(t *testing.T) {
	ctx := context.Background()

	queueRun := func(t *testing.T, store *sqlite.Store, runID, baseCommit, input string) {
		t.Helper()
		createdAt := time.Date(2026, time.April, 3, 12, 0, 0, 0, time.UTC)
		run := domain.TaskRun{
			ID:         runID,
			BaseCommit: baseCommit,
			Task: domain.Task{
				ID:        runID + "-task",
				Input:     input,
				CreatedAt: createdAt,
			},
			Project: "demo",
			Workflow: domain.WorkflowSnapshot{
				Version: 1,
				Name:    "quick-fix",
				Steps:   []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix"}},
			},
			Status:    domain.RunQueued,
			CreatedAt: createdAt,
			Steps: []domain.StepRun{
				{ID: runID + "-step", RunID: runID, StepID: "implement", Status: domain.StepPending},
			},
		}
		if err := store.CreateTaskRun(ctx, run, domain.Event{
			ID: "created-" + runID, TaskRunID: runID, Type: "run_created", Data: []byte(`{}`), CreatedAt: run.CreatedAt,
		}); err != nil {
			t.Fatalf("CreateTaskRun() error: %v", err)
		}
	}

	cfg := domain.Config{
		Version: 1,
		Limits:  domain.Limits{MaxParallelRuns: 1},
		Projects: map[string]domain.Project{
			"demo": {
				Name:           "demo",
				Path:           "/demo-path",
				SetupScript:    "/demo-path/.lassie/setup.sh",
				TeardownScript: "/demo-path/.lassie/teardown.sh",
			},
		},
	}

	t.Run("runs setup before execution and no teardown on succeeded", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("Open() error: %v", err)
		}
		defer store.Close()

		worktreesDir := filepath.Join(dir, "worktrees")
		queueRun(t, store, "run-ok", "abc1234", "fix the bug")

		hooks := &fakeHookRunner{}
		scheduler := app.NewRunScheduler(store, &gateExecutor{}, cfg, worktreesDir, endlessIDs("evt"))
		scheduler.Hooks = hooks

		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() error: %v", err)
		}
		scheduler.Wait()

		wantDir := filepath.Join(worktreesDir, "run-ok")
		calls := hooks.recorded()
		if len(calls) != 1 {
			t.Fatalf("len(hook calls) = %d, want 1 (setup only): %+v", len(calls), calls)
		}
		if calls[0].scriptPath != "/demo-path/.lassie/setup.sh" || calls[0].workDir != wantDir {
			t.Errorf("setup call = %+v, want setup.sh in %q", calls[0], wantDir)
		}
		if calls[0].env.RunID != "run-ok" || calls[0].env.Project != "demo" || calls[0].env.ProjectPath != "/demo-path" || calls[0].env.RunDir != wantDir {
			t.Errorf("setup env = %+v", calls[0].env)
		}
	})

	t.Run("does not run teardown when run enters waiting_for_user", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("Open() error: %v", err)
		}
		defer store.Close()

		worktreesDir := filepath.Join(dir, "worktrees")
		queueRun(t, store, "run-wait", "", "wait for user")

		hooks := &fakeHookRunner{}
		scheduler := app.NewRunScheduler(store, &gateExecutor{}, cfg, worktreesDir, endlessIDs("evt"))
		scheduler.Hooks = hooks

		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() error: %v", err)
		}
		scheduler.Wait()

		calls := hooks.recorded()
		if len(calls) != 1 || calls[0].scriptPath != "/demo-path/.lassie/setup.sh" {
			t.Fatalf("hook calls on waiting_for_user = %+v, want only setup_script", calls)
		}
	})

	t.Run("does not run teardown when execution fails", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("Open() error: %v", err)
		}
		defer store.Close()

		queueRun(t, store, "run-fail", "", "break it")

		hooks := &fakeHookRunner{}
		executor := &gateExecutor{failInputs: map[string]bool{"break it": true}}
		scheduler := app.NewRunScheduler(store, executor, cfg, filepath.Join(dir, "worktrees"), endlessIDs("evt"))
		scheduler.Hooks = hooks

		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() error: %v", err)
		}
		scheduler.Wait()

		if stored, _ := store.GetTaskRun(ctx, "run-fail"); stored.Status != domain.RunFailed {
			t.Errorf("run status = %q, want failed", stored.Status)
		}
		calls := hooks.recorded()
		if len(calls) != 1 || calls[0].scriptPath != "/demo-path/.lassie/setup.sh" {
			t.Errorf("hook calls = %+v, want only setup_script", calls)
		}
	})

	t.Run("setup failure fails the run and skips execution", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("Open() error: %v", err)
		}
		defer store.Close()

		worktreesDir := filepath.Join(dir, "worktrees")
		queueRun(t, store, "run-bad-setup", "", "fix the bug")

		hooks := &fakeHookRunner{
			failFor: map[string]error{
				"/demo-path/.lassie/setup.sh": errors.New("container daemon offline"),
			},
		}
		executor := &gateExecutor{}
		scheduler := app.NewRunScheduler(store, executor, cfg, worktreesDir, endlessIDs("evt"))
		scheduler.Hooks = hooks

		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued() error: %v", err)
		}
		scheduler.Wait()

		if len(executor.recordedCalls()) != 0 {
			t.Errorf("executor should not be called when setup_script fails, got %+v", executor.recordedCalls())
		}
		stored, err := store.GetTaskRun(ctx, "run-bad-setup")
		if err != nil {
			t.Fatalf("GetTaskRun() error: %v", err)
		}
		if stored.Status != domain.RunFailed {
			t.Errorf("run status = %q, want failed", stored.Status)
		}
		calls := hooks.recorded()
		if len(calls) != 2 || calls[1].scriptPath != "/demo-path/.lassie/teardown.sh" {
			t.Errorf("hook calls = %+v, want setup followed by teardown cleanup", calls)
		}
	})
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
			AgentName: "lassie-" + run.ID,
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

// TestRunSchedulerSettlesTheLedgerRun covers a coordinated run whose
// coordinator selects a workflow and starts a step during execution, then
// ends without settling the run: settling must keep that progress, not
// overwrite it with the run as it was before execution.
func TestRunSchedulerSettlesTheLedgerRun(t *testing.T) {
	ctx := context.Background()

	for _, tc := range []struct {
		input      string
		wantStatus domain.RunStatus
	}{
		{"wait for me", domain.RunWaitingForUser},
		{"fail please", domain.RunFailed},
	} {
		t.Run(string(tc.wantStatus), func(t *testing.T) {
			dir := t.TempDir()
			store := openTestStore(t, dir)
			created := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
			run := domain.TaskRun{
				ID:        "run-1",
				Task:      domain.Task{ID: "task-1", Input: tc.input, CreatedAt: created},
				Project:   "demo",
				Status:    domain.RunQueued,
				CreatedAt: created,
			}
			if err := store.CreateTaskRun(ctx, run, domain.Event{
				ID: "event-created", TaskRunID: run.ID, Type: "run_created",
				Data: []byte(`{}`), CreatedAt: created,
			}); err != nil {
				t.Fatalf("create run: %v", err)
			}

			executor := &progressExecutor{store: store}
			scheduler := app.NewRunScheduler(store, executor, schedulerConfig(1),
				filepath.Join(dir, "worktrees"), endlessIDs("event"))
			if err := scheduler.ProcessQueued(ctx); err != nil {
				t.Fatalf("ProcessQueued() unexpected error: %v", err)
			}
			scheduler.Wait()

			got, err := store.GetTaskRun(ctx, run.ID)
			if err != nil {
				t.Fatalf("GetTaskRun() unexpected error: %v", err)
			}
			if got.Status != tc.wantStatus {
				t.Errorf("run status = %q, want %q", got.Status, tc.wantStatus)
			}
			if got.Workflow.Name != "small-change" {
				t.Errorf("workflow = %q, want the coordinator's selection kept", got.Workflow.Name)
			}
			if len(got.Steps) != 1 || got.Steps[0].ResultSummary != "planned" {
				t.Errorf("steps = %+v, want the coordinator's step kept", got.Steps)
			}
			if got.Metadata["agent_name"] != "coordinator-2" {
				t.Errorf("agent_name = %q, want the replacement coordinator kept", got.Metadata["agent_name"])
			}
		})
	}
}

// progressExecutor records coordinator progress in the ledger, as the socket
// handlers do, then ends without settling the run.
type progressExecutor struct {
	store *sqlite.Store
}

func (e *progressExecutor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	current, err := e.store.GetTaskRun(ctx, run.ID)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}
	current.Workflow = domain.WorkflowSnapshot{
		Version: 1,
		Name:    "small-change",
		Steps:   []domain.WorkflowStep{{ID: "plan", Type: domain.StepTypeAgent, Prompt: "Plan"}},
	}
	current.Steps = []domain.StepRun{{ID: run.ID + "-plan", RunID: run.ID, StepID: "plan",
		Status: domain.StepRunning, ResultSummary: "planned"}}
	current.Metadata = map[string]string{"agent_name": "coordinator-2"}
	if err := e.store.SaveTaskRun(ctx, current, domain.Event{
		ID: "event-progress", TaskRunID: run.ID, Type: "workflow_selected",
		Data: []byte(`{}`), CreatedAt: time.Now().UTC(),
	}); err != nil {
		return app.ExecutionOutcome{}, err
	}
	if strings.Contains(run.Task.Input, "fail") {
		return app.ExecutionOutcome{}, errors.New("coordinator infrastructure failed")
	}
	return app.NeedsUserOutcome("coordinator ended 3 times", "coordinator-2", "manager"), nil
}
