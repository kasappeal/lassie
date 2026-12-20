package orca_test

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

	"github.com/kasappeal/lassie/internal/adapters/executor/orca"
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

func eventNames(events []domain.Event) []string {
	names := make([]string, 0, len(events))
	for _, event := range events {
		names = append(names, event.Type)
	}
	return names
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

func flagValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

var boomError = errors.New("boom")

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
		return "", fmt.Errorf("unexpected orca call: orca %s", strings.Join(args, " "))
	}
	next := r.responses[0]
	r.responses = r.responses[1:]
	return next.output, next.err
}

func jsonResponse(value any) response {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return response{output: string(encoded)}
}

func okResponse() response {
	return response{output: `{"ok":true,"result":{}}`}
}

func workspaceHit(wsID, repoID string) response {
	return jsonResponse(map[string]any{"ok": true, "result": map[string]any{
		"worktree": map[string]any{"id": wsID, "repoId": repoID},
	}})
}

func workspaceMiss() response {
	return response{err: errors.New("selector_not_found: no workspace at path")}
}

func repoAdd(repoID string) response {
	return jsonResponse(map[string]any{"ok": true, "result": map[string]any{
		"repo": map[string]any{"id": repoID},
	}})
}

func terminalCreate(handle string) response {
	return jsonResponse(map[string]any{"ok": true, "result": map[string]any{
		"terminal": map[string]any{"handle": handle, "status": "running"},
	}})
}

func waitSatisfied() response {
	return response{output: `{"ok":true,"result":{"condition":"tui-idle","satisfied":true,"status":"running","exitCode":null}}`}
}

func waitTimedOut() response {
	return response{output: `{"ok":true,"result":{"condition":"tui-idle","satisfied":false,"status":"running","timedOut":true}}`}
}

func streamResponse(tail []string, next, latest string, limited bool) response {
	return jsonResponse(map[string]any{"ok": true, "result": map[string]any{
		"terminal": map[string]any{
			"handle":       "term",
			"status":       "running",
			"tail":         tail,
			"nextCursor":   next,
			"latestCursor": latest,
			"limited":      limited,
			"source":       "stream",
		},
	}})
}

func screenResponse(tail []string) response {
	return jsonResponse(map[string]any{"ok": true, "result": map[string]any{
		"terminal": map[string]any{
			"handle": "term",
			"status": "running",
			"tail":   tail,
			"source": "screen",
		},
	}})
}

func freshCoordinatorResponses(runDir, handle, wsID, repoID string) []response {
	return []response{
		workspaceMiss(),
		repoAdd(repoID),
		workspaceHit(wsID, repoID),
		terminalCreate(handle),
		okResponse(),
		waitSatisfied(),
		okResponse(),
	}
}

func existingCoordinatorResponses(handle, wsID, repoID string) []response {
	return []response{
		workspaceHit(wsID, repoID),
		terminalCreate(handle),
		okResponse(),
		waitSatisfied(),
		okResponse(),
	}
}

