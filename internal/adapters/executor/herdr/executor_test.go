package herdr_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/Collie/internal/adapters/executor/herdr"
	"github.com/kasappeal/Collie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/Collie/internal/domain"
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

// transcriptResponse builds the canned `agent read` output for an agent that
// declared its outcome in the conversation protocol.
func transcriptResponse(summary, status string) response {
	return response{output: summary + "\nCOLLIE-RESULT: " + status}
}

func TestExecutorExecute(t *testing.T) {
	ctx := context.Background()
	createdSession := []response{
		{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
		{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"collie/demo"},"root_pane":{"pane_id":"w5B:p1"}}}`},
		{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t1"}}}`},
		{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
	}

	t.Run("creates the session, renders the prompt, and reads the result", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, nil)

		runner := &fakeRunner{responses: append(append(append([]response{}, createdSession...),
			promptResponse("done")), transcriptResponse("Fixed the validation by trimming the input.", "succeeded"))}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "Fixed the validation by trimming the input." {
			t.Errorf("outcome = %+v, want the transcript summary", outcome)
		}

		if len(runner.calls) != 6 {
			t.Fatalf("herdr calls = %d, want workspace list, create, tab, agent start, prompt, read", len(runner.calls))
		}
		promptCall := runner.calls[4]
		if !strings.Contains(promptCall.args[3], "Fix the validation error") {
			t.Errorf("prompt text = %q, want the rendered task input", promptCall.args[3])
		}
		if !strings.Contains(promptCall.args[3], "COLLIE-RESULT: succeeded") {
			t.Errorf("prompt text = %q, want the outcome marker protocol", promptCall.args[3])
		}
		if !containsAll(promptCall.args, []string{"--wait", "--until", "done", "idle", "blocked", "unknown"}) {
			t.Errorf("prompt args = %v, want wait with until states", promptCall.args)
		}
		readCall := runner.calls[5]
		if !containsAll(readCall.args, []string{"agent", "read", "--source", "recent-unwrapped", "--lines", "60"}) {
			t.Errorf("read args = %v, want the transcript read", readCall.args)
		}

		stored, err := store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun: %v", err)
		}
		if stored.Metadata["executor"] != "herdr" || stored.Metadata["agent_name"] == "" {
			t.Errorf("metadata = %v, want the persisted session identifiers", stored.Metadata)
		}
		agentName := stored.Metadata["agent_name"]
		if len(agentName) > 32 || !strings.HasPrefix(agentName, "collie-") {
			t.Errorf("agent name = %q, want a Herdr-compatible collie- name within 32 characters", agentName)
		}
	})

	t.Run("reports a blocked agent as needing the user", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, nil)

		runner := &fakeRunner{responses: append(append([]response{}, createdSession...), response{
			output: `{"id":"x","result":{"type":"agent_status","status":"blocked"}}`,
		})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.AgentName == "" {
			t.Fatalf("outcome = %+v, want NeedsUser with an attachable agent", outcome)
		}
		if !strings.Contains(outcome.NeedsUser.Reason, "blocked") {
			t.Errorf("reason = %q, want the blocked state", outcome.NeedsUser.Reason)
		}
	})

	t.Run("reports missing valid results as needing the user", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, nil)

		runner := &fakeRunner{responses: append(append(append([]response{}, createdSession...),
			promptResponse("done")), response{output: "Worked on it, then the turn ended."})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || !strings.Contains(outcome.NeedsUser.Reason, "never declared an outcome") {
			t.Fatalf("outcome = %+v, want NeedsUser for the missing marker", outcome)
		}
	})

	t.Run("sends an outcome-less transcript to the user", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, nil)

		runner := &fakeRunner{responses: append(append(append([]response{}, createdSession...),
			promptResponse("done")), response{output: "I did some work but forgot the marker."})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || !strings.Contains(outcome.NeedsUser.Reason, "never declared an outcome") {
			t.Fatalf("outcome = %+v, want NeedsUser for the missing marker", outcome)
		}
	})

	t.Run("fails the run when the agent reports a failed step", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, nil)

		runner := &fakeRunner{responses: append(append(append([]response{}, createdSession...),
			promptResponse("done")), transcriptResponse("Tests still fail after my change.", "failed"))}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), "", "sock", "collie")

		_, err = executor.Execute(ctx, run, "/worktree")
		if err == nil || !strings.Contains(err.Error(), "Tests still fail") {
			t.Fatalf("Execute() error = %v, want the agent failure", err)
		}
	})

	t.Run("reuses a persisted session without prompting again", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, map[string]string{"agent_name": "collie-run-1"})

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"idle"}}}`},
			transcriptResponse("Recovered work from the persisted session.", "succeeded"),
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "Recovered work from the persisted session." {
			t.Errorf("outcome = %+v, want the recovered summary", outcome)
		}
		if len(runner.calls) != 2 || runner.calls[0].args[1] != "wait" || runner.calls[1].args[1] != "read" {
			t.Errorf("calls = %+v, want one wait and one read without prompting", runner.calls)
		}
	})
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
		Version: 1,
		Projects: map[string]domain.Project{
			"collie": {Name: "collie", Path: "/project"},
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
	{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"collie/demo"},"root_pane":{"pane_id":"w5B:p1"}}}`},
	{err: fmt.Errorf("agent_not_found")},
	{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
}

