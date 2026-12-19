package httpapi_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type fakeWorkflowStore struct {
	entries     map[string]app.WorkflowFileEntry
	createCalls int
	updateCalls int
	deleteCalls int
	deleted     []string
	writes      []string
	err         error
}

var fakeWorkflowNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

func (f *fakeWorkflowStore) Catalog() ([]app.WorkflowFileEntry, error) {
	if f.err != nil {
		return nil, f.err
	}
	names := make([]string, 0, len(f.entries))
	for name := range f.entries {
		names = append(names, name)
	}
	sort.Strings(names)
	entries := make([]app.WorkflowFileEntry, 0, len(names))
	for _, name := range names {
		entries = append(entries, f.entries[name])
	}
	return entries, nil
}

func (f *fakeWorkflowStore) Get(name string) (app.WorkflowFileEntry, error) {
	if f.err != nil {
		return app.WorkflowFileEntry{}, f.err
	}
	entry, ok := f.entries[name]
	if !ok {
		return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}
	return entry, nil
}

func validateFakeCandidate(candidate app.WorkflowCandidate) error {
	workflow := domain.Workflow{Version: 1, Name: candidate.Name, Description: candidate.Description, Steps: candidate.Steps}
	if errs := workflow.FieldErrors(); len(errs) > 0 {
		return &app.ValidationError{Fields: errs}
	}
	return nil
}

func (f *fakeWorkflowStore) Create(candidate app.WorkflowCandidate) (app.WorkflowFileEntry, error) {
	f.createCalls++
	if f.err != nil {
		return app.WorkflowFileEntry{}, f.err
	}
	if !fakeWorkflowNamePattern.MatchString(candidate.Name) {
		return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowNameInvalid, candidate.Name)
	}
	if err := validateFakeCandidate(candidate); err != nil {
		return app.WorkflowFileEntry{}, err
	}
	if f.entries == nil {
		f.entries = map[string]app.WorkflowFileEntry{}
	}
	if _, ok := f.entries[candidate.Name]; ok {
		return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowExists, candidate.Name)
	}
	entry := app.WorkflowFileEntry{
		Name:             candidate.Name,
		Description:      candidate.Description,
		Path:             "/workflows/" + candidate.Name + ".yaml",
		Revision:         fmt.Sprintf("rev-%d", len(f.writes)+1),
		Modified:         "2026-01-01T00:00:00Z",
		Valid:            true,
		Diagnostics:      []string{},
		AllowingProjects: []string{},
		Steps:            candidate.Steps,
	}
	f.entries[candidate.Name] = entry
	f.writes = append(f.writes, candidate.Name)
	return entry, nil
}

func (f *fakeWorkflowStore) Update(candidate app.WorkflowCandidate, revision string) (app.WorkflowFileEntry, error) {
	f.updateCalls++
	if f.err != nil {
		return app.WorkflowFileEntry{}, f.err
	}
	if err := validateFakeCandidate(candidate); err != nil {
		return app.WorkflowFileEntry{}, err
	}
	entry, ok := f.entries[candidate.Name]
	if !ok {
		return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, candidate.Name)
	}
	if entry.Revision != revision {
		return app.WorkflowFileEntry{}, fmt.Errorf("workflow %q %w", candidate.Name, app.ErrWorkflowStale)
	}
	entry.Description = candidate.Description
	entry.Steps = candidate.Steps
	entry.Revision = fmt.Sprintf("rev-%d", len(f.writes)+2)
	f.entries[candidate.Name] = entry
	f.writes = append(f.writes, candidate.Name)
	return entry, nil
}

func (f *fakeWorkflowStore) Delete(name string) error {
	f.deleteCalls++
	if f.err != nil {
		return f.err
	}
	if _, ok := f.entries[name]; !ok {
		return fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}
	delete(f.entries, name)
	f.deleted = append(f.deleted, name)
	f.writes = append(f.writes, name)
	return nil
}

func newWorkflowServer(store *fakeWorkflowStore, cfg domain.Config, reloader app.Reloader) (*httpapi.Server, *app.ConfigSource) {
	config := app.NewConfigSource(cfg)
	editor := app.NewWorkflowEditor(store, config, reloader)
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, cfg, nil, nil)
	server.SetConfigSource(config)
	server.SetWorkflowEditor(editor)
	return server, config
}

