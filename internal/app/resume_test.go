package app_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// These tests cover the seam between the scheduler (which parks a run in
// waiting_for_user when its coordinator needs the user) and the coordinator
// service (whose Answer puts the run back to running): what must hold once a
// run was answered. Issue #138.

// parkedRunHarness wires the scheduler and the coordinator service the way
// serve.go does, parks one run through the executor's agent door, and leaves
// it waiting for the user.
type parkedRunHarness struct {
	store     *sqlite.Store
	scheduler *app.RunScheduler
	svc       *app.CoordinatorService
	spawner   *fakeSpawner
	executor  *resumeExecutor
}

// wireResume connects the coordinator service to the scheduler as serve.go
// does. The fix for #138 adds its resume hook here, the composition root.
func wireResume(svc *app.CoordinatorService, scheduler *app.RunScheduler) {
	svc.OnSettled = scheduler.ProcessQueued
	svc.OnResumed = scheduler.Supervise
}

// resumeExecutor parks the run on its first Execute (the coordinator reports
// blocked) and hands every later Execute to later: the supervisor started
// after an answer.
type resumeExecutor struct {
	store *sqlite.Store
	// prepare sets the ledger as the coordinator left it before it blocked.
	prepare func(run *domain.TaskRun)
	// later runs for the second and following Execute calls.
	later func(ctx context.Context, run domain.TaskRun) (app.ExecutionOutcome, error)

	mu    sync.Mutex
	calls int
}

func (e *resumeExecutor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	e.mu.Lock()
	e.calls++
	call := e.calls
	e.mu.Unlock()

	if call > 1 {
		return e.later(ctx, run)
	}
	current, err := e.store.GetTaskRun(ctx, run.ID)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}
	e.prepare(&current)
	if err := e.store.SaveTaskRun(ctx, current, domain.Event{
		ID: "event-prepared", TaskRunID: run.ID, Type: "step_started",
		Data: []byte(`{}`), CreatedAt: time.Now().UTC(),
	}); err != nil {
		return app.ExecutionOutcome{}, err
	}
	return app.NeedsUserOutcome("the coordinator agent is blocked and asks for input", "lassie-coordinator", "agent"), nil
}

func (e *resumeExecutor) executeCalls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