var replacementCanned = []response{
	{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"collie/demo"}]}}`},
	{output: `{"id":"x","result":{"type":"pane_list","panes":[{"pane_id":"w5B:p1","tab_id":"w5B:t1"}]}}`},
	{err: fmt.Errorf("agent_not_found")},
	{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
}

func promptResponse(state string) response {
	return response{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"` + state + `"}}}`}
}

func TestExecutorCoordinateRun(t *testing.T) {
	ctx := context.Background()

	t.Run("creates the session, persists identifiers, and briefs the coordinator", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), "", "sock", "collie")

		_, err = executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}

		run, err = store.GetTaskRun(ctx, "run-1")
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if run.Metadata["role"] != "coordinator" || run.Metadata["agent_name"] != "collie-run1" {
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
			!strings.Contains(promptCall.args[3], "engineering coordinator") {
			t.Errorf("briefing = %.120q, want protocol and persona", promptCall.args[3])
		}
		if !strings.Contains(promptCall.args[3], "COLLIE_BIN") {
			t.Errorf("briefing must reference the collie binary variable")
		}
	})

	t.Run("returns the settled outcome from the ledger", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), "", "sock", "collie")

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
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(append(append([]response{}, coordinatorSessionCanned...),
			response{err: errors.New("herdr died")}), replacementCanned...)}
		runner.responses = append(runner.responses, promptResponse("done"))
		runner.onCall = func(index int, args []string) {
			if index == 9 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "replacement finished it")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), "", "sock", "collie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.Steps[0].Summary != "replacement finished it" {
			t.Errorf("outcome = %+v, want the replacement's settled steps", outcome)
		}

		replacementAgent := runner.calls[8]
		if replacementAgent.args[2] != "collie-run1-a1" {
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

	t.Run("waits for the user past the replacement budget", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(append(append([]response{}, coordinatorSessionCanned...),
			response{err: errors.New("herdr died")}), replacementCanned...)}
		runner.responses = append(runner.responses, response{err: errors.New("herdr died again")})
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), "", "sock", "collie")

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
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(append([]response{}, coordinatorSessionCanned...), promptResponse("blocked"))}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), "", "sock", "collie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.Door != "agent" {
			t.Fatalf("outcome = %+v, want NeedsUser through the agent door", outcome)
		}
	})
}