func TestWorkflowCatalogAndDetailEndpoints(t *testing.T) {
	store := &fakeWorkflowStore{entries: map[string]app.WorkflowFileEntry{
		"quick-fix": {
			Name:        "quick-fix",
			Description: "Fix a bug",
			Path:        "/workflows/quick-fix.yaml",
			Revision:    "rev-1",
			Modified:    "2026-01-01T00:00:00Z",
			Valid:       true,
			Diagnostics: []string{},
			Steps: []domain.WorkflowStep{
				{ID: "lint", Type: domain.StepTypeAgent, Prompt: "Lint"},
				{ID: "fix", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
					{ID: "a", Type: domain.StepTypeAgent, Prompt: "A"},
					{ID: "b", Type: domain.StepTypeCommand, Run: "echo b"},
				}},
				{ID: "verify", Type: domain.StepTypeCommand, Run: "go test ./...", MaxAttempts: 2},
			},
		},
	}}
	cfg := domain.Config{Projects: map[string]domain.Project{
		"lassie": {Name: "lassie", Workflows: []string{"quick-fix"}},
	}}
	server, _ := newWorkflowServer(store, cfg, &fakeReloader{})

	t.Run("catalog returns sorted objects", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/workflows", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /v1/workflows status = %d, body %s", recorder.Code, recorder.Body.String())
		}
		var entries []map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &entries); err != nil {
			t.Fatalf("decode catalog: %v", err)
		}
		if len(entries) != 1 {
			t.Fatalf("catalog = %s", recorder.Body.String())
		}
		entry := entries[0]
		for key, want := range map[string]any{
			"name":         "quick-fix",
			"description":  "Fix a bug",
			"step_summary": "lint → fix (2 in parallel) → verify",
			"valid":        true,
			"revision":     "rev-1",
			"modified":     "2026-01-01T00:00:00Z",
			"path":         "/workflows/quick-fix.yaml",
		} {
			if entry[key] != want {
				t.Errorf("catalog[%q] = %v, want %v", key, entry[key], want)
			}
		}
		if _, ok := entry["steps"]; ok {
			t.Error("catalog entry unexpectedly carries steps")
		}
		if projects, ok := entry["allowing_projects"].([]any); !ok || len(projects) != 1 || projects[0] != "lassie" {
			t.Errorf("allowing_projects = %#v", entry["allowing_projects"])
		}
	})

	t.Run("detail returns nested steps", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/workflows/quick-fix", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /v1/workflows/quick-fix status = %d, body %s", recorder.Code, recorder.Body.String())
		}
		var detail struct {
			Name        string `json:"name"`
			StepSummary string `json:"step_summary"`
			Steps       []struct {
				ID          string `json:"id"`
				MaxAttempts *int   `json:"max_attempts"`
				Steps       []struct {
					ID string `json:"id"`
				} `json:"steps"`
			} `json:"steps"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if detail.Name != "quick-fix" || len(detail.Steps) != 3 || len(detail.Steps[1].Steps) != 2 {
			t.Fatalf("detail = %+v", detail)
		}
		if detail.Steps[2].MaxAttempts == nil || *detail.Steps[2].MaxAttempts != 2 {
			t.Errorf("verify max_attempts = %v, want 2", detail.Steps[2].MaxAttempts)
		}
	})

	t.Run("unknown detail is 404", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/workflows/missing", nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("GET /v1/workflows/missing status = %d, want 404", recorder.Code)
		}
	})
}

func TestWorkflowMutationValidationEndpoints(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantField string
		wantInMsg string
	}{
		{
			name: "duplicate id",
			body: `{"name":"verify","description":"d","steps":[
				{"id":"lint","type":"agent","prompt":"one"},
				{"id":"lint","type":"agent","prompt":"two"}]}`,
			wantField: "steps[1].id", wantInMsg: `step "lint": duplicate id`,
		},
		{
			name: "parallel group fewer than two children",
			body: `{"name":"verify","description":"d","steps":[
				{"id":"verify","type":"parallel","steps":[{"id":"a","type":"agent","prompt":"A"}]}]}`,
			wantField: "steps[0].steps", wantInMsg: "a parallel group needs at least two steps",
		},
		{
			name: "unknown template variable",
			body: `{"name":"verify","description":"d","steps":[
				{"id":"lint","type":"agent","prompt":"{{ bogus }}"}]}`,
			wantField: "steps[0].prompt", wantInMsg: `unknown template variable "bogus"`,
		},
		{
			name: "missing prompt and prompt_file",
			body: `{"name":"verify","description":"d","steps":[
				{"id":"lint","type":"agent"}]}`,
			wantField: "steps[0].prompt", wantInMsg: "exactly one of prompt or prompt_file is required",
		},
		{
			name: "group with max_attempts",
			body: `{"name":"verify","description":"d","steps":[
				{"id":"verify","type":"parallel","max_attempts":2,"steps":[
					{"id":"a","type":"agent","prompt":"A"},
					{"id":"b","type":"agent","prompt":"B"}]}]}`,
			wantField: "steps[0].max_attempts", wantInMsg: "max_attempts belongs on the group's children",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &fakeWorkflowStore{}
			reloader := &fakeReloader{}
			server, _ := newWorkflowServer(store, domain.Config{}, reloader)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/workflows", bytes.NewBufferString(tt.body))
			server.Handler().ServeHTTP(recorder, request)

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
			if response.Error != "workflow validation failed" {
				t.Errorf("error = %q, want workflow validation failed", response.Error)
			}
			found := false
			for _, field := range response.Fields {
				if field.Field == tt.wantField && strings.Contains(field.Message, tt.wantInMsg) {
					found = true
				}
			}
			if !found {
				t.Errorf("fields = %+v, want %s containing %q", response.Fields, tt.wantField, tt.wantInMsg)
			}
			if len(store.writes) != 0 || len(store.entries) != 0 {
				t.Errorf("invalid candidate wrote: writes=%v entries=%v", store.writes, store.entries)
			}
			if reloader.calls != 0 {
				t.Errorf("invalid candidate reloaded %d times", reloader.calls)
			}
		})
	}
}

func TestWorkflowEndpointsRejectOversizedBodies(t *testing.T) {
	big := strings.Repeat("a", 1<<20+1)
	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   string
	}{
		{
			name:   "create",
			method: http.MethodPost,
			path:   "/v1/workflows",
			body:   `{"name":"big","description":"` + big + `","steps":[{"id":"a","type":"agent","prompt":"A"}]}`,
		},
		{
			name:   "update",
			method: http.MethodPut,
			path:   "/v1/workflows/quick-fix",
			body:   `{"revision":"rev-1","description":"` + big + `","steps":[{"id":"a","type":"agent","prompt":"A"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &fakeWorkflowStore{entries: map[string]app.WorkflowFileEntry{
				"quick-fix": {Name: "quick-fix", Revision: "rev-1", Valid: true, Diagnostics: []string{}},
			}}
			reloader := &fakeReloader{}
			server, _ := newWorkflowServer(store, domain.Config{}, reloader)
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
			if recorder.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want 413 (body %s)", recorder.Code, recorder.Body.String())
			}
			if !jsonContains(recorder.Body.String(), "request body too large") {
				t.Errorf("body = %s, want request body too large", recorder.Body.String())
			}
			if store.createCalls != 0 || store.updateCalls != 0 || len(store.writes) != 0 || reloader.calls != 0 {
				t.Errorf("oversized request touched store/reloader: create=%d update=%d writes=%v reload=%d", store.createCalls, store.updateCalls, store.writes, reloader.calls)
			}
		})
	}
}