func briefingTurnResponses(activity []string) []response {
	return []response{
		okResponse(),
		streamResponse([]string{"baseline"}, "1", "1", false),
		waitSatisfied(),
		streamResponse(activity, "2", "2", false),
	}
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
		run := newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(
			freshCoordinatorResponses("/project", "term_c1", "repo-1::/project", "repo-1"),
			briefingTurnResponses([]string{"settled"})...,
		)}
		settled := false
		runner.onCall = func(index int, args []string) {
			if !settled && containsAll(args, []string{"terminal", "send", "## Protocol"}) {
				settled = true
				settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
			}
		}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "did the thing" {
			t.Errorf("outcome = %+v, want the ledger's settled steps", outcome)
		}
		if outcome.NeedsUser != nil {
			t.Errorf("NeedsUser = %+v, want nil for a settled run", outcome)
		}

		got := mustRun(t, store, "run-1")
		if got.Metadata["executor"] != "orca" {
			t.Errorf("executor metadata = %q, want orca", got.Metadata["executor"])
		}
		if got.Metadata["agent_name"] != "term_c1" || got.Metadata["pane_id"] != "term_c1" {
			t.Errorf("metadata = %v, want the terminal handle as coordinator identity", got.Metadata)
		}
		if got.Metadata["workspace_id"] != "repo-1::/project" || got.Metadata["orca_repo_id"] != "repo-1" {
			t.Errorf("metadata = %v, want the Orca workspace and repo ids", got.Metadata)
		}

		if len(runner.calls) != 11 {
			t.Fatalf("orca calls = %d, want workspace lookup, repo add, re-show, terminal, launch, briefing, baseline, waits and activity read", len(runner.calls))
		}
		launch := flagValue(runner.calls[4].args, "--text")
		wantLaunch := `LASSIE_BIN='lassie' LASSIE_RUN_ID='run-1' LASSIE_SOCKET='sock' 'pi'`
		if launch != wantLaunch {
			t.Errorf("coordinator launch = %q, want %q", launch, wantLaunch)
		}
		briefing := flagValue(runner.calls[7].args, "--text")
		if !strings.Contains(briefing, "## Protocol") {
			t.Errorf("briefing = %.120q, want the coordinator protocol", briefing)
		}
		if !strings.Contains(briefing, "lassie coordinator select-workflow") {
			t.Errorf("briefing must carry the concrete lassie command")
		}
		if !strings.Contains(briefing, "none selected yet") {
			t.Errorf("briefing must state that triage still chooses the workflow")
		}
		if got := strings.Join(runner.calls[8].args, " "); got != "terminal read --terminal term_c1 --json" {
			t.Errorf("baseline read = %q, want an un-cursored stream read", got)
		}
		if got := strings.Join(runner.calls[10].args, " "); got != "terminal read --terminal term_c1 --cursor 1 --json" {
			t.Errorf("activity read = %q, want a cursor read", got)
		}
	})

	t.Run("launches the coordinator on the configured claude harness", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		runner := &fakeRunner{responses: append(
			freshCoordinatorResponses("/project", "term_c1", "repo-1::/project", "repo-1"),
			briefingTurnResponses([]string{"settled"})...,
		)}
		settled := false
		runner.onCall = func(index int, args []string) {
			if !settled && containsAll(args, []string{"terminal", "send", "## Protocol"}) {
				settled = true
				settleRunForTest(t, store, mustRun(t, store, "run-1"), domain.RunSucceeded, "done")
			}
		}
		cfg := coordinatorProjects()
		cfg.Harnesses["claude-opus"] = domain.HarnessProfile{Type: "claude", Model: "claude-opus-5-5", Thinking: "medium"}
		cfg.Defaults.Coordinator.Harness = "claude-opus"
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), cfg, testCatalog(), "", "sock", "lassie")

		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		launch := flagValue(runner.calls[4].args, "--text")
		want := `LASSIE_BIN='lassie' LASSIE_RUN_ID='run-1' LASSIE_SOCKET='sock' 'claude' '--model' 'claude-opus-5-5' '--effort' 'medium'`
		if launch != want {
			t.Errorf("coordinator launch = %q, want %q", launch, want)
		}
	})

	t.Run("handles a settled turn without run progress and never reports blocked", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		newCoordinatorRun(t, store)

		responses := freshCoordinatorResponses("/project", "term_c1", "repo-1::/project", "repo-1")
		responses = append(responses, briefingTurnResponses([]string{"thinking"})...)
		responses = append(responses, existingCoordinatorResponses("term_c2", "repo-1::/project", "repo-1")...)
		responses = append(responses, briefingTurnResponses([]string{"still thinking"})...)
		runner := &fakeRunner{responses: responses}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		outcome, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.Door != "manager" {
			t.Fatalf("outcome = %+v, want NeedsUser through the manager door", outcome)
		}
		if !strings.Contains(outcome.NeedsUser.Reason, "ended its turn 2 times") {
			t.Errorf("reason = %q, want the turn count", outcome.NeedsUser.Reason)
		}
		got := mustRun(t, store, "run-1")
		if got.Metadata["agent_name"] != "term_c2" {
			t.Errorf("agent_name = %q, want the replacement terminal handle", got.Metadata["agent_name"])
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
		for _, call := range runner.calls {
			for _, arg := range call.args {
				if arg == "blocked" {
					t.Errorf("unexpected blocked state in call: %v", call.args)
				}
			}
		}
	})

	t.Run("reuses a persisted coordinator terminal without sending the briefing twice", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name"] = "term_existing"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "saved", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save metadata: %v", err)
		}

		runner := &fakeRunner{responses: briefingTurnResponses([]string{"continuing"})}
		settled := false
		runner.onCall = func(index int, args []string) {
			if !settled && containsAll(args, []string{"terminal", "send", "## Protocol"}) {
				settled = true
				settleRunForTest(t, store, run, domain.RunSucceeded, "done")
			}
		}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(runner.calls) != 4 {
			t.Fatalf("orca calls = %d, want deliver, baseline read, wait, activity read", len(runner.calls))
		}
		briefing := flagValue(runner.calls[0].args, "--text")
		if !strings.Contains(briefing, "## Handoff") {
			t.Errorf("briefing = %.200q, want the handoff note for a reused session", briefing)
		}
	})
}

