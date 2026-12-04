package workflow_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/workflow"
	"github.com/kasappeal/lassie/internal/app"
)

func TestDirectoryResolve(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "quick-fix.yaml"), []byte(`version: 1
name: quick-fix
steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
`), 0o600); err != nil {
		t.Fatalf("write workflow fixture: %v", err)
	}

	t.Run("lists the available workflow names sorted", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(dir, "zz-last.yaml"), []byte(`version: 1
name: zz-last
steps:
  - id: implement
    type: agent
    prompt: ok
`), 0o600); err != nil {
			t.Fatalf("write second workflow fixture: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("not a workflow"), 0o600); err != nil {
			t.Fatalf("write non-workflow fixture: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(dir, "nested"), 0o755); err != nil {
			t.Fatalf("create directory fixture: %v", err)
		}

		names, err := workflow.NewDirectory(dir).List()
		if err != nil {
			t.Fatalf("List() unexpected error: %v", err)
		}
		if len(names) != 2 || names[0] != "quick-fix" || names[1] != "zz-last" {
			t.Errorf("names = %v, want [quick-fix zz-last] sorted", names)
		}
	})

	t.Run("resolves a named workflow into a snapshot", func(t *testing.T) {
		snapshot, err := workflow.NewDirectory(dir).Resolve("quick-fix")
		if err != nil {
			t.Fatalf("Resolve() unexpected error: %v", err)
		}
		if snapshot.Name != "quick-fix" {
			t.Errorf("snapshot name = %q, want quick-fix", snapshot.Name)
		}
		if len(snapshot.Steps) != 1 || snapshot.Steps[0].Prompt != "Fix {{ task.input }}" {
			t.Errorf("snapshot steps = %+v, want the resolved implement step", snapshot.Steps)
		}
	})

	t.Run("reports missing workflows through the port sentinel", func(t *testing.T) {
		_, err := workflow.NewDirectory(dir).Resolve("missing")
		if !errors.Is(err, app.ErrWorkflowNotFound) {
			t.Fatalf("Resolve() error = %v, want app.ErrWorkflowNotFound", err)
		}
	})

	t.Run("reports invalid names as missing workflows", func(t *testing.T) {
		for _, name := range []string{"", "../escape", "a/b"} {
			_, err := workflow.NewDirectory(dir).Resolve(name)
			if !errors.Is(err, app.ErrWorkflowNotFound) {
				t.Fatalf("Resolve(%q) error = %v, want app.ErrWorkflowNotFound", name, err)
			}
		}
	})
}
