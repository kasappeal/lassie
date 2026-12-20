package herdrcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type response struct {
	output string
	err    error
}

type call struct {
	args []string
}

type fakeRunner struct {
	calls     []call
	responses []response
	onCall    func(callIndex int, args []string)
}

func (r *fakeRunner) Output(ctx context.Context, args ...string) (string, error) {
	index := len(r.calls)
	r.calls = append(r.calls, call{args: args})
	if r.onCall != nil {
		r.onCall(index, args)
	}
	if len(r.responses) == 0 {
		return "", fmt.Errorf("unexpected hc call: hc %s", strings.Join(args, " "))
	}
	next := r.responses[0]
	r.responses = r.responses[1:]
	return next.output, next.err
}

func newStore(t *testing.T) *sqlite.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func executorProjects() domain.Config {
	return domain.Config{
		Version: 1,
		Harnesses: map[string]domain.HarnessProfile{
			"pi":     {Type: "pi"},
			"claude": {Type: "claude"},
		},
		Defaults: domain.Defaults{Harness: "pi"},
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
			"demo":   {Name: "demo", Path: "/project"},
		},
	}
}

func coordinatorProjects() domain.Config {
	config := executorProjects()
	config.Projects = map[string]domain.Project{
		"demo": {Name: "demo", Path: "/project"},
	}
	config.Defaults.Coordinator.Harness = "pi"
	config.Defaults.Coordinator.MaxDeaths = 1
	return config
}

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

func mustRun(t *testing.T, store *sqlite.Store, runID string) domain.TaskRun {
	t.Helper()
	run, err := store.GetTaskRun(context.Background(), runID)
	if err != nil {
		t.Fatalf("GetTaskRun(%q): %v", runID, err)
	}
	return run
}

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

func runResponse(name string) response {
	return response{output: `{"address":"t1","name":"` + name + `","state":"live","status":"idle","turn":0,"exit_code":0,"reason":"","cwd":"/project","agent":"pi"}`}
}

func terminalResponse(name string, reported bool) response {
	reportedText := "false"
	if reported {
		reportedText = "true"
	}
	status := "null"
	if reported {
		status = `{"state":"idle"}`
	}
	return response{output: `{"address":"t1","name":"` + name + `","state":"live","status":` + status + `,"reported":` + reportedText + `}`}
}

func waitStatus(status string) response {
	return response{output: `{"ended":true,"reason":"status","status":"` + status + `","turn":1}`}
}

func waitExit(code int) response {
	return response{output: fmt.Sprintf(`{"ended":true,"reason":"exit","exit_code":%d,"turn":1}`, code)}
}

func sendWaitResponse(wait string) response {
	return response{output: `{"turn":1,"started":true,"status":"working","wait":` + wait + `}`}
}

func eventNames(events []domain.Event) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, event.Type)
	}
	return names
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

