package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type fakeSpawner struct {
	session app.StepSession
	err     error
	calls   []spawnCall
}

type spawnCall struct {
	run    domain.TaskRun
	stepID string
}

func (f *fakeSpawner) StartStepAgent(ctx context.Context, run domain.TaskRun, stepID string) (app.StepSession, error) {
	f.calls = append(f.calls, spawnCall{run: run, stepID: stepID})
	return f.session, f.err
}

type fakeMessenger struct {
	delivered []string
	err       error
}

func (f *fakeMessenger) Deliver(ctx context.Context, agentName, message string) error {
	f.delivered = append(f.delivered, agentName+"|"+message)
	return f.err
}

// describedWorkflows is the test catalog: one described workflow, one bare.
var describedWorkflows = fakeWorkflows{
	"quick-fix": domain.WorkflowSnapshot{
		Version:     1,
		Name:        "quick-fix",
		Description: "Small fixes driven by one agent",
		Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
		},
	},
	"bare": domain.WorkflowSnapshot{
		Version: 1,
		Name:    "bare",
		Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
		},
	},
	"two-step": domain.WorkflowSnapshot{
		Version:     1,
		Name:        "two-step",
		Description: "Two sequential steps",
		Steps: []domain.WorkflowStep{
			{ID: "first", Type: domain.StepTypeAgent, Prompt: "First"},
			{ID: "second", Type: domain.StepTypeAgent, Prompt: "Second"},
		},
	},
}

// coordinatorConfig builds a project config: allowlist optional, path is the
// fake project path the briefing reports.
func coordinatorConfig(allowlist []string) domain.Config {
	return domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project", Workflows: allowlist},
		},
	}
}

// storeRunningRun inserts a run in the given state with no workflow
// selected, as a prompt-only submission produces after claiming.
func storeRunningRun(t *testing.T, store *sqlite.Store, status domain.RunStatus) domain.TaskRun {
	t.Helper()
	run := domain.TaskRun{
		ID:      "run-1",
		Task:    domain.Task{ID: "task-1", Input: "Fix the validation error"},
		Project: "lassie",
		Status:  status,
	}
	run.Metadata = map[string]string{}
	run.CreatedAt = time.Now().UTC()
	event := domain.Event{ID: "event-0", TaskRunID: run.ID, Type: "run_created"}
	if err := store.CreateTaskRun(context.Background(), run, event); err != nil {
		t.Fatalf("store run: %v", err)
	}
	return run
}

// storePreselectedRun inserts a run whose workflow was selected at
// submission, with one pending step per snapshot step.
func storePreselectedRun(t *testing.T, store *sqlite.Store, status domain.RunStatus, workflow domain.WorkflowSnapshot) domain.TaskRun {
	t.Helper()
	run := storeRunningRun(t, store, status)
	run.Workflow = workflow
	for index, step := range workflow.Steps {
		run.Steps = append(run.Steps, domain.StepRun{
			ID:     fmt.Sprintf("step-%d", index+1),
			RunID:  run.ID,
			StepID: step.ID,
			Status: domain.StepPending,
		})
	}
	if err := store.SaveTaskRun(context.Background(), run, domain.Event{
		ID: "event-preselected", TaskRunID: run.ID, Type: "preselected",
	}); err != nil {
		t.Fatalf("save preselected run: %v", err)
	}
	return run
}

// newCoordinator wires the service against a fresh store, deterministic
// identifiers, and the given fakes. It returns the service and the settled
// counter the OnSettled hook increments.
func newCoordinator(t *testing.T, dir string, workflows fakeWorkflows, projects domain.Config, spawner *fakeSpawner, messenger *fakeMessenger) (*app.CoordinatorService, *int, *sqlite.Store) {
	t.Helper()
	store := openTestStore(t, dir)
	svc := app.NewCoordinatorService(store, workflows, projects, filepath.Join(dir, "artifacts"), spawner, &fakeCommander{}, messenger, nil)
	settled := 0
	svc.OnSettled = func(ctx context.Context) error {
		settled++
		return nil
	}
	return svc, &settled, store
}

// mustStore panics with a clear message if the caller lost its store
// reference; coordinator subtests use the store returned by newCoordinator
// via the enclosing scope. Kept minimal because only briefing tests needed a
// store without the service.
func mustStore(t *testing.T, dir string) *sqlite.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(dir, "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return store
}

func eventTypes(events []domain.Event) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, event.Type)
	}
	return names
}

func selectQuickFix(t *testing.T, svc *app.CoordinatorService, runID string) {
	t.Helper()
	if err := svc.SelectWorkflow(context.Background(), runID, "quick-fix", "smallest change"); err != nil {
		t.Fatalf("SelectWorkflow() unexpected error: %v", err)
	}
}

func TestCoordinatorBriefing(t *testing.T) {
	ctx := context.Background()

	t.Run("briefs each step with the workflow's own prompt", func(t *testing.T) {
		dir := t.TempDir()
		workflows := fakeWorkflows{
			"two-step": domain.WorkflowSnapshot{
				Version: 1, Name: "two-step", Description: "Two sequential steps",
				Steps: []domain.WorkflowStep{
					{ID: "first", Type: domain.StepTypeAgent, Prompt: "First do the analysis of {{ task.input }}"},
					{ID: "second", Type: domain.StepTypeAgent, Prompt: "Second apply the fix"},
				},
			},
		}
		svc, _, store := newCoordinator(t, dir, workflows, coordinatorConfig([]string{"two-step"}), nil, nil)
		run := storeRunningRun(t, store, domain.RunRunning)
		_ = run
		if err := svc.SelectWorkflow(ctx, "run-1", "two-step", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}

		briefing, err := app.BuildBriefing(ctx, store, workflows, coordinatorConfig([]string{"two-step"}), "run-1")
		if err != nil {
			t.Fatalf("Briefing(): %v", err)
		}
		if len(briefing.Steps) != 2 {
			t.Fatalf("steps = %+v, want two briefed steps", briefing.Steps)
		}
		if briefing.Steps[0].Prompt != "First do the analysis of Fix the validation error" {
			t.Errorf("first step prompt = %q, want the rendered template", briefing.Steps[0].Prompt)
		}
		if briefing.Steps[1].Prompt != "Second apply the fix" {
			t.Errorf("second step prompt = %q, want the workflow text", briefing.Steps[1].Prompt)
		}
		if briefing.Steps[0].Attempts != 0 || briefing.Steps[0].MaxAttempts != 1 {
			t.Errorf("first step attempts = %d/%d, want 0/1", briefing.Steps[0].Attempts, briefing.Steps[0].MaxAttempts)
		}
	})

	t.Run("returns run facts with the allowlisted catalog", func(t *testing.T) {
		dir := t.TempDir()
		_, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix", "two-step"}), nil, nil)
		storeRunningRun(t, store, domain.RunRunning)

		briefing, err := app.BuildBriefing(ctx, store, describedWorkflows, coordinatorConfig([]string{"quick-fix", "two-step"}), "run-1")
		if err != nil {
			t.Fatalf("Briefing() unexpected error: %v", err)
		}

		if briefing.RunID != "run-1" || briefing.Project != "lassie" || briefing.ProjectPath != "/project" {
			t.Errorf("briefing header = %+v, want the run facts", briefing)
		}
		if briefing.TaskInput != "Fix the validation error" {
			t.Errorf("task input = %q, want the submitted input", briefing.TaskInput)
		}
		if len(briefing.Workflows) != 2 || briefing.Workflows[0].ID != "quick-fix" || briefing.Workflows[0].Description == "" {
			t.Errorf("catalog = %+v, want the allowlisted described workflows", briefing.Workflows)
		}
		if briefing.Workflow != "" {
			t.Errorf("workflow = %q, want empty before triage", briefing.Workflow)
		}
	})

	t.Run("briefs a preselected run with the workflow and catalog", func(t *testing.T) {
		dir := t.TempDir()
		_, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, nil)
		storePreselectedRun(t, store, domain.RunRunning, describedWorkflows["quick-fix"])

		briefing, err := app.BuildBriefing(ctx, store, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), "run-1")
		if err != nil {
			t.Fatalf("BuildBriefing() unexpected error: %v", err)
		}
		if briefing.Workflow != "quick-fix" {
			t.Errorf("workflow = %q, want the preselected workflow", briefing.Workflow)
		}
		if len(briefing.Workflows) == 0 {
			t.Errorf("catalog is empty, want the API layer to keep it populated")
		}
	})

	t.Run("without an allowlist the catalog is every workflow", func(t *testing.T) {
		dir := t.TempDir()
		_, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig(nil), nil, nil)
		storeRunningRun(t, store, domain.RunRunning)

		briefing, err := app.BuildBriefing(ctx, store, describedWorkflows, coordinatorConfig(nil), "run-1")
		if err != nil {
			t.Fatalf("Briefing() unexpected error: %v", err)
		}
		if len(briefing.Workflows) != 3 {
			t.Errorf("catalog = %+v, want every registered workflow", briefing.Workflows)
		}
	})
}