func TestExecutorStepAgentPorts(t *testing.T) {
	ctx := context.Background()

	openStore := func(t *testing.T) (*sqlite.Store, string) {
		t.Helper()
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		t.Cleanup(func() { store.Close() })
		return store, dir
	}

	t.Run("spawns a per-step terminal with env prefixes and bare pi", func(t *testing.T) {
		store, dir := openStore(t)
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"
		runDir := filepath.Join(dir, "worktrees", "run-1")
		wsID := "repo-1::" + runDir

		runner := &fakeRunner{responses: []response{
			workspaceHit(wsID, "repo-1"),
			terminalCreate("term_w1"),
			okResponse(),
			waitSatisfied(),
			okResponse(),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "term_w1" || session.WorkspaceID != wsID || session.PaneID != "term_w1" {
			t.Errorf("session = %+v, want the terminal handle and workspace id", session)
		}
		if got := strings.Join(runner.calls[1].args, " "); got != "terminal create --worktree path:"+runDir+" --title implement --json" {
			t.Errorf("create args = %q", got)
		}
		launch := flagValue(runner.calls[2].args, "--text")
		wantLaunch := `LASSIE_RUN_ID='run-1' LASSIE_STEP_ID='implement' 'pi'`
		if launch != wantLaunch {
			t.Errorf("launch = %q, want %q", launch, wantLaunch)
		}
		if got := strings.Join(runner.calls[3].args, " "); got != "terminal wait --terminal term_w1 --for tui-idle --timeout-ms 60000 --json" {
			t.Errorf("readiness wait args = %q", got)
		}
		if got := strings.Join(runner.calls[4].args, " "); got != "terminal set-pane-title --terminal term_w1 --title implement --json" {
			t.Errorf("pane title args = %q", got)
		}
	})

	t.Run("registers the project and names a fresh run worktree under it", func(t *testing.T) {
		store, dir := openStore(t)
		run := newCoordinatorRun(t, store)
		run.BaseCommit = "abc"
		run.Task.Title = "Fix the count"
		runDir := filepath.Join(dir, "worktrees", "run-1")
		wsID := "repo-1::" + runDir
		fresh := jsonResponse(map[string]any{"ok": true, "result": map[string]any{
			"worktree": map[string]any{"id": wsID, "repoId": "repo-1", "displayNameMode": "automatic"},
		}})

		runner := &fakeRunner{responses: []response{
			workspaceMiss(),
			repoAdd("repo-1"),
			fresh,
			okResponse(),
			okResponse(),
			terminalCreate("term_w1"),
			okResponse(),
			waitSatisfied(),
			okResponse(),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.WorkspaceID != wsID {
			t.Errorf("workspace id = %q, want %q", session.WorkspaceID, wsID)
		}
		want := []string{
			"worktree show --worktree path:" + runDir + " --json",
			"repo add --path /project --json",
			"worktree show --worktree path:" + runDir + " --json",
			"repo set --repo id:repo-1 --external-worktree-visibility show --json",
			"worktree set --worktree path:" + runDir + " --display-name 🐶 Fix the count --json",
			"terminal create --worktree path:" + runDir + " --title implement --json",
		}
		for i, w := range want {
			if got := strings.Join(runner.calls[i].args, " "); got != w {
				t.Errorf("call %d = %q, want %q", i, got, w)
			}
		}
	})

	t.Run("launches with the step's harness profile", func(t *testing.T) {
		store, dir := openStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Harness: "kimi"},
			},
		}
		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_w1"),
			okResponse(),
			waitSatisfied(),
			okResponse(),
		}}
		kimiProjects := coordinatorProjects()
		kimiProjects.Harnesses["kimi"] = domain.HarnessProfile{Type: "pi", Model: "opencode-go/kimi-k3.1-pro", Thinking: "high"}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), kimiProjects, testCatalog(), "", "sock", "lassie")

		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		launch := flagValue(runner.calls[2].args, "--text")
		want := `LASSIE_RUN_ID='run-1' LASSIE_STEP_ID='implement' 'pi' '--model' 'opencode-go/kimi-k3.1-pro' '--thinking' 'high'`
		if launch != want {
			t.Errorf("launch = %q, want %q", launch, want)
		}
	})

	t.Run("launches with the profile args after the launch flags", func(t *testing.T) {
		store, dir := openStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps:   []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent}},
		}
		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_w1"),
			okResponse(),
			waitSatisfied(),
			okResponse(),
		}}
		projects := coordinatorProjects()
		projects.Harnesses["worker"] = domain.HarnessProfile{Type: "pi", Thinking: "high", Args: []string{"--allowedTools", "Bash(go test:*)"}}
		projects.Defaults.Harness = "worker"
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, testCatalog(), "", "sock", "lassie")

		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		launch := flagValue(runner.calls[2].args, "--text")
		if want := `'--thinking' 'high' '--allowedTools' 'Bash(go test:*)'`; !strings.HasSuffix(launch, want) {
			t.Errorf("launch = %q, want it to end with %q", launch, want)
		}
	})

	t.Run("launches a claude step through the configured default harness", func(t *testing.T) {
		store, dir := openStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix it"},
			},
		}
		cfg := coordinatorProjects()
		cfg.Harnesses["claude-sonnet"] = domain.HarnessProfile{Type: "claude", Model: "claude-sonnet-5-5", Thinking: "high"}
		cfg.Defaults.Harness = "claude-sonnet"
		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_w1"),
			okResponse(),
			waitSatisfied(),
			okResponse(),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), cfg, testCatalog(), "", "sock", "lassie")

		if _, err := executor.StartStepAgent(ctx, run, "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		launch := flagValue(runner.calls[2].args, "--text")
		want := `LASSIE_RUN_ID='run-1' LASSIE_STEP_ID='implement' 'claude' '--model' 'claude-sonnet-5-5' '--effort' 'high'`
		if launch != want {
			t.Errorf("launch = %q, want %q", launch, want)
		}
	})

	t.Run("StartStepAgent reports an unusable thinking level without calling Orca", func(t *testing.T) {
		store, dir := openStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps:   []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Harness: "bad"}},
		}
		runner := &fakeRunner{}
		badProjects := coordinatorProjects()
		badProjects.Harnesses["bad"] = domain.HarnessProfile{Type: "pi", Thinking: "aggressive"}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), badProjects, testCatalog(), "", "sock", "lassie")

		_, err := executor.StartStepAgent(ctx, run, "implement")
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

	t.Run("Deliver sends into the terminal without waiting", func(t *testing.T) {
		store, dir := openStore(t)
		newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{okResponse()}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")

		if err := executor.Deliver(ctx, "term_abc", "The user answered: B"); err != nil {
			t.Fatalf("Deliver() unexpected error: %v", err)
		}
		want := "terminal send --terminal term_abc --text The user answered: B --enter --json"
		if got := strings.Join(runner.calls[0].args, " "); got != want {
			t.Errorf("send args = %q, want %q", got, want)
		}
	})
}

