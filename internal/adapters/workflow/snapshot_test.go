package workflow

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotResolvesPromptFiles(t *testing.T) {
	directory := t.TempDir()
	workflowPath := filepath.Join(directory, "workflows", "planned-change.yaml")
	promptPath := filepath.Join(directory, "workflows", "prompts", "plan.md")
	writeTestFile(t, promptPath, "Plan {{ task.input }} without changing files.\n")
	writeTestFile(t, workflowPath, `
version: 1
name: planned-change
steps:
  - id: plan
    type: agent
    prompt_file: prompts/plan.md
  - id: implement
    type: agent
    prompt: Implement the plan.
`)

	snapshot, err := Snapshot(workflowPath)
	if err != nil {
		t.Fatalf("Snapshot() unexpected error: %v", err)
	}

	if snapshot.Steps[0].Prompt != "Plan {{ task.input }} without changing files.\n" {
		t.Errorf("resolved prompt = %q, want prompt file content", snapshot.Steps[0].Prompt)
	}
	if snapshot.Steps[0].PromptFile != "" {
		t.Errorf("PromptFile = %q, want resolved snapshot to clear it", snapshot.Steps[0].PromptFile)
	}
	if snapshot.Steps[1].Prompt != "Implement the plan." {
		t.Errorf("inline prompt = %q, want original inline prompt", snapshot.Steps[1].Prompt)
	}

	writeTestFile(t, promptPath, "Changed after snapshot creation.\n")
	if snapshot.Steps[0].Prompt != "Plan {{ task.input }} without changing files.\n" {
		t.Fatal("snapshot changed after editing the source prompt file")
	}
}

func TestSnapshotResolvesParallelChildPromptFiles(t *testing.T) {
	directory := t.TempDir()
	workflowPath := filepath.Join(directory, "verify.yaml")
	writeTestFile(t, filepath.Join(directory, "review.md"), "Review {{ task.input }}.\n")
	writeTestFile(t, workflowPath, `
version: 1
name: verify
steps:
  - id: verify
    type: parallel
    steps:
      - id: test
        type: command
        run: make test
      - id: review
        type: agent
        prompt_file: review.md
`)

	snapshot, err := Snapshot(workflowPath)
	if err != nil {
		t.Fatalf("Snapshot() unexpected error: %v", err)
	}
	review := snapshot.Steps[0].Steps[1]
	if review.Prompt != "Review {{ task.input }}.\n" || review.PromptFile != "" {
		t.Errorf("review child = %+v, want the resolved prompt file", review)
	}
}

func TestSnapshotRejectsInvalidPromptFiles(t *testing.T) {
	t.Run("missing file", func(t *testing.T) {
		directory := t.TempDir()
		workflowPath := filepath.Join(directory, "workflow.yaml")
		writeTestFile(t, workflowPath, `
version: 1
name: quick-fix
steps:
  - id: implement
    type: agent
    prompt_file: missing.md
`)

		_, err := Snapshot(workflowPath)
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("Snapshot() error = %v, want os.ErrNotExist", err)
		}
	})

	t.Run("empty file", func(t *testing.T) {
		directory := t.TempDir()
		workflowPath := filepath.Join(directory, "workflow.yaml")
		writeTestFile(t, filepath.Join(directory, "empty.md"), "")
		writeTestFile(t, workflowPath, `
version: 1
name: quick-fix
steps:
  - id: implement
    type: agent
    prompt_file: empty.md
`)

		if _, err := Snapshot(workflowPath); err == nil {
			t.Fatal("Snapshot() error = nil, want empty prompt error")
		}
	})
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create test directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write test file: %v", err)
	}
}