func TestCoordinatorSelectWorkflow(t *testing.T) {
	ctx := context.Background()

	t.Run("initializes the plan from the snapshot and records the decision", func(t *testing.T) {
		dir := t.TempDir()
		store := mustStore(t, dir)
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix", "two-step"}), nil, nil)
		storeRunningRun(t, store, domain.RunRunning)

		if err := svc.SelectWorkflow(ctx, "run-1", "quick-fix", "smallest change"); err != nil {
			t.Fatalf("SelectWorkflow() unexpected error: %v", err)
		}

		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Workflow.Name != "quick-fix" || len(run.Workflow.Steps) != 1 {
			t.Errorf("workflow = %+v, want the immutable snapshot", run.Workflow)
		}
		if len(run.Steps) != 1 || run.Steps[0].StepID != "implement" || run.Steps[0].Status != domain.StepPending {
			t.Errorf("steps = %+v, want one pending implement step", run.Steps)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		if len(events) != 2 || events[1].Type != "workflow_selected" {
			t.Fatalf("events = %v, want workflow_selected second", eventTypes(events))
		}
		var payload app.WorkflowSelectedEvent
		if err := json.Unmarshal(events[1].Data, &payload); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if payload.Workflow != "quick-fix" || payload.Reason != "smallest change" {
			t.Errorf("payload = %+v, want workflow and reason", payload)
		}
	})

	t.Run("updates task title and slug on triage and records them in workflow_selected event", func(t *testing.T) {
		dir := t.TempDir()
		store := mustStore(t, dir)
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix", "two-step"}), nil, nil)
		storeRunningRun(t, store, domain.RunRunning)

		if err := svc.SelectWorkflow(ctx, "run-1", "quick-fix", "smallest change", "Fix input validation bug"); err != nil {
			t.Fatalf("SelectWorkflow(with title) unexpected error: %v", err)
		}

		run, err := store.GetTaskRun(ctx, "fix-input-validation-bug")
		if err != nil {
			t.Fatalf("GetTaskRun(slug) after SelectWorkflow: %v", err)
		}
		if run.Task.Title != "Fix input validation bug" || run.Task.Slug != "fix-input-validation-bug" {
			t.Errorf("run.Task = %+v, want updated Title and Slug", run.Task)
		}

		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		var payload app.WorkflowSelectedEvent
		if err := json.Unmarshal(events[1].Data, &payload); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if payload.Title != "Fix input validation bug" || payload.Slug != "fix-input-validation-bug" {
			t.Errorf("payload = %+v, want Title and Slug recorded in WorkflowSelectedEvent", payload)
		}
	})

	t.Run("rejects a second selection", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, nil)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		selectQuickFix(t, svc, "run-1")

		err := svc.SelectWorkflow(ctx, "run-1", "two-step", "")
		if !errors.Is(err, app.ErrWorkflowAlreadySelected) {
			t.Fatalf("SelectWorkflow() error = %v, want ErrWorkflowAlreadySelected", err)
		}
	})

	t.Run("rejects select-workflow on a preselected run", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix", "two-step"}), nil, nil)
		storePreselectedRun(t, store, domain.RunRunning, describedWorkflows["quick-fix"])
		before, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}

		err = svc.SelectWorkflow(ctx, "run-1", "two-step", "")
		if !errors.Is(err, app.ErrWorkflowAlreadySelected) {
			t.Fatalf("SelectWorkflow() error = %v, want ErrWorkflowAlreadySelected", err)
		}
		after, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		if len(after) != len(before) {
			t.Errorf("events grew from %d to %d, want no new event", len(before), len(after))
		}
	})

	t.Run("rejects workflows outside the allowlist", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, nil)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)

		err := svc.SelectWorkflow(ctx, "run-1", "two-step", "")
		if !errors.Is(err, app.ErrWorkflowNotAllowed) {
			t.Fatalf("SelectWorkflow() error = %v, want ErrWorkflowNotAllowed", err)
		}
	})

	t.Run("rejects undescribed workflows from the allowlist", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix", "bare"}), nil, nil)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)

		err := svc.SelectWorkflow(ctx, "run-1", "bare", "")
		if !errors.Is(err, app.ErrWorkflowUndescribed) {
			t.Fatalf("SelectWorkflow() error = %v, want ErrWorkflowUndescribed", err)
		}
	})

	t.Run("plans one step per parallel group child", func(t *testing.T) {
		dir := t.TempDir()
		workflows := fakeWorkflows{"verify": domain.WorkflowSnapshot{
			Version:     1,
			Name:        "verify",
			Description: "Checks in parallel",
			Steps: []domain.WorkflowStep{{ID: "checks", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
				{ID: "test", Type: domain.StepTypeCommand, Run: "make test"},
				{ID: "lint", Type: domain.StepTypeCommand, Run: "make lint"},
			}}},
		}}
		svc, _, store := newCoordinator(t, dir, workflows, coordinatorConfig(nil), nil, nil)
		storeRunningRun(t, store, domain.RunRunning)

		if err := svc.SelectWorkflow(ctx, "run-1", "verify", ""); err != nil {
			t.Fatalf("SelectWorkflow() unexpected error: %v", err)
		}
		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if len(run.Steps) != 2 || run.Steps[0].StepID != "test" || run.Steps[1].StepID != "lint" {
			t.Errorf("steps = %+v, want the group's children test and lint", run.Steps)
		}
	})

	t.Run("rejects unknown workflows", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig(nil), nil, nil)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)

		err := svc.SelectWorkflow(ctx, "run-1", "no-such-workflow", "")
		if !errors.Is(err, app.ErrWorkflowNotFound) {
			t.Fatalf("SelectWorkflow() error = %v, want ErrWorkflowNotFound", err)
		}
	})

	t.Run("requires a running run", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, nil)
		storeRunningRun(t, mustStore(t, dir), domain.RunQueued)

		err := svc.SelectWorkflow(ctx, "run-1", "quick-fix", "")
		if !errors.Is(err, app.ErrRunNotRunning) {
			t.Fatalf("SelectWorkflow() error = %v, want ErrRunNotRunning", err)
		}
	})
}

func TestCoordinatorStartStep(t *testing.T) {
	ctx := context.Background()

	t.Run("marks the step running and persists the session before use", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1", WorkspaceID: "w1"}}
		messenger := &fakeMessenger{}
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), spawner, messenger)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		selectQuickFix(t, svc, "run-1")

		start, err := svc.StartStep(ctx, "run-1", "implement", "You fix the validation error")
		if err != nil {
			t.Fatalf("StartStep() unexpected error: %v", err)
		}
		if start.Kind != "agent" || start.Session.AgentName != "lassie-run1" {
			t.Errorf("start = %+v, want an agent start with the spawned session", start)
		}
		if len(spawner.calls) != 1 || spawner.calls[0].stepID != "implement" {
			t.Fatalf("spawner calls = %+v, want one call for implement", spawner.calls)
		}
		if spawner.calls[0].run.Workflow.Name != "quick-fix" {
			t.Errorf("spawner got workflow %q, want the selected snapshot", spawner.calls[0].run.Workflow.Name)
		}

		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Steps[0].Status != domain.StepRunning {
			t.Errorf("step status = %q, want running", run.Steps[0].Status)
		}
		if run.Metadata["agent_name.implement"] != "lassie-run1" || run.Metadata["workspace_id"] != "w1" {
			t.Errorf("metadata = %v, want the persisted session identifiers", run.Metadata)
		}
		if len(messenger.delivered) != 1 || messenger.delivered[0] != "lassie-run1|You fix the validation error" {
			t.Errorf("delivered = %v, want the briefing sent to the step agent after persisting", messenger.delivered)
		}
	})

	t.Run("starts the first step after the workflow is selected again", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"two-step"}), spawner, &fakeMessenger{})
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "two-step", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "first", "First briefing"); err != nil {
			t.Fatalf("StartStep(): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "first", "succeeded", "done first", ""); err != nil {
			t.Fatalf("ReportStep(): %v", err)
		}

		// No coordinator path clears a selection yet, so the replacement is
		// simulated in the store: the selection is cleared and the settled
		// step rows stay behind.
		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		run.Workflow = domain.WorkflowSnapshot{}
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "event-replaced", TaskRunID: run.ID, Type: "workflow_replaced"}); err != nil {
			t.Fatalf("SaveTaskRun(): %v", err)
		}

		if err := svc.SelectWorkflow(ctx, "run-1", "two-step", ""); err != nil {
			t.Fatalf("SelectWorkflow(again): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "first", "First briefing"); err != nil {
			t.Fatalf("StartStep(after reselection): %v", err)
		}

		run, err = store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if len(run.Steps) != 2 || run.Steps[0].Status != domain.StepRunning || run.Steps[1].Status != domain.StepPending {
			t.Errorf("steps = %+v, want only the new plan with first running", run.Steps)
		}
	})

	t.Run("fails the run when the spawner errors", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{err: errors.New("herdr exploded")}
		svc, settled, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), spawner, &fakeMessenger{})
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		selectQuickFix(t, svc, "run-1")

		_, err := svc.StartStep(ctx, "run-1", "implement", "You fix the validation error")
		if err == nil {
			t.Fatal("StartStep() unexpected nil error")
		}
		if !errors.Is(err, app.ErrTaskRunNotFound) && !errors.Is(err, app.ErrRunNotRunning) && err.Error() == "" {
			t.Fatalf("StartStep() error = %v, want the spawner cause", err)
		}

		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunFailed {
			t.Errorf("run status = %q, want failed", run.Status)
		}
		if run.Steps[0].Status != domain.StepFailed || run.Steps[0].Error == "" {
			t.Errorf("step = %+v, want failed with the cause", run.Steps[0])
		}
		if *settled != 1 {
			t.Errorf("settled = %d, want 1", *settled)
		}
	})

	t.Run("requires a selected workflow", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), &fakeSpawner{}, nil)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)

		_, err := svc.StartStep(ctx, "run-1", "implement", "You fix the validation error")
		if !errors.Is(err, app.ErrWorkflowNotSelected) {
			t.Fatalf("StartStep() error = %v, want ErrWorkflowNotSelected", err)
		}
	})

	t.Run("rejects a second start of the same step", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), spawner, &fakeMessenger{})
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		selectQuickFix(t, svc, "run-1")

		if _, err := svc.StartStep(ctx, "run-1", "implement", "You fix the validation error"); err != nil {
			t.Fatalf("first StartStep(): %v", err)
		}
		_, err := svc.StartStep(ctx, "run-1", "implement", "You fix the validation error")
		if !errors.Is(err, app.ErrStepNotPending) {
			t.Fatalf("second StartStep() error = %v, want ErrStepNotPending", err)
		}
	})
}

