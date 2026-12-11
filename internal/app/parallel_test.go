package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// gatedCommander runs command steps concurrently: each command blocks until
// its gate is closed (when it has one) and exits with its configured code.
type gatedCommander struct {
	mu        sync.Mutex
	exitCodes map[string]int
	gates     map[string]chan struct{}
}

func (g *gatedCommander) RunStepCommand(ctx context.Context, run domain.TaskRun, definition domain.WorkflowStep) (int, string, error) {
	g.mu.Lock()
	gate := g.gates[definition.ID]
	code := g.exitCodes[definition.ID]
	g.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return code, definition.ID + " output", nil
}

// parallelWorkflow is implement → verify{test (command), review (agent)} →
// summarize.
func parallelWorkflow(testAttempts, reviewAttempts int) fakeWorkflows {
	return fakeWorkflows{"verify": domain.WorkflowSnapshot{
		Version: 1, Name: "verify", Description: "Implement, then check in parallel",
		Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement", MaxAttempts: 2},
			{ID: "verify", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
				{ID: "test", Type: domain.StepTypeCommand, Run: "make test", MaxAttempts: testAttempts},
				{ID: "review", Type: domain.StepTypeAgent, Prompt: "Review", MaxAttempts: reviewAttempts},
			}},
			{ID: "summarize", Type: domain.StepTypeAgent, Prompt: "Summarize"},
		},
	}}
}

// newParallelRun selects the workflow, runs implement, and returns the
// service positioned at the parallel group.
func newParallelRun(t *testing.T, workflows fakeWorkflows, commander app.StepCommandRunner) (*app.CoordinatorService, *sqlite.Store) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store := openTestStore(t, dir)
	svc := app.NewCoordinatorService(store, workflows, coordinatorConfig(nil), filepath.Join(dir, "artifacts"),
		&fakeSpawner{session: app.StepSession{AgentName: "worker"}}, commander, &fakeMessenger{}, nil)
	storeRunningRun(t, store, domain.RunRunning)
	if err := svc.SelectWorkflow(ctx, "run-1", "verify", ""); err != nil {
		t.Fatalf("SelectWorkflow(): %v", err)
	}
	startStep(t, svc, "implement")
	if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "implemented", ""); err != nil {
		t.Fatalf("ReportStep(implement): %v", err)
	}
	return svc, store
}

func startStep(t *testing.T, svc *app.CoordinatorService, stepID string) app.StepStart {
	t.Helper()
	start, err := svc.StartStep(context.Background(), "run-1", stepID, "brief "+stepID)
	if err != nil {
		t.Fatalf("StartStep(%s): %v", stepID, err)
	}
	return start
}

func waitStep(t *testing.T, svc *app.CoordinatorService, stepID string) string {
	t.Helper()
	// A lost update leaves a step running forever; fail instead of hanging.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	outcome, err := svc.WaitStep(ctx, "run-1", stepID)
	if err != nil {
		t.Fatalf("WaitStep(%s): %v", stepID, err)
	}
	return outcome.State
}

func loadRun(t *testing.T, store *sqlite.Store) domain.TaskRun {
	t.Helper()
	run, err := store.GetTaskRun(context.Background(), "run-1")
	if err != nil {
		t.Fatalf("GetTaskRun(): %v", err)
	}
	return run
}

func stepStatuses(run domain.TaskRun) map[string]domain.StepStatus {
	statuses := map[string]domain.StepStatus{}
	for _, step := range run.Steps {
		statuses[step.StepID] = step.Status
	}
	return statuses
}

func TestParallelGroupBriefing(t *testing.T) {
	workflows := parallelWorkflow(1, 1)
	_, store := newParallelRun(t, workflows, &gatedCommander{})

	briefing, err := app.BuildBriefing(context.Background(), store, workflows, coordinatorConfig(nil), "run-1")
	if err != nil {
		t.Fatalf("BuildBriefing(): %v", err)
	}
	groups := map[string]string{}
	for _, step := range briefing.Steps {
		groups[step.ID] = step.Group
	}
	want := map[string]string{"implement": "", "test": "verify", "review": "verify", "summarize": ""}
	for id, group := range want {
		if groups[id] != group {
			t.Errorf("step %s group = %q, want %q", id, groups[id], group)
		}
	}
}

func TestParallelGroupSucceeds(t *testing.T) {
	ctx := context.Background()
	gate := make(chan struct{})
	commander := &gatedCommander{gates: map[string]chan struct{}{"test": gate}}
	svc, store := newParallelRun(t, parallelWorkflow(1, 1), commander)

	start := startStep(t, svc, "test")
	if start.Kind != "command" || !start.Background {
		t.Fatalf("start(test) = %+v, want a background command", start)
	}
	startStep(t, svc, "review")
	if err := svc.ReportStep(ctx, "run-1", "review", "succeeded", "looks good", ""); err != nil {
		t.Fatalf("ReportStep(review): %v", err)
	}

	run := loadRun(t, store)
	if run.Status != domain.RunRunning || stepStatuses(run)["test"] != domain.StepRunning {
		t.Fatalf("run %q, steps %v, want running with test still running", run.Status, stepStatuses(run))
	}

	close(gate)
	if state := waitStep(t, svc, "test"); state != "succeeded" {
		t.Fatalf("WaitStep(test) = %q, want succeeded", state)
	}
	run = loadRun(t, store)
	if run.Status != domain.RunRunning || run.Steps[run.CurrentStep].StepID != "summarize" {
		t.Fatalf("run %q at %d, want running at summarize", run.Status, run.CurrentStep)
	}

	startStep(t, svc, "summarize")
	if err := svc.ReportStep(ctx, "run-1", "summarize", "succeeded", "all done", ""); err != nil {
		t.Fatalf("ReportStep(summarize): %v", err)
	}
	if run := loadRun(t, store); run.Status != domain.RunSucceeded {
		t.Fatalf("run status = %q, want succeeded", run.Status)
	}
}

