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
	"github.com/kasappeal/Collie/internal/app"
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

// transcriptResponse builds the canned `agent read` output: the agent's own
// words, as the terminal would carry them.
func transcriptResponse(summary string) response {
	return response{output: summary}
}

func TestExecutorExecute(t *testing.T) {
	ctx := context.Background()
	createdSession := []response{
		{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
		{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 the validation error"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
		{output: `{"id":"x","result":{"type":"ok"}}`},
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
			promptResponse("done")), transcriptResponse("Fixed the validation by trimming the input."))}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), nil, "", "sock", "collie")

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
		createCall := runner.calls[1]
		if !containsAll(createCall.args, []string{"--label", "🐶 the validation error", "--cwd", "/project"}) {
			t.Errorf("workspace create args = %v, want the run title at the project path", createCall.args)
		}
		if got := strings.Join(runner.calls[2].args, " "); got != "tab rename w5B:t1 implement" {
			t.Errorf("first tab call = %q, want the step label", got)
		}
		promptCall := runner.calls[4]
		if !strings.Contains(promptCall.args[3], "Fix the validation error") {
			t.Errorf("prompt text = %q, want the rendered task input", promptCall.args[3])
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), nil, "", "sock", "collie")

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

	t.Run("sends an empty transcript to the user", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, nil)

		runner := &fakeRunner{responses: append(append(append([]response{}, createdSession...),
			promptResponse("done")), response{output: ""})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), nil, "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || !strings.Contains(outcome.NeedsUser.Reason, "transcript is empty") {
			t.Fatalf("outcome = %+v, want NeedsUser for the empty transcript", outcome)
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
			transcriptResponse("Recovered work from the persisted session."),
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, executorProjects(), nil, "", "sock", "collie")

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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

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
		if !strings.Contains(promptCall.args[3], "collie coordinator select-workflow") {
			t.Errorf("briefing must carry the concrete collie command")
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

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
			if index == 10 && len(args) > 1 && args[1] == "prompt" {
				settleRunForTest(t, store, run, domain.RunSucceeded, "replacement finished it")
			}
		}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.Steps[0].Summary != "replacement finished it" {
			t.Errorf("outcome = %+v, want the replacement's settled steps", outcome)
		}

		replacementAgent := runner.calls[9]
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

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
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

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
		if !containsAll(runner.calls[3].args, []string{"agent", "start", "collie-run1", "--pane", "w5B:p3"}) {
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
				store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
				executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "collie")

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

		// Step workers get their own tab inside the run's worktree workspace:
		// source lookup, worktree open, tab create, agent start.
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"worktree_list","source":{"source_workspace_id":"w33"}}}`},
			{output: `{"id":"x","result":{"type":"worktree_opened","already_open":true,"workspace":{"workspace_id":"w5B"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t3"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "collie-run1-implement" || session.WorkspaceID != "w5B" || session.PaneID != "w5B:t3" {
			t.Errorf("session = %+v, want the per-step agent and pane in the found workspace", session)
		}
		tabCall := runner.calls[2]
		if !containsAll(tabCall.args, []string{"--label", "implement", "COLLIE_STEP_ID=implement"}) {
			t.Errorf("tab args = %v, want the short step label", tabCall.args)
		}
	})

	t.Run("StartStepAgent suffixes the agent name on rewound attempts", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "collie-run1-implement-a2" {
			t.Errorf("session.AgentName = %q, want collie-run1-implement-a2", session.AgentName)
		}
	})

	t.Run("re-running two steps after a rewind through CoordinatorService spawns distinct Herdr agent names", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, projects, catalog, "", "sock", "collie")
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

		if startA1.Session.AgentName != "collie-run1-implement" {
			t.Errorf("startA1 agent = %q, want collie-run1-implement", startA1.Session.AgentName)
		}
		if startB1.Session.AgentName != "collie-run1-adversarial-review" {
			t.Errorf("startB1 agent = %q, want collie-run1-adversarial-review", startB1.Session.AgentName)
		}
		if startA2.Session.AgentName != "collie-run1-implement-a1" {
			t.Errorf("startA2 agent = %q, want collie-run1-implement-a1", startA2.Session.AgentName)
		}
		if startB2.Session.AgentName != "collie-run1-adversarial-revie-a1" {
			t.Errorf("startB2 agent = %q, want collie-run1-adversarial-revie-a1", startB2.Session.AgentName)
		}
	})

	t.Run("StartStepAgent launches the agent with the step's settings", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "collie")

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

	t.Run("StartStepAgent falls back to defaults.thinking when step thinking is unset", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "collie")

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
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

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
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"working"}}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "collie")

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