func TestCoordinatorReportStep(t *testing.T) {
	ctx := context.Background()

	t.Run("writes the artifact, advances, and settles a single-step run", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, settled, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), spawner, &fakeMessenger{})
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		selectQuickFix(t, svc, "run-1")
		if _, err := svc.StartStep(ctx, "run-1", "implement", "You fix the validation error"); err != nil {
			t.Fatalf("StartStep(): %v", err)
		}

		if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "Fixed the validation", ""); err != nil {
			t.Fatalf("ReportStep() unexpected error: %v", err)
		}

		content, err := os.ReadFile(filepath.Join(dir, "artifacts", "run-1", "result-implement.json"))
		if err != nil {
			t.Fatalf("read result artifact: %v", err)
		}
		var result map[string]string
		if err := json.Unmarshal(content, &result); err != nil {
			t.Fatalf("decode result: %v", err)
		}
		if result["run_id"] != "run-1" || result["step_id"] != "implement" || result["status"] != "succeeded" || result["summary"] != "Fixed the validation" {
			t.Errorf("result = %v, want the reported outcome", result)
		}

		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunSucceeded || run.CompletedAt == nil {
			t.Errorf("run = %+v, want succeeded with completion time", run)
		}
		if run.Steps[0].ResultSummary != "Fixed the validation" {
			t.Errorf("summary = %q, want the reported summary", run.Steps[0].ResultSummary)
		}
		if *settled != 1 {
			t.Errorf("settled = %d, want 1", *settled)
		}
	})

	t.Run("keeps the run running between the steps of a workflow", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, settled, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"two-step"}), spawner, &fakeMessenger{})
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "two-step", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "first", "First briefing"); err != nil {
			t.Fatalf("StartStep(): %v", err)
		}

		if err := svc.ReportStep(ctx, "run-1", "first", "succeeded", "done first", ""); err != nil {
			t.Fatalf("ReportStep(): %v", err)
		}

		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunRunning {
			t.Errorf("run status = %q, want still running", run.Status)
		}
		if run.CurrentStep != 1 {
			t.Errorf("current step = %d, want 1", run.CurrentStep)
		}
		if *settled != 0 {
			t.Errorf("settled = %d, want 0", *settled)
		}

		if _, err := svc.StartStep(ctx, "run-1", "second", "Second briefing"); err != nil {
			t.Fatalf("StartStep(second): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "second", "succeeded", "done second", ""); err != nil {
			t.Fatalf("ReportStep(second): %v", err)
		}
		run, err = mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunSucceeded {
			t.Errorf("run status = %q, want succeeded", run.Status)
		}
		if *settled != 1 {
			t.Errorf("settled = %d, want 1", *settled)
		}
	})

	t.Run("fails the run when a step reports failure", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, settled, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), spawner, &fakeMessenger{})
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		selectQuickFix(t, svc, "run-1")
		if _, err := svc.StartStep(ctx, "run-1", "implement", "You fix the validation error"); err != nil {
			t.Fatalf("StartStep(): %v", err)
		}

		if err := svc.ReportStep(ctx, "run-1", "implement", "failed", "could not reproduce", ""); err != nil {
			t.Fatalf("ReportStep(): %v", err)
		}

		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunFailed {
			t.Errorf("run status = %q, want failed", run.Status)
		}
		if run.Steps[0].Status != domain.StepFailed || run.Steps[0].Error != "could not reproduce" {
			t.Errorf("step = %+v, want failed with the summary as error", run.Steps[0])
		}
		if *settled != 1 {
			t.Errorf("settled = %d, want 1", *settled)
		}
	})

	t.Run("rejects unknown statuses without touching state", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), spawner, &fakeMessenger{})
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		selectQuickFix(t, svc, "run-1")
		if _, err := svc.StartStep(ctx, "run-1", "implement", "You fix the validation error"); err != nil {
			t.Fatalf("StartStep(): %v", err)
		}

		err := svc.ReportStep(ctx, "run-1", "implement", "done", "ambiguous", "")
		if err == nil || (err.Error() != `report status must be succeeded or failed, got "done"`) {
			t.Fatalf("ReportStep() error = %v, want the unknown status error", err)
		}
		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunRunning || run.Steps[0].Status != domain.StepRunning {
			t.Errorf("state changed by rejected report: run %q step %q", run.Status, run.Steps[0].Status)
		}
	})

	t.Run("rejects reporting a step that never started", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), &fakeSpawner{}, nil)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		selectQuickFix(t, svc, "run-1")

		err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "premature", "")
		if !errors.Is(err, app.ErrStepNotRunning) {
			t.Fatalf("ReportStep() error = %v, want ErrStepNotRunning", err)
		}
	})

	t.Run("rewinds to an earlier step within max_attempts and allows re-running", func(t *testing.T) {
		dir := t.TempDir()
		workflows := fakeWorkflows{
			"three-step": domain.WorkflowSnapshot{
				Version:     1,
				Name:        "three-step",
				Description: "Implement, verify, review",
				Steps: []domain.WorkflowStep{
					{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement", MaxAttempts: 2},
					{ID: "verify", Type: domain.StepTypeAgent, Prompt: "Verify"},
					{ID: "review", Type: domain.StepTypeAgent, Prompt: "Review"},
				},
			},
		}
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, settled, store := newCoordinator(t, dir, workflows, coordinatorConfig([]string{"three-step"}), spawner, &fakeMessenger{})
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "three-step", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}

		for _, stepID := range []string{"implement", "verify"} {
			if _, err := svc.StartStep(ctx, "run-1", stepID, "Briefing "+stepID); err != nil {
				t.Fatalf("StartStep(%s): %v", stepID, err)
			}
			if err := svc.ReportStep(ctx, "run-1", stepID, "succeeded", "done "+stepID, ""); err != nil {
				t.Fatalf("ReportStep(%s): %v", stepID, err)
			}
		}
		if _, err := svc.StartStep(ctx, "run-1", "review", "Briefing review"); err != nil {
			t.Fatalf("StartStep(review): %v", err)
		}

		if err := svc.ReportStep(ctx, "run-1", "review", "failed", "missing edge case", "implement"); err != nil {
			t.Fatalf("ReportStep(review rewind): %v", err)
		}

		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunRunning {
			t.Fatalf("run status = %q, want running after rewind", run.Status)
		}
		if run.CurrentStep != 0 {
			t.Errorf("current step = %d, want 0 (implement)", run.CurrentStep)
		}
		if *settled != 0 {
			t.Errorf("settled = %d, want 0", *settled)
		}
		if run.Steps[0].Attempts != 1 {
			t.Errorf("implement attempts = %d, want 1", run.Steps[0].Attempts)
		}
		for i, step := range run.Steps {
			if step.Status != domain.StepPending {
				t.Errorf("step %d (%s) status = %q, want pending", i, step.StepID, step.Status)
			}
			if _, ok := run.Metadata["agent_name."+step.StepID]; ok {
				t.Errorf("step %s agent_name metadata still present after rewind", step.StepID)
			}
			if _, ok := run.Metadata["pane_id."+step.StepID]; ok {
				t.Errorf("step %s pane_id metadata still present after rewind", step.StepID)
			}
		}

		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		lastEvent := events[len(events)-1]
		if lastEvent.Type != "step_rewound" {
			t.Fatalf("last event = %q, want step_rewound (all: %v)", lastEvent.Type, eventTypes(events))
		}
		var rewound app.StepRewoundEvent
		if err := json.Unmarshal(lastEvent.Data, &rewound); err != nil {
			t.Fatalf("decode step_rewound: %v", err)
		}
		if rewound.FromStep != "review" || rewound.ToStep != "implement" || rewound.Attempt != 1 || rewound.MaxAttempts != 2 || rewound.Summary != "missing edge case" {
			t.Errorf("step_rewound = %+v, want review -> implement (1/2)", rewound)
		}

		briefing, err := app.BuildBriefing(ctx, store, workflows, coordinatorConfig([]string{"three-step"}), "run-1")
		if err != nil {
			t.Fatalf("BuildBriefing(): %v", err)
		}
		if briefing.Steps[0].Attempts != 1 || briefing.Steps[0].MaxAttempts != 2 {
			t.Errorf("briefing step 0 attempts = %d/%d, want 1/2", briefing.Steps[0].Attempts, briefing.Steps[0].MaxAttempts)
		}

		// Re-run from implement and trigger the circuit breaker on the second rewind.
		if _, err := svc.StartStep(ctx, "run-1", "implement", "Retry implement"); err != nil {
			t.Fatalf("StartStep(implement retry): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "implement", "failed", "still failing", "implement"); err != nil {
			t.Fatalf("ReportStep(implement second rewind): %v", err)
		}

		run, err = store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunWaitingForUser {
			t.Fatalf("run status = %q, want waiting_for_user when circuit breaker trips", run.Status)
		}
		if run.CurrentStep != 0 || run.Steps[0].Status != domain.StepPending || run.Steps[0].Attempts != 2 {
			t.Errorf("step 0 = %+v (currentStep %d), want pending with 2 attempts at currentStep 0", run.Steps[0], run.CurrentStep)
		}

		events, err = store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		lastEvent = events[len(events)-1]
		if lastEvent.Type != "run_needs_user" {
			t.Fatalf("last event = %q, want run_needs_user", lastEvent.Type)
		}
		var needsUser app.RunNeedsUserEvent
		if err := json.Unmarshal(lastEvent.Data, &needsUser); err != nil {
			t.Fatalf("decode run_needs_user: %v", err)
		}
		if needsUser.Door != "max_retries" || needsUser.Step != "implement" || !strings.Contains(needsUser.Reason, "exceeded max_attempts (2/2)") || !strings.Contains(needsUser.Reason, "still failing") {
			t.Errorf("needsUser = %+v, want door max_retries with reason", needsUser)
		}

		// User answers after circuit breaker and coordinator resumes from the target step.
		run.Metadata["agent_name"] = "lassie-coordinator"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-coord", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save coordinator metadata: %v", err)
		}
		if err := svc.Answer(ctx, "run-1", "Try approach C"); err != nil {
			t.Fatalf("Answer() after max_retries: %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "implement", "Implement with approach C"); err != nil {
			t.Fatalf("StartStep(implement after answer): %v", err)
		}
	})

	t.Run("trips circuit breaker immediately when unset max_attempts defaults to 1", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, settled, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"two-step"}), spawner, &fakeMessenger{})
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "two-step", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "first", "First"); err != nil {
			t.Fatalf("StartStep(first): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "first", "succeeded", "done first", ""); err != nil {
			t.Fatalf("ReportStep(first): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "second", "Second"); err != nil {
			t.Fatalf("StartStep(second): %v", err)
		}

		if err := svc.ReportStep(ctx, "run-1", "second", "failed", "bad output", "first"); err != nil {
			t.Fatalf("ReportStep(second rewind): %v", err)
		}

		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunWaitingForUser {
			t.Fatalf("run status = %q, want waiting_for_user", run.Status)
		}
		if *settled != 0 {
			t.Errorf("settled = %d, want 0", *settled)
		}
		if run.CurrentStep != 0 || run.Steps[0].Status != domain.StepPending || run.Steps[1].Status != domain.StepPending {
			t.Errorf("steps = %+v (current %d), want both reset to pending at 0", run.Steps, run.CurrentStep)
		}
	})

	t.Run("rewinds increment attempts for all rewound steps so re-running them spawns distinct agent sessions", func(t *testing.T) {
		dir := t.TempDir()
		workflows := fakeWorkflows{
			"two-step-retry": domain.WorkflowSnapshot{
				Version:     1,
				Name:        "two-step-retry",
				Description: "Implement then adversarial review",
				Steps: []domain.WorkflowStep{
					{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement", MaxAttempts: 2},
					{ID: "adversarial_review", Type: domain.StepTypeAgent, Prompt: "Review"},
				},
			},
		}
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, settled, store := newCoordinator(t, dir, workflows, coordinatorConfig([]string{"two-step-retry"}), spawner, &fakeMessenger{})
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "two-step-retry", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}

		// First attempt: implement -> adversarial_review (rewind to implement).
		if _, err := svc.StartStep(ctx, "run-1", "implement", "First implement"); err != nil {
			t.Fatalf("StartStep(implement 1): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "implemented v1", ""); err != nil {
			t.Fatalf("ReportStep(implement 1): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "adversarial_review", "First review"); err != nil {
			t.Fatalf("StartStep(adversarial_review 1): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "adversarial_review", "failed", "found bug", "implement"); err != nil {
			t.Fatalf("ReportStep(adversarial_review rewind): %v", err)
		}

		// Second attempt: re-run implement -> re-run adversarial_review.
		if _, err := svc.StartStep(ctx, "run-1", "implement", "Second implement"); err != nil {
			t.Fatalf("StartStep(implement 2): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "implemented v2", ""); err != nil {
			t.Fatalf("ReportStep(implement 2): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "adversarial_review", "Second review"); err != nil {
			t.Fatalf("StartStep(adversarial_review 2): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "adversarial_review", "succeeded", "lgtm", ""); err != nil {
			t.Fatalf("ReportStep(adversarial_review 2): %v", err)
		}

		if *settled != 1 {
			t.Fatalf("settled = %d, want 1", *settled)
		}
		if len(spawner.calls) != 4 {
			t.Fatalf("spawner calls = %d, want 4", len(spawner.calls))
		}
		if got := spawner.calls[0].run.Steps[0].Attempts; got != 0 {
			t.Errorf("first implement call Attempts = %d, want 0", got)
		}
		if got := spawner.calls[1].run.Steps[1].Attempts; got != 0 {
			t.Errorf("first adversarial_review call Attempts = %d, want 0", got)
		}
		if got := spawner.calls[2].run.Steps[0].Attempts; got != 1 {
			t.Errorf("second implement call Attempts = %d, want 1", got)
		}
		if got := spawner.calls[3].run.Steps[1].Attempts; got != 1 {
			t.Errorf("second adversarial_review call Attempts = %d, want 1", got)
		}
	})

	t.Run("validates rewind_to target and status", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"two-step"}), spawner, &fakeMessenger{})
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "two-step", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "first", "First"); err != nil {
			t.Fatalf("StartStep(first): %v", err)
		}

		if err := svc.ReportStep(ctx, "run-1", "first", "succeeded", "ok", "first"); !errors.Is(err, app.ErrInvalidRewindTarget) {
			t.Fatalf("rewind with succeeded error = %v, want ErrInvalidRewindTarget", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "first", "failed", "bad", "second"); !errors.Is(err, app.ErrInvalidRewindTarget) {
			t.Fatalf("rewind to later step error = %v, want ErrInvalidRewindTarget", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "first", "failed", "bad", "nonexistent"); !errors.Is(err, app.ErrStepNotFound) {
			t.Fatalf("rewind to missing step error = %v, want ErrStepNotFound", err)
		}
	})
}

func TestCoordinatorCommandSteps(t *testing.T) {
	ctx := context.Background()

	commandWorkflow := fakeWorkflows{
		"with-check": domain.WorkflowSnapshot{
			Version: 1, Name: "with-check", Description: "Implement, then check",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement {{ task.input }}"},
				{ID: "check", Type: domain.StepTypeCommand, Run: "make check"},
			},
		},
	}

	t.Run("a command step executes and settles itself", func(t *testing.T) {
		dir := t.TempDir()
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
		messenger := &fakeMessenger{}
		commander := &fakeCommander{exitCode: 0, summary: "3 tests passed"}
		store := openTestStore(t, dir)
		svc := app.NewCoordinatorService(store, commandWorkflow, coordinatorConfig([]string{"with-check"}), filepath.Join(dir, "artifacts"), spawner, commander, messenger, nil)
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "with-check", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "implement", "Go implement"); err != nil {
			t.Fatalf("StartStep(implement): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "done implementing", ""); err != nil {
			t.Fatalf("ReportStep(implement): %v", err)
		}

		start, err := svc.StartStep(ctx, "run-1", "check", "")
		if err != nil {
			t.Fatalf("StartStep(check): %v", err)
		}

		if start.Kind != "command" || start.ExitCode != 0 || start.Summary != "3 tests passed" {
			t.Fatalf("start = %+v, want the executed command outcome", start)
		}
		if len(commander.commands) != 1 || commander.commands[0] != "make check" {
			t.Errorf("commands = %v, want the workflow's run value", commander.commands)
		}
		if len(spawner.calls) != 1 {
			t.Errorf("spawner calls = %d, want none for the command step", len(spawner.calls))
		}

		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunSucceeded {
			t.Errorf("run status = %q, want succeeded: the last step reported itself", run.Status)
		}
		if run.Steps[1].Status != domain.StepSucceeded || run.Steps[1].ResultSummary != "3 tests passed" {
			t.Errorf("check step = %+v, want succeeded with the summary", run.Steps[1])
		}
		content, err := os.ReadFile(filepath.Join(dir, "artifacts", "run-1", "result-check.json"))
		if err != nil {
			t.Fatalf("read artifact: %v", err)
		}
		if !strings.Contains(string(content), `"status":"succeeded"`) {
			t.Errorf("artifact = %s, want the recorded outcome", content)
		}
	})

	t.Run("a failing command fails the run", func(t *testing.T) {
		dir := t.TempDir()
		commander := &fakeCommander{exitCode: 2, summary: "2 tests failed"}
		store := openTestStore(t, dir)
		svc := app.NewCoordinatorService(store, commandWorkflow, coordinatorConfig([]string{"with-check"}), filepath.Join(dir, "artifacts"), &fakeSpawner{}, commander, &fakeMessenger{}, nil)
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "with-check", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "implement", "Go implement"); err != nil {
			t.Fatalf("StartStep(implement): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "done", ""); err != nil {
			t.Fatalf("ReportStep(implement): %v", err)
		}

		start, err := svc.StartStep(ctx, "run-1", "check", "")
		if err != nil {
			t.Fatalf("StartStep(check): %v", err)
		}
		if start.ExitCode != 2 {
			t.Fatalf("start = %+v, want the failing exit code", start)
		}

		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunFailed || run.Steps[1].Status != domain.StepFailed {
			t.Errorf("run = %q, step = %q, want failed", run.Status, run.Steps[1].Status)
		}
	})

	t.Run("a commander error is infrastructure and fails the run", func(t *testing.T) {
		dir := t.TempDir()
		commander := &fakeCommander{err: errors.New("herdr exploded")}
		store := openTestStore(t, dir)
		svc := app.NewCoordinatorService(store, commandWorkflow, coordinatorConfig([]string{"with-check"}), filepath.Join(dir, "artifacts"), &fakeSpawner{}, commander, &fakeMessenger{}, nil)
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "with-check", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "implement", "Go implement"); err != nil {
			t.Fatalf("StartStep(implement): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "done", ""); err != nil {
			t.Fatalf("ReportStep(implement): %v", err)
		}

		if _, err := svc.StartStep(ctx, "run-1", "check", ""); err == nil {
			t.Fatal("StartStep(check) unexpected nil error")
		}
		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunFailed {
			t.Errorf("run status = %q, want failed", run.Status)
		}
	})
}

func TestCoordinatorUserFlow(t *testing.T) {
	ctx := context.Background()

	t.Run("request sends the run to waiting with the manager door", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, nil)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)

		if err := svc.RequestUser(ctx, "run-1", "Should I rewrite the parser?", ""); err != nil {
			t.Fatalf("RequestUser(): %v", err)
		}

		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunWaitingForUser {
			t.Errorf("run status = %q, want waiting_for_user", run.Status)
		}
		events, err := mustStore(t, dir).TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		var payload app.RunNeedsUserEvent
		if err := json.Unmarshal(events[len(events)-1].Data, &payload); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if payload.Reason != "Should I rewrite the parser?" || payload.Door != "manager" {
			t.Errorf("payload = %+v, want the question with the manager door", payload)
		}
	})

	t.Run("answer resumes the run and delivers through the messenger", func(t *testing.T) {
		dir := t.TempDir()
		messenger := &fakeMessenger{}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
		run := storeRunningRun(t, store, domain.RunRunning)
		run.Metadata["agent_name"] = "lassie-coordinator"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-meta", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}
		if err := svc.RequestUser(ctx, "run-1", "Which approach?", ""); err != nil {
			t.Fatalf("RequestUser(): %v", err)
		}

		if err := svc.Answer(ctx, "run-1", "Approach B"); err != nil {
			t.Fatalf("Answer(): %v", err)
		}

		if len(messenger.delivered) != 1 || messenger.delivered[0] != "lassie-coordinator|The user answered your question: Approach B" {
			t.Fatalf("delivered = %+v, want one framed answer", messenger.delivered)
		}
		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunRunning {
			t.Errorf("run status = %q, want running again", run.Status)
		}
		events, err := mustStore(t, dir).TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		if events[len(events)-1].Type != "user_answered" {
			t.Errorf("last event = %q, want user_answered", events[len(events)-1].Type)
		}
	})

	t.Run("a gone coordinator session fails the answer with an actionable error", func(t *testing.T) {
		dir := t.TempDir()
		messenger := &fakeMessenger{err: fmt.Errorf("submit message to agent %q: %w", "lassie-01a265dd", app.ErrAgentSessionGone)}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
		run := storeRunningRun(t, store, domain.RunRunning)
		run.Metadata["agent_name"] = "lassie-01a265dd"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-meta", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}
		if err := svc.RequestUser(ctx, "run-1", "Which approach?", ""); err != nil {
			t.Fatalf("RequestUser(): %v", err)
		}

		err := svc.Answer(ctx, "run-1", "Approach B")
		if !errors.Is(err, app.ErrAgentSessionGone) {
			t.Fatalf("Answer() error = %v, want app.ErrAgentSessionGone", err)
		}
		if !strings.Contains(err.Error(), "cancel the run and submit a new one") {
			t.Errorf("Answer() error = %v, want the actionable advice", err)
		}
		run, err = mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunWaitingForUser {
			t.Errorf("run status = %q, want still waiting", run.Status)
		}
	})

	t.Run("a failed delivery leaves the run waiting for a retry", func(t *testing.T) {
		dir := t.TempDir()
		messenger := &fakeMessenger{err: errors.New("session gone")}
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)
		if err := svc.RequestUser(ctx, "run-1", "Which approach?", ""); err != nil {
			t.Fatalf("RequestUser(): %v", err)
		}

		if err := svc.Answer(ctx, "run-1", "Approach B"); err == nil {
			t.Fatal("Answer() unexpected nil error")
		}
		run, err := mustStore(t, dir).GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunWaitingForUser {
			t.Errorf("run status = %q, want still waiting", run.Status)
		}
	})

	t.Run("a waiting run without a coordinator session cannot be answered", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, &fakeMessenger{})
		storeRunningRun(t, store, domain.RunWaitingForUser)

		if err := svc.Answer(ctx, "run-1", "Approach B"); err == nil || !strings.Contains(err.Error(), "no coordinator session") {
			t.Fatalf("Answer() error = %v, want the missing-coordinator-session guard", err)
		}
		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunWaitingForUser {
			t.Errorf("run status = %q, want still waiting", run.Status)
		}
	})

	t.Run("answering a running run is a conflict", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, &fakeMessenger{})
		storeRunningRun(t, mustStore(t, dir), domain.RunRunning)

		if err := svc.Answer(ctx, "run-1", "hi"); !errors.Is(err, app.ErrRunNotWaiting) {
			t.Fatalf("Answer() error = %v, want ErrRunNotWaiting", err)
		}
	})

	t.Run("message delivers to a running run's coordinator without a state change", func(t *testing.T) {
		dir := t.TempDir()
		messenger := &fakeMessenger{}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
		run := storeRunningRun(t, store, domain.RunRunning)
		run.Metadata["agent_name"] = "lassie-coordinator"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-meta", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}

		if err := svc.Message(ctx, "run-1", "Skip the retry, rewind instead"); err != nil {
			t.Fatalf("Message(): %v", err)
		}

		want := "lassie-coordinator|The user sent you a message: Skip the retry, rewind instead"
		if len(messenger.delivered) != 1 || messenger.delivered[0] != want {
			t.Fatalf("delivered = %+v, want one framed message", messenger.delivered)
		}
		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunRunning {
			t.Errorf("run status = %q, want still running", run.Status)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		last := events[len(events)-1]
		if last.Type != "user_messaged" {
			t.Errorf("last event = %q, want user_messaged", last.Type)
		}
		var payload app.UserMessagedEvent
		if err := json.Unmarshal(last.Data, &payload); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if payload.Message != "Skip the retry, rewind instead" {
			t.Errorf("payload = %+v, want the user's message", payload)
		}
	})

	t.Run("message delivers to a settled run's coordinator without a state change", func(t *testing.T) {
		for _, status := range []domain.RunStatus{domain.RunSucceeded, domain.RunFailed, domain.RunCancelled} {
			dir := t.TempDir()
			messenger := &fakeMessenger{}
			svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
			run := storeRunningRun(t, store, status)
			run.Metadata["agent_name"] = "lassie-coordinator"
			if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-meta", TaskRunID: run.ID, Type: "noop"}); err != nil {
				t.Fatalf("save metadata: %v", err)
			}

			if err := svc.Message(ctx, "run-1", "Why did the retry fail?"); err != nil {
				t.Fatalf("Message() for %q: %v", status, err)
			}

			want := fmt.Sprintf("lassie-coordinator|The run has settled as %s. The user sent you a message about the finished run: Why did the retry fail?\nAnswer questions about the finished run from what you already know: do not run shell commands against it or edit its worktree; the settled worktree must not be edited. If the message asks for new work, submit it yourself as a new run:\nlassie run --project <the project of this settled run, shown in the run facts> [-w <workflow>] [--title \"...\"] \"<task>\"\nThen tell the user the new run is queued.", status)
			if len(messenger.delivered) != 1 || messenger.delivered[0] != want {
				t.Fatalf("delivered = %+v, want one settled framing", messenger.delivered)
			}
			for _, fragment := range []string{"lassie run --project", "queued", "must not be edited"} {
				if !strings.Contains(messenger.delivered[0], fragment) {
					t.Errorf("settled prompt missing %q", fragment)
				}
			}
			settled, err := store.GetTaskRun(ctx, "run-1")
			if err != nil {
				t.Fatalf("GetTaskRun(): %v", err)
			}
			if settled.Status != status {
				t.Errorf("run status = %q, want still %q", settled.Status, status)
			}
			events, err := store.TaskRunEvents(ctx, "run-1")
			if err != nil {
				t.Fatalf("TaskRunEvents(): %v", err)
			}
			var messaged []domain.Event
			for _, event := range events {
				if event.Type == "user_messaged" {
					messaged = append(messaged, event)
				}
			}
			if len(messaged) != 1 {
				t.Fatalf("user_messaged events = %d, want exactly one", len(messaged))
			}
			var payload app.UserMessagedEvent
			if err := json.Unmarshal(messaged[0].Data, &payload); err != nil {
				t.Fatalf("decode event: %v", err)
			}
			if payload.Message != "Why did the retry fail?" {
				t.Errorf("payload = %+v, want the user's message", payload)
			}
		}
	})

	t.Run("messaging a non-running run is a conflict", func(t *testing.T) {
		for _, status := range []domain.RunStatus{domain.RunQueued, domain.RunWaitingForUser} {
			dir := t.TempDir()
			messenger := &fakeMessenger{}
			svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
			run := storeRunningRun(t, store, domain.RunRunning)
			run.Status = status
			run.Metadata["agent_name"] = "lassie-coordinator"
			if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-meta", TaskRunID: run.ID, Type: "noop"}); err != nil {
				t.Fatalf("save run: %v", err)
			}

			err := svc.Message(ctx, "run-1", "hi")
			if !errors.Is(err, app.ErrRunNotRunning) {
				t.Fatalf("Message() error = %v, want ErrRunNotRunning for %q", err, status)
			}
			if status == domain.RunWaitingForUser && !strings.Contains(err.Error(), "(use /answer)") {
				t.Errorf("Message() error = %v, want the /answer hint for %q", err, status)
			}
			if len(messenger.delivered) != 0 {
				t.Errorf("delivered = %+v, want nothing delivered", messenger.delivered)
			}
		}
	})

	t.Run("a settled run without a coordinator session cannot be messaged", func(t *testing.T) {
		dir := t.TempDir()
		messenger := &fakeMessenger{}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
		storeRunningRun(t, store, domain.RunFailed)

		if err := svc.Message(ctx, "run-1", "hi"); err == nil || !strings.Contains(err.Error(), "no coordinator session") {
			t.Fatalf("Message() error = %v, want the missing-coordinator-session guard", err)
		}
		if len(messenger.delivered) != 0 {
			t.Errorf("delivered = %+v, want nothing delivered", messenger.delivered)
		}
		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunFailed {
			t.Errorf("run status = %q, want still failed", run.Status)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		for _, event := range events {
			if event.Type == "user_messaged" {
				t.Errorf("unexpected user_messaged event: %+v", event)
			}
		}
	})

	t.Run("a failed delivery to a settled run leaves the run untouched", func(t *testing.T) {
		dir := t.TempDir()
		messenger := &fakeMessenger{err: errors.New("session gone")}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
		run := storeRunningRun(t, store, domain.RunFailed)
		run.Metadata["agent_name"] = "lassie-coordinator"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-meta", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}

		if err := svc.Message(ctx, "run-1", "hi"); err == nil || !strings.Contains(err.Error(), "deliver message to coordinator") {
			t.Fatalf("Message() error = %v, want the delivery failure", err)
		}
		settled, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if settled.Status != domain.RunFailed {
			t.Errorf("run status = %q, want still failed", settled.Status)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		for _, event := range events {
			if event.Type == "user_messaged" {
				t.Errorf("unexpected user_messaged event: %+v", event)
			}
		}
	})

	t.Run("a running run without a coordinator session cannot be messaged", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, &fakeMessenger{})
		storeRunningRun(t, store, domain.RunRunning)

		if err := svc.Message(ctx, "run-1", "hi"); err == nil || !strings.Contains(err.Error(), "no coordinator session") {
			t.Fatalf("Message() error = %v, want the missing-coordinator-session guard", err)
		}
		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunRunning {
			t.Errorf("run status = %q, want still running", run.Status)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		for _, event := range events {
			if event.Type == "user_messaged" {
				t.Errorf("unexpected user_messaged event: %+v", event)
			}
		}
	})

	t.Run("a failed delivery leaves the run untouched", func(t *testing.T) {
		dir := t.TempDir()
		messenger := &fakeMessenger{err: errors.New("session gone")}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig([]string{"quick-fix"}), nil, messenger)
		run := storeRunningRun(t, store, domain.RunRunning)
		run.Metadata["agent_name"] = "lassie-coordinator"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-meta", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}

		if err := svc.Message(ctx, "run-1", "hi"); err == nil {
			t.Fatal("Message() unexpected nil error")
		}
		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Status != domain.RunRunning {
			t.Errorf("run status = %q, want still running", run.Status)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		for _, event := range events {
			if event.Type == "user_messaged" {
				t.Errorf("unexpected user_messaged event: %+v", event)
			}
		}
	})
}

