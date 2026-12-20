package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type fakeProjectStore struct {
	entries     map[string]app.ProjectFileEntry
	createCalls int
	updateCalls int
	deleteCalls int
	writes      []string
	deleted     []string
	err         error
}

func (f *fakeProjectStore) Catalog() ([]app.ProjectFileEntry, error) {
	if f.err != nil {
		return nil, f.err
	}
	names := make([]string, 0, len(f.entries))
	for name := range f.entries {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]app.ProjectFileEntry, 0, len(names))
	for _, name := range names {
		entries = append(entries, f.entries[name])
	}
	return entries, nil
}

func (f *fakeProjectStore) Get(name string) (app.ProjectFileEntry, error) {
	if f.err != nil {
		return app.ProjectFileEntry{}, f.err
	}
	entry, ok := f.entries[name]
	if !ok {
		return app.ProjectFileEntry{}, fmt.Errorf("%w: %q", app.ErrProjectNotFound, name)
	}
	return entry, nil
}

func projectEntryFromCandidate(candidate app.ProjectCandidate, revision string) app.ProjectFileEntry {
	mode := "auto"
	if candidate.Worktree != nil {
		if *candidate.Worktree {
			mode = "always"
		} else {
			mode = "never"
		}
	}
	workflows := append([]string{}, candidate.Workflows...)
	return app.ProjectFileEntry{
		Name:         candidate.Name,
		Path:         candidate.Path,
		WorktreeMode: mode,
		Coordinator:  candidate.Coordinator,
		Workflows:    workflows,
		Scripts: app.ProjectScripts{
			SetupScript:    candidate.SetupScript,
			StepScript:     candidate.StepScript,
			TeardownScript: candidate.TeardownScript,
		},
		Valid:       true,
		Diagnostics: []string{},
		Revision:    revision,
	}
}

func (f *fakeProjectStore) Create(candidate app.ProjectCandidate) (app.ProjectFileEntry, error) {
	f.createCalls++
	if f.err != nil {
		return app.ProjectFileEntry{}, f.err
	}
	if f.entries == nil {
		f.entries = map[string]app.ProjectFileEntry{}
	}
	if _, ok := f.entries[candidate.Name]; ok {
		return app.ProjectFileEntry{}, fmt.Errorf("%w: %q", app.ErrProjectExists, candidate.Name)
	}
	entry := projectEntryFromCandidate(candidate, fmt.Sprintf("rev-create-%d", len(f.writes)+1))
	f.entries[candidate.Name] = entry
	f.writes = append(f.writes, candidate.Name)
	return entry, nil
}

func (f *fakeProjectStore) Update(candidate app.ProjectCandidate, revision string) (app.ProjectFileEntry, error) {
	f.updateCalls++
	if f.err != nil {
		return app.ProjectFileEntry{}, f.err
	}
	entry, ok := f.entries[candidate.Name]
	if !ok {
		return app.ProjectFileEntry{}, fmt.Errorf("%w: %q", app.ErrProjectNotFound, candidate.Name)
	}
	if entry.Revision != revision {
		return app.ProjectFileEntry{}, fmt.Errorf("project %q %w", candidate.Name, app.ErrProjectStale)
	}
	entry = projectEntryFromCandidate(candidate, fmt.Sprintf("rev-update-%d", len(f.writes)+1))
	f.entries[candidate.Name] = entry
	f.writes = append(f.writes, candidate.Name)
	return entry, nil
}

func (f *fakeProjectStore) Delete(name, revision string) error {
	f.deleteCalls++
	if f.err != nil {
		return f.err
	}
	entry, ok := f.entries[name]
	if !ok {
		return fmt.Errorf("%w: %q", app.ErrProjectNotFound, name)
	}
	if entry.Revision != revision {
		return fmt.Errorf("project %q %w", name, app.ErrProjectStale)
	}
	delete(f.entries, name)
	f.deleted = append(f.deleted, name)
	f.writes = append(f.writes, name)
	return nil
}

