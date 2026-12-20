package app_test

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type fakeProjectStore struct {
	entries   []app.ProjectFileEntry
	created   []app.ProjectCandidate
	updated   []app.ProjectCandidate
	deleted   []string
	updateRev string
	deleteRev string
	err       error
}

func (f *fakeProjectStore) Catalog() ([]app.ProjectFileEntry, error) {
	return f.entries, f.err
}

func (f *fakeProjectStore) Get(name string) (app.ProjectFileEntry, error) {
	for _, entry := range f.entries {
		if entry.Name == name {
			return entry, nil
		}
	}
	return app.ProjectFileEntry{}, app.ErrProjectNotFound
}

func (f *fakeProjectStore) Create(candidate app.ProjectCandidate) (app.ProjectFileEntry, error) {
	f.created = append(f.created, candidate)
	if f.err != nil {
		return app.ProjectFileEntry{}, f.err
	}
	return app.ProjectFileEntry{
		Name:        candidate.Name,
		Path:        candidate.Path,
		Coordinator: candidate.Coordinator,
		Workflows:   candidate.Workflows,
		Scripts: app.ProjectScripts{
			SetupScript:    candidate.SetupScript,
			StepScript:     candidate.StepScript,
			TeardownScript: candidate.TeardownScript,
		},
		Valid:       true,
		Revision:    "rev-created",
		ConfigPath:  f.configPath(),
		Diagnostics: []string{},
	}, nil
}

func (f *fakeProjectStore) Update(candidate app.ProjectCandidate, revision string) (app.ProjectFileEntry, error) {
	f.updated = append(f.updated, candidate)
	f.updateRev = revision
	if f.err != nil {
		return app.ProjectFileEntry{}, f.err
	}
	return app.ProjectFileEntry{
		Name:        candidate.Name,
		Path:        candidate.Path,
		Coordinator: candidate.Coordinator,
		Workflows:   candidate.Workflows,
		Scripts: app.ProjectScripts{
			SetupScript:    candidate.SetupScript,
			StepScript:     candidate.StepScript,
			TeardownScript: candidate.TeardownScript,
		},
		Valid:       true,
		Revision:    "rev-updated",
		ConfigPath:  f.configPath(),
		Diagnostics: []string{},
	}, nil
}

func (f *fakeProjectStore) Delete(name, revision string) error {
	f.deleted = append(f.deleted, name)
	f.deleteRev = revision
	return f.err
}

func (f *fakeProjectStore) configPath() string {
	if len(f.entries) > 0 {
		return f.entries[0].ConfigPath
	}
	return ""
}

type fakeProjectWorkflows struct {
	snapshots map[string]domain.WorkflowSnapshot
	names     []string
	listErr   error
}

func newFakeProjectWorkflows(snapshots ...domain.WorkflowSnapshot) *fakeProjectWorkflows {
	byName := map[string]domain.WorkflowSnapshot{}
	names := make([]string, 0, len(snapshots))
	for _, snapshot := range snapshots {
		byName[snapshot.Name] = snapshot
		names = append(names, snapshot.Name)
	}
	return &fakeProjectWorkflows{snapshots: byName, names: names}
}

func (f *fakeProjectWorkflows) Resolve(name string) (domain.WorkflowSnapshot, error) {
	if f.listErr != nil {
		return domain.WorkflowSnapshot{}, f.listErr
	}
	snapshot, ok := f.snapshots[name]
	if !ok {
		return domain.WorkflowSnapshot{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}
	return snapshot, nil
}

func (f *fakeProjectWorkflows) List() ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.names, nil
}

type fakeActiveRunCounter struct {
	counts map[string]int
	err    error
	calls  []string
}

func (f *fakeActiveRunCounter) CountActiveRunsByProject(ctx context.Context, project string) (int, error) {
	f.calls = append(f.calls, project)
	if f.err != nil {
		return 0, f.err
	}
	return f.counts[project], nil
}