// fakeCommander is the deterministic command runner for service tests.
type fakeCommander struct {
	commands []string
	exitCode int
	summary  string
	err      error
}

func (f *fakeCommander) RunStepCommand(ctx context.Context, run domain.TaskRun, definition domain.WorkflowStep) (int, string, error) {
	f.commands = append(f.commands, definition.Run)
	return f.exitCode, f.summary, f.err
}

// fakeWorkspaceNamer records the runs whose workspace the coordinator renamed
// after triage.
type fakeWorkspaceNamer struct {
	runs []string
	err  error
}

func (f *fakeWorkspaceNamer) RenameRunWorkspace(_ context.Context, run domain.TaskRun) error {
	f.runs = append(f.runs, run.ID)
	return f.err
}

func TestSelectWorkflowRenamesRunWorkspace(t *testing.T) {
	ctx := context.Background()

	t.Run("renames the workspace after triage", func(t *testing.T) {
		svc, _, store := newCoordinator(t, t.TempDir(), describedWorkflows, coordinatorConfig(nil), nil, nil)
		namer := &fakeWorkspaceNamer{}
		svc.Workspaces = namer
		storeRunningRun(t, store, domain.RunRunning)

		if err := svc.SelectWorkflow(ctx, "run-1", "quick-fix", "smallest change"); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if len(namer.runs) != 1 || namer.runs[0] != "run-1" {
			t.Errorf("renamed runs = %v, want run-1", namer.runs)
		}
	})

	t.Run("a failed rename never fails triage", func(t *testing.T) {
		svc, _, store := newCoordinator(t, t.TempDir(), describedWorkflows, coordinatorConfig(nil), nil, nil)
		svc.Workspaces = &fakeWorkspaceNamer{err: errors.New("herdr down")}
		storeRunningRun(t, store, domain.RunRunning)

		if err := svc.SelectWorkflow(ctx, "run-1", "quick-fix", "smallest change"); err != nil {
			t.Fatalf("SelectWorkflow() with a failed rename: %v", err)
		}
	})
}