// parkRun stores a queued run with one workflow step in stepStatus once the
// coordinator is blocked, runs it until the scheduler parks it in
// waiting_for_user, and returns the harness. later is what a supervisor
// started after the answer does; nil blocks it until the test ends.
func parkRun(t *testing.T, stepStatus domain.StepStatus, later func(ctx context.Context, run domain.TaskRun) (app.ExecutionOutcome, error)) *parkedRunHarness {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store := openTestStore(t, dir)

	created := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	run := domain.TaskRun{
		ID:      "run-1",
		Task:    domain.Task{ID: "task-1", Input: "Fix the validation error", CreatedAt: created},
		Project: "demo",
		Workflow: domain.WorkflowSnapshot{
			Version: 1, Name: "quick-fix",
			Steps: []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix it"}},
		},
		Status:    domain.RunQueued,
		CreatedAt: created,
		Metadata:  map[string]string{"agent_name": "lassie-coordinator"},
		Steps:     []domain.StepRun{{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepPending}},
	}
	if err := store.CreateTaskRun(ctx, run, domain.Event{
		ID: "event-created", TaskRunID: run.ID, Type: "run_created", Data: []byte(`{}`), CreatedAt: created,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}

	release := make(chan struct{})
	if later == nil {
		later = func(ctx context.Context, run domain.TaskRun) (app.ExecutionOutcome, error) {
			<-release
			return app.ExecutionOutcome{}, nil
		}
	}
	executor := &resumeExecutor{
		store: store,
		prepare: func(run *domain.TaskRun) {
			if stepStatus == domain.StepRunning {
				if err := run.Steps[0].TransitionTo(domain.StepRunning); err != nil {
					t.Fatalf("start step: %v", err)
				}
			}
		},
		later: later,
	}
	cfg := schedulerConfig(1)
	scheduler := app.NewRunScheduler(store, executor, cfg, filepath.Join(dir, "worktrees"), endlessIDs("sched"))
	spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-worker"}}
	svc := app.NewCoordinatorService(store, describedWorkflows, cfg, filepath.Join(dir, "artifacts"),
		spawner, &fakeCommander{}, &fakeMessenger{}, nil)
	wireResume(svc, scheduler)

	// Registered after the store's own cleanup, so it runs first: let any
	// supervisor still blocked finish before the store closes.
	t.Cleanup(func() {
		close(release)
		scheduler.Wait()
	})

	if err := scheduler.ProcessQueued(ctx); err != nil {
		t.Fatalf("ProcessQueued(): %v", err)
	}
	waitUntil(t, "run parked in waiting_for_user", func() bool {
		got, err := store.GetTaskRun(ctx, run.ID)
		return err == nil && got.Status == domain.RunWaitingForUser
	})
	return &parkedRunHarness{store: store, scheduler: scheduler, svc: svc, spawner: spawner, executor: executor}
}

// RC1: after an answer the run is running again and its coordinator must be
// supervised again; a coordinator that then dies or stops early has to be
// handled (here: the executor settles the run as failed) instead of leaving
// the run running forever.
func TestAnsweredRunIsSupervisedAgain(t *testing.T) {
	ctx := context.Background()
	h := parkRun(t, domain.StepRunning, func(ctx context.Context, run domain.TaskRun) (app.ExecutionOutcome, error) {
		return app.ExecutionOutcome{}, errors.New("coordinator infrastructure failed")
	})

	if err := h.svc.Answer(ctx, "run-1", "Approach B"); err != nil {
		t.Fatalf("Answer(): %v", err)
	}

	waitUntil(t, "the answered run is supervised again and settles", func() bool {
		got, err := h.store.GetTaskRun(ctx, "run-1")
		return err == nil && got.Status == domain.RunFailed
	})
	if calls := h.executor.executeCalls(); calls != 2 {
		t.Errorf("executor Execute calls = %d, want 2 (the original and one after the answer)", calls)
	}
}

// RC2: a run parked while its coordinator is blocked must give the step back
// exactly as it was once the user answers, so the coordinator can carry on:
// report the step it was on, or start the one it had not started yet.
func TestAnsweredRunKeepsItsStepInPlace(t *testing.T) {
	ctx := context.Background()

	t.Run("a running step can still be reported", func(t *testing.T) {
		h := parkRun(t, domain.StepRunning, nil)
		if err := h.svc.Answer(ctx, "run-1", "Approve"); err != nil {
			t.Fatalf("Answer(): %v", err)
		}
		if err := h.svc.ReportStep(ctx, "run-1", "implement", "succeeded", "done", ""); err != nil {
			t.Fatalf("ReportStep() after the answer: %v", err)
		}
	})

	t.Run("a pending step can still be started", func(t *testing.T) {
		h := parkRun(t, domain.StepPending, nil)
		if err := h.svc.Answer(ctx, "run-1", "Approve"); err != nil {
			t.Fatalf("Answer(): %v", err)
		}
		if _, err := h.svc.StartStep(ctx, "run-1", "implement", ""); err != nil {
			t.Fatalf("StartStep() after the answer: %v", err)
		}
		if len(h.spawner.calls) != 1 {
			t.Errorf("spawned %d step agents, want 1", len(h.spawner.calls))
		}
	})
}

// TestSuperviseKeepsOneSupervisorPerRun checks that concurrent or repeated
// Supervise calls never run two Execute calls for the same run at once.
func TestSuperviseKeepsOneSupervisorPerRun(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := openTestStore(t, dir)

	created := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	run := domain.TaskRun{
		ID:      "run-1",
		Task:    domain.Task{ID: "task-1", Input: "Fix the validation error", CreatedAt: created},
		Project: "demo",
		Workflow: domain.WorkflowSnapshot{
			Version: 1, Name: "quick-fix",
			Steps: []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix it"}},
		},
		Status:    domain.RunRunning,
		CreatedAt: created,
		Steps:     []domain.StepRun{{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepPending}},
	}
	if err := store.CreateTaskRun(ctx, run, domain.Event{
		ID: "event-created", TaskRunID: run.ID, Type: "run_created", Data: []byte(`{}`), CreatedAt: created,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}

	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	executor := &concurrencyExecutor{started: make(chan struct{}, 1), release: release}
	scheduler := app.NewRunScheduler(store, executor, schedulerConfig(1),
		filepath.Join(dir, "worktrees"), endlessIDs("sched"))
	t.Cleanup(func() {
		releaseAll()
		scheduler.Wait()
	})

	var callers sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		callers.Add(1)
		go func() {
			defer callers.Done()
			errs <- scheduler.Supervise(ctx, "run-1")
		}()
	}
	callers.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Supervise(): %v", err)
		}
	}

	select {
	case <-executor.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the supervisor did not start Execute")
	}
	if err := scheduler.Supervise(ctx, "run-1"); err != nil {
		t.Fatalf("Supervise() while running: %v", err)
	}
	if calls := executor.calls(); calls != 1 {
		t.Errorf("executor Execute calls = %d, want 1 while the supervisor is alive", calls)
	}
	if max := executor.maxActive(); max != 1 {
		t.Errorf("max concurrent Execute calls = %d, want 1", max)
	}

	releaseAll()
	scheduler.Wait()

	got, err := store.GetTaskRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("GetTaskRun(): %v", err)
	}
	if got.Status != domain.RunSucceeded {
		t.Errorf("run status = %q, want succeeded", got.Status)
	}
	if calls := executor.calls(); calls != 1 {
		t.Errorf("executor Execute calls = %d, want 1", calls)
	}
}