type projectFakeWorkflows struct {
	snapshots map[string]domain.WorkflowSnapshot
}

func newProjectFakeWorkflows(snapshots ...domain.WorkflowSnapshot) *projectFakeWorkflows {
	byName := map[string]domain.WorkflowSnapshot{}
	for _, snapshot := range snapshots {
		byName[snapshot.Name] = snapshot
	}
	return &projectFakeWorkflows{snapshots: byName}
}

func (f *projectFakeWorkflows) Resolve(name string) (domain.WorkflowSnapshot, error) {
	snapshot, ok := f.snapshots[name]
	if !ok {
		return domain.WorkflowSnapshot{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}
	return snapshot, nil
}

func (f *projectFakeWorkflows) List() ([]string, error) {
	names := make([]string, 0, len(f.snapshots))
	for name := range f.snapshots {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

type projectFakeCounter struct {
	counts map[string]int
	err    error
}

func (f *projectFakeCounter) CountActiveRunsByProject(ctx context.Context, project string) (int, error) {
	if f.err != nil {
		return 0, f.err
	}
	return f.counts[project], nil
}

func projectTestConfig(projectPath string) domain.Config {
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
			"alpha": {Name: "alpha", Path: projectPath},
		},
	}
}

func newProjectServer(store *fakeProjectStore, cfg domain.Config, reloader app.Reloader, counter *projectFakeCounter) (*httpapi.Server, *app.ConfigSource) {
	if counter == nil {
		counter = &projectFakeCounter{counts: map[string]int{}}
	}
	config := app.NewConfigSource(cfg)
	workflows := newProjectFakeWorkflows(domain.WorkflowSnapshot{Name: "quick-fix", Description: "Fix a task"})
	editor := app.NewProjectEditor(store, config, reloader, workflows, counter)
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, workflows, cfg, nil, nil)
	server.SetConfigSource(config)
	server.SetProjectEditor(editor)
	return server, config
}

func TestProjects_List_Unwired(t *testing.T) {
	projectPath := t.TempDir()
	cfg := projectTestConfig(projectPath)
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, cfg, nil, nil)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/projects", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	var projects []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &projects); err != nil {
		t.Fatalf("decode projects: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("projects = %s", recorder.Body.String())
	}
	if len(projects[0]) != 3 {
		t.Errorf("unwired list shape = %v, want only name/path/worktree", projects[0])
	}
	if projects[0]["name"] != "alpha" || projects[0]["path"] != projectPath || projects[0]["worktree"] != "auto" {
		t.Errorf("project = %v", projects[0])
	}
}

func TestProjects_List_Extended(t *testing.T) {
	projectPath := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"zeta": {
			Name: "zeta", Path: projectPath, WorktreeMode: "never", Coordinator: "lead",
			Workflows: []string{"quick-fix"}, Valid: false, Diagnostics: []string{"broken"},
			Revision: "rev-z", ConfigPath: configPath,
		},
		"alpha": {
			Name: "alpha", Path: projectPath, WorktreeMode: "always", Coordinator: "",
			Workflows: []string{}, Valid: true, Diagnostics: []string{},
			Revision: "rev-a", ConfigPath: configPath,
		},
	}}
	cfg := projectTestConfig(projectPath)
	server, _ := newProjectServer(store, cfg, &fakeReloader{}, &projectFakeCounter{counts: map[string]int{"alpha": 2, "zeta": 0}})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/projects", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	var projects []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &projects); err != nil {
		t.Fatalf("decode projects: %v", err)
	}
	if len(projects) != 2 || projects[0]["name"] != "alpha" || projects[1]["name"] != "zeta" {
		t.Fatalf("projects = %v, want sorted alpha then zeta", projects)
	}
	alpha := projects[0]
	for key, want := range map[string]any{
		"name": "alpha", "path": projectPath, "worktree": "always",
		"coordinator": "", "valid": true, "active_runs": float64(2),
		"revision": "rev-a", "config_path": configPath,
	} {
		if alpha[key] != want {
			t.Errorf("alpha[%q] = %v, want %v", key, alpha[key], want)
		}
	}
	if allowlist, ok := alpha["allowlist"].([]any); !ok || len(allowlist) != 0 {
		t.Errorf("alpha allowlist = %#v, want []", alpha["allowlist"])
	}
	if diagnostics, ok := alpha["diagnostics"].([]any); !ok || len(diagnostics) != 0 {
		t.Errorf("alpha diagnostics = %#v, want []", alpha["diagnostics"])
	}
	zeta := projects[1]
	if zeta["valid"] != false || zeta["coordinator"] != "lead" || zeta["worktree"] != "never" {
		t.Errorf("zeta = %v", zeta)
	}
	if diag, ok := zeta["diagnostics"].([]any); !ok || len(diag) != 1 || diag[0] != "broken" {
		t.Errorf("zeta diagnostics = %#v", zeta["diagnostics"])
	}
}