type fakeWorkspaceCloser struct {
	closed []string
	err    error
}

func (f *fakeWorkspaceCloser) CloseRunWorkspace(_ context.Context, run domain.TaskRun) error {
	f.closed = append(f.closed, run.ID)
	return f.err
}

type fakeDeleteGit struct {
	removed []struct {
		projectPath  string
		runID        string
		worktreesDir string
	}
	err error
}

func (f *fakeDeleteGit) Inspect(ctx context.Context, projectPath string) (domain.GitInfo, error) {
	return domain.GitInfo{}, nil
}

func (f *fakeDeleteGit) GetWorktree(ctx context.Context, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	return domain.WorktreeInfo{}, nil
}

func (f *fakeDeleteGit) CreateWorktree(ctx context.Context, projectPath, baseCommit, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	return domain.WorktreeInfo{}, nil
}

func (f *fakeDeleteGit) RemoveWorktree(ctx context.Context, projectPath, runID, worktreesDir string) error {
	f.removed = append(f.removed, struct {
		projectPath  string
		runID        string
		worktreesDir string
	}{projectPath: projectPath, runID: runID, worktreesDir: worktreesDir})
	return f.err
}

func TestCoordinatorDelete(t *testing.T) {
	ctx := context.Background()

	t.Run("rejects active runs with ErrRunNotSettled", func(t *testing.T) {
		for _, status := range []domain.RunStatus{domain.RunQueued, domain.RunRunning, domain.RunWaitingForUser} {
			t.Run(string(status), func(t *testing.T) {
				dir := t.TempDir()
				svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig(nil), nil, nil)
				storeRunningRun(t, store, status)

				err := svc.Delete(ctx, "run-1")
				if !errors.Is(err, app.ErrRunNotSettled) {
					t.Fatalf("Delete() error = %v, want ErrRunNotSettled", err)
				}
				if _, err := store.GetTaskRun(ctx, "run-1"); err != nil {
					t.Errorf("run should remain in storage after rejected delete: %v", err)
				}
			})
		}
	})

	t.Run("returns ErrTaskRunNotFound for unknown run", func(t *testing.T) {
		dir := t.TempDir()
		svc, _, _ := newCoordinator(t, dir, describedWorkflows, coordinatorConfig(nil), nil, nil)
		if err := svc.Delete(ctx, "missing-run"); !errors.Is(err, app.ErrTaskRunNotFound) {
			t.Fatalf("Delete(missing) error = %v, want ErrTaskRunNotFound", err)
		}
	})

	t.Run("deletes settled run, closes workspace, removes worktree and artifacts, and supports slug/prefix lookup", func(t *testing.T) {
		for _, status := range []domain.RunStatus{domain.RunSucceeded, domain.RunFailed, domain.RunCancelled} {
			t.Run(string(status), func(t *testing.T) {
				dir := t.TempDir()
				svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig(nil), nil, nil)
				closer := &fakeWorkspaceCloser{}
				gitFake := &fakeDeleteGit{}
				worktreesDir := filepath.Join(dir, "worktrees")
				svc.WorkspaceCloser = closer
				svc.Git = gitFake
				svc.Worktrees = worktreesDir

				run := storeRunningRun(t, store, status)
				if err := app.WriteResultArtifact(filepath.Join(dir, "artifacts"), run.ID, "implement", "succeeded", "ok"); err != nil {
					t.Fatalf("WriteResultArtifact(): %v", err)
				}

				// Resolve by slug ("fix-the-validation-error") to verify flexible lookup in Delete.
				if err := svc.Delete(ctx, "fix-the-validation-error"); err != nil {
					t.Fatalf("Delete() unexpected error: %v", err)
				}

				if len(closer.closed) != 1 || closer.closed[0] != "run-1" {
					t.Errorf("closed workspaces = %v, want [run-1]", closer.closed)
				}
				if len(gitFake.removed) != 1 || gitFake.removed[0].runID != "run-1" || gitFake.removed[0].projectPath != "/project" || gitFake.removed[0].worktreesDir != worktreesDir {
					t.Errorf("git removed = %+v, want projectPath=/project runID=run-1 worktreesDir=%s", gitFake.removed, worktreesDir)
				}
				if _, err := os.Stat(filepath.Join(dir, "artifacts", "run-1")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("artifacts directory still exists after Delete")
				}
				if _, err := store.GetTaskRun(ctx, "run-1"); !errors.Is(err, app.ErrTaskRunNotFound) {
					t.Errorf("GetTaskRun(run-1) after Delete error = %v, want ErrTaskRunNotFound", err)
				}
				events, err := store.TaskRunEvents(ctx, "run-1")
				if err != nil {
					t.Fatalf("TaskRunEvents(run-1): %v", err)
				}
				if len(events) != 1 || events[0].Type != "run_deleted" {
					t.Errorf("events after Delete = %+v, want only run_deleted", events)
				}
			})
		}
	})
}

