package herdr_test

import (
	"context"
	"encoding/json"
	"os"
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

func writeResultFile(t *testing.T, artifactsDir, dirRunID string, result herdr.StepResult) {
	t.Helper()

	directory := filepath.Join(artifactsDir, dirRunID)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("create artifacts directory: %v", err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatalf("encode result: %v", err)
	}
	path := filepath.Join(directory, "result-implement.json")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatalf("write result file: %v", err)
	}
}

func TestExecutorExecute(t *testing.T) {
	ctx := context.Background()
	createdSession := []response{
		{output: `{"id":"x","result":{"type":"workspace_list","workspaces":[]}}`},
		{output: `{"id":"x","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"collie/demo"}}}`},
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
		writeResultFile(t, artifacts, run.ID, herdr.StepResult{
			RunID: run.ID, StepID: "implement", Status: "succeeded", Summary: "fixed the validation",
		})

		runner := &fakeRunner{responses: append(append([]response{}, createdSession...), response{
			output: `{"id":"x","result":{"type":"agent_status","status":"done"}}`,
		})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts)

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "fixed the validation" {
			t.Errorf("outcome = %+v, want the implement summary", outcome)
		}

		if len(runner.calls) != 5 {
			t.Fatalf("herdr calls = %d, want workspace list, create, tab, agent start, prompt", len(runner.calls))
		}
		promptCall := runner.calls[4]
		if !strings.Contains(promptCall.args[3], "Fix the validation error") {
			t.Errorf("prompt text = %q, want the rendered task input", promptCall.args[3])
		}
		wantResultPath := filepath.Join(artifacts, run.ID, "result-implement.json")
		for _, fragment := range []string{wantResultPath, `"run_id"`, `"status": "succeeded" or "failed"`} {
			if !strings.Contains(promptCall.args[3], fragment) {
				t.Errorf("prompt text = %q, want the result contract fragment %q", promptCall.args[3], fragment)
			}
		}
		if !containsAll(promptCall.args, []string{"--wait", "--until", "done", "idle", "blocked", "unknown"}) {
			t.Errorf("prompt args = %v, want wait with until states", promptCall.args)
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
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts)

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

		runner := &fakeRunner{responses: append(append([]response{}, createdSession...), response{
			output: `{"id":"x","result":{"type":"agent_status","status":"done"}}`,
		})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts)

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || !strings.Contains(outcome.NeedsUser.Reason, "no valid result") {
			t.Fatalf("outcome = %+v, want NeedsUser for the missing result", outcome)
		}
	})

	t.Run("rejects results that do not match the run", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, nil)
		writeResultFile(t, artifacts, run.ID, herdr.StepResult{
			RunID: "other-run", StepID: "implement", Status: "succeeded", Summary: "stale",
		})

		runner := &fakeRunner{responses: append(append([]response{}, createdSession...), response{
			output: `{"id":"x","result":{"type":"agent_status","status":"done"}}`,
		})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts)

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || !strings.Contains(outcome.NeedsUser.Reason, "other-run") {
			t.Fatalf("outcome = %+v, want NeedsUser naming the mismatch", outcome)
		}
	})

	t.Run("sends unknown result statuses to the user", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "collie.db"))
		if err != nil {
			t.Fatalf("open store: %v", err)
		}
		defer store.Close()
		artifacts := filepath.Join(dir, "artifacts")
		run := newExecutorRun(t, store, nil)
		writeResultFile(t, artifacts, run.ID, herdr.StepResult{
			RunID: run.ID, StepID: "implement", Status: "done", Summary: "ambiguous",
		})

		runner := &fakeRunner{responses: append(append([]response{}, createdSession...), response{
			output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"done"}}}`,
		})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts)

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if outcome.NeedsUser == nil || !strings.Contains(outcome.NeedsUser.Reason, `"done"`) {
			t.Fatalf("outcome = %+v, want NeedsUser for the unknown status", outcome)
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
		writeResultFile(t, artifacts, run.ID, herdr.StepResult{
			RunID: run.ID, StepID: "implement", Status: "failed", Summary: "tests still fail",
		})

		runner := &fakeRunner{responses: append(append([]response{}, createdSession...), response{
			output: `{"id":"x","result":{"type":"agent_status","status":"done"}}`,
		})}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts)

		_, err = executor.Execute(ctx, run, "/worktree")
		if err == nil || !strings.Contains(err.Error(), "tests still fail") {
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
		writeResultFile(t, artifacts, run.ID, herdr.StepResult{
			RunID: run.ID, StepID: "implement", Status: "succeeded", Summary: "recovered work",
		})

		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"idle"}}}`},
		}}
		executor := herdr.NewExecutor(herdr.NewClient(runner), store, artifacts)

		outcome, err := executor.Execute(ctx, run, "/worktree")
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "recovered work" {
			t.Errorf("outcome = %+v, want the recovered summary", outcome)
		}
		if len(runner.calls) != 1 || runner.calls[0].args[0] != "agent" || runner.calls[0].args[1] != "wait" {
			t.Errorf("calls = %+v, want a single agent wait without prompting", runner.calls)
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