func TestProjects_Get_UnwiredAndNotFound(t *testing.T) {
	unwired := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/v1/projects/alpha", ""},
		{http.MethodPost, "/v1/projects", `{"name":"x","path":"/x"}`},
		{http.MethodPut, "/v1/projects/alpha", `{"revision":"r","path":"/x"}`},
		{http.MethodDelete, "/v1/projects/alpha?revision=r", ""},
	} {
		recorder := httptest.NewRecorder()
		unwired.Handler().ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s status = %d, want 503", tc.method, tc.path, recorder.Code)
		}
		if !jsonContains(recorder.Body.String(), "project editing is not enabled") {
			t.Errorf("%s %s body = %s", tc.method, tc.path, recorder.Body.String())
		}
	}

	projectPath := t.TempDir()
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{}}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), &fakeReloader{}, nil)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/projects/missing", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("GET missing status = %d, want 404 (body %s)", recorder.Code, recorder.Body.String())
	}
}

func TestProjects_Get_Detail(t *testing.T) {
	projectPath := t.TempDir()
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"alpha": {
			Name: "alpha", Path: projectPath, WorktreeMode: "always", Coordinator: "lead",
			Workflows: []string{"quick-fix"},
			Scripts:   app.ProjectScripts{SetupScript: "scripts/setup.sh", StepScript: "/abs/step.sh"},
			Valid:     true, Diagnostics: []string{}, Revision: "rev-1", Modified: "2026-01-01T00:00:00Z", ConfigPath: configPath,
		},
	}}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), &fakeReloader{}, &projectFakeCounter{counts: map[string]int{"alpha": 3}})
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/projects/alpha", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	var detail map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	for key, want := range map[string]any{
		"name": "alpha", "path": projectPath, "worktree": "always", "coordinator": "lead",
		"setup_script": "scripts/setup.sh", "step_script": "/abs/step.sh", "teardown_script": "",
		"valid": true, "active_runs": float64(3), "revision": "rev-1",
		"modified": "2026-01-01T00:00:00Z", "config_path": configPath,
	} {
		if detail[key] != want {
			t.Errorf("detail[%q] = %v, want %v", key, detail[key], want)
		}
	}
	inherited, ok := detail["inherited_defaults"].(map[string]any)
	if !ok {
		t.Fatalf("inherited_defaults = %#v", detail["inherited_defaults"])
	}
	for key, want := range map[string]any{
		"setup_script": "/defaults/setup.sh", "step_script": "/defaults/step.sh",
		"teardown_script": "/defaults/teardown.sh", "coordinator": "", "worktree": "auto",
	} {
		if inherited[key] != want {
			t.Errorf("inherited_defaults[%q] = %v, want %v", key, inherited[key], want)
		}
	}
	allowlistDetails, ok := detail["allowlist_details"].([]any)
	if !ok || len(allowlistDetails) != 1 {
		t.Fatalf("allowlist_details = %#v", detail["allowlist_details"])
	}
	item := allowlistDetails[0].(map[string]any)
	if item["name"] != "quick-fix" || item["description"] != "Fix a task" {
		t.Errorf("allowlist_details[0] = %v", item)
	}
}