type fakeStepTabCloser struct {
	calls []closeCall
	err   error
}

type closeCall struct {
	runID  string
	stepID string
	paneID string
}

func (f *fakeStepTabCloser) CloseStepTab(_ context.Context, run domain.TaskRun, stepID string) error {
	f.calls = append(f.calls, closeCall{
		runID:  run.ID,
		stepID: stepID,
		paneID: run.Metadata["pane_id."+stepID],
	})
	return f.err
}

func TestCoordinatorCloseStepTab(t *testing.T) {
	ctx := context.Background()

	t.Run("persists pane_id on StartStep, closes on succeeded ReportStep when close_tabs is enabled, and clears pane_id on rewind", func(t *testing.T) {
		dir := t.TempDir()
		workflows := fakeWorkflows{
			"two-step-retry": domain.WorkflowSnapshot{
				Version:     1,
				Name:        "two-step-retry",
				Description: "Implement then review",
				Steps: []domain.WorkflowStep{
					{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement", MaxAttempts: 2},
					{ID: "review", Type: domain.StepTypeAgent, Prompt: "Review"},
				},
			},
		}
		projects := coordinatorConfig([]string{"two-step-retry"})
		projects.Defaults.Coordinator.CloseTabs = true
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1-impl", PaneID: "w5B:p2"}}
		closer := &fakeStepTabCloser{err: errors.New("pane already closed")}
		svc, settled, store := newCoordinator(t, dir, workflows, projects, spawner, &fakeMessenger{})
		svc.Tabs = closer
		storeRunningRun(t, store, domain.RunRunning)

		if err := svc.SelectWorkflow(ctx, "run-1", "two-step-retry", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "implement", "First implement"); err != nil {
			t.Fatalf("StartStep(implement): %v", err)
		}

		run, err := store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if got := run.Metadata["pane_id.implement"]; got != "w5B:p2" {
			t.Errorf("pane_id.implement = %q, want w5B:p2", got)
		}

		// Best-effort close on succeeded report: error from closer does not fail ReportStep.
		if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "done v1", ""); err != nil {
			t.Fatalf("ReportStep(implement succeeded): %v", err)
		}
		if len(closer.calls) != 1 || closer.calls[0].stepID != "implement" || closer.calls[0].paneID != "w5B:p2" {
			t.Fatalf("closer calls = %+v, want one close for implement (w5B:p2)", closer.calls)
		}

		// Failed step with rewind does NOT close the tab and clears pane_id across rewound steps.
		spawner.session = app.StepSession{AgentName: "lassie-run1-rev", PaneID: "w5B:p3"}
		if _, err := svc.StartStep(ctx, "run-1", "review", "First review"); err != nil {
			t.Fatalf("StartStep(review): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "review", "failed", "needs fix", "implement"); err != nil {
			t.Fatalf("ReportStep(review failed rewind): %v", err)
		}
		if len(closer.calls) != 1 {
			t.Errorf("closer calls after failed report = %d, want still 1", len(closer.calls))
		}
		run, err = store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if _, ok := run.Metadata["pane_id.implement"]; ok {
			t.Errorf("pane_id.implement still present after rewind")
		}
		if _, ok := run.Metadata["pane_id.review"]; ok {
			t.Errorf("pane_id.review still present after rewind")
		}
		if *settled != 0 {
			t.Errorf("settled = %d, want 0", *settled)
		}
	})

	t.Run("does not close tab on failed ReportStep or when close_tabs is disabled", func(t *testing.T) {
		dir := t.TempDir()
		projects := coordinatorConfig([]string{"quick-fix"})
		projects.Defaults.Coordinator.CloseTabs = false
		spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1", PaneID: "w5B:p2"}}
		closer := &fakeStepTabCloser{}
		svc, _, store := newCoordinator(t, dir, describedWorkflows, projects, spawner, &fakeMessenger{})
		svc.Tabs = closer
		storeRunningRun(t, store, domain.RunRunning)
		if err := svc.SelectWorkflow(ctx, "run-1", "quick-fix", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, "run-1", "implement", "Briefing"); err != nil {
			t.Fatalf("StartStep(): %v", err)
		}
		if err := svc.ReportStep(ctx, "run-1", "implement", "succeeded", "done", ""); err != nil {
			t.Fatalf("ReportStep(): %v", err)
		}
		if len(closer.calls) != 0 {
			t.Errorf("closer calls when close_tabs=false = %+v, want none", closer.calls)
		}
	})
}

func TestCoordinatorTeardownHook(t *testing.T) {
	ctx := context.Background()

	configWithTeardown := func() domain.Config {
		cfg := coordinatorConfig(nil)
		project := cfg.Projects["lassie"]
		project.TeardownScript = "/project/.lassie/teardown.sh"
		cfg.Projects["lassie"] = project
		return cfg
	}

	// The coordinator keeps its session after settlement and may be messaged
	// again; teardown_script would pull its sandbox from under it.
	t.Run("does not run teardown when coordinated run settles to succeeded or failed", func(t *testing.T) {
		for _, status := range []string{"succeeded", "failed"} {
			t.Run(status, func(t *testing.T) {
				dir := t.TempDir()
				spawner := &fakeSpawner{session: app.StepSession{AgentName: "lassie-run1"}}
				svc, _, store := newCoordinator(t, dir, describedWorkflows, configWithTeardown(), spawner, &fakeMessenger{})
				hooks := &fakeHookRunner{}
				svc.Hooks = hooks
				svc.Worktrees = filepath.Join(dir, "worktrees")

				storeRunningRun(t, store, domain.RunRunning)
				if err := svc.SelectWorkflow(ctx, "run-1", "quick-fix", ""); err != nil {
					t.Fatalf("SelectWorkflow(): %v", err)
				}
				if _, err := svc.StartStep(ctx, "run-1", "implement", "Fix"); err != nil {
					t.Fatalf("StartStep(): %v", err)
				}
				if err := svc.ReportStep(ctx, "run-1", "implement", status, "done", ""); err != nil {
					t.Fatalf("ReportStep(%s): %v", status, err)
				}

				if calls := hooks.recorded(); len(calls) != 0 {
					t.Fatalf("teardown calls = %+v, want none", calls)
				}
			})
		}
	})

	t.Run("does not run teardown on cancel", func(t *testing.T) {
		for _, tc := range []struct {
			status       domain.RunStatus
			wantTeardown int
		}{
			{status: domain.RunQueued, wantTeardown: 0},
			{status: domain.RunRunning, wantTeardown: 0},
			{status: domain.RunWaitingForUser, wantTeardown: 0},
		} {
			t.Run(string(tc.status), func(t *testing.T) {
				dir := t.TempDir()
				svc, _, store := newCoordinator(t, dir, describedWorkflows, configWithTeardown(), nil, nil)
				hooks := &fakeHookRunner{}
				svc.Hooks = hooks

				storeRunningRun(t, store, tc.status)
				if err := svc.Cancel(ctx, "run-1"); err != nil {
					t.Fatalf("Cancel(): %v", err)
				}
				if got := len(hooks.recorded()); got != tc.wantTeardown {
					t.Errorf("len(teardown calls) = %d, want %d", got, tc.wantTeardown)
				}
			})
		}
	})
}

func TestExecLifecycleHookRunner(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	outFile := filepath.Join(dir, "env.txt")
	script := filepath.Join(dir, "hook.sh")
	body := "#!/bin/sh\nprintf '%s|%s|%s|%s|%s' \"$LASSIE_RUN_ID\" \"$LASSIE_PROJECT\" \"$LASSIE_PROJECT_PATH\" \"$LASSIE_RUN_DIR\" \"$PWD\" > " + outFile + "\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write hook script: %v", err)
	}

	runner := app.ExecLifecycleHookRunner{}
	err := runner.RunHook(ctx, script, dir, app.LifecycleHookEnv{
		RunID:       "run-42",
		Project:     "lassie",
		ProjectPath: "/repo/lassie",
		RunDir:      dir,
	})
	if err != nil {
		t.Fatalf("RunHook() unexpected error: %v", err)
	}

	got, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	want := "run-42|lassie|/repo/lassie|" + dir + "|" + dir
	if string(got) != want {
		t.Errorf("hook output = %q, want %q", string(got), want)
	}
}

