package herdr_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/executor/herdr"
	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func newExecutorRun(t *testing.T, store *sqlite.Store, metadata map[string]string) domain.TaskRun {
	t.Helper()

	createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	run := domain.TaskRun{
		ID: "run-1",
		Task: domain.Task{
			ID:        "task-1",
			Input:     "the validation error",
			CreatedAt: createdAt,
		},
		Project:  "demo",
		Metadata: metadata,
		Workflow: domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
			},
		},
		Status:    domain.RunRunning,
		CreatedAt: createdAt,
		Steps: []domain.StepRun{
			{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepRunning},
		},
	}
	if err := store.CreateTaskRun(context.Background(), run, domain.Event{
		ID:        "event-1",
		TaskRunID: run.ID,
		Type:      "run_created",
		Data:      []byte(`{}`),
		CreatedAt: createdAt,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	return run
}

func containsAll(args []string, want []string) bool {
	text := strings.Join(args, " ")
	for _, fragment := range want {
		if !strings.Contains(text, fragment) {
			return false
		}
	}
	return true
}

// executorProjects is the minimal config the herdr executor consults: the
// project name for workspace labels.
func executorProjects() domain.Config {
	return domain.Config{
		Version:  1,
		Defaults: domain.Defaults{Harness: "pi"},
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
			"demo":   {Name: "demo", Path: "/project"},
		},
	}
}

// coordinatorProjects is the executor config for coordinator tests: the demo
// project, one replacement allowed, no referenced coordinator.
func coordinatorProjects() domain.Config {
	config := executorProjects()
	config.Projects = map[string]domain.Project{
		"demo": {Name: "demo", Path: "/project"},
	}
	config.Defaults.Coordinator.Harness = "pi"
	config.Defaults.Coordinator.MaxDeaths = 1
	return config
}