func TestParallelGroupFailsOnlyAfterEveryChildSettles(t *testing.T) {
	ctx := context.Background()
	commander := &gatedCommander{exitCodes: map[string]int{"test": 1}}
	svc, store := newParallelRun(t, parallelWorkflow(1, 1), commander)

	startStep(t, svc, "test")
	if state := waitStep(t, svc, "test"); state != "failed" {
		t.Fatalf("WaitStep(test) = %q, want failed", state)
	}
	startStep(t, svc, "review")
	if run := loadRun(t, store); run.Status != domain.RunRunning {
		t.Fatalf("run status = %q, want running while review is open", run.Status)
	}

	if err := svc.ReportStep(ctx, "run-1", "review", "succeeded", "looks good", ""); err != nil {
		t.Fatalf("ReportStep(review): %v", err)
	}
	run := loadRun(t, store)
	if run.Status != domain.RunFailed {
		t.Fatalf("run status = %q, want failed: a child of the group failed", run.Status)
	}
	events, err := store.TaskRunEvents(ctx, "run-1")
	if err != nil {
		t.Fatalf("TaskRunEvents(): %v", err)
	}
	last := events[len(events)-1]
	if last.Type != "run_failed" || !strings.Contains(string(last.Data), `parallel group \"verify\" failed`) {
		t.Errorf("last event = %s %s, want run_failed naming the group", last.Type, last.Data)
	}
}