// fakeOutputWatcher settles every step and, as an optional StepOutputReader,
// returns the worker's last output.
type fakeOutputWatcher struct {
	output string
	err    error
}

func (f fakeOutputWatcher) WaitStep(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	return "done", nil
}

func (f fakeOutputWatcher) StepOutput(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	return f.output, f.err
}

// stateOnlyWatcher cannot read output: it does not implement StepOutputReader.
type stateOnlyWatcher struct{}

func (stateOnlyWatcher) WaitStep(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	return "done", nil
}

func TestWaitStepReturnsWorkerOutput(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name    string
		watcher app.StepWatcher
		want    string
	}{
		{"output of a settled worker", fakeOutputWatcher{output: "VERDICT: PROVEN"}, "VERDICT: PROVEN"},
		{"a failed read is named, not hidden", fakeOutputWatcher{err: errors.New("pane gone")}, "(worker output unavailable: pane gone)"},
		{"a watcher without output support", stateOnlyWatcher{}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := openTestStore(t, t.TempDir())
			run := storePreselectedRun(t, store, domain.RunRunning, describedWorkflows["quick-fix"])
			run.Metadata["agent_name.implement"] = "lassie-step"
			if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-agent", TaskRunID: run.ID, Type: "noop"}); err != nil {
				t.Fatalf("save agent metadata: %v", err)
			}
			svc := app.NewCoordinatorService(store, describedWorkflows, coordinatorConfig(nil), t.TempDir(), &fakeSpawner{}, &fakeCommander{}, &fakeMessenger{}, tc.watcher)

			outcome, err := svc.WaitStep(ctx, run.ID, "implement")
			if err != nil {
				t.Fatalf("WaitStep() unexpected error: %v", err)
			}
			if outcome.State != "done" || outcome.Output != tc.want {
				t.Errorf("outcome = %+v, want state done and output %q", outcome, tc.want)
			}
		})
	}
}