func TestExecutorStepAgentPorts(t *testing.T) {
	ctx := context.Background()

	t.Run("StartStepAgent spawns a per-step session", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"

		// Step workers always get their own tab: workspace find, root pane
		// lookup, tab create, agent start.
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"collie/demo"}]}}`},
			{output: `{"id":"x","result":{"type":"pane_list","panes":[{"pane_id":"w5B:p1","tab_id":"w5B:t1"},{"pane_id":"w5B:p2","tab_id":"w5B:t2"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), "", "sock", "collie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "collie-run1-implement" || session.WorkspaceID != "w5B" {
			t.Errorf("session = %+v, want the per-step agent in the found workspace", session)
		}
		tabCall := runner.calls[2]
		if !containsAll(tabCall.args, []string{"COLLIE_STEP_ID=implement"}) {
			t.Errorf("tab env = %v, want the step identifier", tabCall.args)
		}
	})

	t.Run("Deliver submits without waiting", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"working"}}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), "", "sock", "collie")

		if err := executor.Deliver(ctx, "collie-agent", "The user answered: B"); err != nil {
			t.Fatalf("Deliver() unexpected error: %v", err)
		}
		call := runner.calls[0]
		if containsAll(call.args, []string{"--wait"}) {
			t.Errorf("submit args = %v, want no --wait", call.args)
		}
		if call.args[2] != "collie-agent" || call.args[3] != "The user answered: B" {
			t.Errorf("submit args = %v, want the target and message", call.args)
		}
	})

	t.Run("WaitStep waits on the step's persisted agent", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name.implement"] = "collie-step"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "e1", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"done"}}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), "", "sock", "collie")

		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep() unexpected error: %v", err)
		}
		if state != "done" {
			t.Errorf("state = %q, want done", state)
		}
		if !containsAll(runner.calls[0].args, []string{"agent", "wait", "collie-step", "--until", "done"}) {
			t.Errorf("wait args = %v, want the wait command", runner.calls[0].args)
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

func TestReadTranscriptResult(t *testing.T) {
	tests := []struct {
		name       string
		transcript string
		wantOK     bool
		wantStatus string
		wantSum    string
	}{
		{
			name:       "marker at the end with a summary above",
			transcript: "I trimmed the input validation.\nCOLLIE-RESULT: succeeded",
			wantOK:     true, wantStatus: "succeeded", wantSum: "I trimmed the input validation.",
		},
		{
			name:       "the last marker wins",
			transcript: "COLLIE-RESULT: failed\nI fixed it anyway.\nCOLLIE-RESULT: succeeded",
			wantOK:     true, wantStatus: "succeeded", wantSum: "I fixed it anyway.",
		},
		{
			name:       "unknown status values reach the caller",
			transcript: "Hmm.\nCOLLIE-RESULT: mostly-done",
			wantOK:     true, wantStatus: "mostly-done", wantSum: "Hmm.",
		},
		{
			// A mid-line mention is not a marker; it is part of the story.
			name:       "mid-line mentions do not count as markers",
			transcript: "The protocol says print COLLIE-RESULT: succeeded.\nWork done.\nCOLLIE-RESULT: failed",
			wantOK:     true, wantStatus: "failed",
			wantSum: "The protocol says print COLLIE-RESULT: succeeded.\nWork done.",
		},
		{
			name:       "no marker at all",
			transcript: "Worked on it, then the turn ended.",
			wantOK:     false,
		},
		{
			name:       "empty transcript",
			transcript: "",
			wantOK:     false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, ok := herdr.ReadTranscriptResult(test.transcript)
			if ok != test.wantOK {
				t.Fatalf("ok = %v, want %v", ok, test.wantOK)
			}
			if ok {
				if result.Status != test.wantStatus {
					t.Errorf("status = %q, want %q", result.Status, test.wantStatus)
				}
				if result.Summary != test.wantSum {
					t.Errorf("summary = %q, want %q", result.Summary, test.wantSum)
				}
			}
		})
	}
}