func TestProjects_Create_201(t *testing.T) {
	projectPath := t.TempDir()
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
	}}
	reloader := &fakeReloader{}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), reloader, nil)
	body := fmt.Sprintf(`{"name":"new","path":%q,"worktree":"always","coordinator":"lead","allowlist":["quick-fix"],"setup_script":"scripts/setup.sh","step_script":"/bin/step"}`, projectPath)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/projects", strings.NewReader(body)))
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201 (body %s)", recorder.Code, recorder.Body.String())
	}
	if store.createCalls != 1 || reloader.calls != 1 || len(store.writes) != 1 || store.writes[0] != "new" {
		t.Errorf("createCalls=%d reloads=%d writes=%v", store.createCalls, reloader.calls, store.writes)
	}
	var detail map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detail["name"] != "new" || detail["revision"] != "rev-create-1" || detail["worktree"] != "always" {
		t.Errorf("detail = %v", detail)
	}
}

func TestProjects_Create_Duplicate409(t *testing.T) {
	projectPath := t.TempDir()
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
	}}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), &fakeReloader{}, nil)
	body := fmt.Sprintf(`{"name":"alpha","path":%q}`, projectPath)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/projects", strings.NewReader(body)))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409 (body %s)", recorder.Code, recorder.Body.String())
	}
	if !jsonContains(recorder.Body.String(), "already exists") {
		t.Errorf("body = %s, want duplicate error", recorder.Body.String())
	}
}