// newCoordinatorRun creates a prompt-only running run: no workflow, no steps.
func newCoordinatorRun(t *testing.T, store *sqlite.Store) domain.TaskRun {
	t.Helper()
	createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	run := domain.TaskRun{
		ID:        "run-1",
		Task:      domain.Task{ID: "task-1", Input: "fix the count of changes", CreatedAt: createdAt},
		Project:   "demo",
		Metadata:  map[string]string{},
		Status:    domain.RunRunning,
		CreatedAt: createdAt,
	}
	if err := store.CreateTaskRun(context.Background(), run, domain.Event{
		ID: "event-1", TaskRunID: run.ID, Type: "run_created", CreatedAt: createdAt,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	return run
}

// coordinatorSessionCanned matches the fresh-session call order: workspace
// list, create (root pane included, as the real response has it), a free
// shell pane check (agent_not_found), then the agent start.
var coordinatorSessionCanned = []response{
	{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
	{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 fix the count of changes"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
	{output: `{"id":"x","result":{"type":"ok"}}`},
	{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
}

var replacementCanned = []response{
	{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 fix the count of changes"}]}}`},
	{output: `{"id":"x","result":{"type":"tab_list","tabs":[{"tab_id":"w5B:t1","number":1}]}}`},
	{output: `{"id":"x","result":{"type":"pane_list","panes":[{"pane_id":"w5B:p1","tab_id":"w5B:t1"}]}}`},
	{err: fmt.Errorf("agent_not_found")},
	{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
}

func promptResponse(state string) response {
	return response{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"` + state + `"}}}`}
}

func TestExecutorAlwaysCoordinates(t *testing.T) {
	ctx := context.Background()

	newStore := func(t *testing.T) *sqlite.Store {
		t.Helper()
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		t.Cleanup(func() { store.Close() })
		return store
	}

	t.Run("spawns a coordinator for a run without a workflow", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("done"))}
		runner.onCall = func(index int, args []string) {
			if index == 4 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		if _, err := executor.Execute(ctx, run, "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(runner.calls) != 5 {
			t.Fatalf("herdr calls = %d, want workspace list, create, tab, agent start, prompt", len(runner.calls))
		}
		for _, call := range runner.calls {
			if len(call.args) > 1 && call.args[0] == "agent" && call.args[1] == "read" {
				t.Errorf("unexpected transcript read: %v", call.args)
			}
		}
		briefing := runner.calls[4].args[3]
		if !strings.Contains(briefing, "## Protocol") {
			t.Errorf("briefing = %.120q, want the coordinator protocol", briefing)
		}
		if !strings.Contains(briefing, "none selected yet") || !strings.Contains(briefing, "Workflow catalog:") {
			t.Errorf("briefing = %.300q, want the triage wording and catalog", briefing)
		}
	})

	t.Run("spawns a coordinator for a preselected workflow and states the workflow is fixed", func(t *testing.T) {
		store := newStore(t)
		run := newExecutorRun(t, store, nil)
		runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("done"))}
		runner.onCall = func(index int, args []string) {
			if index == 4 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		if _, err := executor.Execute(ctx, run, "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(runner.calls) != 5 {
			t.Fatalf("herdr calls = %d, want workspace list, create, tab, agent start, prompt", len(runner.calls))
		}
		briefing := runner.calls[4].args[3]
		if !strings.Contains(briefing, "selected by the user") || !strings.Contains(briefing, "select-workflow (it is rejected)") {
			t.Errorf("briefing = %.300q, want the fixed-workflow wording", briefing)
		}
		if strings.Contains(briefing, "Workflow catalog:") {
			t.Errorf("briefing = %.300q, want no catalog for a preselected workflow", briefing)
		}
	})

	t.Run("lists the run's artifacts with absolute paths", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		data, _ := json.Marshal(app.ArtifactAddedEvent{Artifacts: []app.Artifact{
			{ID: "a1", Origin: app.ArtifactOriginTask, Name: "bug.png", Path: "files/task/bug.png", Size: 3, ContentType: "image/png"},
		}})
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "event-artifact", TaskRunID: run.ID, Type: "artifact_added", Data: data}); err != nil {
			t.Fatalf("save artifact event: %v", err)
		}
		runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("done"))}
		runner.onCall = func(index int, args []string) {
			if index == 4 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
			}
		}
		artifacts := filepath.Join(t.TempDir(), "artifacts")
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		if _, err := executor.Execute(ctx, run, "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		briefing := runner.calls[4].args[3]
		want := "- bug.png (attached by the user to the task, image/png, 3 bytes): " + filepath.Join(artifacts, run.ID, "files/task/bug.png")
		if !strings.Contains(briefing, "Artifacts (") || !strings.Contains(briefing, want) {
			t.Errorf("briefing = %q, want the artifact line %q", briefing, want)
		}
	})
}

func TestExecutorCoordinateRun(t *testing.T) {
	ctx := context.Background()

	t.Run("creates the session, persists identifiers, and briefs the coordinator", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		run := mustRun(t, store, "run-1")
		runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("done"))}
		runner.onCall = func(index int, args []string) {
			// The coordinator drives the whole run through the socket during
			// its turn: settle the run underneath the briefing prompt.
			if index == 4 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		_, err = executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}

		run, err = store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if _, ok := run.Metadata["role"]; ok {
			t.Errorf("metadata = %v, want no role bookkeeping", run.Metadata)
		}
		if run.Metadata["agent_name"] != "lassie-run1" {
			t.Errorf("metadata = %v, want the coordinator session persisted", run.Metadata)
		}
		if run.Metadata["workspace_id"] != "w5B" {
			t.Errorf("workspace id = %q, want w5B", run.Metadata["workspace_id"])
		}

		promptCall := runner.calls[4]
		if !containsAll(promptCall.args, []string{"--wait", "--until", "done", "blocked", "unknown"}) {
			t.Errorf("prompt args = %v, want a supervised prompt", promptCall.args)
		}
		if !strings.Contains(promptCall.args[3], "## Protocol") ||
			!strings.Contains(promptCall.args[3], "workflows coordinator") {
			t.Errorf("briefing = %.120q, want protocol and persona", promptCall.args[3])
		}
		if !strings.Contains(promptCall.args[3], "lassie coordinator select-workflow") {
			t.Errorf("briefing must carry the concrete lassie command")
		}
		if !strings.Contains(promptCall.args[3], "none selected yet") {
			t.Errorf("briefing must state that triage still chooses the workflow")
		}
	})

	t.Run("briefs a parallel group's steps together under the group", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
		run := domain.TaskRun{
			ID: "run-1", Task: domain.Task{ID: "task-1", Input: "fix it", CreatedAt: createdAt},
			Project: "demo", Metadata: map[string]string{}, Status: domain.RunRunning, CreatedAt: createdAt,
			Workflow: domain.WorkflowSnapshot{Version: 1, Name: "verify", Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement"},
				{ID: "verify", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
					{ID: "test", Type: domain.StepTypeCommand, Run: "make test"},
					{ID: "review", Type: domain.StepTypeAgent, Prompt: "Review"},
				}},
				{ID: "summarize", Type: domain.StepTypeAgent, Prompt: "Summarize"},
			}},
		}
		for index, id := range []string{"implement", "test", "review", "summarize"} {
			run.Steps = append(run.Steps, domain.StepRun{ID: fmt.Sprintf("step-%d", index), RunID: run.ID, StepID: id, Status: domain.StepPending})
		}
		if err := store.CreateTaskRun(ctx, run, domain.Event{ID: "event-1", TaskRunID: run.ID, Type: "run_created", CreatedAt: createdAt}); err != nil {
			t.Fatalf("create run: %v", err)
		}

		runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("done"))}
		runner.onCall = func(index int, args []string) {
			if index == 4 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}

		briefing := runner.calls[4].args[3]
		want := "- implement [pending, attempts 0/1]\n  intent: Implement\n" +
			"- parallel group verify: start every step below before waiting on any; the group settles when all have settled\n" +
			"  - test [pending, attempts 0/1]\n    intent: shell: make test\n" +
			"  - review [pending, attempts 0/1]\n    intent: Review\n" +
			"- summarize [pending, attempts 0/1]\n  intent: Summarize\n"
		if !strings.Contains(briefing, want) {
			t.Errorf("briefing steps missing the grouped layout:\n%s", briefing)
		}
	})

	t.Run("returns the settled outcome from the ledger", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("done"))}
		runner.onCall = func(index int, args []string) {
			// When the briefing is submitted, the coordinator has already
			// driven the whole run through the socket: settle it underneath.
			if index == 4 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].StepID != "implement" || outcome.Steps[0].Summary != "did the thing" {
			t.Errorf("outcome = %+v, want the ledger's settled steps", outcome)
		}
		if outcome.NeedsUser != nil {
			t.Errorf("NeedsUser = %+v, want nil for a settled run", outcome.NeedsUser)
		}
	})

	t.Run("replaces a dead coordinator within the budget", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(append(append([]response{}, coordinatorSessionCanned...),
			response{err: errors.New("herdr died")}), replacementCanned...)}
		runner.responses = append(runner.responses, promptResponse("done"))
		runner.onCall = func(index int, args []string) {
			if index == 10 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "replacement finished it")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.Steps[0].Summary != "replacement finished it" {
			t.Errorf("outcome = %+v, want the replacement's settled steps", outcome)
		}

		replacementAgent := runner.calls[9]
		if replacementAgent.args[2] != "lassie-run1-a1" {
			t.Errorf("replacement agent = %v, want the attempt-suffixed name", replacementAgent.args)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		found := false
		for _, event := range events {
			if event.Type == "coordinator_replaced" {
				found = true
			}
		}
		if !found {
			t.Errorf("events = %v, want coordinator_replaced", eventNames(events))
		}
	})

	t.Run("observes the persisted coordinator without prompting it again", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name"] = "lassie-existing"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "save", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save run: %v", err)
		}
		runner := &fakeRunner{responses: []response{promptResponse("done")}}
		runner.onCall = func(index int, args []string) {
			if index == 0 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "resumed")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(runner.calls) != 1 {
			t.Fatalf("calls = %v, want only one wait on the persisted coordinator", len(runner.calls))
		}
		if !containsAll(runner.calls[0].args, []string{"agent", "wait", "lassie-existing", "--until", "done"}) {
			t.Errorf("call = %v, want wait on the persisted coordinator", runner.calls[0].args)
		}
	})

	t.Run("continues the replacement attempt sequence after a restart", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name"] = "lassie-run1-a1"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "save", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save run: %v", err)
		}
		responses := append([]response{promptResponse("done")}, replacementCanned...)
		responses = append(responses, promptResponse("done"))
		runner := &fakeRunner{responses: responses}
		runner.onCall = func(index int, args []string) {
			if index == 6 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "replacement finished")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "replacement finished" {
			t.Errorf("outcome = %+v, want the replacement's settled step", outcome)
		}
		if !containsAll(runner.calls[5].args, []string{"agent", "start", "lassie-run1-a2"}) {
			t.Errorf("replacement spawn = %v, want the next attempt name", runner.calls[5].args)
		}
		if !strings.Contains(runner.calls[6].args[3], "## Handoff") {
			t.Errorf("replacement briefing = %.300q, want handoff note", runner.calls[6].args[3])
		}
		if got := mustRun(t, store, "run-1"); got.Metadata["agent_name"] != "lassie-run1-a2" {
			t.Errorf("agent_name = %q, want lassie-run1-a2", got.Metadata["agent_name"])
		}
	})

	t.Run("keeps the selected workflow across a coordinator replacement", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(append(append([]response{}, coordinatorSessionCanned...),
			response{err: errors.New("herdr died")}), replacementCanned...)}
		runner.responses = append(runner.responses, promptResponse("blocked"))
		runner.onCall = func(index int, args []string) {
			// While the first coordinator is briefed, it selects a workflow and
			// completes the first step through the socket, then dies.
			if index == 4 && len(args) > 1 && args[1] == "prompt" {
				current := mustRun(t, store, "run-1")
				current.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "build", Steps: []domain.WorkflowStep{
					{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement"},
					{ID: "review", Type: domain.StepTypeAgent, Prompt: "Review"},
				}}
				current.Steps = []domain.StepRun{
					{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepSucceeded, Attempts: 1, ResultSummary: "implemented"},
					{ID: "step-2", RunID: "run-1", StepID: "review", Status: domain.StepPending},
				}
				current.CurrentStep = 1
				if err := store.SaveTaskRun(ctx, current, domain.Event{ID: "selected", TaskRunID: "run-1", Type: "workflow_selected"}); err != nil {
					t.Fatalf("select workflow: %v", err)
				}
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}

		got := mustRun(t, store, "run-1")
		if got.Workflow.Name != "build" || len(got.Workflow.Steps) != 2 {
			t.Errorf("workflow = %+v, want the selected build workflow", got.Workflow)
		}
		if got.CurrentStep != 1 {
			t.Errorf("CurrentStep = %d, want 1", got.CurrentStep)
		}
		if len(got.Steps) != 2 || got.Steps[0].Status != domain.StepSucceeded || got.Steps[0].ResultSummary != "implemented" || got.Steps[0].Attempts != 1 {
			t.Errorf("steps = %+v, want the completed implement step kept", got.Steps)
		}
		if got.Metadata["agent_name"] != "lassie-run1-a1" {
			t.Errorf("agent_name = %q, want the replacement agent", got.Metadata["agent_name"])
		}
	})

	t.Run("waits for the user past the replacement budget", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(append(append([]response{}, coordinatorSessionCanned...),
			response{err: errors.New("herdr died")}), replacementCanned...)}
		runner.responses = append(runner.responses, response{err: errors.New("herdr died again")})
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.Door != "manager" {
			t.Fatalf("outcome = %+v, want NeedsUser through the manager door", outcome)
		}
		if !strings.Contains(outcome.NeedsUser.Reason, "ended 2 times") {
			t.Errorf("reason = %q, want the death count", outcome.NeedsUser.Reason)
		}
	})

	t.Run("reports a blocked coordinator through the agent door", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("blocked"))}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.Door != "agent" {
			t.Fatalf("outcome = %+v, want NeedsUser through the agent door", outcome)
		}
	})

	t.Run("opens a coordinator tab when the workspace's first tab was closed", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 fix the count of changes"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_list","tabs":[{"tab_id":"w5B:t2","number":2}]}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:p3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
			promptResponse("done"),
		}}
		runner.onCall = func(index int, args []string) {
			if index == 4 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing in a new tab")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "did the thing in a new tab" {
			t.Errorf("outcome = %+v, want the settled step", outcome)
		}
		if len(runner.calls) < 4 || runner.calls[2].args[0] != "tab" || runner.calls[2].args[1] != "create" {
			t.Errorf("calls = %+v, want tab create after missing root pane", runner.calls)
		}
		if !containsAll(runner.calls[2].args, []string{"--label", "coordinator"}) {
			t.Errorf("coordinator tab args = %v, want the short coordinator label", runner.calls[2].args)
		}
		if !containsAll(runner.calls[3].args, []string{"agent", "start", "lassie-run1", "--pane", "w5B:p3"}) {
			t.Errorf("agent start args = %v, want new tab pane w5B:p3", runner.calls[3].args)
		}
	})

	t.Run("coordinator thinking follows coordinator > defaults.coordinator.thinking > defaults.thinking", func(t *testing.T) {
		tests := []struct {
			name                  string
			defaultsThinking      string
			coordDefaultsThinking string
			coordinatorThinking   string
			useNamedCoordinator   bool
			wantThinkingFlagValue string
		}{
			{
				name:                  "built-in coordinator falls back to defaults.thinking",
				defaultsThinking:      "low",
				wantThinkingFlagValue: "low",
			},
			{
				name:                  "defaults.coordinator.thinking overrides defaults.thinking",
				defaultsThinking:      "low",
				coordDefaultsThinking: "medium",
				wantThinkingFlagValue: "medium",
			},
			{
				name:                  "named coordinator inherits defaults.thinking when coordinator thinking unset",
				defaultsThinking:      "low",
				useNamedCoordinator:   true,
				wantThinkingFlagValue: "low",
			},
			{
				name:                  "named coordinator thinking overrides defaults.coordinator.thinking and defaults.thinking",
				defaultsThinking:      "low",
				coordDefaultsThinking: "medium",
				coordinatorThinking:   "high",
				useNamedCoordinator:   true,
				wantThinkingFlagValue: "high",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
				if err != nil {
					t.Fatalf("open store: %v", err)
				}
				defer store.Close()
				run := newCoordinatorRun(t, store)

				projects := coordinatorProjects()
				projects.Defaults.Thinking = tc.defaultsThinking
				projects.Defaults.Coordinator.Thinking = tc.coordDefaultsThinking
				if tc.useNamedCoordinator {
					projects.Coordinators = map[string]domain.Coordinator{
						"builder": {
							ID:        "builder",
							Prompt:    "You are builder.",
							Harness:   "pi",
							Thinking:  tc.coordinatorThinking,
							MaxDeaths: 1,
						},
					}
					proj := projects.Projects["demo"]
					proj.Coordinator = "builder"
					projects.Projects["demo"] = proj
				}

				runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("done"))}
				runner.onCall = func(index int, args []string) {
					if index == 4 && len(args) > 1 && args[1] == "prompt" {
						settleRunForTest(t, store, run, domain.RunSucceeded, "settled")
					}
				}
				executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "lassie")

				if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
					t.Fatalf("Execute() unexpected error: %v", err)
				}
				startArgs := runner.calls[3].args
				if got := flagValue(startArgs, "--thinking"); got != tc.wantThinkingFlagValue {
					t.Errorf("coordinator --thinking = %q, want %q (args=%v)", got, tc.wantThinkingFlagValue, startArgs)
				}
			})
		}
	})
}

func TestExecutorCoordinatorLaunch(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name        string
		coordinator *domain.Coordinator
		wantTail    []string
	}{
		{
			name:     "built-in coordinator uses defaults.coordinator params",
			wantTail: []string{"--", "--coordinator-default"},
		},
		{
			name:        "named claude coordinator starts claude with its effort",
			coordinator: &domain.Coordinator{ID: "reviewer", Prompt: "You are reviewer.", Harness: "claude", Thinking: "max", MaxDeaths: 1},
			wantTail:    []string{"--kind", "claude", "--pane", "w5B:p1", "--", "--effort", "max"},
		},
		{
			name:        "named coordinator uses its resolved params",
			coordinator: &domain.Coordinator{ID: "builder", Prompt: "You are builder.", Harness: "pi", HarnessParams: []string{"--builder"}, MaxDeaths: 1},
			wantTail:    []string{"--", "--builder"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
			if err != nil {
				t.Fatalf("open store: %v", err)
			}
			defer store.Close()
			run := newCoordinatorRun(t, store)

			projects := coordinatorProjects()
			projects.Defaults.HarnessParams = []string{"--worker-only"}
			projects.Defaults.Coordinator.HarnessParams = []string{"--coordinator-default"}
			if tc.coordinator != nil {
				projects.Coordinators = map[string]domain.Coordinator{tc.coordinator.ID: *tc.coordinator}
				proj := projects.Projects["demo"]
				proj.Coordinator = tc.coordinator.ID
				projects.Projects["demo"] = proj
			}

			runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("done"))}
			runner.onCall = func(index int, args []string) {
				if index == 4 && len(args) > 1 && args[1] == "prompt" {
					settleRunForTest(t, store, run, domain.RunSucceeded, "settled")
				}
			}
			executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "lassie")

			if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
				t.Fatalf("Execute() unexpected error: %v", err)
			}
			args := runner.calls[3].args
			if len(args) < len(tc.wantTail) || !slices.Equal(args[len(args)-len(tc.wantTail):], tc.wantTail) {
				t.Errorf("coordinator start args = %q, want them to end with %q", args, tc.wantTail)
			}
		})
	}
}

func TestExecutorStepAgentPorts(t *testing.T) {
	ctx := context.Background()

	t.Run("StartStepAgent spawns a per-step session", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"

		// Step workers get their own tab inside the run's worktree workspace:
		// source lookup, worktree open, tab create, agent start.
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"worktree_list","source":{"source_workspace_id":"w33"}}}`},
			{output: `{"id":"x","result":{"type":"worktree_opened","already_open":true,"workspace":{"workspace_id":"w5B"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "lassie-run1-implement" || session.WorkspaceID != "w5B" || session.PaneID != "w5B:t3" {
			t.Errorf("session = %+v, want the per-step agent and pane in the found workspace", session)
		}
		tabCall := runner.calls[2]
		if !containsAll(tabCall.args, []string{"--label", "implement", "LASSIE_STEP_ID=implement"}) {
			t.Errorf("tab args = %v, want the short step label", tabCall.args)
		}
	})

	t.Run("StartStepAgent suffixes the agent name on rewound attempts", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"
		run.Steps = []domain.StepRun{
			{ID: "step-1", RunID: run.ID, StepID: "implement", Status: domain.StepRunning, Attempts: 2},
		}

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"worktree_list","source":{"source_workspace_id":"w33"}}}`},
			{output: `{"id":"x","result":{"type":"worktree_opened","already_open":true,"workspace":{"workspace_id":"w5B"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "lassie-run1-implement-a2" {
			t.Errorf("session.AgentName = %q, want lassie-run1-implement-a2", session.AgentName)
		}
	})

	t.Run("re-running two steps after a rewind through CoordinatorService spawns distinct Herdr agent names", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)

		catalog := fakeCatalog{
			"two-step-retry": {
				Version:     1,
				Name:        "two-step-retry",
				Description: "Implement then adversarial review",
				Steps: []domain.WorkflowStep{
					{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Implement", MaxAttempts: 2},
					{ID: "adversarial_review", Type: domain.StepTypeAgent, Prompt: "Review"},
				},
			},
		}
		createdWorkspace := []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
			{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 fix the count of changes"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"ok"}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"working"}}}`},
		}
		existingWorkspace := []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 fix the count of changes"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_list","tabs":[{"tab_id":"w5B:t1","number":1}]}}`},
			{output: `{"id":"x","result":{"type":"pane_list","panes":[{"pane_id":"w5B:p1","tab_id":"w5B:t1"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"working"}}}`},
		}
		allResponses := append([]response{}, createdWorkspace...)
		for i := 0; i < 3; i++ {
			allResponses = append(allResponses, existingWorkspace...)
		}
		runner := &fakeRunner{responses: allResponses}
		artifacts := filepath.Join(dir, "artifacts")
		projects := coordinatorProjects()
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, projects, catalog, "", "sock", "lassie")
		svc := app.NewCoordinatorService(store, catalog, projects, artifacts, executor, executor, executor, executor)

		if err := svc.SelectWorkflow(ctx, run.ID, "two-step-retry", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}

		// Run 1: implement -> adversarial_review (rewind to implement).
		startA1, err := svc.StartStep(ctx, run.ID, "implement", "First implement")
		if err != nil {
			t.Fatalf("StartStep(implement 1): %v", err)
		}
		if err := svc.ReportStep(ctx, run.ID, "implement", "succeeded", "v1", ""); err != nil {
			t.Fatalf("ReportStep(implement 1): %v", err)
		}
		startB1, err := svc.StartStep(ctx, run.ID, "adversarial_review", "First review")
		if err != nil {
			t.Fatalf("StartStep(adversarial_review 1): %v", err)
		}
		if err := svc.ReportStep(ctx, run.ID, "adversarial_review", "failed", "bug found", "implement"); err != nil {
			t.Fatalf("ReportStep(adversarial_review rewind): %v", err)
		}

		// Run 2: implement -> adversarial_review.
		startA2, err := svc.StartStep(ctx, run.ID, "implement", "Second implement")
		if err != nil {
			t.Fatalf("StartStep(implement 2): %v", err)
		}
		if err := svc.ReportStep(ctx, run.ID, "implement", "succeeded", "v2", ""); err != nil {
			t.Fatalf("ReportStep(implement 2): %v", err)
		}
		startB2, err := svc.StartStep(ctx, run.ID, "adversarial_review", "Second review")
		if err != nil {
			t.Fatalf("StartStep(adversarial_review 2): %v", err)
		}

		if startA1.Session.AgentName != "lassie-run1-implement" {
			t.Errorf("startA1 agent = %q, want lassie-run1-implement", startA1.Session.AgentName)
		}
		if startB1.Session.AgentName != "lassie-run1-adversarial-review" {
			t.Errorf("startB1 agent = %q, want lassie-run1-adversarial-review", startB1.Session.AgentName)
		}
		if startA2.Session.AgentName != "lassie-run1-implement-a1" {
			t.Errorf("startA2 agent = %q, want lassie-run1-implement-a1", startA2.Session.AgentName)
		}
		if startB2.Session.AgentName != "lassie-run1-adversarial-revie-a1" {
			t.Errorf("startB2 agent = %q, want lassie-run1-adversarial-revie-a1", startB2.Session.AgentName)
		}
	})

	t.Run("StartStepAgent launches the agent with the step's settings", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Model: "opencode-go/kimi-k3.1-pro", Thinking: "high"},
				{ID: "verify", Type: domain.StepTypeAgent},
			},
		}

		// Two step workers, each with its own worktree workspace open, tab
		// create, and agent start.
		stepSession := []response{
			{output: `{"id":"x","result":{"type":"worktree_list","source":{"source_workspace_id":"w33"}}}`},
			{output: `{"id":"x","result":{"type":"worktree_opened","already_open":true,"workspace":{"workspace_id":"w5B"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}
		runner := &fakeRunner{responses: append(append([]response{}, stepSession...), stepSession...)}
		projects := coordinatorProjects()
		projects.Defaults.Model = "fallback/model"
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "lassie")

		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent(implement) unexpected error: %v", err)
		}
		if _, err := executor.StartStepAgent(ctx, run, "verify"); err != nil {
			t.Fatalf("StartStepAgent(verify) unexpected error: %v", err)
		}

		implementStart := runner.calls[3]
		if !containsAll(implementStart.args, []string{"--", "--model", "opencode-go/kimi-k3.1-pro", "--thinking", "high"}) {
			t.Errorf("implement start args = %v, want the step's model and thinking", implementStart.args)
		}
		verifyStart := runner.calls[7]
		if !containsAll(verifyStart.args, []string{"--", "--model", "fallback/model"}) {
			t.Errorf("verify start args = %v, want the default model", verifyStart.args)
		}
		if containsAll(verifyStart.args, []string{"--thinking"}) {
			t.Errorf("verify start args = %v, want no thinking flag", verifyStart.args)
		}
	})

	t.Run("StartStepAgent launches the step's harness, or the default one", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "default-harness", Type: domain.StepTypeAgent, Thinking: "high"},
				{ID: "own-harness", Type: domain.StepTypeAgent, Harness: "pi", Thinking: "minimal"},
			},
		}

		stepSession := []response{
			{output: `{"id":"x","result":{"type":"worktree_list","source":{"source_workspace_id":"w33"}}}`},
			{output: `{"id":"x","result":{"type":"worktree_opened","already_open":true,"workspace":{"workspace_id":"w5B"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}
		runner := &fakeRunner{responses: append(append([]response{}, stepSession...), stepSession...)}
		projects := coordinatorProjects()
		projects.Defaults.Harness = "claude"
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "lassie")

		tests := []struct {
			stepID   string
			wantArgs []string
		}{
			{"default-harness", []string{"--kind", "claude", "--pane", "w5B:t3", "--", "--effort", "high"}},
			{"own-harness", []string{"--kind", "pi", "--pane", "w5B:t3", "--", "--thinking", "minimal"}},
		}
		for i, tt := range tests {
			if _, err := executor.StartStepAgent(ctx, run, tt.stepID); err != nil {
				t.Fatalf("StartStepAgent(%s) unexpected error: %v", tt.stepID, err)
			}
			args := runner.calls[i*4+3].args
			if len(args) < len(tt.wantArgs) || !slices.Equal(args[len(args)-len(tt.wantArgs):], tt.wantArgs) {
				t.Errorf("%s start args = %q, want them to end with %q", tt.stepID, args, tt.wantArgs)
			}
		}
	})

	t.Run("StartStepAgent appends harness params after the launch flags", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "inherits", Type: domain.StepTypeAgent},
				{ID: "replaces", Type: domain.StepTypeAgent, HarnessParams: []string{"--own"}},
				{ID: "names-harness", Type: domain.StepTypeAgent, Harness: "pi"},
			},
		}

		stepSession := []response{
			{output: `{"id":"x","result":{"type":"worktree_list","source":{"source_workspace_id":"w33"}}}`},
			{output: `{"id":"x","result":{"type":"worktree_opened","already_open":true,"workspace":{"workspace_id":"w5B"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}
		var responses []response
		for range run.Workflow.Steps {
			responses = append(responses, stepSession...)
		}
		runner := &fakeRunner{responses: responses}
		projects := coordinatorProjects()
		projects.Defaults.Model = "fallback/model"
		projects.Defaults.HarnessParams = []string{"--allowedTools", "Bash(go test:*)"}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "lassie")

		tests := []struct {
			stepID   string
			wantTail []string
		}{
			{"inherits", []string{"--", "--model", "fallback/model", "--allowedTools", "Bash(go test:*)"}},
			{"replaces", []string{"--", "--model", "fallback/model", "--own"}},
			{"names-harness", []string{"--", "--model", "fallback/model"}},
		}
		for i, tt := range tests {
			if _, err := executor.StartStepAgent(ctx, run, tt.stepID); err != nil {
				t.Fatalf("StartStepAgent(%s) unexpected error: %v", tt.stepID, err)
			}
			args := runner.calls[i*4+3].args
			if len(args) < len(tt.wantTail) || !slices.Equal(args[len(args)-len(tt.wantTail):], tt.wantTail) {
				t.Errorf("%s start args = %q, want them to end with %q", tt.stepID, args, tt.wantTail)
			}
		}
	})

	t.Run("StartStepAgent falls back to defaults.thinking when step thinking is unset", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Thinking: "high"},
				{ID: "verify", Type: domain.StepTypeAgent},
			},
		}

		stepSession := []response{
			{output: `{"id":"x","result":{"type":"worktree_list","source":{"source_workspace_id":"w33"}}}`},
			{output: `{"id":"x","result":{"type":"worktree_opened","already_open":true,"workspace":{"workspace_id":"w5B"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}
		runner := &fakeRunner{responses: append(append([]response{}, stepSession...), stepSession...)}
		projects := coordinatorProjects()
		projects.Defaults.Thinking = "low"
		projects.Defaults.Coordinator.Thinking = "medium"
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "lassie")

		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent(implement) unexpected error: %v", err)
		}
		if _, err := executor.StartStepAgent(ctx, run, "verify"); err != nil {
			t.Fatalf("StartStepAgent(verify) unexpected error: %v", err)
		}

		if got := flagValue(runner.calls[3].args, "--thinking"); got != "high" {
			t.Errorf("implement --thinking = %q, want step override %q", got, "high")
		}
		if got := flagValue(runner.calls[7].args, "--thinking"); got != "low" {
			t.Errorf("verify --thinking = %q, want defaults.thinking fallback %q", got, "low")
		}
	})

	t.Run("StartStepAgent reports an unusable thinking level", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps:   []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Thinking: "aggressive"}},
		}

		runner := &fakeRunner{}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		_, err = executor.StartStepAgent(ctx, run, "implement")
		if err == nil {
			t.Fatal("StartStepAgent() error = nil, want the launch settings error")
		}
		if !strings.Contains(err.Error(), "implement") || !strings.Contains(err.Error(), "aggressive") {
			t.Errorf("error = %q, want the step and the rejected level", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls = %+v, want none before the launch settings resolve", runner.calls)
		}
	})

	t.Run("Deliver submits without waiting", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"working"}}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		if err := executor.Deliver(ctx, "lassie-agent", "The user answered: B"); err != nil {
			t.Fatalf("Deliver() unexpected error: %v", err)
		}
		call := runner.calls[0]
		if containsAll(call.args, []string{"--wait"}) {
			t.Errorf("submit args = %v, want no --wait", call.args)
		}
		if call.args[2] != "lassie-agent" || call.args[3] != "The user answered: B" {
			t.Errorf("submit args = %v, want the target and message", call.args)
		}
	})

	t.Run("WaitStep waits on the step's persisted agent", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name.implement"] = "lassie-step"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e1", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"done"}}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep() unexpected error: %v", err)
		}
		if state != "done" {
			t.Errorf("state = %q, want done", state)
		}
		if !containsAll(runner.calls[0].args, []string{"agent", "wait", "lassie-step", "--until", "done"}) {
			t.Errorf("wait args = %v, want the wait command", runner.calls[0].args)
		}
	})
	t.Run("StepOutput reads the end of the step agent's screen", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name.proof"] = "lassie-proof"

		runner := &fakeRunner{responses: []response{{output: "Bundle: .lassie/proof\nVERDICT: PROVEN\n"}}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		output, err := executor.StepOutput(ctx, run, "proof")
		if err != nil {
			t.Fatalf("StepOutput() unexpected error: %v", err)
		}
		if output != "Bundle: .lassie/proof\nVERDICT: PROVEN" {
			t.Errorf("output = %q, want the screen text without trailing blank lines", output)
		}
		want := "agent read lassie-proof --source recent-unwrapped --lines 200"
		if got := strings.Join(runner.calls[0].args, " "); got != want {
			t.Errorf("read args = %q, want %q", got, want)
		}
	})
}

// mustRun reloads a run from the store for the executor's value semantics.
func mustRun(t *testing.T, store *sqlite.Store, runID string) domain.TaskRun {
	t.Helper()
	run, err := store.GetTaskRun(context.Background(), runID)
	if err != nil {
		t.Fatalf("GetTaskRun(%q): %v", runID, err)
	}
	return run
}

// settleRunForTest moves the stored run to a settled state with one step
// result, simulating what the socket handlers do underneath a coordinator.
func settleRunForTest(t *testing.T, store *sqlite.Store, run domain.TaskRun, status domain.RunStatus, summary string) {
	t.Helper()
	current, err := store.GetTaskRun(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun(): %v", err)
	}
	if err := current.TransitionTo(status); err != nil {
		t.Fatalf("settle run: %v", err)
	}
	if len(current.Steps) == 0 {
		// A coordinated run gets its steps when the coordinator selects the
		// workflow; a settled run therefore has one persisted row.
		current.Steps = []domain.StepRun{{
			ID: "step-settle", RunID: run.ID, StepID: "implement",
			Status: domain.StepSucceeded, ResultSummary: summary,
		}}
	} else {
		current.Steps[0].Status = domain.StepSucceeded
		current.Steps[0].ResultSummary = summary
	}
	current.CurrentStep = 1
	now := time.Now().UTC()
	current.CompletedAt = &now
	if err := store.SaveTaskRun(context.Background(), current, domain.Event{
		ID: "settled", TaskRunID: run.ID, Type: "run_succeeded",
	}); err != nil {
		t.Fatalf("save settled run: %v", err)
	}
}

func eventNames(events []domain.Event) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, event.Type)
	}
	return names
}

func TestCommandSummary(t *testing.T) {
	longOutput := func() string {
		lines := []string{"FAIL\tgithub.com/kasappeal/lassie/cmd/lassie\t0.581s"}
		for i := 0; i < 16; i++ {
			lines = append(lines, fmt.Sprintf("ok  \tpackage %02d", i))
		}
		lines = append(lines, "make: *** [Makefile:7: integration-tests] Error 1")
		return strings.Join(lines, "\n")
	}

	t.Run("a failure keeps the FAIL line above the tail", func(t *testing.T) {
		got := herdr.CommandSummary(longOutput(), 1)
		if !strings.Contains(got, "FAIL\tgithub.com/kasappeal/lassie/cmd/lassie") {
			t.Errorf("summary dropped the failing package: %q", got)
		}
		if !strings.HasSuffix(got, "make: *** [Makefile:7: integration-tests] Error 1") {
			t.Errorf("summary dropped the tail: %q", got)
		}
	})

	t.Run("a success keeps only the tail", func(t *testing.T) {
		got := herdr.CommandSummary(longOutput(), 0)
		if strings.Contains(got, "FAIL") {
			t.Errorf("summary kept an earlier FAIL line on success: %q", got)
		}
		if !strings.HasSuffix(got, "make: *** [Makefile:7: integration-tests] Error 1") {
			t.Errorf("summary dropped the tail: %q", got)
		}
	})

	t.Run("a short failure is unchanged", func(t *testing.T) {
		const output = "panic: boom"
		if got := herdr.CommandSummary(output, 2); got != output {
			t.Errorf("summary = %q, want %q", got, output)
		}
	})
}

// testCatalog is the workflow source for coordinator tests: one described
// workflow the coordinator can triage to.
func testCatalog() fakeCatalog {
	return fakeCatalog{
		"ok-fix": {Name: "ok-fix", Description: "A trivial task: one agent says ok and reports.", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Do this: {{ task.input }}"},
		}},
	}
}

type fakeCatalog map[string]domain.WorkflowSnapshot

func (f fakeCatalog) Resolve(name string) (domain.WorkflowSnapshot, error) {
	snapshot, ok := f[name]
	if !ok {
		return domain.WorkflowSnapshot{}, fmt.Errorf("workflow not found: %q", name)
	}
	return snapshot, nil
}

func (f fakeCatalog) List() ([]string, error) {
	names := make([]string, 0, len(f))
	for name := range f {
		names = append(names, name)
	}
	return names, nil
}

func TestExecutorTabLabelsAndCommandStep(t *testing.T) {
	ctx := context.Background()

	t.Run("RunStepCommand opens a tab labeled with the run title and step ID", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newExecutorRun(t, store, nil)
		run.Task.Title = "Fix validation"
		definition := domain.WorkflowStep{
			ID:   "check",
			Type: domain.StepTypeCommand,
			Run:  "make check",
		}

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 Fix validation"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_list","tabs":[{"tab_id":"w5B:t1","number":1}]}}`},
			{output: `{"id":"x","result":{"type":"pane_list","panes":[{"pane_id":"w5B:p1","tab_id":"w5B:t1"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t4"}}}`},
			{output: `{"id":"x","result":{"type":"pane_result"}}`},
			{output: `{"id":"x","result":{"type":"pane_wait_result","matched_line":"LASSIE-EXIT:0","read":{"text":"all checks passed"}}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 0 || summary != "all checks passed" {
			t.Errorf("RunStepCommand() = (%d, %q), want (0, \"all checks passed\")", exitCode, summary)
		}
		tabCall := runner.calls[3]
		if got := flagValue(tabCall.args, "--label"); got != "check" {
			t.Errorf("command tab label = %q, want %q", got, "check")
		}
	})

	t.Run("title resolution falls back from Task.Title to derived Task.Input to run.ID", func(t *testing.T) {
		tests := []struct {
			name      string
			title     string
			input     string
			wantLabel string
		}{
			{
				name:      "uses explicit Task.Title when present",
				title:     "  Explicit title  ",
				input:     "Ignored input text",
				wantLabel: "🐶 Explicit title",
			},
			{
				name:      "derives title from Task.Input when Task.Title is empty",
				title:     "   ",
				input:     "Fix the count of changes: in the summary view.",
				wantLabel: "🐶 Fix the count of changes",
			},
			{
				name:      "falls back to run.ID when both Task.Title and Task.Input are empty",
				title:     "",
				input:     "   \n\t  ",
				wantLabel: "🐶 run-1",
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
				if err != nil {
					t.Fatalf("open store: %v", err)
				}
				defer store.Close()

				run := newExecutorRun(t, store, nil)
				run.Task.Title = tc.title
				run.Task.Input = tc.input

				runner := &fakeRunner{responses: []response{
					{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
					{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 demo"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
					{output: `{"id":"x","result":{"type":"ok"}}`},
					{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
					promptResponse("done"),
				}}
				executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "lassie")

				if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
					t.Fatalf("StartStepAgent() unexpected error: %v", err)
				}
				if got := flagValue(runner.calls[1].args, "--label"); got != tc.wantLabel {
					t.Errorf("workspace label = %q, want %q", got, tc.wantLabel)
				}
			})
		}
	})
}

func flagValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func TestRenameRunWorkspace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	run := newExecutorRun(t, store, nil)
	run.Metadata = map[string]string{"workspace_id": "w5B"}
	run.Task.Title = "  Fix validation  "

	runner := &fakeRunner{responses: []response{{output: `{"id":"x","result":{"type":"ok"}}`}}}
	executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "lassie")

	if err := executor.RenameRunWorkspace(ctx, run); err != nil {
		t.Fatalf("RenameRunWorkspace() unexpected error: %v", err)
	}
	if got := strings.Join(runner.calls[0].args, " "); got != "workspace rename w5B 🐶 Fix validation" {
		t.Errorf("rename args = %q, want the dog-prefixed run title", got)
	}
}

func TestCloseRunWorkspace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	run := newExecutorRun(t, store, nil)
	run.Metadata = map[string]string{"workspace_id": "w5B"}

	runner := &fakeRunner{responses: []response{{output: `{"id":"x","result":{"type":"ok"}}`}}}
	executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "lassie")

	if err := executor.CloseRunWorkspace(ctx, run); err != nil {
		t.Fatalf("CloseRunWorkspace() unexpected error: %v", err)
	}
	if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != "workspace close w5B" {
		t.Errorf("close args = %+v, want workspace close w5B", runner.calls)
	}

	// No-op when workspace_id is empty.
	run.Metadata = map[string]string{}
	if err := executor.CloseRunWorkspace(ctx, run); err != nil {
		t.Fatalf("CloseRunWorkspace() without workspace_id unexpected error: %v", err)
	}
	if len(runner.calls) != 1 {
		t.Errorf("calls = %d, want 1", len(runner.calls))
	}
}

func TestExecutorCloseTabs(t *testing.T) {
	ctx := context.Background()

	t.Run("CloseStepTab closes the step's pane when close_tabs is enabled", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newCoordinatorRun(t, store)
		run.Metadata["pane_id.implement"] = "w5B:t3"

		projects := coordinatorProjects()
		projects.Defaults.Coordinator.CloseTabs = true
		runner := &fakeRunner{responses: []response{{output: `{}`}}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "lassie")

		if err := executor.CloseStepTab(ctx, run, "implement"); err != nil {
			t.Fatalf("CloseStepTab() unexpected error: %v", err)
		}
		if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != "pane close w5B:t3" {
			t.Errorf("calls = %+v, want pane close w5B:t3", runner.calls)
		}
	})

	t.Run("CloseStepTab does nothing when close_tabs is disabled or pane_id is missing", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newCoordinatorRun(t, store)
		run.Metadata["pane_id.implement"] = "w5B:t3"

		runner := &fakeRunner{}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		if err := executor.CloseStepTab(ctx, run, "implement"); err != nil {
			t.Fatalf("CloseStepTab(disabled) unexpected error: %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls when disabled = %+v, want none", runner.calls)
		}

		projects := coordinatorProjects()
		projects.Defaults.Coordinator.CloseTabs = true
		executor = herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "lassie")
		if err := executor.CloseStepTab(ctx, run, "verify"); err != nil {
			t.Fatalf("CloseStepTab(missing pane) unexpected error: %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls when missing pane = %+v, want none", runner.calls)
		}
	})

	t.Run("RunStepCommand closes pane on exitCode 0 when close_tabs is enabled, not on failure", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newExecutorRun(t, store, nil)
		definition := domain.WorkflowStep{
			ID:   "check",
			Type: domain.StepTypeCommand,
			Run:  "make check",
		}
		projects := coordinatorProjects()
		projects.Defaults.Coordinator.CloseTabs = true

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
			{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 the validation error"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"ok"}}`},
			{output: `{"id":"x","result":{"type":"pane_result"}}`},
			{output: `{"id":"x","result":{"type":"pane_wait_result","matched_line":"LASSIE-EXIT:0","read":{"text":"all checks passed"}}}`},
			{output: `{}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "lassie")

		exitCode, _, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil || exitCode != 0 {
			t.Fatalf("RunStepCommand() = (%d, %v), want (0, nil)", exitCode, err)
		}
		lastCall := runner.calls[len(runner.calls)-1]
		if got := strings.Join(lastCall.args, " "); got != "pane close w5B:p1" {
			t.Errorf("last call = %q, want pane close w5B:p1", got)
		}

		// Non-zero exit code keeps the tab open for debugging.
		failRunner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
			{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 the validation error"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"ok"}}`},
			{output: `{"id":"x","result":{"type":"pane_result"}}`},
			{output: `{"id":"x","result":{"type":"pane_wait_result","matched_line":"LASSIE-EXIT:1","read":{"text":"FAIL"}}}`},
		}}
		failExecutor := herdr.NewExecutor(herdr.NewClient(failRunner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "lassie")
		exitCode, _, err = failExecutor.RunStepCommand(ctx, run, definition)
		if err != nil || exitCode != 1 {
			t.Fatalf("RunStepCommand() = (%d, %v), want (1, nil)", exitCode, err)
		}
		for _, call := range failRunner.calls {
			if strings.Join(call.args, " ") == "pane close w5B:p1" {
				t.Errorf("unexpected pane close on failed command")
			}
		}
	})

}

