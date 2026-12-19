package workflow

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/kasappeal/lassie/internal/domain"
)

func TestLoad(t *testing.T) {
	path := writeWorkflow(t, `
version: 1
name: planned-change
description: Plan, approve, implement, and test a change.
steps:
  - id: plan
    type: agent
    harness: pi
    harness_params: ["--allowedTools", "Bash(go test:*)"]
    model: opencode-go/kimi-k3.1-pro
    prompt: |
      Plan this task for {{ project.name }}:
      {{ task.input }}
  - id: approve-plan
    type: approval
    title: Approve plan
    message: "{{ steps.plan.summary }}"
  - id: implement
    type: agent
    max_attempts: 3
    prompt: |
      Implement this plan:
      {{ steps.plan.summary }}
  - id: test
    type: command
    run: go test ./...
`)

	workflow, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if workflow.Name != "planned-change" {
		t.Errorf("Name = %q, want planned-change", workflow.Name)
	}
	if len(workflow.Steps) != 4 {
		t.Fatalf("len(Steps) = %d, want 4", len(workflow.Steps))
	}
	plan := workflow.Steps[0]
	if plan.Type != domain.StepTypeAgent || plan.Harness != "pi" {
		t.Errorf("plan step = %+v, want pi agent step", plan)
	}
	if want := []string{"--allowedTools", "Bash(go test:*)"}; !slices.Equal(plan.HarnessParams, want) {
		t.Errorf("HarnessParams = %q, want %q", plan.HarnessParams, want)
	}
	if plan.Model != "opencode-go/kimi-k3.1-pro" {
		t.Errorf("Model = %q, want configured model", plan.Model)
	}
	if workflow.Steps[1].Type != domain.StepTypeApproval {
		t.Errorf("approval type = %q, want approval", workflow.Steps[1].Type)
	}
	if plan.MaxAttempts != 1 {
		t.Errorf("default MaxAttempts = %d, want 1", plan.MaxAttempts)
	}
	if workflow.Steps[2].MaxAttempts != 3 {
		t.Errorf("explicit MaxAttempts = %d, want 3", workflow.Steps[2].MaxAttempts)
	}
	if workflow.Steps[3].Run != "go test ./..." {
		t.Errorf("command = %q, want go test ./...", workflow.Steps[3].Run)
	}
}

func TestLoadParallelGroup(t *testing.T) {
	path := writeWorkflow(t, `
version: 1
name: verify
description: Implement, then check in parallel.
steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
  - id: verify
    type: parallel
    steps:
      - id: test
        type: command
        run: make test
      - id: review
        type: agent
        max_attempts: 2
        prompt: Review {{ steps.implement.summary }}
  - id: summarize
    type: agent
    prompt: "{{ steps.test.summary }} {{ steps.review.summary }}"
`)

	workflow, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	group := workflow.Steps[1]
	if group.Type != domain.StepTypeParallel || len(group.Steps) != 2 {
		t.Fatalf("group = %+v, want a parallel group with two children", group)
	}
	if group.MaxAttempts != 0 {
		t.Errorf("group MaxAttempts = %d, want 0 (children own the budget)", group.MaxAttempts)
	}
	if group.Steps[0].MaxAttempts != 1 || group.Steps[1].MaxAttempts != 2 {
		t.Errorf("child MaxAttempts = %d, %d, want 1, 2", group.Steps[0].MaxAttempts, group.Steps[1].MaxAttempts)
	}
}

func TestLoadClaudeStep(t *testing.T) {
	path := writeWorkflow(t, `
version: 1
name: claude-step
steps:
  - id: review
    type: agent
    harness: claude
    model: opus
    thinking: max
    prompt: Review {{ task.input }}
  - id: fix
    type: agent
    thinking: minimal
    prompt: Fix it
`)
	workflow, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if got := workflow.Steps[0]; got.Harness != "claude" || got.Thinking != "max" {
		t.Errorf("review step = %+v, want a claude step with thinking max", got)
	}
}