func TestExecutorCoordinateRun(t *testing.T) {
	ctx := context.Background()

	t.Run("spawns the coordinator terminal directly and briefs protocol, facts, and persona", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, args []string) {
			if index == 2 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "did the thing" {
			t.Errorf("outcome = %+v, want the ledger's settled steps", outcome)
		}
		if len(runner.calls) != 3 {
			t.Fatalf("hc calls = %d, want spawn, readiness get, send --wait", len(runner.calls))
		}
		wantSpawn := "run --bg --name lassie-run1 --cwd /project --label lassie-run=run-1 -- " +
			"/usr/bin/env PI_PROGRAM_STATUS=1 LASSIE_RUN_ID=run-1 LASSIE_SOCKET=sock LASSIE_BIN=lassie LASSIE_ROLE=coordinator " + harnessProgram("pi")
		if got := strings.Join(runner.calls[0].args, " "); got != wantSpawn {
			t.Errorf("spawn args = %q, want %q", got, wantSpawn)
		}
		if got := strings.Join(runner.calls[1].args, " "); got != "get lassie-run1" {
			t.Errorf("readiness args = %q, want get lassie-run1", got)
		}
		sendArgs := runner.calls[2].args
		if sendArgs[0] != "send" || sendArgs[1] != "lassie-run1" || sendArgs[3] != "--wait" || sendArgs[4] != "--timeout" || sendArgs[5] != "60" {
			t.Errorf("send args = %v, want send --wait --timeout 60", sendArgs)
		}
		run = mustRun(t, store, "run-1")
		briefing := sendArgs[2]
		for _, want := range []string{"## Protocol", "none selected yet", "Workflow catalog:", "lassie coordinator select-workflow", "workflows coordinator"} {
			if !strings.Contains(briefing, want) {
				t.Errorf("briefing missing %q:\n%.400s", want, briefing)
			}
		}
		if run.Metadata["executor"] != "herdr-core" || run.Metadata["agent_name"] != "lassie-run1" {
			t.Errorf("metadata = %v, want executor herdr-core and coordinator agent_name", run.Metadata)
		}
		if _, ok := run.Metadata["workspace_id"]; ok {
			t.Errorf("metadata = %v, want no workspace_id under flat herdr-core terminals", run.Metadata)
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		if !strings.Contains(fmt.Sprint(eventNames(events)), "execution_started") {
			t.Errorf("events = %v, want execution_started", eventNames(events))
		}
	})

	t.Run("preselected workflow briefing states the workflow is fixed", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "ok-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Do this: {{ task.input }}"},
		}}
		run.Steps = []domain.StepRun{{ID: "step-1", RunID: run.ID, StepID: "implement", Status: domain.StepPending}}
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "save", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save run: %v", err)
		}

		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, args []string) {
			if index == 2 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did it")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		briefing := runner.calls[2].args[2]
		if !strings.Contains(briefing, "selected by the user") || !strings.Contains(briefing, "select-workflow (it is rejected)") {
			t.Errorf("briefing = %.300q, want fixed-workflow wording", briefing)
		}
		if strings.Contains(briefing, "Workflow catalog:") {
			t.Errorf("briefing = %.300q, want no catalog for a preselected workflow", briefing)
		}
	})

	t.Run("lists the run's artifacts with absolute paths", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		data, _ := json.Marshal(app.ArtifactAddedEvent{Artifacts: []app.Artifact{
			{ID: "a1", Origin: app.ArtifactOriginTask, Name: "bug.png", Path: "files/task/bug.png", Size: 7, ContentType: "image/png"},
		}})
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "artifact", TaskRunID: run.ID, Type: "artifact_added", Data: data}); err != nil {
			t.Fatalf("save artifact event: %v", err)
		}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, args []string) {
			if index == 2 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did it")
			}
		}
		artifacts := filepath.Join(t.TempDir(), "artifacts")
		executor := NewExecutor(NewClient(runner), store, artifacts, coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		briefing := runner.calls[2].args[2]
		want := "- bug.png (attached by the user to the task, image/png, 7 bytes): " + filepath.Join(artifacts, "run-1", "files/task/bug.png")
		if !strings.Contains(briefing, want) {
			t.Errorf("briefing = %q, want the artifact line %q", briefing, want)
		}
	})

	t.Run("spawns through a step script and sends the env-prefixed launch line", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		projects := coordinatorProjects()
		project := projects.Projects["demo"]
		project.StepScript = "/project/.lassie/step.sh"
		projects.Projects["demo"] = project

		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			{output: `{"turn":1,"started":true,"status":"working"}`},
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, args []string) {
			if index == 3 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did it")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), projects, testCatalog(), "", "sock", "lassie")
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(runner.calls) != 4 {
			t.Fatalf("calls = %d, want spawn shell, launch send, readiness get, briefing send", len(runner.calls))
		}
		wantShell := "run --bg --name lassie-run1 --cwd /project --label lassie-run=run-1"
		if got := strings.Join(runner.calls[0].args, " "); got != wantShell {
			t.Errorf("shell spawn args = %q, want %q", got, wantShell)
		}
		launch := runner.calls[1].args
		if launch[0] != "send" || launch[1] != "lassie-run1" {
			t.Fatalf("launch args = %v, want send to terminal", launch)
		}
		line := launch[2]
		wantFragments := []string{
			"PI_PROGRAM_STATUS=1",
			"LASSIE_RUN_ID='run-1'",
			"LASSIE_SOCKET='sock'",
			"LASSIE_BIN='lassie'",
			"LASSIE_ROLE='coordinator'",
			"LASSIE_PROJECT='demo'",
			"LASSIE_PROJECT_PATH='/project'",
			"LASSIE_RUN_DIR='/project'",
			"LASSIE_STEP_SCRIPT='/project/.lassie/step.sh'",
			shellQuote("/project/.lassie/step.sh"),
			shellQuote(harnessProgram("pi")),
		}
		for _, want := range wantFragments {
			if !strings.Contains(line, want) {
				t.Errorf("launch line missing %q:\n%s", want, line)
			}
		}
		if strings.Contains(line, "LASSIE_STEP_ID=") {
			t.Errorf("coordinator launch line = %q, want no LASSIE_STEP_ID", line)
		}
	})

	t.Run("reports a blocked coordinator through the agent door", func(t *testing.T) {
		store := newStore(t)
		newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"blocked"}`),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.Door != "agent" {
			t.Fatalf("outcome = %+v, want NeedsUser through the agent door", outcome)
		}
	})

	t.Run("exit counts as a death and replaces the coordinator with a handoff briefing", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"exit","exit_code":1,"turn":1}`),
			runResponse("lassie-run1-a1"),
			terminalResponse("lassie-run1-a1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, args []string) {
			if index == 5 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "replacement finished it")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.Steps[0].Summary != "replacement finished it" {
			t.Errorf("outcome = %+v, want replacement's settled step", outcome)
		}
		if !containsAll(runner.calls[3].args, []string{"--name", "lassie-run1-a1"}) {
			t.Errorf("replacement spawn = %v, want attempt-suffixed terminal name", runner.calls[3].args)
		}
		if !strings.Contains(runner.calls[5].args[2], "## Handoff") {
			t.Errorf("replacement briefing = %.300q, want handoff note", runner.calls[5].args[2])
		}
		got := mustRun(t, store, "run-1")
		if got.Metadata["agent_name"] != "lassie-run1-a1" {
			t.Errorf("agent_name = %q, want replacement", got.Metadata["agent_name"])
		}
		events, err := store.TaskRunEvents(ctx, "run-1")
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		if !strings.Contains(fmt.Sprint(eventNames(events)), "coordinator_replaced") {
			t.Errorf("events = %v, want coordinator_replaced", eventNames(events))
		}
	})

	t.Run("send errors count as deaths and past max_deaths waits through the manager door", func(t *testing.T) {
		store := newStore(t)
		newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			{err: errors.New("hc send: blocked: target is blocked")},
			runResponse("lassie-run1-a1"),
			terminalResponse("lassie-run1-a1", true),
			{err: errors.New("hc send: finished: target finished")},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.Door != "manager" {
			t.Fatalf("outcome = %+v, want NeedsUser through the manager door", outcome)
		}
		if !strings.Contains(outcome.NeedsUser.Reason, "ended 2 times") {
			t.Errorf("reason = %q, want death count", outcome.NeedsUser.Reason)
		}
	})

	t.Run("observes the persisted coordinator without prompting it again", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name"] = "lassie-existing"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "save", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save run: %v", err)
		}
		runner := &fakeRunner{responses: []response{
			waitStatus("done"),
		}}
		runner.onCall = func(index int, args []string) {
			if index == 0 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "resumed")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(runner.calls) != 1 {
			t.Fatalf("calls = %v, want only one wait on the persisted coordinator", runner.calls)
		}
		if runner.calls[0].args[0] != "wait" || runner.calls[0].args[1] != "lassie-existing" {
			t.Errorf("call = %v, want wait on the persisted coordinator", runner.calls[0].args)
		}
	})

	t.Run("continues the replacement attempt sequence after a restart", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name"] = "lassie-run1-a1"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "save", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save run: %v", err)
		}
		runner := &fakeRunner{responses: []response{
			waitStatus("done"),
			runResponse("lassie-run1-a2"),
			terminalResponse("lassie-run1-a2", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, args []string) {
			if index == 3 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "replacement finished")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "replacement finished" {
			t.Errorf("outcome = %+v, want the replacement's settled step", outcome)
		}
		if !containsAll(runner.calls[1].args, []string{"run", "--bg", "--name", "lassie-run1-a2"}) {
			t.Errorf("replacement spawn = %v, want the next attempt name", runner.calls[1].args)
		}
		if !strings.Contains(runner.calls[3].args[2], "## Handoff") {
			t.Errorf("replacement briefing = %.300q, want handoff note", runner.calls[3].args[2])
		}
		if got := mustRun(t, store, "run-1"); got.Metadata["agent_name"] != "lassie-run1-a2" {
			t.Errorf("agent_name = %q, want lassie-run1-a2", got.Metadata["agent_name"])
		}
	})
}