func TestWorkflowCreateUpdateDeleteEndpoints(t *testing.T) {
	t.Run("create writes and reloads", func(t *testing.T) {
		store := &fakeWorkflowStore{}
		reloader := &fakeReloader{}
		server, _ := newWorkflowServer(store, domain.Config{}, reloader)
		body := `{"name":"new-one","description":"New workflow","steps":[{"id":"implement","type":"agent","prompt":"Do it"}]}`
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/workflows", bytes.NewBufferString(body)))
		if recorder.Code != http.StatusCreated {
			t.Fatalf("POST /v1/workflows status = %d, want 201 (body %s)", recorder.Code, recorder.Body.String())
		}
		if len(store.writes) != 1 || store.writes[0] != "new-one" {
			t.Errorf("writes = %v, want [new-one]", store.writes)
		}
		if reloader.calls != 1 {
			t.Errorf("reload calls = %d, want 1", reloader.calls)
		}
		var detail map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &detail); err != nil {
			t.Fatalf("decode detail: %v", err)
		}
		if detail["name"] != "new-one" || detail["revision"] != "rev-1" {
			t.Errorf("detail = %v", detail)
		}
		if steps, ok := detail["steps"].([]any); !ok || len(steps) != 1 {
			t.Errorf("detail steps = %#v", detail["steps"])
		}
	})

	t.Run("update writes and reloads", func(t *testing.T) {
		store := &fakeWorkflowStore{entries: map[string]app.WorkflowFileEntry{
			"quick-fix": {Name: "quick-fix", Description: "Old", Revision: "rev-1", Valid: true, Diagnostics: []string{}},
		}}
		reloader := &fakeReloader{}
		server, _ := newWorkflowServer(store, domain.Config{}, reloader)
		body := `{"revision":"rev-1","description":"New","steps":[{"id":"implement","type":"agent","prompt":"Do it"}]}`
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/v1/workflows/quick-fix", bytes.NewBufferString(body)))
		if recorder.Code != http.StatusOK {
			t.Fatalf("PUT /v1/workflows/quick-fix status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
		}
		if len(store.writes) != 1 || store.entries["quick-fix"].Description != "New" {
			t.Errorf("store after update = %+v", store.entries)
		}
		if reloader.calls != 1 {
			t.Errorf("reload calls = %d, want 1", reloader.calls)
		}
	})

	t.Run("stale update is 409 and untouched", func(t *testing.T) {
		store := &fakeWorkflowStore{entries: map[string]app.WorkflowFileEntry{
			"quick-fix": {Name: "quick-fix", Description: "Old", Revision: "rev-1", Valid: true, Diagnostics: []string{}},
		}}
		reloader := &fakeReloader{}
		server, _ := newWorkflowServer(store, domain.Config{}, reloader)
		body := `{"revision":"stale","description":"New","steps":[{"id":"implement","type":"agent","prompt":"Do it"}]}`
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPut, "/v1/workflows/quick-fix", bytes.NewBufferString(body)))
		if recorder.Code != http.StatusConflict {
			t.Fatalf("stale PUT status = %d, want 409 (body %s)", recorder.Code, recorder.Body.String())
		}
		if !jsonContains(recorder.Body.String(), `workflow \"quick-fix\" was modified since it was read`) {
			t.Errorf("stale body = %s", recorder.Body.String())
		}
		if len(store.writes) != 0 || store.entries["quick-fix"].Description != "Old" || store.entries["quick-fix"].Revision != "rev-1" {
			t.Errorf("stale update touched store: %+v", store)
		}
		if reloader.calls != 0 {
			t.Errorf("stale update reloaded %d times", reloader.calls)
		}
	})

	t.Run("rename, missing revision, invalid name, collision", func(t *testing.T) {
		store := &fakeWorkflowStore{entries: map[string]app.WorkflowFileEntry{
			"existing": {Name: "existing", Revision: "rev-1", Valid: true, Diagnostics: []string{}},
		}}
		server, _ := newWorkflowServer(store, domain.Config{}, &fakeReloader{})
		cases := []struct {
			name       string
			method     string
			path       string
			body       string
			wantStatus int
		}{
			{name: "rename rejected", method: http.MethodPut, path: "/v1/workflows/existing", body: `{"revision":"rev-1","name":"other","steps":[{"id":"a","type":"agent","prompt":"A"}]}`, wantStatus: http.StatusBadRequest},
			{name: "missing revision", method: http.MethodPut, path: "/v1/workflows/existing", body: `{"steps":[{"id":"a","type":"agent","prompt":"A"}]}`, wantStatus: http.StatusBadRequest},
			{name: "invalid name", method: http.MethodPost, path: "/v1/workflows", body: `{"name":"../escape","steps":[{"id":"a","type":"agent","prompt":"A"}]}`, wantStatus: http.StatusBadRequest},
			{name: "collision", method: http.MethodPost, path: "/v1/workflows", body: `{"name":"existing","steps":[{"id":"a","type":"agent","prompt":"A"}]}`, wantStatus: http.StatusConflict},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				recorder := httptest.NewRecorder()
				server.Handler().ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body)))
				if recorder.Code != tc.wantStatus {
					t.Errorf("status = %d, want %d (body %s)", recorder.Code, tc.wantStatus, recorder.Body.String())
				}
			})
		}
		if store.updateCalls != 0 {
			t.Errorf("rename/missing revision reached store update %d times", store.updateCalls)
		}
	})

	t.Run("delete allowlisted is 409 naming projects", func(t *testing.T) {
		store := &fakeWorkflowStore{entries: map[string]app.WorkflowFileEntry{
			"quick-fix": {Name: "quick-fix", Revision: "rev-1", Valid: true, Diagnostics: []string{}},
		}}
		cfg := domain.Config{Projects: map[string]domain.Project{
			"zeta":  {Name: "zeta", Workflows: []string{"quick-fix"}},
			"alpha": {Name: "alpha", Workflows: []string{"quick-fix"}},
		}}
		server, _ := newWorkflowServer(store, cfg, &fakeReloader{})
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/workflows/quick-fix", nil))
		if recorder.Code != http.StatusConflict {
			t.Fatalf("DELETE allowlisted status = %d, want 409 (body %s)", recorder.Code, recorder.Body.String())
		}
		if !jsonContains(recorder.Body.String(), `workflow \"quick-fix\" is allowlisted by projects: alpha, zeta`) {
			t.Errorf("delete body = %s", recorder.Body.String())
		}
		if store.deleteCalls != 0 || len(store.entries) != 1 {
			t.Errorf("allowlisted delete touched store: deleteCalls=%d entries=%v", store.deleteCalls, store.entries)
		}

	})

	t.Run("delete unlisted succeeds", func(t *testing.T) {
		store := &fakeWorkflowStore{entries: map[string]app.WorkflowFileEntry{
			"unused": {Name: "unused", Revision: "rev-1", Valid: true, Diagnostics: []string{}},
		}}
		server, _ := newWorkflowServer(store, domain.Config{}, &fakeReloader{})
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodDelete, "/v1/workflows/unused", nil))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("DELETE unused status = %d, want 204 (body %s)", recorder.Code, recorder.Body.String())
		}
		if len(store.deleted) != 1 || store.deleted[0] != "unused" {
			t.Errorf("deleted = %v", store.deleted)
		}
	})

	t.Run("reload rejection is 500 and config unchanged", func(t *testing.T) {
		store := &fakeWorkflowStore{}
		cfg := domain.Config{Projects: map[string]domain.Project{"lassie": {Name: "lassie", Workflows: []string{"quick-fix"}}}}
		server, config := newWorkflowServer(store, cfg, &fakeReloader{err: errors.New("project allowlist broke")})
		body := `{"name":"new-one","description":"New","steps":[{"id":"implement","type":"agent","prompt":"Do it"}]}`
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/workflows", bytes.NewBufferString(body)))
		if recorder.Code != http.StatusInternalServerError {
			t.Fatalf("reload failure status = %d, want 500 (body %s)", recorder.Code, recorder.Body.String())
		}
		if !jsonContains(recorder.Body.String(), "was written but the reload rejected it") {
			t.Errorf("reload failure body = %s", recorder.Body.String())
		}
		if len(store.writes) != 1 {
			t.Errorf("store should keep the written file: writes=%v", store.writes)
		}
		current := config.Current()
		if len(current.Projects) != 1 || current.Projects["lassie"].Workflows[0] != "quick-fix" {
			t.Errorf("active config changed after reload failure: %+v", current)
		}
	})

	t.Run("allowlisted workflow needs description before write", func(t *testing.T) {
		store := &fakeWorkflowStore{}
		cfg := domain.Config{Projects: map[string]domain.Project{"lassie": {Name: "lassie", Workflows: []string{"quick-fix"}}}}
		server, _ := newWorkflowServer(store, cfg, &fakeReloader{})
		body := `{"name":"quick-fix","description":"","steps":[{"id":"implement","type":"agent","prompt":"Do it"}]}`
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/workflows", bytes.NewBufferString(body)))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("allowlisted no-description status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
		}
		if !jsonContains(recorder.Body.String(), `"field":"description"`) {
			t.Errorf("allowlisted no-description body = %s", recorder.Body.String())
		}
		if store.createCalls != 0 {
			t.Errorf("editor should reject before store create, createCalls=%d", store.createCalls)
		}
	})

	t.Run("unwired editor is 503 on mutations", func(t *testing.T) {
		server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
		for _, tc := range []struct {
			method string
			path   string
			body   string
		}{
			{http.MethodPost, "/v1/workflows", `{"name":"x","steps":[]}`},
			{http.MethodPut, "/v1/workflows/x", `{"revision":"r","steps":[]}`},
			{http.MethodDelete, "/v1/workflows/x", ""},
		} {
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body)))
			if recorder.Code != http.StatusServiceUnavailable {
				t.Errorf("%s %s status = %d, want 503", tc.method, tc.path, recorder.Code)
			}
			if !jsonContains(recorder.Body.String(), "workflow editing is not enabled") {
				t.Errorf("%s %s body = %s", tc.method, tc.path, recorder.Body.String())
			}
		}
	})
}

func TestUIBoardAdaptsWorkflowCatalog(t *testing.T) {
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", recorder.Code)
	}
	body := recorder.Body.String()
	for _, want := range []string{
		`state.workflows = Array.isArray(workflows) ? workflows : [];`,
		`const wfNames = (Array.isArray(state.workflows) ? state.workflows : []).map(w => w.name);`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET / body is missing %q", want)
		}
	}
}