func validProjectEditorConfig(projectPath, configPath string) domain.Config {
	return domain.Config{
		Version:   1,
		Limits:    domain.Limits{MaxParallelRuns: 2},
		Harnesses: map[string]domain.HarnessProfile{"pi": {Type: "pi"}},
		Defaults: domain.Defaults{
			Harness:        "pi",
			Executor:       "fake",
			SetupScript:    "/defaults/setup.sh",
			StepScript:     "/defaults/step.sh",
			TeardownScript: "/defaults/teardown.sh",
			Coordinator:    domain.CoordinatorDefaults{Harness: "pi", MaxDeaths: 2},
		},
		Coordinators: map[string]domain.Coordinator{
			"lead": {ID: "lead", Prompt: "Lead", Harness: "pi", MaxDeaths: 2},
		},
		Projects: map[string]domain.Project{
			"alpha": {
				Name:        "alpha",
				Path:        projectPath,
				Coordinator: "lead",
				Workflows:   []string{"quick-fix"},
			},
		},
	}
}

func TestProjectEditor_CatalogAndGet(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: []app.ProjectFileEntry{{
		Name:         "alpha",
		Path:         projectDir,
		WorktreeMode: "always",
		Coordinator:  "lead",
		Workflows:    []string{"quick-fix"},
		Scripts:      app.ProjectScripts{SetupScript: "scripts/setup.sh"},
		Valid:        true,
		Diagnostics:  []string{},
		Revision:     "rev-1",
		ConfigPath:   configPath,
	}}}
	config := app.NewConfigSource(validProjectEditorConfig(projectDir, configPath))
	workflows := newFakeProjectWorkflows(domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix a task"})
	counter := &fakeActiveRunCounter{counts: map[string]int{"alpha": 2}}
	editor := app.NewProjectEditor(store, config, &fakeEditorReloader{}, workflows, counter)

	details, err := editor.Catalog(context.Background())
	if err != nil {
		t.Fatalf("Catalog() error: %v", err)
	}
	if len(details) != 1 {
		t.Fatalf("Catalog() len = %d, want 1", len(details))
	}
	detail := details[0]
	if detail.Name != "alpha" || detail.ActiveRuns != 2 || detail.WorktreeMode != "always" || detail.Revision != "rev-1" {
		t.Errorf("detail = %+v", detail)
	}
	if len(detail.AllowlistDetails) != 1 || detail.AllowlistDetails[0].Name != "quick-fix" || detail.AllowlistDetails[0].Description != "Fix a task" {
		t.Errorf("AllowlistDetails = %+v", detail.AllowlistDetails)
	}
	if detail.InheritedDefaults.SetupScript != "/defaults/setup.sh" || detail.InheritedDefaults.StepScript != "/defaults/step.sh" || detail.InheritedDefaults.TeardownScript != "/defaults/teardown.sh" || detail.InheritedDefaults.Coordinator != "" || detail.InheritedDefaults.WorktreeMode != "auto" {
		t.Errorf("InheritedDefaults = %+v", detail.InheritedDefaults)
	}

	got, err := editor.Get(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("Get(alpha) error: %v", err)
	}
	if got.Name != "alpha" || got.ActiveRuns != 2 || got.Revision != detail.Revision {
		t.Errorf("Get(alpha) = %+v", got)
	}
	if _, err := editor.Get(context.Background(), "missing"); !errors.Is(err, app.ErrProjectNotFound) {
		t.Errorf("Get(missing) error = %v, want ErrProjectNotFound", err)
	}
	if len(counter.calls) != 2 || counter.calls[0] != "alpha" || counter.calls[1] != "alpha" {
		t.Errorf("counter calls = %v", counter.calls)
	}
}