func TestExecutorWaitStep(t *testing.T) {
	ctx := context.Background()

	storeWithWaitRun := func(t *testing.T, handle string) (*sqlite.Store, domain.TaskRun, string) {
		t.Helper()
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		t.Cleanup(func() { store.Close() })
		run := newCoordinatorRun(t, store)
		if handle != "" {
			run.Metadata["agent_name.implement"] = handle
		}
		return store, run, dir
	}

	t.Run("loops chunked waits until the terminal settles", func(t *testing.T) {
		store, run, dir := storeWithWaitRun(t, "term_w1")
		runner := &fakeRunner{responses: []response{
			streamResponse([]string{"baseline"}, "1", "1", false),
			waitTimedOut(),
			waitSatisfied(),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep() unexpected error: %v", err)
		}
		if state != "done" {
			t.Errorf("state = %q, want done", state)
		}
		if len(runner.calls) != 3 {
			t.Fatalf("calls = %d, want baseline read and two wait chunks", len(runner.calls))
		}
		for _, index := range []int{1, 2} {
			want := "terminal wait --terminal term_w1 --for tui-idle --timeout-ms 60000 --json"
			if got := strings.Join(runner.calls[index].args, " "); got != want {
				t.Errorf("wait %d args = %q, want %q", index, got, want)
			}
		}
	})

	t.Run("immediate idle with activity settles after the cursor cross-check", func(t *testing.T) {
		store, run, dir := storeWithWaitRun(t, "term_w1")
		runner := &fakeRunner{responses: []response{
			streamResponse([]string{"baseline"}, "5", "5", false),
			waitSatisfied(),
			streamResponse([]string{"working output"}, "6", "6", false),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep() unexpected error: %v", err)
		}
		if state != "done" {
			t.Errorf("state = %q, want done", state)
		}
		if len(runner.calls) != 3 {
			t.Fatalf("calls = %d, want baseline, wait, cursor read", len(runner.calls))
		}
		want := "terminal read --terminal term_w1 --cursor 5 --json"
		if got := strings.Join(runner.calls[2].args, " "); got != want {
			t.Errorf("activity read args = %q, want %q", got, want)
		}
	})

	t.Run("immediate idle without activity is cross-checked once and waits again", func(t *testing.T) {
		store, run, dir := storeWithWaitRun(t, "term_w1")
		runner := &fakeRunner{responses: []response{
			streamResponse([]string{"baseline"}, "5", "5", false),
			waitSatisfied(),
			streamResponse(nil, "5", "5", false),
			waitSatisfied(),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep() unexpected error: %v", err)
		}
		if state != "done" {
			t.Errorf("state = %q, want done", state)
		}
		if len(runner.calls) != 4 {
			t.Fatalf("calls = %d, want baseline, wait, empty cursor read, second wait (no second cross-check)", len(runner.calls))
		}
	})

	t.Run("returns unknown when the context ends", func(t *testing.T) {
		store, run, dir := storeWithWaitRun(t, "term_w1")
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		runner := &fakeRunner{responses: []response{streamResponse([]string{"baseline"}, "1", "1", false)}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		state, err := executor.WaitStep(cancelled, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep(cancelled) unexpected error: %v", err)
		}
		if state != "unknown" {
			t.Errorf("state = %q, want unknown", state)
		}
	})

	t.Run("returns unknown when the terminal is gone", func(t *testing.T) {
		store, run, dir := storeWithWaitRun(t, "term_w1")
		runner := &fakeRunner{responses: []response{
			streamResponse([]string{"baseline"}, "1", "1", false),
			{err: errors.New("terminal_not_found: stale handle")},
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil {
			t.Fatalf("WaitStep(missing terminal) unexpected error: %v", err)
		}
		if state != "unknown" {
			t.Errorf("state = %q, want unknown", state)
		}
	})

	t.Run("fails when the step has no persisted session", func(t *testing.T) {
		store, run, dir := storeWithWaitRun(t, "")
		runner := &fakeRunner{}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		if _, err := executor.WaitStep(ctx, run, "implement"); err == nil {
			t.Fatal("WaitStep() error = nil, want a missing-session error")
		}
	})
}

func TestExecutorCommandStep(t *testing.T) {
	ctx := context.Background()

	t.Run("runs the command in a fresh terminal and parses the sentinel", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newExecutorRun(t, store, nil)
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "make check"}

		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_cmd"),
			okResponse(),
			waitSatisfied(),
			streamResponse([]string{"all checks passed", "LASSIE-EXIT:0"}, "2", "2", false),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 0 || summary != "all checks passed" {
			t.Errorf("RunStepCommand() = (%d, %q), want (0, \"all checks passed\")", exitCode, summary)
		}
		if got := strings.Join(runner.calls[1].args, " "); got != "terminal create --worktree path:/project --title check --json" {
			t.Errorf("create args = %q", got)
		}
		wantCommand := `LASSIE_RUN_ID='run-1' LASSIE_STEP_ID='check' /bin/bash -c 'make check'` + "; printf '\nLASSIE-EXIT:%s\n' \"$?\""
		if got := flagValue(runner.calls[2].args, "--text"); got != wantCommand {
			t.Errorf("submitted command = %q, want %q", got, wantCommand)
		}
		if got := strings.Join(runner.calls[3].args, " "); got != "terminal wait --terminal term_cmd --for tui-idle --timeout-ms 60000 --json" {
			t.Errorf("wait args = %q", got)
		}
		if got := strings.Join(runner.calls[4].args, " "); got != "terminal read --terminal term_cmd --json" {
			t.Errorf("read args = %q", got)
		}
	})

	t.Run("keeps an unterminated final output line when the sentinel is on its own line", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newExecutorRun(t, store, nil)
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "printf verdict"}

		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_cmd_f2"),
			okResponse(),
			waitSatisfied(),
			streamResponse([]string{"final verdict with no newline"}, "1", "1", false),
			waitSatisfied(),
			streamResponse([]string{"LASSIE-EXIT:0"}, "2", "2", false),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 0 || summary != "final verdict with no newline" {
			t.Errorf("RunStepCommand() = (%d, %q), want (0, \"final verdict with no newline\")", exitCode, summary)
		}
		submitted := flagValue(runner.calls[2].args, "--text")
		if !strings.Contains(submitted, "; printf '\nLASSIE-EXIT:%s\n' \"$?\"") {
			t.Errorf("submitted command = %q, want the newline-prefixed printf sentinel", submitted)
		}
	})

	t.Run("trusts only the final non-empty line as the sentinel", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newExecutorRun(t, store, nil)
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "make check"}

		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_cmd_spoof"),
			okResponse(),
			waitSatisfied(),
			streamResponse([]string{"LASSIE-EXIT:0", "still working"}, "1", "1", false),
			waitSatisfied(),
			streamResponse([]string{"done", "LASSIE-EXIT:1"}, "2", "2", false),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 1 {
			t.Errorf("exitCode = %d, want the final sentinel's 1", exitCode)
		}
		if !strings.Contains(summary, "still working") || !strings.Contains(summary, "done") {
			t.Errorf("summary = %q, want output from both reads", summary)
		}
		if len(runner.calls) != 7 {
			t.Errorf("calls = %d, want the second wait and read after the mid-stream sentinel", len(runner.calls))
		}
	})

	t.Run("pages cursor reads and parses a non-zero exit code", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newExecutorRun(t, store, nil)
		definition := domain.WorkflowStep{ID: "verify", Type: domain.StepTypeCommand, Run: "echo hi"}

		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_cmd2"),
			okResponse(),
			waitSatisfied(),
			streamResponse([]string{"first line"}, "1", "3", false),
			waitSatisfied(),
			streamResponse([]string{"second line", "LASSIE-EXIT:1"}, "3", "3", false),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 1 {
			t.Errorf("exitCode = %d, want 1", exitCode)
		}
		if strings.Contains(summary, "LASSIE-EXIT") {
			t.Errorf("summary = %q, want the sentinel removed", summary)
		}
		if !strings.Contains(summary, "first line") || !strings.Contains(summary, "second line") {
			t.Errorf("summary = %q, want both cursor pages", summary)
		}
		want := "terminal read --terminal term_cmd2 --cursor 1 --json"
		if got := strings.Join(runner.calls[6].args, " "); got != want {
			t.Errorf("second read args = %q, want %q", got, want)
		}
	})

	t.Run("non-zero exit fails the run through the coordinator service", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		catalog := fakeCatalog{
			"check": {
				Version:     1,
				Name:        "check",
				Description: "Run a check command",
				Steps:       []domain.WorkflowStep{{ID: "check", Type: domain.StepTypeCommand, Run: "make check"}},
			},
		}
		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_cmd3"),
			okResponse(),
			waitSatisfied(),
			streamResponse([]string{"FAIL", "LASSIE-EXIT:1"}, "2", "2", false),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), catalog, "", "sock", "lassie")
		svc := app.NewCoordinatorService(store, catalog, coordinatorProjects(), filepath.Join(dir, "artifacts"), executor, executor, executor, executor)

		if err := svc.SelectWorkflow(ctx, run.ID, "check", ""); err != nil {
			t.Fatalf("SelectWorkflow(): %v", err)
		}
		if _, err := svc.StartStep(ctx, run.ID, "check", ""); err != nil {
			t.Fatalf("StartStep() unexpected error: %v", err)
		}
		if got := mustRun(t, store, "run-1"); got.Status != domain.RunFailed {
			t.Errorf("run status = %q, want failed", got.Status)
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
		got := orca.CommandSummary(longOutput(), 1)
		if !strings.Contains(got, "FAIL\tgithub.com/kasappeal/lassie/cmd/lassie") {
			t.Errorf("summary dropped the failing package: %q", got)
		}
		if !strings.HasSuffix(got, "make: *** [Makefile:7: integration-tests] Error 1") {
			t.Errorf("summary dropped the tail: %q", got)
		}
	})

	t.Run("a success keeps only the tail", func(t *testing.T) {
		got := orca.CommandSummary(longOutput(), 0)
		if strings.Contains(got, "FAIL") {
			t.Errorf("summary kept an earlier FAIL line on success: %q", got)
		}
		if !strings.HasSuffix(got, "make: *** [Makefile:7: integration-tests] Error 1") {
			t.Errorf("summary dropped the tail: %q", got)
		}
	})

	t.Run("a short failure is unchanged", func(t *testing.T) {
		const output = "panic: boom"
		if got := orca.CommandSummary(output, 2); got != output {
			t.Errorf("summary = %q, want %q", got, output)
		}
	})
}