func TestProjects_Create_Validation400(t *testing.T) {
	projectPath := t.TempDir()
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
	}}
	reloader := &fakeReloader{}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), reloader, nil)

	cases := []struct {
		name      string
		body      string
		wantField string
		wantMsg   string
	}{
		{name: "relative path", body: `{"name":"new","path":"relative/path"}`, wantField: "projects.new.path", wantMsg: "path must be absolute"},
		{name: "unknown coordinator", body: fmt.Sprintf(`{"name":"new","path":%q,"coordinator":"missing"}`, projectPath), wantField: "projects.new.coordinator", wantMsg: "unknown coordinator"},
		{name: "unknown allowlist workflow", body: fmt.Sprintf(`{"name":"new","path":%q,"allowlist":["missing"]}`, projectPath), wantField: "projects.new.workflows[0]", wantMsg: "does not exist"},
		{name: "bad worktree", body: fmt.Sprintf(`{"name":"new","path":%q,"worktree":"sometimes"}`, projectPath), wantField: "projects.new.worktree", wantMsg: "worktree must be auto, always, or never"},
		{name: "empty name", body: fmt.Sprintf(`{"name":"","path":%q}`, projectPath), wantField: "projects..name", wantMsg: "name is required"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store.createCalls = 0
			reloader.calls = 0
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/projects", strings.NewReader(tc.body)))
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
			}
			var response struct {
				Error  string `json:"error"`
				Fields []struct {
					Field   string `json:"field"`
					Message string `json:"message"`
				} `json:"fields"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode error response: %v (%s)", err, recorder.Body.String())
			}
			if response.Error != "project validation failed" {
				t.Errorf("error = %q, want project validation failed", response.Error)
			}
			found := false
			for _, field := range response.Fields {
				if field.Field == tc.wantField && strings.Contains(field.Message, tc.wantMsg) {
					found = true
				}
			}
			if !found {
				t.Errorf("fields = %+v, want %s containing %q", response.Fields, tc.wantField, tc.wantMsg)
			}
			if store.createCalls != 0 || reloader.calls != 0 {
				t.Errorf("invalid candidate touched store/reloader: createCalls=%d reloads=%d", store.createCalls, reloader.calls)
			}
		})
	}
}

func TestProjects_Put_NameImmutable400(t *testing.T) {
	projectPath := t.TempDir()
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
	}}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), &fakeReloader{}, nil)
	body := fmt.Sprintf(`{"revision":"rev-1","name":"beta","path":%q}`, projectPath)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/v1/projects/alpha", strings.NewReader(body)))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
	}
	if !jsonContains(recorder.Body.String(), "project name cannot be changed on update") {
		t.Errorf("body = %s", recorder.Body.String())
	}
	if store.updateCalls != 0 {
		t.Errorf("rename reached store update %d times", store.updateCalls)
	}
}

func TestProjects_Put_200AndStale409(t *testing.T) {
	projectPath := t.TempDir()
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
	}}
	reloader := &fakeReloader{}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), reloader, nil)

	body := fmt.Sprintf(`{"revision":"stale","path":%q}`, projectPath)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/v1/projects/alpha", strings.NewReader(body)))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("stale PUT status = %d, want 409 (body %s)", recorder.Code, recorder.Body.String())
	}
	if !jsonContains(recorder.Body.String(), `project \"alpha\" was modified since it was read`) {
		t.Errorf("stale body = %s", recorder.Body.String())
	}
	if reloader.calls != 0 || len(store.writes) != 0 {
		t.Errorf("stale update reloaded=%d wrote=%v", reloader.calls, store.writes)
	}

	body = fmt.Sprintf(`{"revision":"rev-1","name":"alpha","path":%q,"worktree":"never","allowlist":["quick-fix"]}`, projectPath)
	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/v1/projects/alpha", strings.NewReader(body)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	if store.updateCalls != 2 || reloader.calls != 1 {
		t.Errorf("updateCalls=%d reloads=%d, want 2/1", store.updateCalls, reloader.calls)
	}
	var detail map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil {
		t.Fatalf("decode detail: %v", err)
	}
	if detail["revision"] != "rev-update-1" || detail["worktree"] != "never" {
		t.Errorf("detail = %v", detail)
	}

	// Missing revision is rejected before the store.
	body = fmt.Sprintf(`{"path":%q}`, projectPath)
	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/v1/projects/alpha", strings.NewReader(body)))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("missing revision status = %d, want 400", recorder.Code)
	}
	if store.updateCalls != 2 {
		t.Errorf("missing revision reached store: updateCalls=%d", store.updateCalls)
	}
}

func TestProjects_Delete_204AndErrors(t *testing.T) {
	projectPath := t.TempDir()
	newStore := func() *fakeProjectStore {
		return &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
			"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
			"beta":  {Name: "beta", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-2"},
		}}
	}
	store := newStore()
	reloader := &fakeReloader{}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), reloader, nil)

	t.Run("query revision", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/projects/alpha?revision=rev-1", nil))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204 (body %s)", recorder.Code, recorder.Body.String())
		}
		if len(store.deleted) != 1 || store.deleted[0] != "alpha" || reloader.calls != 1 {
			t.Errorf("deleted=%v reloads=%d", store.deleted, reloader.calls)
		}
	})

	t.Run("body revision", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/projects/beta", strings.NewReader(`{"revision":"rev-2"}`)))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want 204 (body %s)", recorder.Code, recorder.Body.String())
		}
		if len(store.deleted) != 2 || store.deleted[1] != "beta" {
			t.Errorf("deleted=%v", store.deleted)
		}
	})

	t.Run("stale is 409", func(t *testing.T) {
		store := newStore()
		server, _ := newProjectServer(store, projectTestConfig(projectPath), &fakeReloader{}, nil)
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/projects/alpha?revision=stale", nil))
		if recorder.Code != http.StatusConflict {
			t.Fatalf("status = %d, want 409 (body %s)", recorder.Code, recorder.Body.String())
		}
		if len(store.deleted) != 0 || len(store.writes) != 0 {
			t.Errorf("stale delete wrote: deleted=%v writes=%v", store.deleted, store.writes)
		}
	})

	t.Run("missing revision is 400", func(t *testing.T) {
		store := newStore()
		server, _ := newProjectServer(store, projectTestConfig(projectPath), &fakeReloader{}, nil)
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/projects/alpha", nil))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
		}
		if store.deleteCalls != 0 {
			t.Errorf("missing revision reached store: deleteCalls=%d", store.deleteCalls)
		}
	})

	t.Run("unknown is 404", func(t *testing.T) {
		store := newStore()
		server, _ := newProjectServer(store, projectTestConfig(projectPath), &fakeReloader{}, nil)
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/projects/missing?revision=r", nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404 (body %s)", recorder.Code, recorder.Body.String())
		}
	})
}

