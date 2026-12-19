package workflow_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/workflow"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func agentStep(id, prompt string) domain.WorkflowStep {
	return domain.WorkflowStep{ID: id, Type: domain.StepTypeAgent, Prompt: prompt}
}

func TestDirectoryCatalogAndGet(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	write("zeta.yaml", "version: 1\nname: zeta\ndescription: Zeta\nsteps:\n  - id: run\n    type: command\n    run: echo zeta\n")
	write("broken.yaml", "version: 1\nname: broken\nsteps:\n  - id: run\n    type: command\n    run: \"\"\n")

	directory := workflow.NewDirectory(dir)
	entries, err := directory.Catalog()
	if err != nil {
		t.Fatalf("Catalog() error: %v", err)
	}
	if len(entries) != 2 || entries[0].Name != "broken" || entries[1].Name != "zeta" {
		t.Fatalf("Catalog() = %+v, want broken then zeta", entries)
	}
	if entries[0].Valid || len(entries[0].Diagnostics) != 1 || !strings.Contains(entries[0].Diagnostics[0], "command run value is required") {
		t.Errorf("invalid entry = %+v, want valid false with load error diagnostic", entries[0])
	}
	if !entries[1].Valid || entries[1].Description != "Zeta" || len(entries[1].Steps) != 1 || len(entries[1].Revision) != 64 {
		t.Errorf("valid entry = %+v, want loaded workflow with sha256 revision", entries[1])
	}
	if entries[1].Modified == "" || entries[1].Path != filepath.Join(dir, "zeta.yaml") {
		t.Errorf("valid entry missing modified/path: %+v", entries[1])
	}

	got, err := directory.Get("zeta")
	if err != nil {
		t.Fatalf("Get(zeta) error: %v", err)
	}
	if got.Revision != entries[1].Revision || got.Name != "zeta" {
		t.Errorf("Get(zeta) = %+v, want same revision as catalog", got)
	}
	if _, err := directory.Get("missing"); !errors.Is(err, app.ErrWorkflowNotFound) {
		t.Errorf("Get(missing) error = %v, want ErrWorkflowNotFound", err)
	}
	if _, err := directory.Get("../escape"); !errors.Is(err, app.ErrWorkflowNotFound) {
		t.Errorf("Get(../escape) error = %v, want ErrWorkflowNotFound", err)
	}
}

func TestDirectoryCreateUpdateDelete(t *testing.T) {
	dir := t.TempDir()
	directory := workflow.NewDirectory(dir)
	first := app.WorkflowCandidate{
		Name:        "quick-fix",
		Description: "Fix a task",
		Steps: []domain.WorkflowStep{
			agentStep("implement", "Fix {{ task.input }}"),
			{ID: "verify", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
				{ID: "test", Type: domain.StepTypeCommand, Run: "go test ./..."},
				{ID: "lint", Type: domain.StepTypeCommand, Run: "go vet ./..."},
			}},
		},
	}

	created, err := directory.Create(first)
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if !created.Valid || created.Description != first.Description || len(created.Steps) != 2 || len(created.Revision) != 64 {
		t.Fatalf("Create() entry = %+v", created)
	}
	path := filepath.Join(dir, "quick-fix.yaml")
	loaded, err := workflow.Load(path)
	if err != nil {
		t.Fatalf("Load(created) error: %v", err)
	}
	if loaded.Name != "quick-fix" || loaded.Steps[0].Prompt != "Fix {{ task.input }}" || len(loaded.Steps[1].Steps) != 2 {
		t.Errorf("loaded created workflow = %+v", loaded)
	}
	if _, err := os.Stat(filepath.Join(dir, ".quick-fix.yaml.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temporary file left behind: %v", err)
	}

	if _, err := directory.Create(first); !errors.Is(err, app.ErrWorkflowExists) {
		t.Errorf("duplicate Create() error = %v, want ErrWorkflowExists", err)
	}
	bad := first
	bad.Name = "../escape"
	if _, err := directory.Create(bad); !errors.Is(err, app.ErrWorkflowNameInvalid) {
		t.Errorf("invalid name Create() error = %v, want ErrWorkflowNameInvalid", err)
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	updatedCandidate := first
	updatedCandidate.Description = "Changed"
	if _, err := directory.Update(updatedCandidate, "stale-revision"); !errors.Is(err, app.ErrWorkflowStale) {
		t.Fatalf("Update(stale) error = %v, want ErrWorkflowStale", err)
	}
	afterStale, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterStale) != string(before) {
		t.Error("stale Update changed the file")
	}

	updated, err := directory.Update(updatedCandidate, created.Revision)
	if err != nil {
		t.Fatalf("Update() error: %v", err)
	}
	if updated.Description != "Changed" {
		t.Errorf("updated description = %q, want Changed", updated.Description)
	}
	if updated.Revision == created.Revision {
		t.Error("revision did not change after content change")
	}

	if err := directory.Delete("quick-fix"); err != nil {
		t.Fatalf("Delete() error: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workflow file still exists after Delete: %v", err)
	}
	if err := directory.Delete("quick-fix"); !errors.Is(err, app.ErrWorkflowNotFound) {
		t.Errorf("second Delete() error = %v, want ErrWorkflowNotFound", err)
	}
}