func TestExecutorStepOutput(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	run := newCoordinatorRun(t, store)
	run.Metadata["agent_name.proof"] = "term_proof"

	runner := &fakeRunner{responses: []response{
		screenResponse([]string{"Bundle: .lassie/proof", "VERDICT: PROVEN", ""}),
	}}
	executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")

	output, err := executor.StepOutput(ctx, run, "proof")
	if err != nil {
		t.Fatalf("StepOutput() unexpected error: %v", err)
	}
	if output != "Bundle: .lassie/proof\nVERDICT: PROVEN" {
		t.Errorf("output = %q, want the screen text without trailing blank lines", output)
	}
	want := "terminal read --terminal term_proof --screen --json"
	if got := strings.Join(runner.calls[0].args, " "); got != want {
		t.Errorf("read args = %q, want %q", got, want)
	}
}

func TestRenameRunWorkspace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()
	run := newExecutorRun(t, store, map[string]string{"workspace_id": "repo-1::/wt"})
	run.Task.Title = "Fix validation"

	t.Run("names the run worktree", func(t *testing.T) {
		worktreeRun := run
		worktreeRun.BaseCommit = "abc"
		runner := &fakeRunner{responses: []response{okResponse()}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "lassie")

		if err := executor.RenameRunWorkspace(ctx, worktreeRun); err != nil {
			t.Fatalf("RenameRunWorkspace() unexpected error: %v", err)
		}
		want := "worktree set --worktree path:" + filepath.Join(dir, "worktrees", "run-1") + " --display-name 🐶 Fix validation --json"
		if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != want {
			t.Errorf("calls = %+v, want %q", runner.calls, want)
		}
	})

	t.Run("leaves the project checkout's name alone", func(t *testing.T) {
		runner := &fakeRunner{}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "lassie")

		if err := executor.RenameRunWorkspace(ctx, run); err != nil {
			t.Fatalf("RenameRunWorkspace() unexpected error: %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls = %+v, want none for a run without a worktree", runner.calls)
		}
	})
}