func TestProjects_BodyTooLarge413(t *testing.T) {
	projectPath := t.TempDir()
	big := strings.Repeat("a", 1<<20+1)
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{name: "create", method: http.MethodPost, path: "/v1/projects", body: fmt.Sprintf(`{"name":"big","path":%q}`, big)},
		{name: "update", method: http.MethodPut, path: "/v1/projects/alpha", body: fmt.Sprintf(`{"revision":"rev-1","path":%q}`, big)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
				"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
			}}
			reloader := &fakeReloader{}
			server, _ := newProjectServer(store, projectTestConfig(projectPath), reloader, nil)
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
			if recorder.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want 413 (body %s)", recorder.Code, recorder.Body.String())
			}
			if !jsonContains(recorder.Body.String(), "request body too large") {
				t.Errorf("body = %s", recorder.Body.String())
			}
			if store.createCalls != 0 || store.updateCalls != 0 || reloader.calls != 0 {
				t.Errorf("oversized request touched store/reloader: create=%d update=%d reloads=%d", store.createCalls, store.updateCalls, reloader.calls)
			}
		})
	}
}

func TestProjects_ReloadRejected500(t *testing.T) {
	projectPath := t.TempDir()
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
	}}
	store = &fakeProjectStore{entries: store.entries}
	server, config := newProjectServer(store, projectTestConfig(projectPath), &fakeReloader{err: errors.New("project allowlist broke")}, nil)
	body := fmt.Sprintf(`{"name":"new","path":%q}`, projectPath)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/projects", strings.NewReader(body)))
	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body %s)", recorder.Code, recorder.Body.String())
	}
	if !jsonContains(recorder.Body.String(), "was written but the reload rejected it") {
		t.Errorf("body = %s", recorder.Body.String())
	}
	if len(store.writes) != 1 {
		t.Errorf("store should keep the written entry: writes=%v", store.writes)
	}
	if current := config.Current(); len(current.Projects) != 1 || current.Projects["alpha"].Path != projectPath {
		t.Errorf("active config changed after reload failure: %+v", current)
	}
}

func TestProjects_NoReloader503(t *testing.T) {
	projectPath := t.TempDir()
	store := &fakeProjectStore{entries: map[string]app.ProjectFileEntry{
		"alpha": {Name: "alpha", Path: projectPath, WorktreeMode: "auto", Valid: true, Diagnostics: []string{}, Revision: "rev-1"},
	}}
	server, _ := newProjectServer(store, projectTestConfig(projectPath), nil, nil)
	body := fmt.Sprintf(`{"name":"new","path":%q}`, projectPath)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/projects", strings.NewReader(body)))
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body %s)", recorder.Code, recorder.Body.String())
	}
	if !jsonContains(recorder.Body.String(), "config reload is not enabled") {
		t.Errorf("body = %s", recorder.Body.String())
	}
	if store.createCalls != 0 {
		t.Errorf("nil reloader reached store: createCalls=%d", store.createCalls)
	}
}