func TestProjectEditor_Get_Diagnostics(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing-project")
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: []app.ProjectFileEntry{{
		Name:        "alpha",
		Path:        missingPath,
		Workflows:   []string{"quick-fix", "missing-workflow", "nodesc"},
		Valid:       true,
		Diagnostics: []string{},
		ConfigPath:  configPath,
	}}}
	config := app.NewConfigSource(validProjectEditorConfig(missingPath, configPath))
	workflows := newFakeProjectWorkflows(
		domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix a task"},
		domain.WorkflowSnapshot{Name: "nodesc", Description: ""},
	)
	editor := app.NewProjectEditor(store, config, &fakeEditorReloader{}, workflows, &fakeActiveRunCounter{})

	detail, err := editor.Get(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("Get() error: %v", err)
	}
	joined := strings.Join(detail.Diagnostics, "\n")
	for _, want := range []string{"is not accessible", `allowlisted workflow "missing-workflow" does not exist`, `allowlisted workflow "nodesc" has no description`} {
		if !strings.Contains(joined, want) {
			t.Errorf("diagnostics missing %q:\n%s", want, joined)
		}
	}
	if len(detail.AllowlistDetails) != 3 {
		t.Fatalf("AllowlistDetails = %+v, want 3 entries", detail.AllowlistDetails)
	}
	if detail.AllowlistDetails[0].Description != "Fix a task" || detail.AllowlistDetails[1].Description != "" || detail.AllowlistDetails[2].Description != "" {
		t.Errorf("AllowlistDetails = %+v", detail.AllowlistDetails)
	}
}

func TestProjectEditor_Precheck_FieldErrors(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{}
	base := validProjectEditorConfig(projectDir, configPath)
	base.Defaults.SetupScript = "relative/setup.sh"
	config := app.NewConfigSource(base)
	reloader := &fakeEditorReloader{}
	workflows := newFakeProjectWorkflows(domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix"})
	editor := app.NewProjectEditor(store, config, reloader, workflows, &fakeActiveRunCounter{})

	cases := []struct {
		name      string
		candidate app.ProjectCandidate
		wantField string
	}{
		{name: "empty name", candidate: app.ProjectCandidate{Name: "", Path: projectDir}, wantField: "projects..name"},
		{name: "spaced name", candidate: app.ProjectCandidate{Name: " bad ", Path: projectDir}, wantField: "projects. bad .name"},
		{name: "slash name", candidate: app.ProjectCandidate{Name: "bad/name", Path: projectDir}, wantField: "projects.bad/name.name"},
		{name: "relative path", candidate: app.ProjectCandidate{Name: "new", Path: "relative/path"}, wantField: "projects.new.path"},
		{name: "unknown coordinator", candidate: app.ProjectCandidate{Name: "new", Path: projectDir, Coordinator: "missing"}, wantField: "projects.new.coordinator"},
		{name: "empty allowlist entry", candidate: app.ProjectCandidate{Name: "new", Path: projectDir, Workflows: []string{""}}, wantField: "projects.new.workflows[0]"},
		{name: "duplicate allowlist entry", candidate: app.ProjectCandidate{Name: "new", Path: projectDir, Workflows: []string{"quick-fix", "quick-fix"}}, wantField: "projects.new.workflows[1]"},
		{name: "inherited relative script", candidate: app.ProjectCandidate{Name: "new", Path: projectDir}, wantField: "projects.new.setup_script"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := editor.Create(context.Background(), tc.candidate)
			var validationErr *app.ValidationError
			if !errors.As(err, &validationErr) {
				t.Fatalf("Create() error = %v, want *app.ValidationError", err)
			}
			found := false
			for _, field := range validationErr.Fields {
				if field.Field == tc.wantField {
					found = true
				}
			}
			if !found {
				t.Errorf("validation fields = %+v, want %q", validationErr.Fields, tc.wantField)
			}
			if len(store.created) != 0 || reloader.calls != 0 {
				t.Errorf("rejected create touched store/reloader: created=%d reloads=%d", len(store.created), reloader.calls)
			}
		})
	}
}