func TestCloseRunWorkspace(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer store.Close()

	run := newExecutorRun(t, store, map[string]string{
		"workspace_id": "repo-1::/wt",
		"orca_repo_id": "repo-1",
	})
	run.BaseCommit = "abc"

	t.Run("bulk closes the worktree's terminals and keeps the project", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{okResponse()}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "lassie")

		if err := executor.CloseRunWorkspace(ctx, run); err != nil {
			t.Fatalf("CloseRunWorkspace() unexpected error: %v", err)
		}
		want := "terminal close --worktree path:" + filepath.Join(dir, "worktrees", "run-1") + " --all --json"
		if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != want {
			t.Errorf("calls = %+v, want only %q", runner.calls, want)
		}
	})

	t.Run("tolerates a gone worktree", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: errors.New("selector_not_found")}}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "lassie")

		if err := executor.CloseRunWorkspace(ctx, run); err != nil {
			t.Fatalf("CloseRunWorkspace() unexpected error: %v", err)
		}
	})

	t.Run("does nothing without metadata or without a worktree", func(t *testing.T) {
		runner := &fakeRunner{}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), executorProjects(), nil, "", "sock", "lassie")

		empty := run
		empty.Metadata = map[string]string{}
		inPlace := run
		inPlace.BaseCommit = ""
		for _, r := range []domain.TaskRun{empty, inPlace} {
			if err := executor.CloseRunWorkspace(ctx, r); err != nil {
				t.Fatalf("CloseRunWorkspace() unexpected error: %v", err)
			}
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls = %+v, want none", runner.calls)
		}
	})
}

