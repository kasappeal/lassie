package app_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type fakeWorkflowStore struct {
	entries   []app.WorkflowFileEntry
	created   []app.WorkflowCandidate
	updated   []app.WorkflowCandidate
	deleted   []string
	updateRev string
	err       error
}

func (f *fakeWorkflowStore) Catalog() ([]app.WorkflowFileEntry, error) {
	return f.entries, f.err
}

func (f *fakeWorkflowStore) Get(name string) (app.WorkflowFileEntry, error) {
	for _, entry := range f.entries {
		if entry.Name == name {
			return entry, nil
		}
	}
	return app.WorkflowFileEntry{}, app.ErrWorkflowNotFound
}

func (f *fakeWorkflowStore) Create(candidate app.WorkflowCandidate) (app.WorkflowFileEntry, error) {
	f.created = append(f.created, candidate)
	if f.err != nil {
		return app.WorkflowFileEntry{}, f.err
	}
	return app.WorkflowFileEntry{Name: candidate.Name, Description: candidate.Description, Steps: candidate.Steps, Valid: true, Diagnostics: []string{}}, nil
}

func (f *fakeWorkflowStore) Update(candidate app.WorkflowCandidate, revision string) (app.WorkflowFileEntry, error) {
	f.updated = append(f.updated, candidate)
	f.updateRev = revision
	if f.err != nil {
		return app.WorkflowFileEntry{}, f.err
	}
	return app.WorkflowFileEntry{Name: candidate.Name, Description: candidate.Description, Steps: candidate.Steps, Valid: true, Diagnostics: []string{}}, nil
}

func (f *fakeWorkflowStore) Delete(name string) error {
	f.deleted = append(f.deleted, name)
	return f.err
}

type fakeEditorReloader struct {
	calls int
	err   error
}

func (f *fakeEditorReloader) Reload(ctx context.Context) (app.ReloadOutcome, error) {
	f.calls++
	return app.ReloadOutcome{}, f.err
}

func workflowConfig(allowlists map[string][]string) domain.Config {
	cfg := domain.Config{Projects: map[string]domain.Project{}}
	for name, workflows := range allowlists {
		cfg.Projects[name] = domain.Project{Name: name, Workflows: workflows}
	}
	return cfg
}

func TestWorkflowEditorCatalogAndGetMergeConfig(t *testing.T) {
	dir := t.TempDir()
	store := &fakeWorkflowStore{entries: []app.WorkflowFileEntry{{
		Name:        "quick-fix",
		Path:        filepath.Join(dir, "quick-fix.yaml"),
		Revision:    "rev-1",
		Modified:    "2026-01-01T00:00:00Z",
		Valid:       true,
		Diagnostics: []string{},
		Steps: []domain.WorkflowStep{
			{ID: "lint", Type: domain.StepTypeAgent, PromptFile: "prompts/missing.md"},
			{ID: "fix", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
				{ID: "a", Type: domain.StepTypeAgent, Prompt: "A"},
				{ID: "b", Type: domain.StepTypeAgent, Prompt: "B"},
			}},
			{ID: "verify", Type: domain.StepTypeCommand, Run: "go test ./..."},
		},
	}}}
	config := app.NewConfigSource(workflowConfig(map[string][]string{
		"website": {"quick-fix"},
		"lassie":  {"quick-fix"},
	}))
	editor := app.NewWorkflowEditor(store, config, &fakeEditorReloader{})

	details, err := editor.Catalog(context.Background())
	if err != nil {
		t.Fatalf("Catalog() error: %v", err)
	}
	if len(details) != 1 {
		t.Fatalf("Catalog() len = %d, want 1", len(details))
	}
	detail := details[0]
	if detail.StepSummary != "lint → fix (2 in parallel) → verify" {
		t.Errorf("StepSummary = %q", detail.StepSummary)
	}
	if len(detail.AllowingProjects) != 2 || detail.AllowingProjects[0] != "lassie" || detail.AllowingProjects[1] != "website" {
		t.Errorf("AllowingProjects = %v, want sorted [lassie website]", detail.AllowingProjects)
	}
	if detail.Diagnostics == nil || len(detail.Diagnostics) != 2 {
		t.Fatalf("Diagnostics = %v, want missing description and prompt_file diagnostics", detail.Diagnostics)
	}
	joined := strings.Join(detail.Diagnostics, "\n")
	if !strings.Contains(joined, "has no description") || !strings.Contains(joined, `read prompt for step "lint"`) {
		t.Errorf("Diagnostics = %v", detail.Diagnostics)
	}

	got, err := editor.Get(context.Background(), "quick-fix")
	if err != nil {
		t.Fatalf("Get() error: %v", err)
	}
	if got.Revision != "rev-1" || got.StepSummary != detail.StepSummary {
		t.Errorf("Get() = %+v", got)
	}
}