func TestExecutorStepScript(t *testing.T) {
	ctx := context.Background()

	projectsWithStepScript := func() domain.Config {
		cfg := executorProjects()
		project := cfg.Projects["demo"]
		project.StepScript = "/project/.lassie/step.sh"
		cfg.Projects["demo"] = project
		return cfg
	}

	t.Run("StartStepAgent and coordinator pass role-specific step_script environment", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newExecutorRun(t, store, nil)
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 the validation error"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_list","tabs":[]}}`},
			{output: `{"id":"x","result":{"type":"tab_created","root_pane":{"pane_id":"w5B:p3"}}}`},
			{output: `{"id":"x","result":{"type":"pane_result"}}`},
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"idle"}}}`},
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"idle"}}}`},
		}}
		artifacts := filepath.Join(dir, "artifacts")
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, projectsWithStepScript(), nil, "", "sock", "lassie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.WorkspaceID != "w5B" {
			t.Errorf("session.WorkspaceID = %q, want w5B", session.WorkspaceID)
		}
		tabCall := runner.calls[2].args
		if !containsAll(tabCall, []string{
			"LASSIE_STEP_SCRIPT=/project/.lassie/step.sh",
			"LASSIE_ROLE=worker",
			"LASSIE_STEP_ID=implement",
			"LASSIE_RUN_DIR=/project",
		}) {
			t.Errorf("worker tab create args = %v", tabCall)
		}
	})

	t.Run("uses the run's pinned config snapshot after a live reload", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		initial := executorProjects()
		initial.Defaults.Model = "provider/model-v1"
		initial.Defaults.Thinking = "low"
		source := app.NewConfigSource(initial)

		// Pin run-1 to the initial config before replacing the active config.
		source.Snapshot("run-1")

		updated := executorProjects()
		updated.Defaults.Model = "provider/model-v2"
		updated.Defaults.Thinking = "high"
		source.Replace(updated)

		run := newExecutorRun(t, store, nil)
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 the validation error"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_list","tabs":[]}}`},
			{output: `{"id":"x","result":{"type":"tab_created","root_pane":{"pane_id":"w5B:p3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), initial, nil, "", "sock", "lassie").WithConfigSource(source)

		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		startArgs := runner.calls[3].args
		if !containsAll(startArgs, []string{"--model", "provider/model-v1", "--thinking", "low"}) {
			t.Errorf("agent start args = %v, want pinned model-v1 and low thinking", startArgs)
		}
	})
}

func TestRunStepCommandThroughStepScript(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	cfg := executorProjects()
	project := cfg.Projects["demo"]
	project.StepScript = "/project/.lassie/step.sh"
	cfg.Projects["demo"] = project

	run := newExecutorRun(t, store, nil)
	definition := domain.WorkflowStep{ID: "verify", Type: domain.StepTypeCommand, Run: "echo 'it''s' && make test"}
	runner := &fakeRunner{responses: []response{
		{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 the validation error"}]}}`},
		{output: `{"id":"x","result":{"type":"tab_list","tabs":[{"tab_id":"w5B:t1","number":1}]}}`},
		{output: `{"id":"x","result":{"type":"pane_list","panes":[{"pane_id":"w5B:p1","tab_id":"w5B:t1"}]}}`},
		{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t4"}}}`},
		{output: `{"id":"x","result":{"type":"pane_result"}}`},
		{output: `{"id":"x","result":{"type":"pane_wait_result","matched_line":"LASSIE-EXIT:0","read":{"text":"ok"}}}`},
	}}
	executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), cfg, nil, "", "sock", "lassie")

	if exitCode, _, err := executor.RunStepCommand(ctx, run, definition); err != nil || exitCode != 0 {
		t.Fatalf("RunStepCommand() = (%d, %v), want (0, nil)", exitCode, err)
	}
	if !containsAll(runner.calls[3].args, []string{"LASSIE_STEP_SCRIPT=/project/.lassie/step.sh", "LASSIE_ROLE=worker", "LASSIE_STEP_ID=verify"}) {
		t.Errorf("tab create args = %v, want step_script env vars", runner.calls[3].args)
	}
	args := runner.calls[4].args
	want := `'/project/.lassie/step.sh' /bin/bash -c 'echo '\''it'\'''\''s'\'' && make test'` + "; printf '\nLASSIE-EXIT:%s\n' \"$?\""
	if got := args[len(args)-1]; got != want {
		t.Errorf("submitted command =\n%s\nwant\n%s", got, want)
	}
}