func TestExecutorCloseTabs(t *testing.T) {
	ctx := context.Background()

	openStore := func(t *testing.T) (*sqlite.Store, string) {
		t.Helper()
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		t.Cleanup(func() { store.Close() })
		return store, dir
	}

	t.Run("CloseStepTab closes the step's terminal from pane_id when close_tabs is enabled", func(t *testing.T) {
		store, dir := openStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["pane_id.implement"] = "term_step"

		projects := coordinatorProjects()
		projects.Defaults.Coordinator.CloseTabs = true
		runner := &fakeRunner{responses: []response{okResponse()}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "lassie")

		if err := executor.CloseStepTab(ctx, run, "implement"); err != nil {
			t.Fatalf("CloseStepTab() unexpected error: %v", err)
		}
		if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != "terminal close --terminal term_step --json" {
			t.Errorf("calls = %+v, want terminal close --terminal term_step --json", runner.calls)
		}
	})

	t.Run("CloseStepTab does nothing when disabled or metadata is missing", func(t *testing.T) {
		store, dir := openStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["pane_id.implement"] = "term_step"

		runner := &fakeRunner{}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		if err := executor.CloseStepTab(ctx, run, "implement"); err != nil {
			t.Fatalf("CloseStepTab(disabled) unexpected error: %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls when disabled = %+v, want none", runner.calls)
		}

		projects := coordinatorProjects()
		projects.Defaults.Coordinator.CloseTabs = true
		executor = orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "lassie")
		if err := executor.CloseStepTab(ctx, run, "verify"); err != nil {
			t.Fatalf("CloseStepTab(missing terminal) unexpected error: %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls when missing metadata = %+v, want none", runner.calls)
		}
	})

	t.Run("RunStepCommand closes on exit 0 when close_tabs is enabled and keeps failures open", func(t *testing.T) {
		store, dir := openStore(t)
		run := newExecutorRun(t, store, nil)
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "make check"}
		projects := coordinatorProjects()
		projects.Defaults.Coordinator.CloseTabs = true

		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_cmd"),
			okResponse(),
			waitSatisfied(),
			streamResponse([]string{"all checks passed", "LASSIE-EXIT:0"}, "2", "2", false),
			okResponse(),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "lassie")

		exitCode, _, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil || exitCode != 0 {
			t.Fatalf("RunStepCommand() = (%d, %v), want (0, nil)", exitCode, err)
		}
		lastCall := runner.calls[len(runner.calls)-1]
		if got := strings.Join(lastCall.args, " "); got != "terminal close --terminal term_cmd --json" {
			t.Errorf("last call = %q, want terminal close --terminal term_cmd --json", got)
		}

		failRunner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_cmd_fail"),
			okResponse(),
			waitSatisfied(),
			streamResponse([]string{"FAIL", "LASSIE-EXIT:1"}, "2", "2", false),
		}}
		failExecutor := orca.NewExecutor(orca.NewClient(failRunner), store, filepath.Join(dir, "artifacts"), projects, nil, "", "sock", "lassie")
		exitCode, _, err = failExecutor.RunStepCommand(ctx, run, definition)
		if err != nil || exitCode != 1 {
			t.Fatalf("RunStepCommand() = (%d, %v), want (1, nil)", exitCode, err)
		}
		for _, call := range failRunner.calls {
			if containsAll(call.args, []string{"terminal", "close"}) {
				t.Errorf("unexpected terminal close on failed command: %v", call.args)
			}
		}
	})
}