func TestSettleStateMapping(t *testing.T) {
	tests := []struct {
		name   string
		result WaitResult
		want   string
	}{
		{name: "done", result: WaitResult{Ended: true, Reason: "status", Status: "done"}, want: "done"},
		{name: "idle", result: WaitResult{Ended: true, Reason: "status", Status: "idle"}, want: "idle"},
		{name: "blocked", result: WaitResult{Ended: true, Reason: "status", Status: "blocked"}, want: "blocked"},
		{name: "error status is unknown", result: WaitResult{Ended: true, Reason: "status", Status: "error"}, want: "unknown"},
		{name: "other status is unknown", result: WaitResult{Ended: true, Reason: "status", Status: "working"}, want: "unknown"},
		{name: "exit is unknown", result: WaitResult{Ended: true, Reason: "exit", ExitCode: 3}, want: "unknown"},
		{name: "timeout check-in is never a state", result: WaitResult{Ended: false, Reason: "timeout"}, want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := settleState(tc.result); got != tc.want {
				t.Errorf("settleState(%+v) = %q, want %q", tc.result, got, tc.want)
			}
		})
	}
}

func TestStartStepAgent(t *testing.T) {
	ctx := context.Background()

	t.Run("direct spawn sets name, label, env, and step settings", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Harness: "tuned"},
		}}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", true),
		}}
		tuned := coordinatorProjects()
		tuned.Harnesses["tuned"] = domain.HarnessProfile{Type: "pi", Model: "demo/model", Thinking: "high"}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), tuned, testCatalog(), "", "sock", "lassie")
		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "lassie-run1-implement" || session.WorkspaceID != "" || session.PaneID != "lassie-run1-implement" {
			t.Errorf("session = %+v, want flat terminal name with empty workspace", session)
		}
		wantSpawn := "run --bg --name lassie-run1-implement --cwd /project --label lassie-run=run-1 -- " +
			"/usr/bin/env PI_PROGRAM_STATUS=1 LASSIE_RUN_ID=run-1 LASSIE_ROLE=worker LASSIE_STEP_ID=implement " +
			harnessProgram("pi") + " --model demo/model --thinking high"
		if got := strings.Join(runner.calls[0].args, " "); got != wantSpawn {
			t.Errorf("spawn args = %q, want %q", got, wantSpawn)
		}
		if strings.Contains(strings.Join(runner.calls[0].args, " "), "LASSIE_SOCKET") || strings.Contains(strings.Join(runner.calls[0].args, " "), "LASSIE_BIN") {
			t.Errorf("worker spawn args = %v, want no coordinator-only socket/bin", runner.calls[0].args)
		}
	})

	t.Run("an unknown profile is refused before spawning", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Harness: "nope"},
		}}
		runner := &fakeRunner{}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err == nil || !strings.Contains(err.Error(), `unknown harness profile "nope"`) {
			t.Fatalf("StartStepAgent() error = %v, want the unknown profile refused", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls = %v, want nothing launched", runner.calls)
		}
	})

	t.Run("a harness without an adapter is refused, not replaced by pi", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Harness: "codex"},
		}}
		runner := &fakeRunner{}
		noAdapter := coordinatorProjects()
		noAdapter.Harnesses["codex"] = domain.HarnessProfile{Type: "codex"}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), noAdapter, testCatalog(), "", "sock", "lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err == nil || !strings.Contains(err.Error(), `harness "codex"`) {
			t.Fatalf("StartStepAgent() error = %v, want the codex harness refused", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls = %v, want nothing launched", runner.calls)
		}
	})

	t.Run("claude launches the claude program with its own flags", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Harness: "claude-opus"},
		}}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", true),
		}}
		opus := coordinatorProjects()
		opus.Harnesses["claude-opus"] = domain.HarnessProfile{Type: "claude", Model: "opus", Thinking: "high"}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), opus, testCatalog(), "", "sock", "lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if got := strings.Join(runner.calls[0].args, " "); !strings.HasSuffix(got, harnessProgram("claude")+" --model opus --effort high") {
			t.Errorf("spawn args = %q, want the claude program with --model and --effort", got)
		}
	})

	t.Run("claude through a step script types the claude program", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Harness: "claude"},
		}}
		projects := coordinatorProjects()
		project := projects.Projects["demo"]
		project.StepScript = "/project/.lassie/step.sh"
		projects.Projects["demo"] = project
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			{output: `{"turn":1,"started":true,"status":"working"}`},
			terminalResponse("lassie-run1-implement", true),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), projects, testCatalog(), "", "sock", "lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if line := runner.calls[1].args[2]; !strings.HasSuffix(line, shellQuote("/project/.lassie/step.sh")+" "+shellQuote(harnessProgram("claude"))) {
			t.Errorf("launch line = %q, want the script then the claude program", line)
		}
	})

	t.Run("a folder trust prompt fails the start with a clear error", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Harness: "claude"},
		}}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			{output: `{"address":"t1","name":"lassie-run1-implement","state":"live","status":{"app":"claude-code","kind":"permission","msg":"trust this folder","state":"blocked"},"reported":true,"turn":0}`},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		_, err := executor.StartStepAgent(ctx, run, "implement")
		if err == nil || !strings.Contains(err.Error(), "trust this folder") {
			t.Fatalf("StartStepAgent() error = %v, want the trust prompt named", err)
		}
		for _, call := range runner.calls {
			if call.args[0] == "send" || call.args[0] == "keys" {
				t.Errorf("call %v answered the prompt; Lassie must not", call.args)
			}
		}
	})

	t.Run("profile args follow the launch flags", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent},
		}}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", true),
		}}
		projects := coordinatorProjects()
		projects.Harnesses["worker"] = domain.HarnessProfile{Type: "pi", Thinking: "high", Args: []string{"--worker"}}
		projects.Harnesses["coord"] = domain.HarnessProfile{Type: "pi", Args: []string{"--coordinator"}}
		projects.Defaults.Harness = "worker"
		projects.Defaults.Coordinator.Harness = "coord"
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), projects, testCatalog(), "", "sock", "lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if got := strings.Join(runner.calls[0].args, " "); !strings.HasSuffix(got, harnessProgram("pi")+" --thinking high --worker") {
			t.Errorf("spawn args = %q, want the profile's args after the launch flags", got)
		}
		_, args, err := executor.coordinatorLaunchArgs(run)
		if err != nil {
			t.Fatalf("coordinatorLaunchArgs() unexpected error: %v", err)
		}
		if got := strings.Join(args, " "); got != "--coordinator" {
			t.Errorf("coordinator launch args = %q, want only the coordinator defaults' params", got)
		}
	})

	t.Run("rewound attempts suffix the terminal name", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Steps = []domain.StepRun{{ID: "step-1", RunID: run.ID, StepID: "implement", Status: domain.StepRunning, Attempts: 2}}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement-a2"),
			terminalResponse("lassie-run1-implement-a2", true),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "lassie-run1-implement-a2" {
			t.Errorf("session = %+v, want attempt-suffixed name", session)
		}
	})

	t.Run("step script spawns a shell then sends one env-prefixed line", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent},
		}}
		projects := coordinatorProjects()
		project := projects.Projects["demo"]
		project.StepScript = "/project/.lassie/step.sh"
		projects.Projects["demo"] = project
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			{output: `{"turn":1,"started":true,"status":"working"}`},
			terminalResponse("lassie-run1-implement", true),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), projects, testCatalog(), "", "sock", "lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if len(runner.calls) != 3 {
			t.Fatalf("calls = %d, want shell spawn, launch send, readiness get", len(runner.calls))
		}
		wantShell := "run --bg --name lassie-run1-implement --cwd /project --label lassie-run=run-1"
		if got := strings.Join(runner.calls[0].args, " "); got != wantShell {
			t.Errorf("shell spawn args = %q, want %q", got, wantShell)
		}
		line := runner.calls[1].args[2]
		for _, want := range []string{
			"PI_PROGRAM_STATUS=1",
			"LASSIE_RUN_ID='run-1'",
			"LASSIE_ROLE='worker'",
			"LASSIE_STEP_ID='implement'",
			"LASSIE_PROJECT='demo'",
			"LASSIE_PROJECT_PATH='/project'",
			"LASSIE_RUN_DIR='/project'",
			"LASSIE_STEP_SCRIPT='/project/.lassie/step.sh'",
			shellQuote("/project/.lassie/step.sh"),
			shellQuote(harnessProgram("pi")),
		} {
			if !strings.Contains(line, want) {
				t.Errorf("launch line missing %q:\n%s", want, line)
			}
		}
		if strings.Contains(line, "LASSIE_SOCKET") || strings.Contains(line, "LASSIE_BIN") {
			t.Errorf("worker line = %q, want no coordinator-only socket/bin", line)
		}
	})

	t.Run("polls hc get until the agent reports readiness", func(t *testing.T) {
		if agentStartTimeout != 60*time.Second {
			t.Errorf("agentStartTimeout = %s, want 60s readiness bound", agentStartTimeout)
		}
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", false),
			terminalResponse("lassie-run1-implement", true),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if len(runner.calls) != 3 {
			t.Fatalf("calls = %d, want spawn then two readiness gets", len(runner.calls))
		}
		for _, index := range []int{1, 2} {
			if got := strings.Join(runner.calls[index].args, " "); got != "get lassie-run1-implement" {
				t.Errorf("call %d = %q, want readiness get", index, got)
			}
		}
	})

	t.Run("fails fast on a hard readiness error", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			{err: errors.New("hc get lassie-run1-implement: spawn_failed: terminal could not start")},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		_, err := executor.StartStepAgent(ctx, run, "implement")
		if err == nil || !strings.Contains(err.Error(), "spawn_failed") {
			t.Fatalf("StartStepAgent() error = %v, want the spawn_failed cause", err)
		}
		if len(runner.calls) != 2 {
			t.Errorf("calls = %d, want spawn then one readiness get", len(runner.calls))
		}
	})

	t.Run("readiness probe stops when the caller cancels", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
		}}
		runner.responses = append(runner.responses, response{output: terminalResponse("lassie-run1-implement", false).output})
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		probeCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
		defer cancel()
		_, err := executor.StartStepAgent(probeCtx, run, "implement")
		if err == nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("StartStepAgent() error = %v, want context deadline while polling", err)
		}
	})

	t.Run("rejects an unusable thinking level before spawning", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Harness: "bad"},
		}}
		runner := &fakeRunner{}
		badProjects := coordinatorProjects()
		badProjects.Harnesses["bad"] = domain.HarnessProfile{Type: "pi", Thinking: "aggressive"}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), badProjects, testCatalog(), "", "sock", "lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err == nil || !strings.Contains(err.Error(), "implement") || !strings.Contains(err.Error(), "aggressive") {
			t.Fatalf("StartStepAgent() error = %v, want step and rejected level", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls = %+v, want none", runner.calls)
		}
	})
}