func TestTranscriptSummary(t *testing.T) {
	tests := []struct {
		name       string
		transcript string
		want       string
	}{
		{
			name:       "the agent's words survive",
			transcript: "I trimmed the input validation and the tests pass.",
			want:       "I trimmed the input validation and the tests pass.",
		},
		{
			name:       "shell noise and blank lines are dropped",
			transcript: "\n~/project (main) $ \n\nI trimmed the input validation.\n\n",
			want:       "~/project (main) $\nI trimmed the input validation.",
		},
		{
			name:       "long transcripts keep the tail",
			transcript: strings.Repeat("x", 900) + " the important ending",
			want:       strings.Repeat("x", 779) + " the important ending",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := herdr.TranscriptSummary(test.transcript); got != test.want {
				t.Errorf("summary = %.80q, want %.80q", got, test.want)
			}
		})
	}
}

func TestCommandSummary(t *testing.T) {
	longOutput := func() string {
		lines := []string{"FAIL\tgithub.com/kasappeal/Collie/cmd/collie\t0.581s"}
		for i := 0; i < 16; i++ {
			lines = append(lines, fmt.Sprintf("ok  \tpackage %02d", i))
		}
		lines = append(lines, "make: *** [Makefile:7: integration-tests] Error 1")
		return strings.Join(lines, "\n")
	}

	t.Run("a failure keeps the FAIL line above the tail", func(t *testing.T) {
		got := herdr.CommandSummary(longOutput(), 1)
		if !strings.Contains(got, "FAIL\tgithub.com/kasappeal/Collie/cmd/collie") {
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

func TestExecutorSessionSettings(t *testing.T) {
	ctx := context.Background()

	// A two-step run whose second step wants a different model: the first
	// step launches the plain session, the second splits into a variant.
	twoStepRun := func(t *testing.T, store *sqlite.Store) domain.TaskRun {
		t.Helper()
		createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
		run := domain.TaskRun{
			ID:       "run-1",
			Task:     domain.Task{ID: "task-1", Input: "the validation error", CreatedAt: createdAt},
			Project:  "demo",
			Metadata: map[string]string{},
			Workflow: domain.WorkflowSnapshot{
				Version: 1, Name: "two-model",
				Steps: []domain.WorkflowStep{
					{ID: "first", Type: domain.StepTypeAgent, Prompt: "First"},
					{ID: "second", Type: domain.StepTypeAgent, Prompt: "Second", Model: "opencode-go/kimi-k3.1-pro", Thinking: "high"},
				},
			},
			Status:    domain.RunRunning,
			CreatedAt: createdAt,
			Steps: []domain.StepRun{
				{ID: "step-1", RunID: "run-1", StepID: "first", Status: domain.StepPending},
				{ID: "step-2", RunID: "run-1", StepID: "second", Status: domain.StepPending},
			},
		}
		if err := store.CreateTaskRun(ctx, run, domain.Event{
			ID: "event-1", TaskRunID: run.ID, Type: "run_created", CreatedAt: createdAt,
		}); err != nil {
			t.Fatalf("create run: %v", err)
		}
		return run
	}

	sessionCanned := func(pane string) []response {
		return []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
			{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 the validation error"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"ok"}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
		}
	}
	promptDone := promptResponse("done")
	readOut := transcriptResponse("Finished the step.")

	t.Run("a step's model and thinking launch the session", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newExecutorRun(t, store, nil)
		run.Workflow.Steps[0].Model = "opencode-go/kimi-k3.1-pro"
		run.Workflow.Steps[0].Thinking = "high"

		runner := &fakeRunner{responses: append(append([]response{}, sessionCanned("w5B:t1")...), promptDone, readOut)}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "collie")

		if _, err := executor.Execute(ctx, run, "/worktree"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}

		startCall := runner.calls[3]
		if !containsAll(startCall.args, []string{"--", "--model", "opencode-go/kimi-k3.1-pro", "--thinking", "high"}) {
			t.Errorf("agent start args = %v, want the launch settings", startCall.args)
		}
		stored, err := store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if stored.Metadata["session_model"] != "opencode-go/kimi-k3.1-pro" || stored.Metadata["session_thinking"] != "high" {
			t.Errorf("metadata = %v, want the persisted session settings", stored.Metadata)
		}
	})

	t.Run("a settings change splits the session", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := twoStepRun(t, store)

		runner := &fakeRunner{responses: append(append(append([]response{},
			sessionCanned("w5B:t1")...), promptDone, readOut),
			append(sessionCanned("w5B:t9"), promptDone, readOut)...)}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 2 {
			t.Fatalf("outcome = %+v, want both steps", outcome)
		}

		firstStart := runner.calls[3]
		if containsAll(firstStart.args, []string{"--model"}) {
			t.Errorf("first session args = %v, want no launch settings", firstStart.args)
		}
		secondStart := runner.calls[9]
		if !containsAll(secondStart.args, []string{"--model", "opencode-go/kimi-k3.1-pro", "--thinking", "high"}) {
			t.Errorf("second session args = %v, want the launch settings", secondStart.args)
		}
		if secondStart.args[2] != "collie-run1-s2" {
			t.Errorf("split agent name = %q, want the session variant", secondStart.args[2])
		}

		stored, err := store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if stored.Metadata["agent_name"] != "collie-run1-s2" || stored.Metadata["session_count"] != "2" {
			t.Errorf("metadata = %v, want the split session recorded", stored.Metadata)
		}
	})

	t.Run("direct step falls back to defaults.thinking and step thinking overrides it", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := twoStepRun(t, store)

		runner := &fakeRunner{responses: append(append(append([]response{},
			sessionCanned("w5B:t1")...), promptDone, readOut),
			append(sessionCanned("w5B:t9"), promptDone, readOut)...)}
		projects := executorProjects()
		projects.Defaults.Thinking = "low"
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "collie")

		if _, err := executor.Execute(ctx, run, "/worktree"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}

		if got := flagValue(runner.calls[3].args, "--thinking"); got != "low" {
			t.Errorf("first session --thinking = %q, want defaults.thinking fallback %q", got, "low")
		}
		if got := flagValue(runner.calls[9].args, "--thinking"); got != "high" {
			t.Errorf("second session --thinking = %q, want step override %q", got, "high")
		}
	})
}