func TestExecutorStepScript(t *testing.T) {
	ctx := context.Background()

	projectsWithStepScript := func() domain.Config {
		cfg := executorProjects()
		cfg.Defaults.Coordinator.Harness = "pi"
		project := cfg.Projects["demo"]
		project.StepScript = "/project/.lassie/step.sh"
		cfg.Projects["demo"] = project
		return cfg
	}

	fakePi := func(t *testing.T) string {
		t.Helper()
		bin := t.TempDir()
		path := filepath.Join(bin, "pi")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatalf("write fake pi: %v", err)
		}
		t.Setenv("PATH", bin)
		return path
	}

	t.Run("StartStepAgent injects worker step_script variables and uses absolute pi", func(t *testing.T) {
		piPath := fakePi(t)
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newExecutorRun(t, store, nil)
		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_w1"),
			okResponse(),
			waitSatisfied(),
			okResponse(),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), projectsWithStepScript(), nil, "", "sock", "lassie")

		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.WorkspaceID != "repo-1::/project" {
			t.Errorf("session.WorkspaceID = %q", session.WorkspaceID)
		}
		launch := flagValue(runner.calls[2].args, "--text")
		if !containsAll([]string{launch}, []string{
			"LASSIE_STEP_SCRIPT='/project/.lassie/step.sh'",
			"LASSIE_ROLE='worker'",
			"LASSIE_STEP_ID='implement'",
			"LASSIE_RUN_ID='run-1'",
			"LASSIE_PROJECT='demo'",
			"LASSIE_PROJECT_PATH='/project'",
			"LASSIE_RUN_DIR='/project'",
			"'/project/.lassie/step.sh' '" + piPath + "'",
		}) {
			t.Errorf("worker launch = %q", launch)
		}
	})

	t.Run("coordinator gets the coordinator role and socket variables", func(t *testing.T) {
		fakePi(t)
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newCoordinatorRun(t, store)
		responses := []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_c1"),
			okResponse(),
			waitSatisfied(),
			okResponse(),
		}
		responses = append(responses, briefingTurnResponses([]string{"working"})...)
		runner := &fakeRunner{responses: responses}
		settled := false
		runner.onCall = func(index int, args []string) {
			if !settled && containsAll(args, []string{"terminal", "send", "## Protocol"}) {
				settled = true
				settleRunForTest(t, store, run, domain.RunSucceeded, "done")
			}
		}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), projectsWithStepScript(), testCatalog(), "", "sock", "lassie")

		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		launch := flagValue(runner.calls[2].args, "--text")
		if !containsAll([]string{launch}, []string{
			"LASSIE_STEP_SCRIPT='/project/.lassie/step.sh'",
			"LASSIE_ROLE='coordinator'",
			"LASSIE_RUN_ID='run-1'",
			"LASSIE_SOCKET='sock'",
			"LASSIE_BIN='lassie'",
			"LASSIE_PROJECT='demo'",
			"LASSIE_PROJECT_PATH='/project'",
			"LASSIE_RUN_DIR='/project'",
		}) {
			t.Errorf("coordinator launch = %q", launch)
		}
		if strings.Contains(launch, "LASSIE_STEP_ID=") {
			t.Errorf("coordinator launch = %q, want no step id", launch)
		}
	})

	t.Run("RunStepCommand wraps /bin/bash through step_script with worker env", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		run := newExecutorRun(t, store, nil)
		definition := domain.WorkflowStep{ID: "verify", Type: domain.StepTypeCommand, Run: "make test"}
		runner := &fakeRunner{responses: []response{
			workspaceHit("repo-1::/project", "repo-1"),
			terminalCreate("term_cmd"),
			okResponse(),
			waitSatisfied(),
			streamResponse([]string{"ok", "LASSIE-EXIT:0"}, "2", "2", false),
		}}
		executor := orca.NewExecutor(orca.NewClient(runner), store, filepath.Join(dir, "artifacts"), projectsWithStepScript(), nil, "", "sock", "lassie")

		if exitCode, _, err := executor.RunStepCommand(ctx, run, definition); err != nil || exitCode != 0 {
			t.Fatalf("RunStepCommand() = (%d, %v), want (0, nil)", exitCode, err)
		}
		submission := flagValue(runner.calls[2].args, "--text")
		want := `LASSIE_PROJECT='demo' LASSIE_PROJECT_PATH='/project' LASSIE_ROLE='worker' LASSIE_RUN_DIR='/project' LASSIE_RUN_ID='run-1' LASSIE_STEP_ID='verify' LASSIE_STEP_SCRIPT='/project/.lassie/step.sh' '/project/.lassie/step.sh' /bin/bash -c 'make test'` + "; printf '\nLASSIE-EXIT:%s\n' \"$?\""
		if submission != want {
			t.Errorf("submitted command =\n%s\nwant\n%s", submission, want)
		}
	})
}

func TestExecutorAttachCommandUnsupported(t *testing.T) {
	executor := orca.NewExecutor(orca.NewClient(&fakeRunner{}), nil, "", domain.Config{}, nil, "", "", "")
	if _, err := executor.AttachCommand("term_1"); !errors.Is(err, app.ErrAttachUnsupported) {
		t.Errorf("AttachCommand() error = %v, want ErrAttachUnsupported", err)
	}
}
