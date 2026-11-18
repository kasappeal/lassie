package fake_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/kasappeal/Collie/internal/adapters/executor/fake"
	"github.com/kasappeal/Collie/internal/domain"
)

func TestFakeExecutorExecute(t *testing.T) {
	ctx := context.Background()
	worktrees := filepath.Join(t.TempDir(), "worktrees")
	artifacts := filepath.Join(t.TempDir(), "artifacts")
	runDir := filepath.Join(worktrees, "run-1")

	run := domain.TaskRun{
		ID: "run-1",
		Task: domain.Task{
			ID:    "task-1",
			Input: "Fix the validation error",
		},
		Workflow: domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
			},
		},
		Steps: []domain.StepRun{
			{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepPending},
		},
	}

	t.Run("settles every step and writes the result file", func(t *testing.T) {
		outcome, err := fake.New(artifacts).Execute(ctx, run, runDir)
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].StepID != "implement" {
			t.Fatalf("outcome steps = %+v, want the implement step", outcome.Steps)
		}
		if outcome.Steps[0].Summary == "" {
			t.Error("step summary is empty")
		}

		content, err := os.ReadFile(filepath.Join(artifacts, run.ID, "result.json"))
		if err != nil {
			t.Fatalf("read result file: %v", err)
		}
		var result fake.Result
		if err := json.Unmarshal(content, &result); err != nil {
			t.Fatalf("decode result file: %v", err)
		}
		if result.Status != "succeeded" {
			t.Errorf("result status = %q, want succeeded", result.Status)
		}
		if result.RunID != run.ID {
			t.Errorf("result run id = %q, want %q", result.RunID, run.ID)
		}
		if result.RunDir != runDir {
			t.Errorf("result run dir = %q, want %q", result.RunDir, runDir)
		}
	})

	t.Run("fails deterministically on marked inputs", func(t *testing.T) {
		failing := run
		failing.Task.Input = "please fail"

		_, err := fake.New(t.TempDir()).Execute(ctx, failing, runDir)
		if err == nil {
			t.Fatal("Execute() error = nil, want deterministic failure")
		}
	})
}