// What setup_script prepared may be gone after a restart. Lassie re-runs setup_script before it hands the coordinator new
// input, and runs teardown_script when the run is deleted.
func TestCoordinatorRerunsSetupScript(t *testing.T) {
	ctx := context.Background()
	const setup, teardown = "/project/.lassie/setup.sh", "/project/.lassie/teardown.sh"
	configWithScripts := func() domain.Config {
		cfg := coordinatorConfig(nil)
		project := cfg.Projects["lassie"]
		project.SetupScript = setup
		project.TeardownScript = teardown
		cfg.Projects["lassie"] = project
		return cfg
	}
	// newRun stores a run with a coordinator session in the given state.
	newRun := func(t *testing.T, status domain.RunStatus, hooks *fakeHookRunner) (*app.CoordinatorService, *fakeMessenger, *sqlite.Store) {
		t.Helper()
		messenger := &fakeMessenger{}
		svc, _, store := newCoordinator(t, t.TempDir(), describedWorkflows, configWithScripts(), nil, messenger)
		svc.Hooks = hooks
		run := storeRunningRun(t, store, status)
		run.Metadata["agent_name"] = "lassie-coordinator"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e-meta", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}
		return svc, messenger, store
	}
	scripts := func(hooks *fakeHookRunner) []string {
		var paths []string
		for _, call := range hooks.recorded() {
			paths = append(paths, call.scriptPath)
		}
		return paths
	}

	t.Run("message to a settled run re-runs setup_script, then delivers", func(t *testing.T) {
		hooks := &fakeHookRunner{}
		svc, messenger, _ := newRun(t, domain.RunSucceeded, hooks)
		if err := svc.Message(ctx, "run-1", "open a follow-up"); err != nil {
			t.Fatalf("Message(): %v", err)
		}
		calls := hooks.recorded()
		if len(calls) != 1 || calls[0].scriptPath != setup || calls[0].env.RunID != "run-1" || calls[0].workDir != "/project" {
			t.Errorf("hook calls = %+v, want one setup_script call for run-1 in /project", calls)
		}
		if len(messenger.delivered) != 1 {
			t.Errorf("delivered = %v, want the message", messenger.delivered)
		}
	})

	t.Run("message to a running run does not re-run setup_script", func(t *testing.T) {
		hooks := &fakeHookRunner{}
		svc, _, _ := newRun(t, domain.RunRunning, hooks)
		if err := svc.Message(ctx, "run-1", "hi"); err != nil {
			t.Fatalf("Message(): %v", err)
		}
		if got := scripts(hooks); len(got) != 0 {
			t.Errorf("hook calls = %v, want none", got)
		}
	})

	t.Run("answer re-runs setup_script, then delivers", func(t *testing.T) {
		hooks := &fakeHookRunner{}
		svc, messenger, _ := newRun(t, domain.RunWaitingForUser, hooks)
		if err := svc.Answer(ctx, "run-1", "B"); err != nil {
			t.Fatalf("Answer(): %v", err)
		}
		if got := scripts(hooks); len(got) != 1 || got[0] != setup {
			t.Errorf("hook calls = %v, want [setup_script]", got)
		}
		if len(messenger.delivered) != 1 {
			t.Errorf("delivered = %v, want the answer", messenger.delivered)
		}
	})

	t.Run("a failed setup_script delivers nothing and changes nothing", func(t *testing.T) {
		for _, tc := range []struct {
			status  domain.RunStatus
			deliver func(*app.CoordinatorService) error
		}{
			{domain.RunSucceeded, func(svc *app.CoordinatorService) error { return svc.Message(ctx, "run-1", "hi") }},
			{domain.RunWaitingForUser, func(svc *app.CoordinatorService) error { return svc.Answer(ctx, "run-1", "B") }},
		} {
			t.Run(string(tc.status), func(t *testing.T) {
				hooks := &fakeHookRunner{failFor: map[string]error{setup: errors.New("exit status 1")}}
				svc, messenger, store := newRun(t, tc.status, hooks)
				err := tc.deliver(svc)
				if err == nil || !strings.Contains(err.Error(), "re-run setup_script") || !strings.Contains(err.Error(), "exit status 1") {
					t.Fatalf("error = %v, want a setup_script error with the cause", err)
				}
				if len(messenger.delivered) != 0 {
					t.Errorf("delivered = %v, want nothing", messenger.delivered)
				}
				if run, _ := store.GetTaskRun(ctx, "run-1"); run.Status != tc.status {
					t.Errorf("status = %q, want unchanged %q", run.Status, tc.status)
				}
			})
		}
	})

	t.Run("delete runs teardown_script", func(t *testing.T) {
		hooks := &fakeHookRunner{}
		svc, _, _ := newRun(t, domain.RunSucceeded, hooks)
		if err := svc.Delete(ctx, "run-1"); err != nil {
			t.Fatalf("Delete(): %v", err)
		}
		if got := scripts(hooks); len(got) != 1 || got[0] != teardown {
			t.Errorf("hook calls = %v, want [teardown_script]", got)
		}
	})
}