func TestLoadRejectsInvalidWorkflow(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "malformed YAML", content: "version: ["},
		{name: "unknown field", content: "version: 1\nname: test\nunknown: true\nsteps: []\n"},
		{name: "unsupported version", content: "version: 2\nname: test\nsteps: []\n"},
		{name: "missing name", content: "version: 1\nsteps:\n  - id: build\n    type: agent\n    prompt: Build\n"},
		{name: "missing steps", content: "version: 1\nname: test\nsteps: []\n"},
		{name: "missing step id", content: "version: 1\nname: test\nsteps:\n  - type: agent\n    prompt: Build\n"},
		{name: "duplicate step id", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    prompt: Build\n  - id: build\n    type: agent\n    prompt: Again\n"},
		{name: "unsupported type", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: unknown\n"},
		{name: "claude step with a pi-only thinking level", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    harness: claude\n    thinking: off\n    prompt: Build\n"},
		{name: "step without harness with an unknown thinking level", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    thinking: aggressive\n    prompt: Build\n"},
		{name: "unsupported harness", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    harness: other\n    prompt: Build\n"},
		{name: "missing agent prompt", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n"},
		{name: "both prompt fields", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    prompt: Build\n    prompt_file: build.md\n"},
		{name: "absolute prompt file", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    prompt_file: /tmp/build.md\n"},
		{name: "escaping prompt file", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    prompt_file: ../escape.md\n"},
		{name: "missing approval title", content: "version: 1\nname: test\nsteps:\n  - id: approve\n    type: approval\n"},
		{name: "approval with model", content: "version: 1\nname: test\nsteps:\n  - id: approve\n    type: approval\n    title: Approve\n    model: test\n"},
		{name: "missing command", content: "version: 1\nname: test\nsteps:\n  - id: test\n    type: command\n"},
		{name: "command with harness", content: "version: 1\nname: test\nsteps:\n  - id: test\n    type: command\n    run: go test ./...\n    harness: pi\n"},
		{name: "command with harness_params", content: "version: 1\nname: test\nsteps:\n  - id: test\n    type: command\n    run: go test ./...\n    harness_params: [--x]\n"},
		{name: "approval with harness_params", content: "version: 1\nname: test\nsteps:\n  - id: approve\n    type: approval\n    title: Approve\n    harness_params: [--x]\n"},
		{name: "group with harness_params", content: "version: 1\nname: test\nsteps:\n  - id: verify\n    type: parallel\n    harness_params: [--x]\n    steps:\n      - id: a\n        type: command\n        run: a\n      - id: b\n        type: command\n        run: b\n"},
		{name: "unknown variable", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    prompt: \"{{ task.unknown }}\"\n"},
		{name: "later step reference", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    prompt: \"{{ steps.review.summary }}\"\n  - id: review\n    type: agent\n    prompt: Review\n"},
		{name: "self reference", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    prompt: \"{{ steps.build.summary }}\"\n"},
		{name: "malformed variable", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    prompt: \"{{ task.input\"\n"},
		{name: "zero max_attempts", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    max_attempts: 0\n    prompt: Build\n"},
		{name: "group with max_attempts", content: "version: 1\nname: test\nsteps:\n  - id: verify\n    type: parallel\n    max_attempts: 2\n    steps:\n      - id: a\n        type: command\n        run: a\n      - id: b\n        type: command\n        run: b\n"},
		{name: "group child with zero max_attempts", content: "version: 1\nname: test\nsteps:\n  - id: verify\n    type: parallel\n    steps:\n      - id: a\n        type: command\n        run: a\n        max_attempts: 0\n      - id: b\n        type: command\n        run: b\n"},
		{name: "group child with unknown field", content: "version: 1\nname: test\nsteps:\n  - id: verify\n    type: parallel\n    steps:\n      - id: a\n        type: command\n        run: a\n        unknown: true\n      - id: b\n        type: command\n        run: b\n"},
		{name: "negative max_attempts", content: "version: 1\nname: test\nsteps:\n  - id: build\n    type: agent\n    max_attempts: -2\n    prompt: Build\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeWorkflow(t, tt.content)
			if _, err := Load(path); err == nil {
				t.Fatal("Load() error = nil, want validation or decoding error")
			}
		})
	}
}

func TestLoadMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	_, err := Load(path)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load() error = %v, want os.ErrNotExist", err)
	}
}

func writeWorkflow(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "workflow.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write test workflow: %v", err)
	}
	return path
}