func TestWorkflowEditorSavePipeline(t *testing.T) {
	store := &fakeWorkflowStore{}
	config := app.NewConfigSource(workflowConfig(map[string][]string{"lassie": {"quick-fix"}}))
	reloader := &fakeEditorReloader{}
	editor := app.NewWorkflowEditor(store, config, reloader)
	candidate := app.WorkflowCandidate{Name: "quick-fix", Description: "Fix it", Steps: []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix"}}}

	// Allowlisted workflow with no description is rejected before touching the store.
	noDescription := candidate
	noDescription.Description = ""
	_, err := editor.Create(context.Background(), noDescription)
	var validationErr *app.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("Create(no description) error = %v, want *app.ValidationError", err)
	}
	if len(validationErr.Fields) != 1 || validationErr.Fields[0].Field != "description" || !strings.Contains(validationErr.Fields[0].Message, "lassie") {
		t.Errorf("validation fields = %+v", validationErr.Fields)
	}
	if len(store.created) != 0 || reloader.calls != 0 {
		t.Errorf("rejected create touched store/reloader: created=%d reloads=%d", len(store.created), reloader.calls)
	}

	if _, err := editor.Create(context.Background(), candidate); err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if len(store.created) != 1 || reloader.calls != 1 {
		t.Errorf("Create() store=%d reloads=%d, want 1/1", len(store.created), reloader.calls)
	}
	if _, err := editor.Update(context.Background(), candidate, "rev-1"); err != nil {
		t.Fatalf("Update() error: %v", err)
	}
	if len(store.updated) != 1 || store.updateRev != "rev-1" || reloader.calls != 2 {
		t.Errorf("Update() updated=%d rev=%q reloads=%d", len(store.updated), store.updateRev, reloader.calls)
	}
}