func TestRunStepCommand(t *testing.T) {
	ctx := context.Background()

	t.Run("runs bash as the terminal program and takes exit_code from WaitResult", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Task.Input = "fix it"
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "echo {{ task.input }}"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-check"),
			{output: `{"ended":false,"reason":"timeout"}`},
			waitExit(3),
			{output: "FAIL\tpkg/a\nok\tpkg/b\nmake failed"},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 3 {
			t.Errorf("exitCode = %d, want 3 from WaitResult", exitCode)
		}
		if !strings.Contains(summary, "FAIL\tpkg/a") || !strings.Contains(summary, "make failed") {
			t.Errorf("summary = %q, want command output summary", summary)
		}
		wantRun := "run --bg --name lassie-run1-check --cwd /project --label lassie-run=run-1 -- /bin/bash -c echo fix it"
		if got := strings.Join(runner.calls[0].args, " "); got != wantRun {
			t.Errorf("run args = %q, want %q", got, wantRun)
		}
		if strings.Contains(strings.Join(runner.calls[0].args, " "), "LASSIE-EXIT") {
			t.Errorf("run args = %v, want no exit sentinel", runner.calls[0].args)
		}
		for _, index := range []int{1, 2} {
			if got := strings.Join(runner.calls[index].args, " "); got != "wait lassie-run1-check --timeout 60" {
				t.Errorf("wait call %d = %q, want 60s chunk", index, got)
			}
		}
		if got := strings.Join(runner.calls[3].args, " "); got != "read lassie-run1-check --lines 100" {
			t.Errorf("read args = %q, want 100 lines", got)
		}
		for _, call := range runner.calls {
			if len(call.args) > 0 && (call.args[0] == "kill" || call.args[0] == "rm") {
				t.Errorf("unexpected terminal close: %v", call.args)
			}
		}
	})

	t.Run("step script receives /bin/bash -c and its exit code is the step's", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		projects := coordinatorProjects()
		project := projects.Projects["demo"]
		project.StepScript = "/project/.lassie/step.sh"
		projects.Projects["demo"] = project
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "make check"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-check"),
			waitExit(0),
			{output: "ok"},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), projects, nil, "", "sock", "lassie")
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 0 || summary != "ok" {
			t.Errorf("RunStepCommand() = (%d, %q), want (0, ok)", exitCode, summary)
		}
		wantRun := "run --bg --name lassie-run1-check --cwd /project --label lassie-run=run-1 -- /project/.lassie/step.sh /bin/bash -c make check"
		if got := strings.Join(runner.calls[0].args, " "); got != wantRun {
			t.Errorf("run args = %q, want %q", got, wantRun)
		}
	})

	t.Run("a signal-killed command fails instead of reporting success", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "sleep 10"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-check"),
			{output: `{"ended":true,"reason":"exit","exit_code":null,"signal":9,"turn":1}`},
			{output: "terminated"},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 137 || summary != "terminated" {
			t.Errorf("RunStepCommand() = (%d, %q), want (137, terminated)", exitCode, summary)
		}
	})

	t.Run("empty output still produces a summary", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "true"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-check"),
			waitExit(0),
			{output: ""},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 0 || summary != "command exited 0 with no output" {
			t.Errorf("RunStepCommand() = (%d, %q), want fallback summary", exitCode, summary)
		}
	})
}