func TestProjectEditor_Precheck_UnknownCoordinatorAndAllowlist(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: []app.ProjectFileEntry{{Name: "alpha", Path: projectDir, ConfigPath: configPath}}}
	config := app.NewConfigSource(validProjectEditorConfig(projectDir, configPath))
	reloader := &fakeEditorReloader{}
	workflows := newFakeProjectWorkflows(
		domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix"},
		domain.WorkflowSnapshot{Name: "nodesc", Description: ""},
	)
	editor := app.NewProjectEditor(store, config, reloader, workflows, &fakeActiveRunCounter{})

	candidate := app.ProjectCandidate{
		Name:        "new",
		Path:        projectDir,
		Coordinator: "missing",
		Workflows:   []string{"absent", "nodesc", "quick-fix"},
	}
	_, err := editor.Create(context.Background(), candidate)
	var validationErr *app.ValidationError
	if !errors.As(err, &validationErr) {
		t.Fatalf("Create() error = %v, want *app.ValidationError", err)
	}
	want := map[string]string{
		"projects.new.coordinator":  "unknown coordinator",
		"projects.new.workflows[0]": "does not exist",
		"projects.new.workflows[1]": "has no description",
	}
	for _, field := range validationErr.Fields {
		if substr, ok := want[field.Field]; ok {
			if !strings.Contains(field.Message, substr) {
				t.Errorf("field %q message = %q, want %q", field.Field, field.Message, substr)
			}
			delete(want, field.Field)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing validation fields %v; got %+v", want, validationErr.Fields)
	}
	if len(store.created) != 0 || reloader.calls != 0 {
		t.Errorf("rejected create touched store/reloader")
	}
}

func TestProjectEditor_CreateUpdatePipeline(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: []app.ProjectFileEntry{{Name: "alpha", Path: projectDir, ConfigPath: configPath}}}
	config := app.NewConfigSource(validProjectEditorConfig(projectDir, configPath))
	reloader := &fakeEditorReloader{}
	workflows := newFakeProjectWorkflows(domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix"})
	counter := &fakeActiveRunCounter{counts: map[string]int{"new": 1}}
	editor := app.NewProjectEditor(store, config, reloader, workflows, counter)

	candidate := app.ProjectCandidate{
		Name:        "new",
		Path:        projectDir,
		Workflows:   []string{"quick-fix"},
		SetupScript: "scripts/setup.sh",
	}
	created, err := editor.Create(context.Background(), candidate)
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if created.Name != "new" || created.ActiveRuns != 1 || len(store.created) != 1 || reloader.calls != 1 {
		t.Errorf("Create() detail=%+v created=%d reloads=%d", created, len(store.created), reloader.calls)
	}

	updated, err := editor.Update(context.Background(), candidate, "rev-1")
	if err != nil {
		t.Fatalf("Update() error: %v", err)
	}
	if updated.Revision != "rev-updated" || len(store.updated) != 1 || store.updateRev != "rev-1" || reloader.calls != 2 {
		t.Errorf("Update() detail=%+v updated=%d rev=%q reloads=%d", updated, len(store.updated), store.updateRev, reloader.calls)
	}

	// Stale update propagates without reload.
	store.err = app.ErrProjectStale
	if _, err := editor.Update(context.Background(), candidate, "stale"); !errors.Is(err, app.ErrProjectStale) {
		t.Errorf("Update(stale) error = %v, want ErrProjectStale", err)
	}
	if reloader.calls != 2 {
		t.Errorf("stale update called reloader: %d", reloader.calls)
	}
}

func TestProjectEditor_ReloadFailureAndNilReloader(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: []app.ProjectFileEntry{{Name: "alpha", Path: projectDir, ConfigPath: configPath}}}
	config := app.NewConfigSource(validProjectEditorConfig(projectDir, configPath))
	reloader := &fakeEditorReloader{err: errors.New("project allowlist broke")}
	workflows := newFakeProjectWorkflows(domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix"})
	editor := app.NewProjectEditor(store, config, reloader, workflows, &fakeActiveRunCounter{})
	candidate := app.ProjectCandidate{Name: "new", Path: projectDir, Workflows: []string{"quick-fix"}}

	_, err := editor.Create(context.Background(), candidate)
	if err == nil || !strings.Contains(err.Error(), "was written but the reload rejected it") {
		t.Fatalf("Create(reload fails) error = %v", err)
	}
	if len(store.created) != 1 {
		t.Error("store create should have happened before reload")
	}

	noReloaderStore := &fakeProjectStore{entries: []app.ProjectFileEntry{{Name: "alpha", Path: projectDir, ConfigPath: configPath}}}
	noReloader := app.NewProjectEditor(noReloaderStore, config, nil, workflows, &fakeActiveRunCounter{})
	if _, err := noReloader.Create(context.Background(), candidate); !errors.Is(err, app.ErrReloadNotEnabled) {
		t.Errorf("Create(nil reloader) error = %v, want ErrReloadNotEnabled", err)
	}
	if _, err := noReloader.Update(context.Background(), candidate, "rev"); !errors.Is(err, app.ErrReloadNotEnabled) {
		t.Errorf("Update(nil reloader) error = %v, want ErrReloadNotEnabled", err)
	}
	if err := noReloader.Delete(context.Background(), "new", "rev"); !errors.Is(err, app.ErrReloadNotEnabled) {
		t.Errorf("Delete(nil reloader) error = %v, want ErrReloadNotEnabled", err)
	}
	if len(noReloaderStore.created) != 0 || len(noReloaderStore.updated) != 0 || len(noReloaderStore.deleted) != 0 {
		t.Error("nil reloader should reject before writing")
	}
}