func TestExecutorTabLabelsAndCommandStep(t *testing.T) {
	ctx := context.Background()

	t.Run("RunStepCommand opens a tab labeled with the run title and step ID", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
			{output: `{"id":"x","result":{"type":"pane_wait_result","matched_line":"COLLIE-EXIT:0","read":{"text":"all checks passed"}}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "collie")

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
				store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
					transcriptResponse("Done."),
				}}
				executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "collie")

				if _, err := executor.Execute(ctx, run, "/worktree"); err != nil {
					t.Fatalf("Execute() unexpected error: %v", err)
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
	store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	run := newExecutorRun(t, store, nil)
	run.Metadata = map[string]string{"workspace_id": "w5B"}
	run.Task.Title = "  Fix validation  "

	runner := &fakeRunner{responses: []response{{output: `{"id":"x","result":{"type":"ok"}}`}}}
	executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "collie")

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
	store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	run := newExecutorRun(t, store, nil)
	run.Metadata = map[string]string{"workspace_id": "w5B"}

	runner := &fakeRunner{responses: []response{{output: `{"id":"x","result":{"type":"ok"}}`}}}
	executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "collie")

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
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newCoordinatorRun(t, store)
		run.Metadata["pane_id.implement"] = "w5B:t3"

		projects := coordinatorProjects()
		projects.Defaults.Coordinator.CloseTabs = true
		runner := &fakeRunner{responses: []response{{output: `{}`}}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "collie")

		if err := executor.CloseStepTab(ctx, run, "implement"); err != nil {
			t.Fatalf("CloseStepTab() unexpected error: %v", err)
		}
		if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != "pane close w5B:t3" {
			t.Errorf("calls = %+v, want pane close w5B:t3", runner.calls)
		}
	})

	t.Run("CloseStepTab does nothing when close_tabs is disabled or pane_id is missing", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newCoordinatorRun(t, store)
		run.Metadata["pane_id.implement"] = "w5B:t3"

		runner := &fakeRunner{}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "collie")

		if err := executor.CloseStepTab(ctx, run, "implement"); err != nil {
			t.Fatalf("CloseStepTab(disabled) unexpected error: %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls when disabled = %+v, want none", runner.calls)
		}

		projects := coordinatorProjects()
		projects.Defaults.Coordinator.CloseTabs = true
		executor = herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "collie")
		if err := executor.CloseStepTab(ctx, run, "verify"); err != nil {
			t.Fatalf("CloseStepTab(missing pane) unexpected error: %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls when missing pane = %+v, want none", runner.calls)
		}
	})

	t.Run("RunStepCommand closes pane on exitCode 0 when close_tabs is enabled, not on failure", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
			{output: `{"id":"x","result":{"type":"pane_wait_result","matched_line":"COLLIE-EXIT:0","read":{"text":"all checks passed"}}}`},
			{output: `{}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "collie")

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
			{output: `{"id":"x","result":{"type":"pane_wait_result","matched_line":"COLLIE-EXIT:1","read":{"text":"FAIL"}}}`},
		}}
		failExecutor := herdr.NewExecutor(herdr.NewClient(failRunner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "collie")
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

	t.Run("direct Execute closes the step pane on success when close_tabs is enabled, not when blocked", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newExecutorRun(t, store, nil)
		projects := executorProjects()
		projects.Defaults.Coordinator.CloseTabs = true

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
			{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 the validation error"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"ok"}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
			promptResponse("done"),
			transcriptResponse("Fixed the validation."),
			{output: `{}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil || outcome.NeedsUser != nil {
			t.Fatalf("Execute() = (%+v, %v), want succeeded outcome", outcome, err)
		}
		lastCall := runner.calls[len(runner.calls)-1]
		if got := strings.Join(lastCall.args, " "); got != "pane close w5B:p1" {
			t.Errorf("last call = %q, want pane close w5B:p1", got)
		}
		stored, err := store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if stored.Metadata["pane_id"] != "w5B:p1" {
			t.Errorf("stored pane_id = %q, want w5B:p1", stored.Metadata["pane_id"])
		}
	})

	t.Run("multi-step direct Execute with nil metadata and close_tabs closes each step tab and starts a fresh session per step", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
		run := domain.TaskRun{
			ID:       "run-1",
			Task:     domain.Task{ID: "task-1", Input: "the validation error", CreatedAt: createdAt},
			Project:  "demo",
			Metadata: nil,
			Workflow: domain.WorkflowSnapshot{
				Version: 1,
				Name:    "two-step",
				Steps: []domain.WorkflowStep{
					{ID: "implement", Type: domain.StepTypeAgent, Prompt: "First step"},
					{ID: "verify", Type: domain.StepTypeAgent, Prompt: "Second step"},
				},
			},
			Status:    domain.RunRunning,
			CreatedAt: createdAt,
			Steps: []domain.StepRun{
				{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepPending},
				{ID: "step-2", RunID: "run-1", StepID: "verify", Status: domain.StepPending},
			},
		}
		if err := store.CreateTaskRun(ctx, run, domain.Event{
			ID: "event-1", TaskRunID: run.ID, Type: "run_created", CreatedAt: createdAt,
		}); err != nil {
			t.Fatalf("create run: %v", err)
		}

		projects := executorProjects()
		projects.Defaults.Coordinator.CloseTabs = true

		runner := &fakeRunner{responses: []response{
			// Step 1: workspace list, workspace create, tab rename, agent start, prompt, read, pane close.
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
			{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 the validation error"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"ok"}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
			promptResponse("done"),
			transcriptResponse("Step 1 completed."),
			{output: `{}`},
			// Step 2: workspace list (existing), tab list, pane list, tab create, agent start, prompt, read, pane close.
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 the validation error"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_list","tabs":[{"tab_id":"w5B:t1","number":1}]}}`},
			{output: `{"id":"x","result":{"type":"pane_list","panes":[{"pane_id":"w5B:p1","tab_id":"w5B:t1"}]}}`},
			{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:p2"}}}`},
			{output: `{"id":"x","result":{"type":"agent_result","status":"ready"}}`},
			promptResponse("done"),
			transcriptResponse("Step 2 completed."),
			{output: `{}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "collie")

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil || outcome.NeedsUser != nil {
			t.Fatalf("Execute() = (%+v, %v), want succeeded two-step outcome", outcome, err)
		}
		if len(outcome.Steps) != 2 || outcome.Steps[0].Summary != "Step 1 completed." || outcome.Steps[1].Summary != "Step 2 completed." {
			t.Fatalf("outcome.Steps = %+v, want both step summaries", outcome.Steps)
		}

		var closeCalls, promptCalls []string
		for _, call := range runner.calls {
			joined := strings.Join(call.args, " ")
			if strings.HasPrefix(joined, "pane close ") {
				closeCalls = append(closeCalls, joined)
			}
			if len(call.args) > 2 && call.args[0] == "agent" && call.args[1] == "prompt" {
				promptCalls = append(promptCalls, call.args[2])
			}
		}
		if strings.Join(closeCalls, ", ") != "pane close w5B:p1, pane close w5B:p2" {
			t.Errorf("close calls = %v, want [pane close w5B:p1, pane close w5B:p2]", closeCalls)
		}
		if strings.Join(promptCalls, ", ") != "collie-run1, collie-run1-s2" {
			t.Errorf("prompted agents = %v, want [collie-run1, collie-run1-s2]", promptCalls)
		}

		stored, err := store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun(): %v", err)
		}
		if stored.Metadata["session_count"] != "2" || stored.Metadata["agent_name"] != "collie-run1-s2" {
			t.Errorf("stored metadata = %v, want session_count=2 and agent_name=collie-run1-s2", stored.Metadata)
		}
	})
}

func TestExecutorStepScript(t *testing.T) {
	ctx := context.Background()

	projectsWithStepScript := func() domain.Config {
		cfg := executorProjects()
		project := cfg.Projects["demo"]
		project.StepScript = "/project/.collie/step.sh"
		cfg.Projects["demo"] = project
		return cfg
	}

	t.Run("direct run passes step_script environment to tab create and closes initial root tab", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()

		run := newExecutorRun(t, store, nil)
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
			{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"🐶 the validation error"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
			{output: `{"id":"x","result":{"type":"tab_created","root_pane":{"pane_id":"w5B:p2"}}}`},
			{output: `{"id":"x","result":{"type":"ok"}}`},
			{output: `{"id":"x","result":{"type":"pane_result"}}`},
			{err: errors.New("agent_not_found")},
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"idle"}}}`},
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"idle"}}}`},
			promptResponse("done"),
			transcriptResponse("Done in sandbox."),
		}}
		artifacts := filepath.Join(dir, "artifacts")
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, projectsWithStepScript(), nil, "", "sock", "collie")

		if _, err := executor.Execute(ctx, run, "/worktree"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}

		tabCall := runner.calls[2].args
		if !containsAll(tabCall, []string{
			"tab", "create", "--workspace", "w5B", "--cwd", "/worktree", "--label", "implement",
			"COLLIE_STEP_SCRIPT=/project/.collie/step.sh",
			"COLLIE_PROJECT=demo",
			"COLLIE_PROJECT_PATH=/project",
			"COLLIE_ROLE=worker",
			"COLLIE_RUN_DIR=/worktree",
			"COLLIE_RUN_ID=run-1",
		}) {
			t.Errorf("tab create args = %v, want step_script env vars", tabCall)
		}
		if got := strings.Join(runner.calls[3].args, " "); got != "tab close w5B:t1" {
			t.Errorf("call[3] = %q, want tab close w5B:t1", got)
		}
		// pi is typed into the pane through the step script, not started by
		// `herdr agent start`, which would bypass the script.
		launch := runner.calls[4].args
		if got := strings.Join(launch[:3], " "); got != "pane run w5B:p2" {
			t.Errorf("call[4] = %q, want pane run w5B:p2", got)
		}
		if cmd := launch[len(launch)-1]; !strings.HasPrefix(cmd, "'/project/.collie/step.sh' '") || !strings.HasSuffix(cmd, "pi'") {
			t.Errorf("launch command = %q, want the step script wrapping pi", cmd)
		}
		// Not detected yet, then ready: the executor waits before naming.
		if got := strings.Join(runner.calls[5].args, " ") + " | " + strings.Join(runner.calls[6].args, " "); got != "agent get w5B:p2 | agent get w5B:p2" {
			t.Errorf("readiness polling = %q", got)
		}
		if got := strings.Join(runner.calls[7].args, " "); got != "agent rename w5B:p2 collie-run1" {
			t.Errorf("call[7] = %q, want agent rename w5B:p2 collie-run1", got)
		}
		for _, call := range runner.calls {
			if len(call.args) > 1 && call.args[0] == "agent" && call.args[1] == "start" {
				t.Errorf("unexpected herdr agent start with a step script: %v", call.args)
			}
		}
	})

	t.Run("StartStepAgent and coordinator pass role-specific step_script environment", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts, projectsWithStepScript(), nil, "", "sock", "collie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.WorkspaceID != "w5B" {
			t.Errorf("session.WorkspaceID = %q, want w5B", session.WorkspaceID)
		}
		tabCall := runner.calls[2].args
		if !containsAll(tabCall, []string{
			"COLLIE_STEP_SCRIPT=/project/.collie/step.sh",
			"COLLIE_ROLE=worker",
			"COLLIE_STEP_ID=implement",
			"COLLIE_RUN_DIR=/project",
		}) {
			t.Errorf("worker tab create args = %v", tabCall)
		}
	})

	t.Run("uses the run's pinned config snapshot after a live reload", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), initial, nil, "", "sock", "collie").WithConfigSource(source)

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
	store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	cfg := executorProjects()
	project := cfg.Projects["demo"]
	project.StepScript = "/project/.collie/step.sh"
	cfg.Projects["demo"] = project

	run := newExecutorRun(t, store, nil)
	definition := domain.WorkflowStep{ID: "verify", Type: domain.StepTypeCommand, Run: "echo 'it''s' && make test"}
	runner := &fakeRunner{responses: []response{
		{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w5B","label":"🐶 the validation error"}]}}`},
		{output: `{"id":"x","result":{"type":"tab_list","tabs":[{"tab_id":"w5B:t1","number":1}]}}`},
		{output: `{"id":"x","result":{"type":"pane_list","panes":[{"pane_id":"w5B:p1","tab_id":"w5B:t1"}]}}`},
		{output: `{"id":"x","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t4"}}}`},
		{output: `{"id":"x","result":{"type":"pane_result"}}`},
		{output: `{"id":"x","result":{"type":"pane_wait_result","matched_line":"COLLIE-EXIT:0","read":{"text":"ok"}}}`},
	}}
	executor := herdr.NewExecutor(herdr.NewClient(runner), store, filepath.Join(dir, "artifacts"), cfg, nil, "", "sock", "collie")

	if exitCode, _, err := executor.RunStepCommand(ctx, run, definition); err != nil || exitCode != 0 {
		t.Fatalf("RunStepCommand() = (%d, %v), want (0, nil)", exitCode, err)
	}
	if !containsAll(runner.calls[3].args, []string{"COLLIE_STEP_SCRIPT=/project/.collie/step.sh", "COLLIE_ROLE=worker", "COLLIE_STEP_ID=verify"}) {
		t.Errorf("tab create args = %v, want step_script env vars", runner.calls[3].args)
	}
	args := runner.calls[4].args
	want := `'/project/.collie/step.sh' /bin/bash -c 'echo '\''it'\'''\''s'\'' && make test'` + "; printf '\nCOLLIE-EXIT:%s\n' \"$?\""
	if got := args[len(args)-1]; got != want {
		t.Errorf("submitted command =\n%s\nwant\n%s", got, want)
	}
}