func TestDeliverWaitStepAndOutput(t *testing.T) {
	ctx := context.Background()

	t.Run("Deliver sends without waiting or forcing", func(t *testing.T) {
		store := newStore(t)
		runner := &fakeRunner{responses: []response{
			{output: `{"turn":2,"started":true,"status":"working"}`},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		if err := executor.Deliver(ctx, "lassie-agent", "The user answered: B"); err != nil {
			t.Fatalf("Deliver() unexpected error: %v", err)
		}
		got := strings.Join(runner.calls[0].args, " ")
		if got != "send lassie-agent The user answered: B" {
			t.Errorf("args = %q, want send without --wait or --force", got)
		}
	})

	t.Run("WaitStep loops check-ins on the step's persisted agent", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name.implement"] = "lassie-step"
		runner := &fakeRunner{responses: []response{
			{output: `{"ended":false,"reason":"timeout"}`},
			waitStatus("done"),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep() unexpected error: %v", err)
		}
		if state != "done" {
			t.Errorf("state = %q, want done", state)
		}
		if len(runner.calls) != 2 {
			t.Fatalf("calls = %d, want timeout check-in then done", len(runner.calls))
		}
		for _, index := range []int{0, 1} {
			if got := strings.Join(runner.calls[index].args, " "); got != "wait lassie-step --timeout 60" {
				t.Errorf("call %d = %q, want wait on step terminal", index, got)
			}
		}
	})

	t.Run("WaitStep maps exit to unknown and requires metadata", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name.implement"] = "lassie-step"
		runner := &fakeRunner{responses: []response{waitExit(1)}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep() unexpected error: %v", err)
		}
		if state != "unknown" {
			t.Errorf("state = %q, want unknown for exit", state)
		}
		if _, err := executor.WaitStep(ctx, run, "missing"); err == nil {
			t.Fatal("WaitStep() error = nil, want missing session error")
		}
	})

	t.Run("StepOutput reads trailing-trimmed text via agent_name metadata", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name.proof"] = "lassie-proof"
		runner := &fakeRunner{responses: []response{{output: "Bundle: .lassie/proof\nVERDICT: PROVEN\n\n"}}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		output, err := executor.StepOutput(ctx, run, "proof")
		if err != nil {
			t.Fatalf("StepOutput() unexpected error: %v", err)
		}
		if output != "Bundle: .lassie/proof\nVERDICT: PROVEN" {
			t.Errorf("output = %q, want trailing-trimmed text", output)
		}
		if got := strings.Join(runner.calls[0].args, " "); got != "read lassie-proof --lines 200" {
			t.Errorf("read args = %q, want read with step output lines", got)
		}
	})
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
		got := CommandSummary(longOutput(), 1)
		if !strings.Contains(got, "FAIL\tgithub.com/kasappeal/lassie/cmd/lassie") {
			t.Errorf("summary dropped the failing package: %q", got)
		}
		if !strings.HasSuffix(got, "make: *** [Makefile:7: integration-tests] Error 1") {
			t.Errorf("summary dropped the tail: %q", got)
		}
	})

	t.Run("a success keeps only the tail", func(t *testing.T) {
		got := CommandSummary(longOutput(), 0)
		if strings.Contains(got, "FAIL") {
			t.Errorf("summary kept FAIL on success: %q", got)
		}
	})

	t.Run("a long failure summary stays within the byte cap", func(t *testing.T) {
		var lines []string
		for i := 0; i < 50; i++ {
			lines = append(lines, fmt.Sprintf("FAIL line %02d %s", i, strings.Repeat("x", 80)))
		}
		got := CommandSummary(strings.Join(lines, "\n"), 1)
		if len(got) > summaryMaxBytes*2+1 {
			t.Errorf("summary length = %d, want bounded", len(got))
		}
	})

	t.Run("a short failure is unchanged", func(t *testing.T) {
		const output = "panic: boom"
		if got := CommandSummary(output, 2); got != output {
			t.Errorf("summary = %q, want %q", got, output)
		}
	})
}