type concurrencyExecutor struct {
	started chan struct{}
	release chan struct{}

	mu         sync.Mutex
	callsMade  int
	active     int
	maxRunning int
}

func (e *concurrencyExecutor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	e.mu.Lock()
	e.callsMade++
	e.active++
	if e.active > e.maxRunning {
		e.maxRunning = e.active
	}
	e.mu.Unlock()

	select {
	case e.started <- struct{}{}:
	default:
	}
	select {
	case <-e.release:
	case <-ctx.Done():
	}

	e.mu.Lock()
	e.active--
	e.mu.Unlock()
	return app.ExecutionOutcome{}, nil
}

func (e *concurrencyExecutor) calls() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.callsMade
}

func (e *concurrencyExecutor) maxActive() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.maxRunning
}

// TestMessageRevivesRunningRunWithoutSupervisor checks that a message to a
// running run starts a supervisor when none is watching it.
func TestMessageRevivesRunningRunWithoutSupervisor(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := openTestStore(t, dir)

	created := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	run := domain.TaskRun{
		ID:      "run-1",
		Task:    domain.Task{ID: "task-1", Input: "Fix the validation error", CreatedAt: created},
		Project: "demo",
		Workflow: domain.WorkflowSnapshot{
			Version: 1, Name: "quick-fix",
			Steps: []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix it"}},
		},
		Status:    domain.RunRunning,
		CreatedAt: created,
		Metadata:  map[string]string{"agent_name": "lassie-coordinator"},
		Steps:     []domain.StepRun{{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepPending}},
	}
	if err := store.CreateTaskRun(ctx, run, domain.Event{
		ID: "event-created", TaskRunID: run.ID, Type: "run_created", Data: []byte(`{}`), CreatedAt: created,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}

	executor := &gateExecutor{}
	executor.gate("run-1")
	cfg := schedulerConfig(1)
	scheduler := app.NewRunScheduler(store, executor, cfg, filepath.Join(dir, "worktrees"), endlessIDs("sched"))
	svc := app.NewCoordinatorService(store, describedWorkflows, cfg, filepath.Join(dir, "artifacts"),
		&fakeSpawner{}, &fakeCommander{}, &fakeMessenger{}, nil)
	wireResume(svc, scheduler)
	t.Cleanup(func() {
		executor.releaseAll()
		scheduler.Wait()
	})

	if err := svc.Message(ctx, "run-1", "Keep going"); err != nil {
		t.Fatalf("Message(): %v", err)
	}
	waitUntil(t, "message revived the supervisor", func() bool {
		return len(executor.recordedCalls()) == 1
	})
	if calls := len(executor.recordedCalls()); calls != 1 {
		t.Errorf("executor Execute calls = %d, want 1", calls)
	}

	executor.releaseAll()
	scheduler.Wait()

	got, err := store.GetTaskRun(ctx, "run-1")
	if err != nil {
		t.Fatalf("GetTaskRun(): %v", err)
	}
	if got.Status != domain.RunSucceeded {
		t.Errorf("run status = %q, want succeeded", got.Status)
	}
}