func TestDirectorySaveValidationWritesNothing(t *testing.T) {
	dir := t.TempDir()
	directory := workflow.NewDirectory(dir)

	candidate := app.WorkflowCandidate{
		Name: "verify",
		Steps: []domain.WorkflowStep{
			agentStep("lint", ""),
			{ID: "checks", Type: domain.StepTypeParallel, MaxAttempts: 2, Steps: []domain.WorkflowStep{
				{ID: "test", Type: domain.StepTypeCommand, Run: "go test"},
			}},
			{ID: "missing-prompt-file", Type: domain.StepTypeAgent, PromptFile: "prompts/missing.md"},
		},
	}
	_, err := directory.Create(candidate)
	var validationErr *app.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("Create() error = %v, want *app.ValidationError", err)
	}
	fields := map[string]string{}
	for _, field := range validationErr.Fields {
		fields[field.Field] = field.Message
	}
	for _, want := range []string{"steps[0].prompt", "steps[1].max_attempts", "steps[1].steps"} {
		if _, ok := fields[want]; !ok {
			t.Errorf("validation fields missing %q: %+v", want, validationErr.Fields)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "verify.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Error("invalid candidate was written")
	}

	// A readable prompt_file check is relative to the workflow directory.
	valid := app.WorkflowCandidate{
		Name:  "prompt-file",
		Steps: []domain.WorkflowStep{{ID: "write", Type: domain.StepTypeAgent, PromptFile: "missing.md"}},
	}
	_, err = directory.Create(valid)
	validationErr = nil
	if !errors.As(err, &validationErr) {
		t.Fatalf("Create(missing prompt_file) error = %v, want *app.ValidationError", err)
	}
	if len(validationErr.Fields) != 1 || validationErr.Fields[0].Field != "steps[0].prompt_file" || !strings.Contains(validationErr.Fields[0].Message, `read prompt for step "write"`) {
		t.Errorf("prompt_file validation = %+v", validationErr.Fields)
	}
	if _, err := os.Stat(filepath.Join(dir, "prompt-file.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Error("missing prompt_file candidate was written")
	}

	if err := os.WriteFile(filepath.Join(dir, "missing.md"), []byte("prompt text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := directory.Create(valid); err != nil {
		t.Fatalf("Create(with readable prompt_file) error: %v", err)
	}

	promptsDir := filepath.Join(dir, "prompts")
	if err := os.MkdirAll(promptsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(promptsDir, "plan.md"), []byte("nested prompt"), 0o600); err != nil {
		t.Fatal(err)
	}
	nested := app.WorkflowCandidate{
		Name:  "nested-prompt",
		Steps: []domain.WorkflowStep{{ID: "write", Type: domain.StepTypeAgent, PromptFile: "prompts/plan.md"}},
	}
	if _, err := directory.Create(nested); err != nil {
		t.Fatalf("Create(with nested readable prompt_file) error: %v", err)
	}
}

func TestDirectoryRejectsEscapingPromptFiles(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(parent, "outside.md")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	directory := workflow.NewDirectory(dir)

	for _, tc := range []struct {
		name       string
		promptFile string
	}{
		{name: "parent traversal", promptFile: "../outside.md"},
		{name: "nested traversal", promptFile: "prompts/../../outside.md"},
		{name: "absolute path", promptFile: outside},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := directory.Create(app.WorkflowCandidate{
				Name:  "traverse",
				Steps: []domain.WorkflowStep{{ID: "write", Type: domain.StepTypeAgent, PromptFile: tc.promptFile}},
			})
			var validationErr *app.ValidationError
			if !errors.As(err, &validationErr) {
				t.Fatalf("Create() error = %v, want *app.ValidationError", err)
			}
			if len(validationErr.Fields) != 1 || validationErr.Fields[0].Field != "steps[0].prompt_file" || !strings.Contains(validationErr.Fields[0].Message, "prompt_file") {
				t.Errorf("validation fields = %+v", validationErr.Fields)
			}
			if _, err := os.Stat(filepath.Join(dir, "traverse.yaml")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("escaping prompt_file candidate was written: %v", err)
			}
		})
	}
}

func TestDirectoryCreateMakesWorkflowsDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "workflows")
	directory := workflow.NewDirectory(dir)
	candidate := app.WorkflowCandidate{
		Name:  "first",
		Steps: []domain.WorkflowStep{agentStep("implement", "Fix {{ task.input }}")},
	}
	if _, err := directory.Create(candidate); err != nil {
		t.Fatalf("Create() in fresh dir error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "first.yaml")); err != nil {
		t.Fatalf("created workflow file missing: %v", err)
	}
}

func TestDirectoryUpdatePreservesFileMode(t *testing.T) {
	dir := t.TempDir()
	directory := workflow.NewDirectory(dir)
	candidate := app.WorkflowCandidate{
		Name:        "private",
		Description: "Private workflow",
		Steps:       []domain.WorkflowStep{agentStep("implement", "Fix {{ task.input }}")},
	}
	created, err := directory.Create(candidate)
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	path := filepath.Join(dir, "private.yaml")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	candidate.Description = "Updated private workflow"
	updated, err := directory.Update(candidate, created.Revision)
	if err != nil {
		t.Fatalf("Update() error: %v", err)
	}
	if updated.Revision == created.Revision {
		t.Error("revision did not change")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode after update = %o, want 600", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, ".private.yaml.tmp")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temporary file left behind after update: %v", err)
	}
}

func TestDirectoryWriteDoesNotFollowTemporarySymlink(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "workflows")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(parent, "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	tmpPath := filepath.Join(dir, ".safe.yaml.tmp")
	if err := os.Symlink(victim, tmpPath); err != nil {
		t.Fatal(err)
	}
	directory := workflow.NewDirectory(dir)
	candidate := app.WorkflowCandidate{
		Name:  "safe",
		Steps: []domain.WorkflowStep{agentStep("implement", "Do it")},
	}
	if _, err := directory.Create(candidate); err == nil {
		t.Fatal("Create() error = nil with pre-existing temp symlink, want error")
	}
	content, err := os.ReadFile(victim)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "keep" {
		t.Errorf("victim content = %q, want keep", content)
	}
	if _, err := os.Stat(filepath.Join(dir, "safe.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workflow file was written despite temp symlink: %v", err)
	}
}

func TestDirectorySaveKeepsHarnessParams(t *testing.T) {
	dir := t.TempDir()
	directory := workflow.NewDirectory(dir)
	withParams := agentStep("review", "Review")
	withParams.HarnessParams = []string{"--allowedTools", "Bash(go test:*)"}
	cleared := agentStep("fix", "Fix")
	cleared.HarnessParams = []string{}
	inherited := agentStep("check", "Check")
	if _, err := directory.Create(app.WorkflowCandidate{
		Name:        "params",
		Description: "Keeps harness params",
		Steps:       []domain.WorkflowStep{withParams, cleared, inherited},
	}); err != nil {
		t.Fatalf("Create() error: %v", err)
	}

	loaded, err := workflow.Load(filepath.Join(dir, "params.yaml"))
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if got := loaded.Steps[0].HarnessParams; strings.Join(got, " ") != "--allowedTools Bash(go test:*)" {
		t.Errorf("review HarnessParams = %q, want the saved list", got)
	}
	if got := loaded.Steps[1].HarnessParams; got == nil || len(got) != 0 {
		t.Errorf("fix HarnessParams = %#v, want an explicit empty list", got)
	}
	if got := loaded.Steps[2].HarnessParams; got != nil {
		t.Errorf("check HarnessParams = %#v, want nil (inherit)", got)
	}
}