func TestNameHelpers(t *testing.T) {
	if got := coordinatorAgentName("01a28ddb-ba28-7282-844d-52fbe387f4d6", 0); got != "lassie-01a28ddbba287282844d52" {
		t.Errorf("coordinator name = %q", got)
	}
	if got := coordinatorAgentName("run-1", 1); got != "lassie-run1-a1" {
		t.Errorf("replacement name = %q, want lassie-run1-a1", got)
	}
	if got := stepAgentName("run-1", "adversarial_review", 1); got != "lassie-run1-adversarial-revie-a1" {
		t.Errorf("step name = %q, want the 32-char budget suffix", got)
	}
	if len(stepAgentName("01a28ddb-ba28-7282-844d-52fbe387f4d6", "implement", 3)) > 32 {
		t.Errorf("step name over 32 chars: %q", stepAgentName("01a28ddb-ba28-7282-844d-52fbe387f4d6", "implement", 3))
	}
}

var _ app.RunExecutor = Executor{}

func TestExecutorAttachCommand(t *testing.T) {
	executor := NewExecutor(NewClient(&fakeRunner{}), nil, "", domain.Config{}, nil, "", "", "")
	got, err := executor.AttachCommand("lassie-run1-build")
	if err != nil || strings.Join(got, " ") != "hc attach lassie-run1-build" {
		t.Errorf("AttachCommand() = %v, %v, want hc attach", got, err)
	}
}