func TestProjectEditor_Delete_KeepsLedgerRuns(t *testing.T) {
	ctx := context.Background()
	projectDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: []app.ProjectFileEntry{{Name: "alpha", Path: projectDir, ConfigPath: configPath}}}
	config := app.NewConfigSource(validProjectEditorConfig(projectDir, configPath))
	reloader := &fakeEditorReloader{}
	workflows := newFakeProjectWorkflows(domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix"})
	editor := app.NewProjectEditor(store, config, reloader, workflows, &fakeActiveRunCounter{})

	ledger, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open sqlite: %v", err)
	}
	defer ledger.Close()
	run := domain.TaskRun{
		ID:         "run-1",
		Project:    "alpha",
		BaseCommit: "abc123",
		Status:     domain.RunQueued,
		Task:       domain.Task{ID: "task-1", Input: "Do it"},
		Workflow:   domain.WorkflowSnapshot{Version: 1, Name: "quick-fix"},
	}
	if err := ledger.CreateTaskRun(ctx, run, domain.Event{ID: "event-1", TaskRunID: run.ID, Type: "run_created"}); err != nil {
		t.Fatalf("CreateTaskRun(): %v", err)
	}

	if err := editor.Delete(ctx, "alpha", "rev-1"); err != nil {
		t.Fatalf("Delete() error: %v", err)
	}
	if len(store.deleted) != 1 || store.deleted[0] != "alpha" || store.deleteRev != "rev-1" || reloader.calls != 1 {
		t.Errorf("Delete() deleted=%v rev=%q reloads=%d", store.deleted, store.deleteRev, reloader.calls)
	}
	if _, err := ledger.GetTaskRun(ctx, "run-1"); err != nil {
		t.Errorf("ledger run removed by project delete: %v", err)
	}

	reloader.err = errors.New("reload broke")
	if err := editor.Delete(ctx, "alpha", "rev-2"); err == nil || !strings.Contains(err.Error(), "was written but the reload rejected it") {
		t.Errorf("Delete(reload fails) error = %v", err)
	}
}

func TestProjectEditor_ActiveRunCountsError(t *testing.T) {
	projectDir := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: []app.ProjectFileEntry{{
		Name: "alpha", Path: projectDir, ConfigPath: configPath,
	}, {
		Name: "beta", Path: projectDir, ConfigPath: configPath,
	}}}
	config := app.NewConfigSource(validProjectEditorConfig(projectDir, configPath))
	workflows := newFakeProjectWorkflows(domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix"})
	counter := &fakeActiveRunCounter{counts: map[string]int{"alpha": 1, "beta": 4}}
	editor := app.NewProjectEditor(store, config, &fakeEditorReloader{}, workflows, counter)
	details, err := editor.Catalog(context.Background())
	if err != nil {
		t.Fatalf("Catalog() error: %v", err)
	}
	if len(details) != 2 || details[0].ActiveRuns != 1 || details[1].ActiveRuns != 4 {
		t.Errorf("Catalog() = %+v", details)
	}
	counter.err = errors.New("counter down")
	if _, err := editor.Get(context.Background(), "alpha"); !errors.Is(err, counter.err) {
		t.Errorf("Get(counter error) = %v, want counter error", err)
	}

}