func TestWorkflowEditorReloadFailureAndNilReloader(t *testing.T) {
	store := &fakeWorkflowStore{}
	initial := workflowConfig(map[string][]string{"lassie": {"quick-fix"}})
	config := app.NewConfigSource(initial)
	reloader := &fakeEditorReloader{err: errors.New("project allowlist broke")}
	editor := app.NewWorkflowEditor(store, config, reloader)
	candidate := app.WorkflowCandidate{Name: "quick-fix", Description: "Fix it", Steps: []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix"}}}

	_, err := editor.Create(context.Background(), candidate)
	if err == nil || !strings.Contains(err.Error(), "was written but the reload rejected it") {
		t.Fatalf("Create(reload fails) error = %v", err)
	}
	if len(store.created) != 1 {
		t.Error("store create should have happened before reload")
	}
	if got := config.Current(); got.Projects["lassie"].Workflows[0] != "quick-fix" || len(got.Projects) != 1 {
		t.Errorf("active config changed after reload failure: %+v", got)
	}

	noReloaderStore := &fakeWorkflowStore{}
	noReloader := app.NewWorkflowEditor(noReloaderStore, config, nil)
	_, err = noReloader.Create(context.Background(), candidate)
	if !errors.Is(err, app.ErrReloadNotEnabled) {
		t.Errorf("Create(nil reloader) error = %v, want ErrReloadNotEnabled", err)
	}
	if len(noReloaderStore.created) != 0 {
		t.Error("nil reloader should reject before writing")
	}
}

func TestWorkflowEditorDeleteBlocksAllowlisted(t *testing.T) {
	store := &fakeWorkflowStore{}
	config := app.NewConfigSource(workflowConfig(map[string][]string{
		"zeta":  {"quick-fix"},
		"alpha": {"quick-fix"},
	}))
	editor := app.NewWorkflowEditor(store, config, &fakeEditorReloader{})

	err := editor.Delete(context.Background(), "quick-fix")
	if !errors.Is(err, app.ErrWorkflowAllowlisted) {
		t.Fatalf("Delete(allowlisted) error = %v, want ErrWorkflowAllowlisted", err)
	}
	if !strings.Contains(err.Error(), `workflow "quick-fix" is allowlisted by projects: alpha, zeta`) {
		t.Errorf("Delete(allowlisted) error = %q", err.Error())
	}
	if len(store.deleted) != 0 {
		t.Error("allowlisted delete reached the store")
	}

	if err := editor.Delete(context.Background(), "unused"); err != nil {
		t.Fatalf("Delete(unused) error: %v", err)
	}
	if len(store.deleted) != 1 || store.deleted[0] != "unused" {
		t.Errorf("deleted = %v, want [unused]", store.deleted)
	}
}

func TestWorkflowEditorRejectsUnknownHarnessProfile(t *testing.T) {
	store := &fakeWorkflowStore{}
	cfg := workflowConfig(nil)
	cfg.Harnesses = map[string]domain.HarnessProfile{"pi": {Type: "pi"}}
	reloader := &fakeEditorReloader{}
	editor := app.NewWorkflowEditor(store, app.NewConfigSource(cfg), reloader)
	candidate := app.WorkflowCandidate{Name: "w", Steps: []domain.WorkflowStep{{ID: "a", Type: domain.StepTypeAgent, Prompt: "x", Harness: "nope"}}}

	_, err := editor.Create(context.Background(), candidate)
	var validationErr *app.ValidationError
	if !errors.As(err, &validationErr) || !strings.Contains(validationErr.Fields[0].Message, `unknown harness profile "nope"`) {
		t.Fatalf("Create() error = %v, want the unknown profile validation error", err)
	}
	if len(store.created) != 0 || reloader.calls != 0 {
		t.Errorf("rejected create touched store/reloader: created=%d reloads=%d", len(store.created), reloader.calls)
	}
}

func TestWorkflowEditorRejectsT3ProfileArgs(t *testing.T) {
	store := &fakeWorkflowStore{}
	cfg := workflowConfig(nil)
	cfg.Defaults.Executor = domain.ExecutorT3
	cfg.Harnesses = map[string]domain.HarnessProfile{
		"claude":    {Type: "claude"},
		"with-args": {Type: "claude", Args: []string{"--yolo"}},
	}
	reloader := &fakeEditorReloader{}
	editor := app.NewWorkflowEditor(store, app.NewConfigSource(cfg), reloader)
	candidate := app.WorkflowCandidate{Name: "w", Steps: []domain.WorkflowStep{{ID: "a", Type: domain.StepTypeAgent, Prompt: "x", Harness: "with-args"}}}

	_, err := editor.Create(context.Background(), candidate)
	var validationErr *app.ValidationError
	if !errors.As(err, &validationErr) || !strings.Contains(validationErr.Fields[0].Message, "args are terminal flags and are not supported under the t3 executor") {
		t.Fatalf("Create() error = %v, want the t3 args validation error", err)
	}
	if len(store.created) != 0 || reloader.calls != 0 {
		t.Errorf("rejected create touched store/reloader: created=%d reloads=%d", len(store.created), reloader.calls)
	}
}