func TestParallelGroupRewind(t *testing.T) {
	ctx := context.Background()

	t.Run("is refused while a sibling is open", func(t *testing.T) {
		gate := make(chan struct{})
		svc, store := newParallelRun(t, parallelWorkflow(2, 2), &gatedCommander{gates: map[string]chan struct{}{"test": gate}})
		startStep(t, svc, "test")
		startStep(t, svc, "review")

		err := svc.ReportStep(ctx, "run-1", "review", "failed", "broken", "verify")
		if !errors.Is(err, app.ErrInvalidRewindTarget) {
			t.Fatalf("ReportStep() error = %v, want ErrInvalidRewindTarget", err)
		}
		if status := stepStatuses(loadRun(t, store))["review"]; status != domain.StepRunning {
			t.Errorf("review = %q, want still running after the refused report", status)
		}
		close(gate)
		waitStep(t, svc, "test")
	})

	t.Run("cannot target a single child", func(t *testing.T) {
		svc, _ := newParallelRun(t, parallelWorkflow(2, 2), &gatedCommander{})
		startStep(t, svc, "test")
		waitStep(t, svc, "test")
		startStep(t, svc, "review")

		err := svc.ReportStep(ctx, "run-1", "review", "failed", "broken", "test")
		if !errors.Is(err, app.ErrInvalidRewindTarget) {
			t.Fatalf("ReportStep() error = %v, want ErrInvalidRewindTarget", err)
		}
	})

	t.Run("to the group resets every child", func(t *testing.T) {
		svc, store := newParallelRun(t, parallelWorkflow(2, 2), &gatedCommander{})
		startStep(t, svc, "test")
		waitStep(t, svc, "test")
		startStep(t, svc, "review")

		if err := svc.ReportStep(ctx, "run-1", "review", "failed", "broken", "verify"); err != nil {
			t.Fatalf("ReportStep(): %v", err)
		}
		run := loadRun(t, store)
		statuses := stepStatuses(run)
		if run.Status != domain.RunRunning || statuses["test"] != domain.StepPending || statuses["review"] != domain.StepPending {
			t.Fatalf("run %q, steps %v, want running with both children pending", run.Status, statuses)
		}
		if statuses["implement"] != domain.StepSucceeded || run.Steps[run.CurrentStep].StepID != "test" {
			t.Errorf("steps %v at %d, want implement kept and the plan back at test", statuses, run.CurrentStep)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		var rewound app.StepRewoundEvent
		if err := json.Unmarshal(events[len(events)-1].Data, &rewound); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if rewound.FromStep != "review" || rewound.ToStep != "verify" || rewound.Attempt != 1 || rewound.MaxAttempts != 2 {
			t.Errorf("step_rewound = %+v, want review → verify at 1/2", rewound)
		}
	})

	t.Run("to an earlier step resets the group too", func(t *testing.T) {
		svc, store := newParallelRun(t, parallelWorkflow(2, 2), &gatedCommander{})
		startStep(t, svc, "test")
		waitStep(t, svc, "test")
		startStep(t, svc, "review")

		if err := svc.ReportStep(ctx, "run-1", "review", "failed", "wrong approach", "implement"); err != nil {
			t.Fatalf("ReportStep(): %v", err)
		}
		run := loadRun(t, store)
		statuses := stepStatuses(run)
		if run.Status != domain.RunRunning || run.CurrentStep != 0 {
			t.Fatalf("run %q at %d, want running back at implement", run.Status, run.CurrentStep)
		}
		for _, id := range []string{"implement", "test", "review"} {
			if statuses[id] != domain.StepPending {
				t.Errorf("%s = %q, want pending", id, statuses[id])
			}
		}
	})

	t.Run("is impossible when a command settles a failed group", func(t *testing.T) {
		svc, store := newParallelRun(t, parallelWorkflow(2, 2), &gatedCommander{})
		startStep(t, svc, "review")
		if err := svc.ReportStep(ctx, "run-1", "review", "failed", "wrong approach", ""); err != nil {
			t.Fatalf("ReportStep(review): %v", err)
		}
		startStep(t, svc, "test")
		waitStep(t, svc, "test")

		// The command settled last; the coordinator cannot rewind on it, so
		// the group failed and the run with it.
		if run := loadRun(t, store); run.Status != domain.RunFailed {
			t.Fatalf("run status = %q, want failed", run.Status)
		}
	})

	t.Run("trips the breaker on the child closest to its limit", func(t *testing.T) {
		svc, store := newParallelRun(t, parallelWorkflow(1, 3), &gatedCommander{})
		startStep(t, svc, "test")
		waitStep(t, svc, "test")
		startStep(t, svc, "review")

		if err := svc.ReportStep(ctx, "run-1", "review", "failed", "broken", "verify"); err != nil {
			t.Fatalf("ReportStep(): %v", err)
		}
		run := loadRun(t, store)
		if run.Status != domain.RunWaitingForUser {
			t.Fatalf("run status = %q, want waiting_for_user: test has max_attempts 1", run.Status)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		var needs app.RunNeedsUserEvent
		if err := json.Unmarshal(events[len(events)-1].Data, &needs); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if needs.Door != "max_retries" || needs.Step != "verify" || !strings.Contains(needs.Reason, "(1/1)") {
			t.Errorf("run_needs_user = %+v, want max_retries on verify at 1/1", needs)
		}
	})
}

func TestWaitStepsReturnsTheFirstStepToSettle(t *testing.T) {
	ctx := context.Background()
	slow := make(chan struct{})
	workflows := fakeWorkflows{"verify": domain.WorkflowSnapshot{
		Version: 1, Name: "verify", Description: "Checks in parallel",
		Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement"},
			{ID: "verify", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
				{ID: "test", Type: domain.StepTypeCommand, Run: "make test"},
				{ID: "lint", Type: domain.StepTypeCommand, Run: "make lint"},
			}},
		},
	}}
	svc, _ := newParallelRun(t, workflows, &gatedCommander{gates: map[string]chan struct{}{"test": slow}})
	startStep(t, svc, "test")
	startStep(t, svc, "lint")

	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	outcome, err := svc.WaitSteps(waitCtx, "run-1", []string{"test", "lint"})
	if err != nil {
		t.Fatalf("WaitSteps(): %v", err)
	}
	if outcome.Step != "lint" || outcome.State != "succeeded" {
		t.Errorf("outcome = %+v, want lint succeeded while test still runs", outcome)
	}

	if _, err := svc.WaitSteps(ctx, "run-1", []string{"lint", "nope"}); !errors.Is(err, app.ErrStepNotFound) {
		t.Errorf("WaitSteps(unknown) error = %v, want ErrStepNotFound", err)
	}

	close(slow)
	waitStep(t, svc, "test")
}

func TestParallelGroupChildrenSettlingTogetherKeepBothResults(t *testing.T) {
	gate := make(chan struct{})
	workflows := fakeWorkflows{"verify": domain.WorkflowSnapshot{
		Version: 1, Name: "verify", Description: "Checks in parallel",
		Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement"},
			{ID: "verify", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
				{ID: "test", Type: domain.StepTypeCommand, Run: "make test"},
				{ID: "lint", Type: domain.StepTypeCommand, Run: "make lint"},
			}},
		},
	}}
	commander := &gatedCommander{gates: map[string]chan struct{}{"test": gate, "lint": gate}}
	svc, store := newParallelRun(t, workflows, commander)

	startStep(t, svc, "test")
	startStep(t, svc, "lint")
	close(gate) // both commands finish at the same moment
	waitStep(t, svc, "test")
	waitStep(t, svc, "lint")

	run := loadRun(t, store)
	statuses := stepStatuses(run)
	if statuses["test"] != domain.StepSucceeded || statuses["lint"] != domain.StepSucceeded {
		t.Fatalf("steps = %v, want both commands succeeded", statuses)
	}
	if run.Status != domain.RunSucceeded {
		t.Fatalf("run status = %q, want succeeded", run.Status)
	}
}
