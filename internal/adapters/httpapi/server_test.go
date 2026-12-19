package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestServerRoutes(t *testing.T) {
	ctx := context.Background()

	submittingRun := domain.TaskRun{
		ID:         "run-1",
		Project:    "lassie",
		BaseCommit: "abc123def",
		Workflow:   domain.WorkflowSnapshot{Version: 1, Name: "quick-fix"},
		Status:     domain.RunQueued,
		Task: domain.Task{
			ID:        "task-1",
			Input:     "Fix the validation error",
			CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
		},
		CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
		Steps: []domain.StepRun{
			{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepPending},
		},
	}

	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/home/kas/Projects/Lassie"},
		},
	}

	type testCase struct {
		name       string
		method     string
		path       string
		body       string
		submitter  *fakeSubmitter
		runs       *fakeRuns
		workflows  *fakeWorkflows
		wantStatus int
		wantBody   string
	}

	newDefaults := func() (*fakeSubmitter, *fakeRuns, *fakeWorkflows) {
		return &fakeSubmitter{run: submittingRun},
			&fakeRuns{runs: map[string]domain.TaskRun{"run-1": submittingRun}},
			&fakeWorkflows{names: []string{"quick-fix", "review"}}
	}

	cases := []testCase{
		{
			name: "health reports ok", method: http.MethodGet, path: "/v1/health",
			wantStatus: http.StatusOK, wantBody: `{"status":"ok"}`,
		},
		{
			name: "projects list configured projects", method: http.MethodGet, path: "/v1/projects",
			wantStatus: http.StatusOK,
			wantBody:   `[{"name":"lassie","path":"/home/kas/Projects/Lassie","worktree":"auto"}]`,
		},
		{
			name: "workflows list catalog entries", method: http.MethodGet, path: "/v1/workflows",
			wantStatus: http.StatusOK, wantBody: `"name":"quick-fix"`,
		},
		{
			name: "submit creates a run", method: http.MethodPost, path: "/v1/runs",
			body:       `{"project":"lassie","workflow":"quick-fix","input":"Fix the validation error"}`,
			wantStatus: http.StatusCreated,
			wantBody:   `"id":"run-1"`,
		},
		{
			name: "submit rejects invalid json", method: http.MethodPost, path: "/v1/runs",
			body:       `{broken`,
			wantStatus: http.StatusBadRequest,
			wantBody:   `"error":"invalid JSON body"`,
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			submitter, runs, workflows := newDefaults()
			if test.submitter != nil {
				submitter = test.submitter
			}
			if test.runs != nil {
				runs = test.runs
			}
			if test.workflows != nil {
				workflows = test.workflows
			}

			server := httpapi.New(submitter, runs, workflows, projects, nil, nil)
			if test.path == "/v1/workflows" {
				entries := map[string]app.WorkflowFileEntry{}
				for _, name := range workflows.names {
					entries[name] = app.WorkflowFileEntry{Name: name, Valid: true, Diagnostics: []string{}, AllowingProjects: []string{}}
				}
				server.SetWorkflowEditor(app.NewWorkflowEditor(&fakeWorkflowStore{entries: entries}, app.NewConfigSource(projects), &fakeReloader{}))
			}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(test.method, test.path, bytes.NewReader([]byte(test.body)))
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != test.wantStatus {
				t.Errorf("status = %d, want %d (body %s)", recorder.Code, test.wantStatus, recorder.Body.String())
			}
			if !jsonContains(recorder.Body.String(), test.wantBody) {
				t.Errorf("body = %s, want it to contain %s", recorder.Body.String(), test.wantBody)
			}
		})
	}

	t.Run("maps submission errors to status codes", func(t *testing.T) {
		errorCases := []struct {
			err        error
			wantStatus int
		}{
			{fmt.Errorf("%w: missing", app.ErrProjectNotFound), http.StatusNotFound},
			{fmt.Errorf("%w: missing", app.ErrWorkflowNotFound), http.StatusNotFound},
			{fmt.Errorf("%w: busy", app.ErrProjectActiveRun), http.StatusConflict},
			{fmt.Errorf("%w: no git", app.ErrNotAGitRepository), http.StatusBadRequest},
			{fmt.Errorf("%w: empty", app.ErrTaskInputRequired), http.StatusBadRequest},
			{errors.New("boom"), http.StatusInternalServerError},
		}
		for _, errorCase := range errorCases {
			submitter := &fakeSubmitter{err: errorCase.err}
			runs, workflows := &fakeRuns{}, &fakeWorkflows{}
			server := httpapi.New(submitter, runs, workflows, projects, nil, nil)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/runs",
				bytes.NewReader([]byte(`{"project":"lassie","workflow":"quick-fix","input":"x"}`)))
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != errorCase.wantStatus {
				t.Errorf("error %v status = %d, want %d", errorCase.err, recorder.Code, errorCase.wantStatus)
			}
		}

		// A body without input is rejected as a bad request, not a server error.
		submitter := &fakeSubmitter{err: fmt.Errorf("%w", app.ErrTaskInputRequired)}
		server := httpapi.New(submitter, &fakeRuns{}, &fakeWorkflows{}, projects, nil, nil)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs",
			bytes.NewReader([]byte(`{"project":"lassie"}`)))
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("body without input status = %d, want %d", recorder.Code, http.StatusBadRequest)
		}
	})

	t.Run("submit stores the source and returns it on the run", func(t *testing.T) {
		withSource := submittingRun
		withSource.Source = "github-personal:kasappeal/lassie#12"
		submitter := &fakeSubmitter{run: withSource}
		server := httpapi.New(submitter, &fakeRuns{}, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs",
			bytes.NewReader([]byte(`{"project":"lassie","input":"x","source":"github-personal:kasappeal/lassie#12"}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusCreated {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusCreated)
		}
		if submitter.lastSource != withSource.Source {
			t.Errorf("submitted source = %q, want %q", submitter.lastSource, withSource.Source)
		}
		if !jsonContains(recorder.Body.String(), `"source":"github-personal:kasappeal/lassie#12"`) {
			t.Errorf("body = %s, want the source", recorder.Body.String())
		}
	})

	t.Run("list runs filters by source", func(t *testing.T) {
		github := submittingRun
		github.Source = "github:a#1"
		slack := submittingRun
		slack.ID = "run-2"
		slack.Source = "slack:b"
		other := submittingRun
		other.ID = "run-3"
		other.Project = "other"
		other.Source = "github:a#1"
		none := submittingRun
		none.ID = "run-4"

		server := httpapi.New(&fakeSubmitter{}, &fakeRuns{list: []domain.TaskRun{github, slack, other, none}}, &fakeWorkflows{}, projects, nil, nil)
		for query, want := range map[string]string{
			"/v1/runs?source=github:a%231":                "run-1,run-3",
			"/v1/runs?source=github:a%231&project=lassie": "run-1",
			"/v1/runs?source=missing":                     "",
		} {
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, query, nil))
			var got []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
				t.Fatalf("%s: decode response: %v", query, err)
			}
			ids := make([]string, 0, len(got))
			for _, run := range got {
				ids = append(ids, run.ID)
			}
			if strings.Join(ids, ",") != want {
				t.Errorf("%s = %v, want %s", query, ids, want)
			}
		}
	})

	t.Run("list runs returns all runs and filters by project and status", func(t *testing.T) {
		run1 := submittingRun
		run2 := submittingRun
		run2.ID = "run-2"
		run2.Project = "other"
		run2.Status = domain.RunRunning

		runs := &fakeRuns{
			list: []domain.TaskRun{run2, run1},
		}
		server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)

		t.Run("no filter returns all runs", func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v1/runs", nil)
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
			}
			var got []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if len(got) != 2 || got[0].ID != "run-2" || got[1].ID != "run-1" {
				t.Errorf("got = %+v, want [run-2, run-1]", got)
			}
		})

		t.Run("filter by project", func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v1/runs?project=lassie", nil)
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
			}
			var got []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if len(got) != 1 || got[0].ID != "run-1" {
				t.Errorf("got = %+v, want [run-1]", got)
			}
		})

		t.Run("filter by status", func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v1/runs?status=running", nil)
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
			}
			var got []struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if len(got) != 1 || got[0].ID != "run-2" {
				t.Errorf("got = %+v, want [run-2]", got)
			}
		})

		t.Run("filter with no matches returns empty JSON array", func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, "/v1/runs?project=lassie&status=running", nil)
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
			}
			if strings.TrimSpace(recorder.Body.String()) != "[]" {
				t.Errorf("body = %q, want []", recorder.Body.String())
			}
		})
	})

	t.Run("get run maps storage state", func(t *testing.T) {
		running := submittingRun
		running.Status = domain.RunRunning
		running.Metadata = map[string]string{"executor": "herdr", "agent_name": "lassie-run-1"}
		running.Steps[0].Status = domain.StepSucceeded
		running.Steps[0].ResultSummary = "finished step implement"

		runs := &fakeRuns{runs: map[string]domain.TaskRun{"run-1": running}}
		server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/runs/run-1", nil)
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
		}
		var response struct {
			ID       string            `json:"id"`
			Status   string            `json:"status"`
			Metadata map[string]string `json:"metadata"`
			Steps    []struct {
				Status        string `json:"status"`
				ResultSummary string `json:"result_summary"`
			} `json:"steps"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if response.ID != "run-1" || response.Status != "running" {
			t.Errorf("response = %s, want run-1 running", recorder.Body.String())
		}
		if response.Metadata["agent_name"] != "lassie-run-1" {
			t.Errorf("metadata = %v, want the persisted session identifiers", response.Metadata)
		}
		if len(response.Steps) != 1 || response.Steps[0].Status != "succeeded" || response.Steps[0].ResultSummary != "finished step implement" {
			t.Errorf("steps = %v, want one succeeded implement step", response.Steps)
		}
	})

	t.Run("get run exposes parallel group membership per step", func(t *testing.T) {
		grouped := submittingRun
		grouped.Status = domain.RunRunning
		grouped.Workflow = domain.WorkflowSnapshot{
			Version: 1,
			Name:    "fanout",
			Steps: []domain.WorkflowStep{
				{ID: "plan"},
				{ID: "fanout", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{{ID: "api"}, {ID: "web"}}},
				{ID: "verify"},
			},
		}
		grouped.Steps = []domain.StepRun{
			{ID: "step-1", RunID: "run-1", StepID: "plan", Status: domain.StepSucceeded},
			{ID: "step-2", RunID: "run-1", StepID: "api", Status: domain.StepRunning},
			{ID: "step-3", RunID: "run-1", StepID: "web", Status: domain.StepRunning},
			{ID: "step-4", RunID: "run-1", StepID: "verify", Status: domain.StepPending},
		}

		runs := &fakeRuns{runs: map[string]domain.TaskRun{"run-1": grouped}}
		server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/runs/run-1", nil))

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
		}
		var response struct {
			Steps []map[string]any `json:"steps"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		wantGroups := map[string]any{"plan": nil, "api": "fanout", "web": "fanout", "verify": nil}
		if len(response.Steps) != len(wantGroups) {
			t.Fatalf("steps = %v, want %d steps", response.Steps, len(wantGroups))
		}
		for _, step := range response.Steps {
			stepID, _ := step["step_id"].(string)
			group, present := step["group"]
			want, known := wantGroups[stepID]
			if !known {
				t.Errorf("unexpected step %q in response", stepID)
				continue
			}
			if want == nil {
				if present {
					t.Errorf("step %q group = %v, want the field omitted outside a group", stepID, group)
				}
				continue
			}
			if !present || group != want {
				t.Errorf("step %q group = %v (present %t), want %q", stepID, group, present, want)
			}
		}

		// A run without a workflow snapshot has no groups to report.
		plain := submittingRun
		plain.Steps = []domain.StepRun{{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepRunning}}
		runs.runs["run-1"] = plain
		recorder = httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/runs/run-1", nil))
		if strings.Contains(recorder.Body.String(), `"group"`) {
			t.Errorf("body = %s, want no group field for a run without a workflow", recorder.Body.String())
		}
	})

	t.Run("get run reports missing runs", func(t *testing.T) {
		runs := &fakeRuns{err: fmt.Errorf("%w: missing", app.ErrTaskRunNotFound)}
		server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/runs/missing", nil)
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want %d", recorder.Code, http.StatusNotFound)
		}
	})

	t.Run("events list run history", func(t *testing.T) {
		runs := &fakeRuns{runs: map[string]domain.TaskRun{"run-1": submittingRun}}
		runs.events = []domain.Event{{
			ID:        "event-1",
			TaskRunID: "run-1",
			Type:      "run_created",
			Data:      json.RawMessage(`{"project":"lassie"}`),
			CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
		}}
		server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/events", nil)
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
		}
		if !jsonContains(recorder.Body.String(), `"type":"run_created"`) {
			t.Errorf("body = %s, want the run_created event", recorder.Body.String())
		}
	})

	t.Run("events resolve run via GetTaskRun so slug or ID prefix forwards canonical run ID", func(t *testing.T) {
		runs := &fakeRuns{runs: map[string]domain.TaskRun{"fix-the-validation-error": submittingRun}}
		runs.events = []domain.Event{{
			ID:        "event-1",
			TaskRunID: "run-1",
			Type:      "run_created",
			Data:      json.RawMessage(`{"project":"lassie"}`),
			CreatedAt: time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC),
		}}
		server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/runs/fix-the-validation-error/events", nil)
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
		}
		if runs.lastEventsRunID != "run-1" {
			t.Errorf("TaskRunEvents called with %q, want canonical run ID %q", runs.lastEventsRunID, "run-1")
		}
	})

	t.Run("events report missing runs", func(t *testing.T) {
		runs := &fakeRuns{err: fmt.Errorf("%w: missing", app.ErrTaskRunNotFound)}
		server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/runs/missing/events", nil)
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusNotFound {
			t.Errorf("status = %d, want %d", recorder.Code, http.StatusNotFound)
		}
	})

	t.Run("GET / serves the embedded web UI and unknown paths return 404", func(t *testing.T) {
		server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Fatalf("GET / status = %d, want %d", recorder.Code, http.StatusOK)
		}
		if got := recorder.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("GET / Content-Type = %q, want %q", got, "text/html; charset=utf-8")
		}
		body := uiSource(t)
		for _, want := range []string{
			"<!doctype html>",
			"<title>Lassie</title>",
			"/v1/runs",
			`id="board-view"`,
			`id="drawer"`,
			"run-modal-backdrop",
			"run-modal",
			`aria-labelledby="drawer-title"`,
			`id="drawer-title"`,
			"Step Pipeline Graph",
			"renderBoardView",
			"renderDAGRowHTML",
			"renderSelectedStepDetailHTML",
			"toggleSelectedStep",
			`id="desktop-notif-btn"`,
			"notifyRunWaiting",
			"lassie-waiting-",
			"run_recovered",
			"user_answered",
			"restart_interrupted",
			"Resume Run",
			`id="waiting-resume-btn"`,
			"max-width: 960px;",
			"max-height: max(120px, 40vh);",
			"min-height: max(120px, 40vh);",
			`<span id="modal-title">New Run</span>`,
			`<div class="field-row">`,
			"grid-template-columns: 1fr 1fr;",
			`id="new-run-input-highlight" class="composer-highlight" aria-hidden="true"`,
			`<textarea id="new-run-input" class="composer-input" rows="2" aria-label="Task prompt"`,
			`id="waiting-answer-input-highlight" class="composer-highlight" aria-hidden="true"`,
			`id="waiting-answer-input" class="composer-input" rows="2" aria-label="Answer for coordinator"`,
			`placeholder="Type your answer for the coordinator…"`,
			`id="running-message-input-highlight"`,
			`id="running-message-input" class="composer-input" rows="2" aria-label="Message for coordinator"`,
			"Message the coordinator…",
			"Ask about the finished run…",
			`id="running-message-form"`,
			`id="running-send-btn"`,
			"renderComposerMarkdownHTML",
			"autoGrowComposer",
			"syncNewRunComposer",
			"syncWaitingAnswerComposer",
			"syncRunningMessageComposer",
			"handleNewRunInputKeydown",
			"handleWaitingAnswerKeydown",
			"handleRunningMessageKeydown",
			`aria-label="Cancel Run"`,
			`id="drawer-cancel-btn"`,
			`class="danger drawer-cancel-btn"`,
			`id="cancel-run-modal"`,
			`id="cancel-modal-title"`,
			`id="cancel-modal-message"`,
			`id="cancel-modal-cancel-btn"`,
			`id="cancel-modal-confirm-btn"`,
			`id="cancel-modal-close-btn"`,
			`aria-label="No, keep run active"`,
			`aria-label="Yes, cancel run"`,
			`title="Confirm cancel (y)">YES</button>`,
			"isCancellableRun",
			"isCancelRunModalOpen",
			"openCancelRunModal",
			"closeCancelRunModal",
			"confirmCancelRun",
			"directCancelRun",
			`aria-label="Delete Run"`,
			`id="drawer-delete-btn"`,
			`id="delete-run-modal"`,
			`id="delete-modal-title"`,
			`id="delete-modal-message"`,
			`id="delete-modal-cancel-btn"`,
			`id="delete-modal-confirm-btn"`,
			`id="delete-modal-close-btn"`,
			`aria-label="No, cancel deletion"`,
			`title="Cancel (n / Esc)">NO</button>`,
			`aria-label="Yes, delete run"`,
			`title="Confirm delete (y)">YES</button>`,
			"isDeletableRun",
			"isDeleteRunModalOpen",
			"openDeleteRunModal",
			"closeDeleteRunModal",
			"confirmDeleteRun",
			"handleBoardKeydown",
			`[data-theme="light"]`,
			`id="settings-btn"`,
			`id="settings-dropdown"`,
			`aria-haspopup="true"`,
			`aria-expanded="false"`,
			`aria-controls="settings-dropdown"`,
			`id="theme-toggle-btn"`,
			`id="keybindings-btn"`,
			`id="keybindings-modal"`,
			`id="keybindings-modal-title"`,
			`id="keybindings-modal-close-btn"`,
			`class="modal keybindings-modal"`,
			`class="kb-group"`,
			`class="kb-group-title"`,
			`class="kb-row"`,
			`class="kb-desc"`,
			`class="kb-keys"`,
			"isKeybindingsModalOpen",
			"openKeybindingsModal",
			"closeKeybindingsModal",
			`lassie.theme`,
			`meta[name="color-scheme"]`,
			"Queued",
			"Running",
			"Waiting for user",
			"Succeeded",
			"Failed / Cancelled",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("GET / body missing %q", want)
			}
		}
		for _, unwanted := range []string{
			"Submit New Run",
			"new-run-title",
			"Task Title",
			"Task Input",
			"Leave as Coordinated to let the manager session triage and select a workflow.",
			`rows="18"`,
			"min-height: 360px;",
			"<span>Waiting for you</span>",
			"waiting-card",
			"waiting-action-card",
			"waiting-head",
			"waiting-title",
			"door-badge",
			"--door-text",
			`id="theme-icon-sun"`,
			`id="theme-icon-moon"`,
			"window.confirm",
			`>Cancel Run</button>`,
			"requires coordinated run",
		} {
			if strings.Contains(body, unwanted) {
				t.Errorf("GET / body unexpectedly contains %q", unwanted)
			}
		}
		fieldRowStart := strings.Index(body, `<div class="field-row">`)
		textareaStart := strings.Index(body, `<textarea id="new-run-input"`)
		projectSelectIdx := strings.Index(body, `id="new-run-project"`)
		workflowSelectIdx := strings.Index(body, `id="new-run-workflow"`)
		if fieldRowStart < 0 || textareaStart < 0 || projectSelectIdx < fieldRowStart || workflowSelectIdx < fieldRowStart || projectSelectIdx > textareaStart || workflowSelectIdx > textareaStart {
			t.Errorf("expected new-run-project and new-run-workflow to be grouped inside .field-row before #new-run-input")
		}

		toolsStart := strings.Index(body, `<div class="tools">`)
		headerEnd := strings.Index(body, `</header>`)
		if toolsStart < 0 || headerEnd < 0 || headerEnd <= toolsStart {
			t.Fatalf("GET / body missing <div class=\"tools\"> inside <header>")
		}
		toolsHTML := body[toolsStart:headerEnd]
		toolIDs := []string{
			`id="sync-indicator"`,
			`id="project-filter"`,
			`id="search-input"`,
			`id="settings-btn"`,
			`id="settings-dropdown"`,
			`id="desktop-notif-btn"`,
			`id="theme-toggle-btn"`,
			`id="keybindings-btn"`,
			`id="new-run-btn"`,
		}
		prevIdx := -1
		for _, toolID := range toolIDs {
			idx := strings.Index(toolsHTML, toolID)
			if idx < 0 {
				t.Fatalf("tools section missing %s", toolID)
			}
			if idx <= prevIdx {
				t.Errorf("tools section order invalid: expected %s after previous tool item in %s", toolID, toolsHTML)
			}
			prevIdx = idx
		}
		dropdownStart := strings.Index(toolsHTML, `id="settings-dropdown"`)
		newRunBtnIdx := strings.Index(toolsHTML, `id="new-run-btn"`)
		notifBtnIdx := strings.Index(toolsHTML, `id="desktop-notif-btn"`)
		themeBtnIdx := strings.Index(toolsHTML, `id="theme-toggle-btn"`)
		keybindingsBtnIdx := strings.Index(toolsHTML, `id="keybindings-btn"`)
		if dropdownStart < 0 || notifBtnIdx < dropdownStart || themeBtnIdx < notifBtnIdx || keybindingsBtnIdx < themeBtnIdx || newRunBtnIdx < keybindingsBtnIdx {
			t.Errorf("expected #desktop-notif-btn, #theme-toggle-btn, and #keybindings-btn inside #settings-dropdown before #new-run-btn")
		}

		t.Run("p and Shift+P roll the project filter with wrap-around", func(t *testing.T) {
			for _, want := range []string{
				"function rollProjectFilter(direction)",
				`if (e.key === "p") {`,
				`if (e.key === "P") {`,
				"rollProjectFilter(1);",
				"rollProjectFilter(-1);",
				`<span class="kb-desc">Roll the project filter to the next / previous project</span>`,
				`<span class="kb-keys"><kbd>p</kbd><kbd>Shift+P</kbd></span>`,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("expected %q in the UI source", want)
				}
			}

			fnSource, err := extractJSFunction(body, "rollProjectFilter")
			if err != nil {
				t.Fatalf("extract rollProjectFilter: %v", err)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := fnSource + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const state = { projectFilter: "", lastBoardSig: "sig" };
const saved = [];
let renderCalls = 0;
function saveStoredProjectFilter(value) { saved.push(value); }
function renderAll() { renderCalls++; }

const document = { getElementById() { return null; } };

function runRoll(values, startIndex, direction) {
  let value = values[startIndex];
  const select = {
    options: values.map(v => ({ value: v })),
    get selectedIndex() { return this.options.findIndex(o => o.value === value); },
    get value() { return value; },
    set value(v) { value = v; }
  };
  document.getElementById = (id) => id === "project-filter" ? select : null;
  const savedBefore = saved.length;
  const rendersBefore = renderCalls;
  rollProjectFilter(direction);
  return { select, savedDelta: saved.slice(savedBefore), renderDelta: renderCalls - rendersBefore };
}

// next from final project wraps to All projects
let r = runRoll(["", "alpha", "beta"], 2, 1);
assert(r.select.value === "", "next from final project should wrap to All projects, got " + JSON.stringify(r.select.value));
assert(state.projectFilter === "" && state.lastBoardSig === "", "roll should update state.projectFilter and clear lastBoardSig");
assert(JSON.stringify(r.savedDelta) === JSON.stringify([""]) && r.renderDelta === 1, "roll should persist and re-render");

// previous from All projects wraps to last project
r = runRoll(["", "alpha", "beta"], 0, -1);
assert(r.select.value === "beta", "previous from All projects should wrap to last project, got " + JSON.stringify(r.select.value));
assert(state.projectFilter === "beta", "state.projectFilter should be updated to beta, got " + JSON.stringify(state.projectFilter));

// normal next/previous
r = runRoll(["", "alpha", "beta"], 1, 1);
assert(r.select.value === "beta", "next from alpha should select beta");
r = runRoll(["", "alpha", "beta"], 2, -1);
assert(r.select.value === "alpha", "previous from beta should select alpha");

// a zero-project list has only All projects, so both directions are no-ops
r = runRoll([""], 0, 1);
assert(r.select.value === "" && r.savedDelta.length === 0 && r.renderDelta === 0,
  "single-option roll should be a no-op");
r = runRoll([""], 0, -1);
assert(r.select.value === "" && r.savedDelta.length === 0 && r.renderDelta === 0,
  "single-option roll backward should be a no-op");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("project roll JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("board CSS lets the 5 columns fill the width and scroll when narrow", func(t *testing.T) {
			cssRule := func(selector string) string {
				start := strings.Index(body, selector)
				if start < 0 {
					t.Fatalf("GET / body missing %q CSS rule", selector)
				}
				rest := body[start:]
				end := strings.Index(rest, "}")
				if end < 0 {
					t.Fatalf("GET / body has unterminated %q CSS rule", selector)
				}
				return rest[:end]
			}
			colRule := cssRule(".col {")
			if !strings.Contains(colRule, "min-width: 265px;") {
				t.Errorf(".col rule missing %q: %s", "min-width: 265px;", colRule)
			}
			if strings.Contains(colRule, "max-width: 360px;") {
				t.Errorf(".col rule still caps the column width with %q: %s", "max-width: 360px;", colRule)
			}
			boardRule := cssRule("#board-view {")
			if !strings.Contains(boardRule, "overflow-x: auto;") {
				t.Errorf("#board-view rule missing %q: %s", "overflow-x: auto;", boardRule)
			}
			lanesRule := cssRule("#board-view.lanes {")
			if !strings.Contains(lanesRule, "overflow-y: auto;") {
				t.Errorf("#board-view.lanes rule missing %q: %s", "overflow-y: auto;", lanesRule)
			}
			laneColsRule := cssRule(".lane-cols {")
			if !strings.Contains(laneColsRule, "repeat(5, minmax(265px, 1fr));") {
				t.Errorf(".lane-cols rule missing %q: %s", "repeat(5, minmax(265px, 1fr));", laneColsRule)
			}
		})

		t.Run("renderBoardView orders the 5 columns and groups failed and cancelled runs together", func(t *testing.T) {
			columnsSource, err := extractJSConstArray(body, "COLUMNS")
			if err != nil {
				t.Fatalf("extract COLUMNS: %v", err)
			}
			var fnSources []string
			for _, fnName := range []string{
				"escapeHTML",
				"relativeTime",
				"stateIconSVG",
				"workflowBadgeHTML",
				"displayTaskTitle",
				"renderStepProgressHTML",
				"artifactsBadgeHTML",
				"renderRunCardHTML",
				"findCardElementByRunId",
				"renderBoardView",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := columnsSource + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const state = { selectedRunId: null, lastBoardSig: "" };
const boardEl = {
  innerHTML: "",
  querySelectorAll() { return []; }
};
const document = {
  getElementById(id) {
    if (id === "board-view") return boardEl;
    return null;
  }
};

assert(COLUMNS.length === 5, "expected 5 columns, got " + COLUMNS.length);
const labels = COLUMNS.map(c => c.label);
const wantLabels = ["Queued", "Running", "Waiting for user", "Succeeded", "Failed / Cancelled"];
assert(JSON.stringify(labels) === JSON.stringify(wantLabels),
  "unexpected column labels: " + JSON.stringify(labels));

renderBoardView([
  { id: "run-q1", project: "lassie", status: "queued", task: { title: "Queued task" }, steps: [] },
  { id: "run-r1", project: "lassie", status: "running", task: { title: "Running task" }, steps: [] },
  { id: "run-w1", project: "lassie", status: "waiting_for_user", task: { title: "Waiting task" }, steps: [] },
  { id: "run-s1", project: "lassie", status: "succeeded", task: { title: "Succeeded task" }, steps: [] },
  { id: "run-f1", project: "lassie", status: "failed", task: { title: "Failed task" }, steps: [] },
  { id: "run-c1", project: "lassie", status: "cancelled", task: { title: "Cancelled task" }, steps: [] }
]);

const html = boardEl.innerHTML;
const sectionParts = html.split("<section class=\"col ").slice(1);
assert(sectionParts.length === 5, "expected 5 rendered column sections, got " + sectionParts.length);

for (let i = 0; i < wantLabels.length; i++) {
  assert(sectionParts[i].includes("<span>" + wantLabels[i] + "</span>"),
    "column " + i + " missing label " + wantLabels[i] + ": " + sectionParts[i]);
}

const failedCancelledCol = sectionParts[4];
assert(failedCancelledCol.includes("<span class=\"count\">2</span>"),
  "expected Failed / Cancelled count = 2, got: " + failedCancelledCol);
assert(failedCancelledCol.includes("kcard s-failed") && failedCancelledCol.includes("data-run-id=\"run-f1\""),
  "expected failed run card with s-failed class in Failed / Cancelled column: " + failedCancelledCol);
assert(failedCancelledCol.includes("kcard s-cancelled") && failedCancelledCol.includes("data-run-id=\"run-c1\""),
  "expected cancelled run card with s-cancelled class in Failed / Cancelled column: " + failedCancelledCol);
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("renderBoardView failed: %v\n%s", err, string(out))
			}
		})

		t.Run("renderBoardView stays flat with swim lanes off and for a single project with swim lanes on", func(t *testing.T) {
			columnsSource, err := extractJSConstArray(body, "COLUMNS")
			if err != nil {
				t.Fatalf("extract COLUMNS: %v", err)
			}
			var fnSources []string
			for _, fnName := range []string{
				"escapeHTML",
				"relativeTime",
				"stateIconSVG",
				"workflowBadgeHTML",
				"displayTaskTitle",
				"renderStepProgressHTML",
				"artifactsBadgeHTML",
				"renderRunCardHTML",
				"findCardElementByRunId",
				"renderBoardView",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := columnsSource + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const state = { selectedRunId: null, lastBoardSig: "", swimLanes: false, focusedRunId: null };
const boardEl = {
  innerHTML: "",
  scrollTop: 0,
  classList: {
    lanes: false,
    toggle(name, enabled) { if (name === "lanes") boardEl.classList.lanes = Boolean(enabled); }
  },
  querySelectorAll() { return []; }
};
const document = {
  activeElement: null,
  getElementById(id) { return id === "board-view" ? boardEl : null; }
};

const singleProjectRuns = [
  { id: "q1", project: "lassie", status: "queued", task: { title: "Queued" }, steps: [] },
  { id: "r1", project: "lassie", status: "running", task: { title: "Running" }, steps: [] },
  { id: "w1", project: "lassie", status: "waiting_for_user", task: { title: "Waiting" }, steps: [] },
  { id: "s1", project: "lassie", status: "succeeded", task: { title: "Succeeded" }, steps: [] },
  { id: "f1", project: "lassie", status: "failed", task: { title: "Failed" }, steps: [] },
  { id: "c1", project: "lassie", status: "cancelled", task: { title: "Cancelled" }, steps: [] }
];

function assertFlat(html, label) {
  assert((html.match(/<section class="col /g) || []).length === 5, label + ": expected 5 column sections");
  for (const forbidden of ["data-project", "lane-cols", "lane-cell", "class=\"lane\""]) {
    assert(!html.includes(forbidden), label + ": flat markup must not contain " + forbidden);
  }
  assert(!boardEl.classList.lanes, label + ": flat markup must not set #board-view.lanes");
}

renderBoardView(singleProjectRuns);
const flatOffHTML = boardEl.innerHTML;
assertFlat(flatOffHTML, "toggle off, single project");

state.swimLanes = true;
state.lastBoardSig = "";
renderBoardView(singleProjectRuns);
const flatSingleOnHTML = boardEl.innerHTML;
assertFlat(flatSingleOnHTML, "toggle on, single project");
assert(flatSingleOnHTML === flatOffHTML, "single-project lanes-on markup must match flat markup byte-for-byte");

state.swimLanes = false;
state.lastBoardSig = "";
const multiProjectRuns = singleProjectRuns.concat([
  { id: "other-1", project: "other", status: "queued", task: { title: "Other queued" }, steps: [] }
]);
renderBoardView(multiProjectRuns);
assertFlat(boardEl.innerHTML, "toggle off, multiple projects");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("flat swim lanes render check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("renderBoardView groups multiple projects into alphabetical horizontal lanes with totals and empty cells", func(t *testing.T) {
			columnsSource, err := extractJSConstArray(body, "COLUMNS")
			if err != nil {
				t.Fatalf("extract COLUMNS: %v", err)
			}
			var fnSources []string
			for _, fnName := range []string{
				"escapeHTML",
				"relativeTime",
				"stateIconSVG",
				"workflowBadgeHTML",
				"displayTaskTitle",
				"renderStepProgressHTML",
				"artifactsBadgeHTML",
				"renderRunCardHTML",
				"findCardElementByRunId",
				"renderBoardView",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := columnsSource + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const state = { selectedRunId: null, lastBoardSig: "", swimLanes: true, focusedRunId: null };
const boardEl = {
  innerHTML: "",
  scrollTop: 0,
  classList: { toggle() {} },
  querySelectorAll() { return []; }
};
const document = {
  activeElement: null,
  getElementById(id) { return id === "board-view" ? boardEl : null; }
};

const runs = [
  { id: "z-q", project: "zeta", status: "queued", task: { title: "Z queued" }, steps: [] },
  { id: "a-r1", project: "alpha", status: "running", task: { title: "A run 1" }, steps: [] },
  { id: "z-s", project: "zeta", status: "succeeded", task: { title: "Z succeeded" }, steps: [] },
  { id: "a-r2", project: "alpha", status: "running", task: { title: "A run 2" }, steps: [] },
  { id: "a-f", project: "alpha", status: "failed", task: { title: "A failed" }, steps: [] },
  { id: "z-c", project: "zeta", status: "cancelled", task: { title: "Z cancelled" }, steps: [] }
];
renderBoardView(runs);
const html = boardEl.innerHTML;

const chunks = html.split('<div class="lane" data-project="');
const head = chunks[0];
const laneChunks = chunks.slice(1);
assert(laneChunks.length === 2, "expected one lane per project (2), got " + laneChunks.length + ": " + html);
const laneOrder = laneChunks.map(chunk => chunk.slice(0, chunk.indexOf('"')));
assert(JSON.stringify(laneOrder) === JSON.stringify(["alpha", "zeta"]),
  "lanes should be ordered alphabetically, got " + JSON.stringify(laneOrder));

assert(head.includes('class="lane-cols-head"'), "missing .lane-cols-head header row: " + head);
const headerCells = head.split('<div class="col-head"').slice(1);
assert(headerCells.length === 5, "expected 5 column headers in lane header row, got " + headerCells.length);
const expectedCols = ["queued", "running", "waiting_for_user", "succeeded", "failed"];
const headerCols = headerCells.map(cell => /data-col="([^"]+)"/.exec(cell)[1]);
assert(JSON.stringify(headerCols) === JSON.stringify(expectedCols),
  "lane header columns should follow COLUMNS order, got " + JSON.stringify(headerCols));
const headerCounts = headerCells.map(cell => Number(/<span class="count">(\d+)<\/span>/.exec(cell)[1]));
assert(JSON.stringify(headerCounts) === JSON.stringify([1, 2, 0, 1, 2]),
  "lane header counts should be per-column totals across lanes, got " + JSON.stringify(headerCounts));

const expectedCards = {
  alpha: { queued: [], running: ["a-r1", "a-r2"], waiting_for_user: [], succeeded: [], failed: ["a-f"] },
  zeta: { queued: ["z-q"], running: [], waiting_for_user: [], succeeded: ["z-s"], failed: ["z-c"] }
};
for (const chunk of laneChunks) {
  const project = chunk.slice(0, chunk.indexOf('"'));
  const headerMatch = new RegExp('<div class="col-head">\\s*' + project + '\\s*</div>').exec(chunk);
  assert(headerMatch, "lane " + project + " should have a project-name .col-head header: " + chunk);
  const cells = chunk.split('<div class="lane-cell"').slice(1);
  assert(cells.length === 5, "lane " + project + " should have 5 lane cells, got " + cells.length);
  for (let i = 0; i < expectedCols.length; i++) {
    const colKey = expectedCols[i];
    const cellMatch = /^ data-col="([^"]+)" data-project="([^"]+)">/.exec(cells[i]);
    assert(cellMatch && cellMatch[1] === colKey && cellMatch[2] === project,
      "lane " + project + " cell " + i + " should target " + colKey + "/" + project + ", got " + cells[i].slice(0, 120));
    const cardIds = [];
    const cardRe = /data-run-id="([^"]+)"/g;
    let cardMatch;
    while ((cardMatch = cardRe.exec(cells[i])) !== null) cardIds.push(cardMatch[1]);
    const wantIds = expectedCards[project][colKey];
    assert(JSON.stringify(cardIds) === JSON.stringify(wantIds),
      "cell " + project + "/" + colKey + " cards mismatch: want " + JSON.stringify(wantIds) + ", got " + JSON.stringify(cardIds));
    if (wantIds.length === 0) {
      assert(cells[i].includes('<div class="col-empty">No runs</div>'),
        "empty cell " + project + "/" + colKey + " should contain col-empty: " + cells[i]);
    } else {
      assert(!cells[i].includes('col-empty'), "non-empty cell " + project + "/" + colKey + " must not contain col-empty");
    }
  }
}
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("lanes render check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("swim lanes signal mode changes and preserve board scroll", func(t *testing.T) {
			columnsSource, err := extractJSConstArray(body, "COLUMNS")
			if err != nil {
				t.Fatalf("extract COLUMNS: %v", err)
			}
			var fnSources []string
			for _, fnName := range []string{
				"escapeHTML",
				"relativeTime",
				"stateIconSVG",
				"workflowBadgeHTML",
				"displayTaskTitle",
				"renderStepProgressHTML",
				"artifactsBadgeHTML",
				"renderRunCardHTML",
				"findCardElementByRunId",
				"renderBoardView",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := columnsSource + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const state = { selectedRunId: null, lastBoardSig: "", swimLanes: true, focusedRunId: null };
let htmlSetCount = 0;
const boardClasses = new Set();
const boardEl = {
  _html: "",
  get innerHTML() { return this._html; },
  set innerHTML(value) {
    htmlSetCount++;
    this._html = value;
    this.scrollTop = 0;
  },
  scrollTop: 0,
  classList: {
    toggle(name, enabled) { if (enabled) boardClasses.add(name); else boardClasses.delete(name); },
    contains(name) { return boardClasses.has(name); }
  },
  querySelectorAll() { return []; }
};
const document = {
  activeElement: null,
  getElementById(id) { return id === "board-view" ? boardEl : null; }
};

const runs = [
  { id: "a1", project: "alpha", status: "queued", task: { title: "Alpha" }, steps: [] },
  { id: "b1", project: "beta", status: "running", task: { title: "Beta" }, steps: [] }
];
const extraRuns = runs.concat([
  { id: "a2", project: "alpha", status: "succeeded", task: { title: "Alpha done" }, steps: [] }
]);

renderBoardView(runs);
assert(htmlSetCount === 1, "first lanes render should write innerHTML once, got " + htmlSetCount);
assert(boardEl.classList.contains("lanes"), "#board-view should have class lanes with multiple projects and swimLanes on");
assert(boardEl.innerHTML.includes('<div class="lane" data-project="alpha"'), "expected lane markup: " + boardEl.innerHTML);

renderBoardView(runs);
assert(htmlSetCount === 1, "identical runs and mode should be deduped by lastBoardSig, got " + htmlSetCount + " writes");

boardEl.scrollTop = 137;
renderBoardView(extraRuns);
assert(htmlSetCount === 2, "changed runs should re-render, got " + htmlSetCount + " writes");
assert(boardEl.scrollTop === 137, "lanes mode should preserve board scrollTop across re-render, got " + boardEl.scrollTop);

state.swimLanes = false;
renderBoardView(extraRuns);
assert(htmlSetCount === 3, "toggling swimLanes off should force re-render with identical runs, got " + htmlSetCount + " writes");
assert(!boardEl.classList.contains("lanes"), "flat mode should remove #board-view.lanes class");
assert((boardEl.innerHTML.match(/<section class="col /g) || []).length === 5, "flat mode should render 5 column sections");

state.swimLanes = true;
renderBoardView(extraRuns);
assert(htmlSetCount === 4, "toggling swimLanes back on should force re-render, got " + htmlSetCount + " writes");
assert(boardEl.classList.contains("lanes"), "lanes class should return when toggled on");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("swim lanes sig/scroll check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("keyboard navigation in lanes mode gathers columns in order across alphabetical lanes and moves through them", func(t *testing.T) {
			columnsSource, err := extractJSConstArray(body, "COLUMNS")
			if err != nil {
				t.Fatalf("extract COLUMNS: %v", err)
			}
			var fnSources []string
			for _, fnName := range []string{
				"shortID",
				"escapeHTML",
				"relativeTime",
				"stateIconSVG",
				"workflowBadgeHTML",
				"displayTaskTitle",
				"renderStepProgressHTML",
				"artifactsBadgeHTML",
				"renderRunCardHTML",
				"findCardElementByRunId",
				"renderBoardView",
				"getNonEmptyCardColumns",
				"navigateBoardCards",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := columnsSource + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

let cardsByCol = {};
let allCards = [];
const document = { activeElement: null };

function makeCard(runId) {
  return {
    dataset: { runId },
    focusCalls: [],
    scrollIntoViewCalls: [],
    focus(opts) {
      this.focusCalls.push(opts || null);
      document.activeElement = this;
    },
    scrollIntoView(opts) {
      this.scrollIntoViewCalls.push(opts || null);
    }
  };
}

const boardEl = {
  _html: "",
  get innerHTML() { return this._html; },
  set innerHTML(html) {
    this._html = html;
    cardsByCol = {};
    allCards = [];
    const scan = /<div class="(?:col-body|lane-cell)" data-col="([^"]+)"|<article class="kcard[^"]*" data-run-id="([^"]+)"/g;
    let currentCol = null;
    let match;
    while ((match = scan.exec(html)) !== null) {
      if (match[1]) {
        currentCol = match[1];
        if (!cardsByCol[currentCol]) cardsByCol[currentCol] = [];
      } else {
        const card = makeCard(match[2]);
        allCards.push(card);
        if (currentCol) cardsByCol[currentCol].push(card);
      }
    }
  },
  scrollTop: 0,
  classList: { toggle() {} },
  querySelectorAll(sel) {
    const colMatch = /^\[data-col="([^"]+)"\] \.kcard\[data-run-id\]$/.exec(sel);
    if (colMatch) return cardsByCol[colMatch[1]] || [];
    if (sel === ".kcard[data-run-id]") return allCards;
    if (sel === ".col-body[data-col]") return [];
    return [];
  }
};
document.getElementById = function(id) { return id === "board-view" ? boardEl : null; };

const state = { selectedRunId: null, lastBoardSig: "", swimLanes: true, focusedRunId: null };
const runs = [
  { id: "r-b1", project: "beta", status: "running", task: { title: "Beta running" }, steps: [] },
  { id: "q-b", project: "beta", status: "queued", task: { title: "Beta queued" }, steps: [] },
  { id: "r-a1", project: "alpha", status: "running", task: { title: "Alpha run 1" }, steps: [] },
  { id: "f-b", project: "beta", status: "failed", task: { title: "Beta failed" }, steps: [] },
  { id: "q-a", project: "alpha", status: "queued", task: { title: "Alpha queued" }, steps: [] },
  { id: "s-b", project: "beta", status: "succeeded", task: { title: "Beta succeeded" }, steps: [] },
  { id: "r-a2", project: "alpha", status: "running", task: { title: "Alpha run 2" }, steps: [] },
  { id: "f-a", project: "alpha", status: "failed", task: { title: "Alpha failed" }, steps: [] }
];
renderBoardView(runs);

const columns = getNonEmptyCardColumns();
const idsByCol = columns.map(col => col.map(card => card.dataset.runId));
assert(JSON.stringify(idsByCol) === JSON.stringify([
  ["q-a", "q-b"],
  ["r-a1", "r-a2", "r-b1"],
  ["s-b"],
  ["f-a", "f-b"]
]), "lanes columns should follow COLUMNS order with cards in alphabetical lane order, got " + JSON.stringify(idsByCol));

function expectMove(action, targetId) {
  const card = navigateBoardCards(action);
  assert(card && card.dataset.runId === targetId,
    action + " should land on " + targetId + ", got " + (card && card.dataset.runId));
  assert(state.focusedRunId === targetId, "state.focusedRunId should be " + targetId + ", got " + state.focusedRunId);
  assert(document.activeElement && document.activeElement.dataset.runId === targetId,
    "document.activeElement should be " + targetId);
  assert(card.focusCalls.length > 0 && card.scrollIntoViewCalls.length > 0,
    "navigation should focus and scrollIntoView " + targetId);
  const scrollOpts = card.scrollIntoViewCalls[card.scrollIntoViewCalls.length - 1];
  assert(scrollOpts && scrollOpts.block === "nearest" && scrollOpts.inline === "nearest",
    "scrollIntoView should use nearest block/inline for " + targetId + ", got " + JSON.stringify(scrollOpts));
}

state.focusedRunId = "q-a";
expectMove("right", "r-a1");
expectMove("down", "r-a2");
expectMove("down", "r-b1");
expectMove("up", "r-a2");
expectMove("right", "s-b");
expectMove("right", "f-a");
expectMove("down", "f-b");
expectMove("left", "s-b");
expectMove("left", "r-a1");
expectMove("left", "q-a");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("lanes keyboard navigation check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("findLatestNeedsUserEvent ignores answered wait events and resolves run_recovered", func(t *testing.T) {
			fnSource, err := extractJSFunction(body, "findLatestNeedsUserEvent")
			if err != nil {
				t.Fatalf("extract findLatestNeedsUserEvent: %v", err)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := fnSource + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

// 1. [run_needs_user, user_answered, run_recovered] -> returns run_recovered
const seqRecovered = [
  { id: "e1", type: "run_needs_user", data: { reason: "Old question?", door: "manager" } },
  { id: "e2", type: "user_answered", data: { answer: "Approach B" } },
  { id: "e3", type: "run_recovered", data: { reason: "restart_interrupted" } }
];
const gotRecovered = findLatestNeedsUserEvent(seqRecovered);
assert(gotRecovered && gotRecovered.id === "e3" && gotRecovered.type === "run_recovered",
  "expected run_recovered (e3), got " + JSON.stringify(gotRecovered));

// 2. [run_needs_user, user_answered] -> returns null (already answered)
const seqAnswered = [
  { id: "e1", type: "run_needs_user", data: { reason: "Old question?", door: "manager" } },
  { id: "e2", type: "user_answered", data: { answer: "Approach B" } }
];
const gotAnswered = findLatestNeedsUserEvent(seqAnswered);
assert(gotAnswered === null,
  "expected null after user_answered, got " + JSON.stringify(gotAnswered));

// 3. [run_needs_user, user_answered, run_needs_user] -> returns the new run_needs_user
const seqNewQuestion = [
  { id: "e1", type: "run_needs_user", data: { reason: "Old question?", door: "manager" } },
  { id: "e2", type: "user_answered", data: { answer: "Approach B" } },
  { id: "e3", type: "run_needs_user", data: { reason: "New question?", door: "manager" } }
];
const gotNewQuestion = findLatestNeedsUserEvent(seqNewQuestion);
assert(gotNewQuestion && gotNewQuestion.id === "e3" && gotNewQuestion.data.reason === "New question?",
  "expected latest unanswered run_needs_user (e3), got " + JSON.stringify(gotNewQuestion));

// 4. [run_needs_user, user_messaged, user_answered] -> still null (a message never resolves a wait)
const seqMessagedThenAnswered = [
  { id: "e1", type: "run_needs_user", data: { reason: "Which approach?", door: "manager" } },
  { id: "e2", type: "user_messaged", data: { message: "Skip the retry" } },
  { id: "e3", type: "user_answered", data: { answer: "Approach B" } }
];
const gotMessagedThenAnswered = findLatestNeedsUserEvent(seqMessagedThenAnswered);
assert(gotMessagedThenAnswered === null,
  "user_messaged must be transparent to the answered wait, got " + JSON.stringify(gotMessagedThenAnswered));

// 5. [run_needs_user, user_messaged] -> still returns the run_needs_user
const seqMessagedOnly = [
  { id: "e1", type: "run_needs_user", data: { reason: "Which approach?", door: "manager" } },
  { id: "e2", type: "user_messaged", data: { message: "Skip the retry" } }
];
const gotMessagedOnly = findLatestNeedsUserEvent(seqMessagedOnly);
assert(gotMessagedOnly && gotMessagedOnly.id === "e1" && gotMessagedOnly.type === "run_needs_user",
  "user_messaged must not resolve an open wait, got " + JSON.stringify(gotMessagedOnly));
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("findLatestNeedsUserEvent failed: %v\n%s", err, string(out))
			}
		})

		t.Run("renderStepProgressHTML and renderRunCardHTML render title first, project and workflow badges, and a step progress bar", func(t *testing.T) {
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			var fnSources []string
			for _, fnName := range []string{
				"escapeHTML",
				"relativeTime",
				"workflowBadgeHTML",
				"displayTaskTitle",
				"renderStepProgressHTML",
				"artifactsBadgeHTML",
				"renderRunCardHTML",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}
			script := "const state = { selectedRunId: null };\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

// 1. No steps yet: keep the label, not an empty 0% bar
assert(renderStepProgressHTML([]) === '<span class="rel-time">no steps yet</span>', "empty array should render no steps yet");
assert(renderStepProgressHTML(null) === '<span class="rel-time">no steps yet</span>', "null steps should render no steps yet");

// 2. Multiple steps render a progress bar filled by the share of succeeded steps
const steps = [
  { step_id: "plan", status: "succeeded", attempts: 1 },
  { step_id: "implement", status: "running", attempts: 2 },
  { step_id: "verify", status: "pending", attempts: 0 }
];
const progressHTML = renderStepProgressHTML(steps);
const expectedProgress = '<div class="step-progress" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow="33" aria-label="1 of 3 steps done (33%)" title="1 of 3 steps done (33%)">' +
  '<div class="step-progress-fill" style="width:33%"></div></div>';
assert(progressHTML === expectedProgress, "unexpected progressHTML: " + progressHTML);
assert(!progressHTML.includes("step-dot") && !progressHTML.includes("step-link"), "progressHTML should not render step dots anymore");

// 3. Percent math: only succeeded steps count as done; failed, cancelled and
//    in-progress states count in the denominator but not the numerator.
const pctCases = [
  { steps: [{ status: "succeeded" }, { status: "failed" }, { status: "cancelled" }], want: 33 },
  { steps: [{ status: "succeeded" }, { status: "waiting_for_user" }], want: 50 },
  { steps: [{ status: "pending" }, { status: "running" }], want: 0 },
  { steps: [{ status: "succeeded" }, { status: "succeeded" }], want: 100 }
];
pctCases.forEach(c => {
  const html = renderStepProgressHTML(c.steps);
  const now = html.match(/aria-valuenow="(\d+)"/);
  assert(now && Number(now[1]) === c.want, "expected aria-valuenow " + c.want + ", got: " + html);
  const width = html.match(/style="width:(\d+)%"/);
  assert(width && Number(width[1]) === c.want, "expected fill width " + c.want + "%, got: " + html);
});

// 4. renderRunCardHTML layout: title -> badges (project + workflow) -> foot (progress bar + rel-time)
const run = {
  id: "01a21e0c-bd67-7551-929c-f9fdf386a9ed",
  project: "lassie",
  workflow: "quick-fix",
  status: "running",
  task: { title: "Redesign card", slug: "redesign-card", input: "Redesign UI card" },
  steps: steps,
  created_at: new Date().toISOString()
};
const cardHTML = renderRunCardHTML(run);
assert(!cardHTML.includes('class="badge'), "cardHTML should not include statusBadgeHTML/.badge");
assert(cardHTML.includes('tabindex="-1"'), "cardHTML should include tabindex=\"-1\": " + cardHTML);
assert(cardHTML.includes('role="button"'), "cardHTML should include role=\"button\": " + cardHTML);
assert(cardHTML.includes('aria-label="Redesign card (running, lassie)"'),
  "cardHTML should include aria-label \"<task title> (<status>, <project>)\": " + cardHTML);

// Order: .card-title before .card-badges before .card-foot
const titleIdx = cardHTML.indexOf('<div class="card-title"');
const badgesIdx = cardHTML.indexOf('<div class="card-badges">');
const footIdx = cardHTML.indexOf('<div class="card-foot">');
assert(titleIdx !== -1 && badgesIdx !== -1 && footIdx !== -1,
  "expected .card-title, .card-badges, and .card-foot in cardHTML: " + cardHTML);
assert(titleIdx < badgesIdx && badgesIdx < footIdx,
  "expected .card-title before .card-badges before .card-foot, got indices " + [titleIdx, badgesIdx, footIdx].join(", "));

// .card-title renders the task title
const titleMatch = cardHTML.match(/<div class="card-title"[^>]*>([\s\S]*?)<\/div>/);
assert(titleMatch && titleMatch[1] === "Redesign card",
  "card-title should render task title: " + cardHTML);

// .card-badges renders project chip and workflow chip
const badgesMatch = cardHTML.match(/<div class="card-badges">([\s\S]*?)<\/div>/);
assert(badgesMatch, "card-badges not found");
assert(badgesMatch[1].includes('<span class="chip">lassie</span>'),
  "card-badges should include project chip: " + badgesMatch[1]);
assert(badgesMatch[1].includes('<span class="chip mono">quick-fix</span>'),
  "card-badges should include workflow chip: " + badgesMatch[1]);

// .card-foot renders the step progress bar and .rel-time
const footMatch = cardHTML.match(/<div class="card-foot">([\s\S]*?)<\/div>\s*<\/article>/);
assert(footMatch, "card-foot not found: " + cardHTML);
assert(footMatch[1].includes(expectedProgress),
  "card-foot should include the step progress bar: " + footMatch[1]);
assert(footMatch[1].includes('class="rel-time"'),
  "card-foot should include .rel-time: " + footMatch[1]);

// cardHTML does not contain .card-head, .cid, run ID text, or .chip.slug / task slug badge
assert(!cardHTML.includes("card-head"), "cardHTML should not include .card-head: " + cardHTML);
assert(!cardHTML.includes('class="cid"'), "cardHTML should not include .cid: " + cardHTML);
assert(!cardHTML.includes("01a21e0c…a9ed") && !cardHTML.includes(">01a21e0c"),
  "cardHTML should not render run ID text: " + cardHTML);
assert(!cardHTML.includes("chip slug") && !cardHTML.includes("redesign-card"),
  "cardHTML should not include .chip.slug or task slug badge: " + cardHTML);
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("card redesign JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("run card renders a step progress bar instead of scrollable step dots inside .card-foot", func(t *testing.T) {
			// The per-step dot row and its horizontal scroll machinery were
			// replaced by a progress bar whose fill encodes the share of
			// succeeded steps.
			progressStart := strings.Index(body, ".step-progress {")
			if progressStart < 0 {
				t.Fatalf("expected .step-progress CSS rule in the UI source")
			}
			progressEnd := strings.Index(body[progressStart:], "}")
			if progressEnd < 0 {
				t.Fatalf("expected closing brace for .step-progress CSS rule in the UI source")
			}
			progressCSS := body[progressStart : progressStart+progressEnd]
			if !strings.Contains(progressCSS, "flex: 1 1 auto;") {
				t.Errorf("expected .step-progress to flex inside .card-foot, got: %q", progressCSS)
			}

			for _, gone := range []string{".step-dots", "syncStepDotsFade", "stepScrolls"} {
				if strings.Contains(body, gone) {
					t.Errorf("expected the step-dots markup and scroll machinery to be removed from the UI source (found %q)", gone)
				}
			}

			// The aria-valuenow/fill width must be computed in
			// renderStepProgressHTML, not hardcoded in CSS.
			progressSrc, err := extractJSFunction(body, "renderStepProgressHTML")
			if err != nil {
				t.Fatalf("extract renderStepProgressHTML: %v", err)
			}
			for _, want := range []string{
				`role="progressbar"`,
				`aria-valuenow="`,
				"step-progress-fill",
				`style="width:`,
			} {
				if !strings.Contains(progressSrc, want) {
					t.Errorf("expected renderStepProgressHTML to emit %q in the UI source", want)
				}
			}
		})

		t.Run("handleNewRunInputKeydown and handleWaitingAnswerKeydown use Enter for newline and Ctrl+Enter/Cmd+Enter to submit", func(t *testing.T) {
			var fnSources []string
			for _, fnName := range []string{
				"handleComposerKeydown",
				"handleNewRunInputKeydown",
				"handleWaitingAnswerKeydown",
				"handleRunningMessageKeydown",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

let newRunSubmitCount = 0;
let answerSubmitCount = 0;
const submitBtn = {
  disabled: false,
  getAttribute(k) { return k === "aria-disabled" ? (this.disabled ? "true" : "false") : null; }
};
const sendBtn = {
  disabled: false,
  getAttribute(k) { return k === "aria-disabled" ? (this.disabled ? "true" : "false") : null; }
};
const newRunForm = {
  requestSubmit() { newRunSubmitCount++; }
};
const answerForm = {
  requestSubmit() { answerSubmitCount++; }
};
let messageSubmitCount = 0;
const messageSendBtn = {
  disabled: false,
  getAttribute(k) { return k === "aria-disabled" ? (this.disabled ? "true" : "false") : null; }
};
const messageForm = {
  requestSubmit() { messageSubmitCount++; }
};
const document = {
  getElementById(id) {
    if (id === "modal-submit-btn") return submitBtn;
    if (id === "new-run-form") return newRunForm;
    if (id === "waiting-send-btn") return sendBtn;
    if (id === "waiting-answer-form") return answerForm;
    if (id === "running-send-btn") return messageSendBtn;
    if (id === "running-message-form") return messageForm;
    return null;
  }
};

function makeEvent(overrides) {
  let prevented = false;
  return Object.assign({
    key: "Enter",
    shiftKey: false,
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    isComposing: false,
    keyCode: 13,
    preventDefault() { prevented = true; },
    get defaultPrevented() { return prevented; }
  }, overrides);
}

// 1. Plain Enter inserts newline (does not submit and does not prevent default)
const plainEnter = makeEvent({});
handleNewRunInputKeydown(plainEnter);
assert(newRunSubmitCount === 0 && !plainEnter.defaultPrevented, "plain Enter should allow native newline in new run");

const plainAnswerEnter = makeEvent({});
handleWaitingAnswerKeydown(plainAnswerEnter);
assert(answerSubmitCount === 0 && !plainAnswerEnter.defaultPrevented, "plain Enter should allow native newline in waiting answer");

const plainMessageEnter = makeEvent({});
handleRunningMessageKeydown(plainMessageEnter);
assert(messageSubmitCount === 0 && !plainMessageEnter.defaultPrevented, "plain Enter should allow native newline in running message");

// 2. Shift+Enter, Ctrl+Shift+Enter, Cmd+Shift+Enter, and Alt+Enter do not submit and do not prevent default (insert newline)
const shiftEnter = makeEvent({ shiftKey: true });
handleNewRunInputKeydown(shiftEnter);
assert(newRunSubmitCount === 0 && !shiftEnter.defaultPrevented, "Shift+Enter should allow native newline in new run");

const shiftAnswerEnter = makeEvent({ shiftKey: true });
handleWaitingAnswerKeydown(shiftAnswerEnter);
assert(answerSubmitCount === 0 && !shiftAnswerEnter.defaultPrevented, "Shift+Enter should allow native newline in waiting answer");

const shiftMessageEnter = makeEvent({ shiftKey: true });
handleRunningMessageKeydown(shiftMessageEnter);
assert(messageSubmitCount === 0 && !shiftMessageEnter.defaultPrevented, "Shift+Enter should allow native newline in running message");

const ctrlShiftEnter = makeEvent({ ctrlKey: true, shiftKey: true });
handleNewRunInputKeydown(ctrlShiftEnter);
assert(newRunSubmitCount === 0 && !ctrlShiftEnter.defaultPrevented, "Ctrl+Shift+Enter should allow newline without submitting");

const cmdShiftEnter = makeEvent({ metaKey: true, shiftKey: true });
handleWaitingAnswerKeydown(cmdShiftEnter);
assert(answerSubmitCount === 0 && !cmdShiftEnter.defaultPrevented, "Cmd+Shift+Enter should allow newline without submitting");

const altEnter = makeEvent({ altKey: true });
handleNewRunInputKeydown(altEnter);
assert(newRunSubmitCount === 0 && !altEnter.defaultPrevented, "Alt+Enter should allow newline without submitting");

const altAnswerEnter = makeEvent({ altKey: true });
handleWaitingAnswerKeydown(altAnswerEnter);
assert(answerSubmitCount === 0 && !altAnswerEnter.defaultPrevented, "Alt+Enter in waiting composer should allow newline without submitting");

const altMessageEnter = makeEvent({ altKey: true });
handleRunningMessageKeydown(altMessageEnter);
assert(messageSubmitCount === 0 && !altMessageEnter.defaultPrevented, "Alt+Enter in running message should allow newline without submitting");

// 3. Ctrl+Enter submits
const ctrlEnter = makeEvent({ ctrlKey: true });
handleNewRunInputKeydown(ctrlEnter);
assert(newRunSubmitCount === 1 && ctrlEnter.defaultPrevented, "Ctrl+Enter should submit new run");

const ctrlAnswerEnter = makeEvent({ ctrlKey: true });
handleWaitingAnswerKeydown(ctrlAnswerEnter);
assert(answerSubmitCount === 1 && ctrlAnswerEnter.defaultPrevented, "Ctrl+Enter should submit waiting answer");

const ctrlMessageEnter = makeEvent({ ctrlKey: true });
handleRunningMessageKeydown(ctrlMessageEnter);
assert(messageSubmitCount === 1 && ctrlMessageEnter.defaultPrevented, "Ctrl+Enter should submit running message");

// 4. Cmd+Enter (metaKey) submits
const cmdEnter = makeEvent({ metaKey: true });
handleNewRunInputKeydown(cmdEnter);
assert(newRunSubmitCount === 2 && cmdEnter.defaultPrevented, "Cmd+Enter should submit new run");

const cmdAnswerEnter = makeEvent({ metaKey: true });
handleWaitingAnswerKeydown(cmdAnswerEnter);
assert(answerSubmitCount === 2 && cmdAnswerEnter.defaultPrevented, "Cmd+Enter should submit waiting answer");

const cmdMessageEnter = makeEvent({ metaKey: true });
handleRunningMessageKeydown(cmdMessageEnter);
assert(messageSubmitCount === 2 && cmdMessageEnter.defaultPrevented, "Cmd+Enter should submit running message");

// 5. IME composition (isComposing or keyCode === 229) never submits and does not prevent default
const composingEnter = makeEvent({ isComposing: true });
handleNewRunInputKeydown(composingEnter);
assert(newRunSubmitCount === 2 && !composingEnter.defaultPrevented, "composing plain Enter should not submit");

const composingCtrlEnter = makeEvent({ ctrlKey: true, isComposing: true });
handleWaitingAnswerKeydown(composingCtrlEnter);
assert(answerSubmitCount === 2 && !composingCtrlEnter.defaultPrevented, "composing Ctrl+Enter should not submit");

const composingMessageCtrlEnter = makeEvent({ ctrlKey: true, isComposing: true });
handleRunningMessageKeydown(composingMessageCtrlEnter);
assert(messageSubmitCount === 2 && !composingMessageCtrlEnter.defaultPrevented, "composing Ctrl+Enter in running message should not submit");

const composingCmdEnter = makeEvent({ metaKey: true, isComposing: true });
handleNewRunInputKeydown(composingCmdEnter);
assert(newRunSubmitCount === 2 && !composingCmdEnter.defaultPrevented, "composing Cmd+Enter should not submit");

const ime229Enter = makeEvent({ keyCode: 229 });
handleNewRunInputKeydown(ime229Enter);
assert(newRunSubmitCount === 2 && !ime229Enter.defaultPrevented, "IME keyCode 229 Enter should not submit");

const ime229CtrlEnter = makeEvent({ ctrlKey: true, keyCode: 229 });
handleWaitingAnswerKeydown(ime229CtrlEnter);
assert(answerSubmitCount === 2 && !ime229CtrlEnter.defaultPrevented, "IME keyCode 229 Ctrl+Enter should not submit");

const ime229MessageCtrlEnter = makeEvent({ ctrlKey: true, keyCode: 229 });
handleRunningMessageKeydown(ime229MessageCtrlEnter);
assert(messageSubmitCount === 2 && !ime229MessageCtrlEnter.defaultPrevented, "IME keyCode 229 Ctrl+Enter in running message should not submit");

// 6. Disabled submit button refuses Ctrl/Cmd+Enter-submit (prevents default newline and does not submit)
submitBtn.disabled = true;
const disabledCtrlEnter = makeEvent({ ctrlKey: true });
handleNewRunInputKeydown(disabledCtrlEnter);
assert(newRunSubmitCount === 2 && disabledCtrlEnter.defaultPrevented, "disabled submit button should refuse Ctrl+Enter submit and prevent default");

const disabledCmdEnter = makeEvent({ metaKey: true });
handleNewRunInputKeydown(disabledCmdEnter);
assert(newRunSubmitCount === 2 && disabledCmdEnter.defaultPrevented, "disabled submit button should refuse Cmd+Enter submit and prevent default");

sendBtn.disabled = true;
const disabledAnswerCtrlEnter = makeEvent({ ctrlKey: true });
handleWaitingAnswerKeydown(disabledAnswerCtrlEnter);
assert(answerSubmitCount === 2 && disabledAnswerCtrlEnter.defaultPrevented, "disabled send button should refuse Ctrl+Enter submit and prevent default");

const disabledAnswerCmdEnter = makeEvent({ metaKey: true });
handleWaitingAnswerKeydown(disabledAnswerCmdEnter);
assert(answerSubmitCount === 2 && disabledAnswerCmdEnter.defaultPrevented, "disabled send button should refuse Cmd+Enter submit and prevent default");

messageSendBtn.disabled = true;
const disabledMessageCtrlEnter = makeEvent({ ctrlKey: true });
handleRunningMessageKeydown(disabledMessageCtrlEnter);
assert(messageSubmitCount === 2 && disabledMessageCtrlEnter.defaultPrevented, "disabled message button should refuse Ctrl+Enter submit and prevent default");

const disabledMessageCmdEnter = makeEvent({ metaKey: true });
handleRunningMessageKeydown(disabledMessageCmdEnter);
assert(messageSubmitCount === 2 && disabledMessageCmdEnter.defaultPrevented, "disabled message button should refuse Cmd+Enter submit and prevent default");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("handleNewRunInputKeydown / handleWaitingAnswerKeydown failed: %v\n%s", err, string(out))
			}
		})

		t.Run("renderComposerMarkdownHTML, autoGrowComposer, and composer disabled-state sync cover all markdown tags, XSS escaping, 1:1 text preservation, and draft persistence", func(t *testing.T) {
			if !strings.Contains(body, "scrollbar-gutter: stable;") {
				t.Errorf("expected .composer-input, .composer-highlight to declare scrollbar-gutter: stable; in the UI source")
			}
			composerRuleStart := strings.Index(body, ".composer-input,")
			if composerRuleStart < 0 {
				t.Fatalf("expected .composer-input, .composer-highlight CSS rule in the UI source")
			}
			composerRuleEnd := strings.Index(body[composerRuleStart:], "}")
			if composerRuleEnd < 0 {
				t.Fatalf("expected closed .composer-input, .composer-highlight CSS rule in the UI source")
			}
			composerRule := body[composerRuleStart : composerRuleStart+composerRuleEnd]
			if strings.Contains(composerRule, "height: max(120px, 40vh);") || strings.Contains(composerRule, "min-height: max(120px, 40vh);") {
				t.Errorf("drawer composers should auto-grow with content instead of sharing the fixed new-run height: %s", composerRule)
			}
			if !strings.Contains(body, "#new-run-input,\n#new-run-input-highlight {") {
				t.Errorf("expected #new-run-input and #new-run-input-highlight to keep the fixed bounded composer height")
			}

			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			var fnSources []string
			for _, fnName := range []string{
				"escapeHTML",
				"renderInlineMarkdownSegment",
				"renderMarkdownLine",
				"renderMarkdownOutsideFences",
				"renderComposerMarkdownHTML",
				"setButtonDisabledState",
				"autoGrowComposer",
				"syncNewRunComposer",
				"syncWaitingAnswerComposer",
				"syncRunningMessageComposer",
				"syncFailedRerunComposer",
				"handleComposerKeydown",
				"handleWaitingAnswerKeydown",
				"handleRunningMessageKeydown",
				"handleFailedRerunKeydown",
				"handleComposerWindowResize",
				"shortID",
				"formatTimestamp",
				"formatDuration",
				"stateIconSVG",
				"statusBadgeHTML",
				"workflowBadgeHTML",
				"slugBadgeHTML",
				"displayTaskTitle",
				"renderDrawerTopBadgesHTML",
				"renderTaskPromptHTML",
				"computeStepDurations",
				"dagNodeHTML",
				"dagArrowHTML",
				"dagUnits",
				"dagUnitStatus",
				"dagUnitHTML",
				"renderDAGRowHTML",
				"renderSelectedStepDetailHTML",
				"findLatestNeedsUserEvent",
				"formatEventDataBadges",
				"formatBytes",
				"artifactGroupLabel",
				"groupArtifacts",
				"artifactURL",
				"renderArtifactsHTML",
				"renderDrawer",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

function decodeHTML(html) {
  return html
    .replace(/<[^>]+>/g, "")
    .replace(/&#39;/g, "'")
    .replace(/&quot;/g, '"')
    .replace(/&gt;/g, ">")
    .replace(/&lt;/g, "<")
    .replace(/&amp;/g, "&");
}

function assertPreservesText(sample) {
  const rendered = renderComposerMarkdownHTML(sample);
  const expectedDecoded = sample.endsWith("\n") ? sample + "\n" : sample;
  const gotDecoded = decodeHTML(rendered);
  assert(gotDecoded === expectedDecoded,
    "1:1 text mismatch for " + JSON.stringify(sample) + ": got " + JSON.stringify(gotDecoded) + ", want " + JSON.stringify(expectedDecoded));
  return rendered;
}

// 1. Markdown constructs coverage + 1:1 character preservation
const boldDouble = assertPreservesText("Hello **world**!");
assert(boldDouble.includes('<span class="md-bold"><span class="md-syntax">**</span>world<span class="md-syntax">**</span></span>'),
  "expected **bold** span: " + boldDouble);

const unclosedBoldBeforeReal = assertPreservesText("**unclosed bold and **real bold**");
assert(!unclosedBoldBeforeReal.includes('>unclosed bold and <'),
  "unclosed ** must not pair across trailing whitespace: " + unclosedBoldBeforeReal);
assert(unclosedBoldBeforeReal.includes('<span class="md-bold"><span class="md-syntax">**</span>real bold<span class="md-syntax">**</span></span>'),
  "second **real bold** should still highlight: " + unclosedBoldBeforeReal);

const boldSingle = assertPreservesText("Hello *slack* style");
assert(boldSingle.includes('class="md-bold md-italic"') && boldSingle.includes('>slack<'),
  "expected *bold/italic* span: " + boldSingle);

const italicUnderscore = assertPreservesText("Use _italic_ text, _waiting_for_user_, and snake_case_var untouched");
assert(italicUnderscore.includes('<span class="md-italic"><span class="md-syntax">_</span>italic<span class="md-syntax">_</span></span>'),
  "expected _italic_ span: " + italicUnderscore);
assert(italicUnderscore.includes('<span class="md-italic"><span class="md-syntax">_</span>waiting_for_user<span class="md-syntax">_</span></span>'),
  "expected _waiting_for_user_ to scan past inner underscores to valid closing boundary: " + italicUnderscore);
assert(!italicUnderscore.includes('<span class="md-italic"><span class="md-syntax">_</span>case<span class="md-syntax">_</span></span>'),
  "snake_case_var mid-word underscores must not be italicized: " + italicUnderscore);

const BT = "\x60";
const FENCE = BT + BT + BT;

const inlineCode = assertPreservesText("Run " + BT + "go test ./..." + BT + " now");
assert(inlineCode.includes('<span class="md-code"><span class="md-syntax">' + BT + '</span>go test ./...<span class="md-syntax">' + BT + '</span></span>'),
  "expected inline code span: " + inlineCode);

const multiTickAndUnclosed = assertPreservesText(BT + BT + "empty" + BT + BT + " and " + BT + "real" + BT + " plus a " + BT + " b and " + BT + "code" + BT);
assert(multiTickAndUnclosed.includes('<span class="md-code"><span class="md-syntax">' + BT + BT + '</span>empty<span class="md-syntax">' + BT + BT + '</span></span>'),
  "double-backtick inline code should pair with matching double backtick: " + multiTickAndUnclosed);
assert(multiTickAndUnclosed.includes('<span class="md-code"><span class="md-syntax">' + BT + '</span>real<span class="md-syntax">' + BT + '</span></span>'),
  "single-backtick inline code should highlight after double-backtick span: " + multiTickAndUnclosed);
assert(!multiTickAndUnclosed.includes('> b and <'),
  "unclosed single backtick surrounded by spaces must not pair across whitespace to later span: " + multiTickAndUnclosed);
assert(multiTickAndUnclosed.includes('<span class="md-code"><span class="md-syntax">' + BT + '</span>code<span class="md-syntax">' + BT + '</span></span>'),
  "later code span after unclosed single backtick should highlight: " + multiTickAndUnclosed);

const midLineFenceExample = assertPreservesText("Inline " + BT + " " + FENCE + "fenced code blocks" + FENCE + " " + BT + " and mid-line " + FENCE + "not a fence" + FENCE);
assert(!midLineFenceExample.includes("md-codeblock"),
  "mid-line triple backticks or inline-code triple backticks must not match as block fences: " + midLineFenceExample);
assert(midLineFenceExample.includes('<span class="md-code"><span class="md-syntax">' + BT + '</span> ' + FENCE + 'fenced code blocks' + FENCE + ' <span class="md-syntax">' + BT + '</span></span>'),
  "inline code wrapping triple backticks should render as inline md-code: " + midLineFenceExample);

const fencedCode = assertPreservesText("Before\n" + FENCE + "go\nfmt.Println(\"**not bold**\")\n" + FENCE + "\nAfter");
assert(fencedCode.includes('<span class="md-codeblock"><span class="md-syntax">' + FENCE + '</span>go\nfmt.Println(&quot;**not bold**&quot;)\n<span class="md-syntax">' + FENCE + '</span></span>'),
  "expected fenced code block without inner bold parsing: " + fencedCode);

const unclosedFenceTrailingNewline = assertPreservesText("Header\n" + FENCE + "sh\necho hi\n");
assert(unclosedFenceTrailingNewline.includes('<span class="md-codeblock"><span class="md-syntax">' + FENCE + '</span>sh\necho hi\n</span>\n'),
  "unclosed fence at EOF ending with newline should preserve md-codeblock and trailing newline: " + unclosedFenceTrailingNewline);

const trailingNewlinePlain = assertPreservesText("Line with trailing newline\n");
assert(trailingNewlinePlain.endsWith("\n\n"),
  "input ending with newline should append extra trailing newline for textarea parity");

const blockquote = assertPreservesText("> quoted **bold** line\nnormal line");
assert(blockquote.includes('<span class="md-quote"><span class="md-syntax">&gt; </span>quoted <span class="md-bold"><span class="md-syntax">**</span>bold<span class="md-syntax">**</span></span> line</span>'),
  "expected blockquote with inline markdown: " + blockquote);

const mdLink = assertPreservesText("See [Lassie docs](https://example.com/docs) and [Wikipedia](https://en.wikipedia.org/wiki/Markdown_(markup_language)) for details");
assert(mdLink.includes('<span class="md-link"><span class="md-syntax">[</span><span class="md-link-text">Lassie docs</span><span class="md-syntax">](</span><span class="md-url">https://example.com/docs</span><span class="md-syntax">)</span></span>'),
  "expected markdown link span: " + mdLink);
assert(mdLink.includes('<span class="md-link"><span class="md-syntax">[</span><span class="md-link-text">Wikipedia</span><span class="md-syntax">](</span><span class="md-url">https://en.wikipedia.org/wiki/Markdown_(markup_language)</span><span class="md-syntax">)</span></span>'),
  "expected markdown link with balanced parentheses in URL: " + mdLink);

const bareUrl = assertPreservesText("Visit https://lassie.dev/path?x=1&y=2. Also (https://en.wikipedia.org/wiki/Markdown_(markup_language)).");
assert(bareUrl.includes('<span class="md-url">https://lassie.dev/path?x=1&amp;y=2</span>.'),
  "expected bare URL span excluding trailing period: " + bareUrl);
assert(bareUrl.includes('(<span class="md-url">https://en.wikipedia.org/wiki/Markdown_(markup_language)</span>).'),
  "expected bare URL with balanced parens inside outer parens: " + bareUrl);

// 2. HTML escaping / XSS safety
const xssInput = '<script>alert("xss")</script> & **<b>bold</b>** ' + BT + '<img>' + BT;
const xssRendered = assertPreservesText(xssInput);
assert(!xssRendered.includes("<script>") && !xssRendered.includes("<b>") && !xssRendered.includes("<img>"),
  "raw HTML tags must be escaped: " + xssRendered);
assert(xssRendered.includes("&lt;script&gt;alert(&quot;xss&quot;)&lt;/script&gt;"),
  "expected escaped script tag: " + xssRendered);

// 3. Auto-grow & disabled-state sync (empty, whitespace-only, non-empty, in-flight, shrink, scrollTop save/restore, scrollbar gutter compensation, resize)
const window = { innerHeight: 800 }; // 40vh = 320px
function makeButton() {
  const attrs = new Map();
  return {
    disabled: false,
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) || null; },
    addEventListener() {}
  };
}

let currentScrollHeight = 42;
let heightAtScrollHeightRead = "";
const newRunTa = {
  value: "",
  scrollTop: 0,
  scrollLeft: 0,
  offsetWidth: 400,
  clientWidth: 400,
  style: {},
  get scrollHeight() {
    heightAtScrollHeightRead = this.style.height;
    return currentScrollHeight;
  },
  set scrollHeight(v) {
    currentScrollHeight = v;
  }
};
const newRunHl = { innerHTML: "", scrollTop: 0, scrollLeft: 0, style: {} };
const modalSubmitBtn = makeButton();
const newRunProj = { value: "lassie" };

const waitingTa = {
  value: "",
  scrollHeight: 40,
  scrollTop: 12,
  scrollLeft: 0,
  offsetWidth: 400,
  clientWidth: 400,
  selectionStart: 4,
  selectionEnd: 4,
  focused: false,
  style: {},
  addEventListener() {},
  focus() { this.focused = true; },
  setSelectionRange(s, e) { this.selectionStart = s; this.selectionEnd = e; }
};
const waitingHl = { innerHTML: "", scrollTop: 0, scrollLeft: 0, style: {} };
const waitingSendBtn = makeButton();
const waitingResumeBtn = makeButton();

const state = {
  runs: [],
  eventsByRun: {},
  selectedRunId: "run-wait-1",
  lastDrawerSig: "",
  openDetailsKeys: new Set(),
  selectedStepByRun: {},
  newRunSubmitting: false,
  answerSubmitting: false,
  messageSubmitting: false,
  rerunSubmitting: false
};

const elements = {
  "new-run-modal": { hidden: false },
  "new-run-input": newRunTa,
  "new-run-input-highlight": newRunHl,
  "modal-submit-btn": modalSubmitBtn,
  "new-run-project": newRunProj,
  "waiting-answer-input": waitingTa,
  "waiting-answer-input-highlight": waitingHl,
  "waiting-send-btn": waitingSendBtn,
  "waiting-resume-btn": waitingResumeBtn,
  "waiting-answer-form": { addEventListener() {} },
  "drawer": { hidden: true },
  "drawer-title": { textContent: "", title: "" },
  "drawer-cancel-btn": { hidden: false },
  "drawer-delete-btn": { hidden: true },
  "drawer-body": { innerHTML: "", scrollTop: 0, querySelectorAll() { return []; } },
  "drawer-task-box": null,
  "task-prompt-toggle": null
};

const document = {
  activeElement: null,
  getElementById(id) {
    return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null;
  }
};

// Empty -> disabled, defaults to max height 40vh (320px)
syncNewRunComposer();
assert(heightAtScrollHeightRead === "auto", "autoGrowComposer must set ta.style.height = 'auto' before reading scrollHeight");
assert(modalSubmitBtn.disabled === true && modalSubmitBtn.getAttribute("aria-disabled") === "true",
  "new-run submit should be disabled when empty");
assert(newRunTa.style.height === "320px" && newRunHl.style.height === "320px" && newRunTa.style.overflowY === "hidden" && newRunHl.style.paddingRight === "10px",
  "empty composer should start at max 40vh (320px) with overflowY hidden and 10px paddingRight, got " + JSON.stringify(newRunTa.style));

// Whitespace-only -> disabled, stays at 40vh (320px)
newRunTa.value = "   \n\t  ";
newRunTa.scrollHeight = 76;
syncNewRunComposer();
assert(modalSubmitBtn.disabled === true && modalSubmitBtn.getAttribute("aria-disabled") === "true",
  "new-run submit should stay disabled when whitespace-only");
assert(newRunTa.style.height === "320px" && newRunTa.style.overflowY === "hidden" && newRunHl.style.height === "320px" && newRunHl.style.paddingRight === "10px",
  "whitespace composer below max should remain at 320px with overflowY hidden");

// Non-empty -> enabled, stays at 40vh (320px) and scrolls once exceeding max, preserves scrollTop, and compensates scrollbar gutter width
newRunTa.value = "Implement **feature**\n" + "line\n".repeat(30);
newRunTa.scrollHeight = 520;
newRunTa.scrollTop = 95;
newRunTa.offsetWidth = 400;
newRunTa.clientWidth = 385; // 15px vertical scrollbar
syncNewRunComposer();
assert(modalSubmitBtn.disabled === false && modalSubmitBtn.getAttribute("aria-disabled") === "false",
  "new-run submit should enable when non-empty");
assert(newRunTa.style.height === "320px" && newRunTa.style.overflowY === "auto" && newRunHl.style.height === "320px",
  "composer exceeding 40vh (320px) should clamp height to 320px and switch overflowY to auto, got " + JSON.stringify(newRunTa.style));
assert(newRunTa.scrollTop === 95 && newRunHl.scrollTop === 95,
  "autoGrowComposer should preserve ta.scrollTop across height='auto' measurement and sync highlightEl.scrollTop");
assert(newRunHl.style.paddingRight === "25px",
  "autoGrowComposer should compensate highlightEl.style.paddingRight by scrollbar width (10 + 15 = 25px), got " + newRunHl.style.paddingRight);
assert(newRunHl.innerHTML.includes('<span class="md-bold">'),
  "highlight layer should render markdown HTML");

// Viewport resize shrinks 40vh and re-syncs open composer
window.innerHeight = 500; // 40vh = 200px
handleComposerWindowResize();
assert(newRunTa.style.height === "200px" && newRunHl.style.height === "200px" && newRunTa.style.overflowY === "auto",
  "window resize should re-clamp open composer to updated 40vh (200px)");
window.innerHeight = 800;

// Short content below 40vh -> overflowY returns to hidden and height stays at 40vh (320px)
newRunTa.value = "Short prompt";
newRunTa.scrollHeight = 64;
newRunTa.scrollTop = 0;
newRunTa.clientWidth = 400;
syncNewRunComposer();
assert(newRunTa.style.height === "320px" && newRunTa.style.overflowY === "hidden" && newRunHl.style.height === "320px" && newRunHl.style.paddingRight === "10px",
  "short content below 40vh should keep height at 320px with overflowY hidden and 10px paddingRight");

// In-flight -> disabled
state.newRunSubmitting = true;
syncNewRunComposer();
assert(modalSubmitBtn.disabled === true && modalSubmitBtn.getAttribute("aria-disabled") === "true",
  "new-run submit should be disabled while newRunSubmitting is true");
state.newRunSubmitting = false;
syncNewRunComposer();
assert(modalSubmitBtn.disabled === false, "new-run submit should re-enable after in-flight finishes");

// Waiting composer: starts at a compact 2-3 line height, grows with content to the 40vh cap, then scrolls
waitingTa.value = "   ";
waitingTa.scrollHeight = 40;
syncWaitingAnswerComposer();
assert(waitingTa.style.height === "64px" && waitingHl.style.height === "64px" && waitingTa.style.overflowY === "hidden" && waitingHl.style.paddingRight === "10px",
  "#waiting-answer-input should start at a compact 64px with overflowY hidden");
assert(waitingSendBtn.disabled === true && waitingSendBtn.getAttribute("aria-disabled") === "true",
  "waiting send button should be disabled on whitespace-only");
assert(waitingResumeBtn.disabled === false && waitingResumeBtn.getAttribute("aria-disabled") === "false",
  "waiting resume button should remain enabled when idle");

waitingTa.value = "Use " + BT + "Approach B" + BT;
waitingTa.scrollHeight = 76;
syncWaitingAnswerComposer();
assert(waitingSendBtn.disabled === false && waitingSendBtn.getAttribute("aria-disabled") === "false",
  "waiting send button should enable on non-empty answer");
assert(waitingTa.style.height === "76px" && waitingHl.style.height === "76px" && waitingTa.style.overflowY === "hidden",
  "#waiting-answer-input should grow to fit content up to the 40vh cap, got " + JSON.stringify(waitingTa.style));

waitingTa.scrollHeight = 460;
waitingTa.scrollTop = 30;
syncWaitingAnswerComposer();
assert(waitingTa.style.height === "320px" && waitingHl.style.height === "320px" && waitingTa.style.overflowY === "auto",
  "#waiting-answer-input should clamp to 40vh (320px) and scroll beyond it, got " + JSON.stringify(waitingTa.style));
assert(waitingTa.scrollTop === 30 && waitingHl.scrollTop === 30,
  "growing #waiting-answer-input should preserve scrollTop and sync the highlight layer");

window.innerHeight = 500; // 40vh = 200px
syncWaitingAnswerComposer();
assert(waitingTa.style.height === "200px" && waitingHl.style.height === "200px" && waitingTa.style.overflowY === "auto",
  "#waiting-answer-input should re-clamp to the updated 40vh (200px) cap");
window.innerHeight = 800;
waitingTa.scrollHeight = 40;
waitingTa.scrollTop = 12;

state.answerSubmitting = true;
syncWaitingAnswerComposer();
assert(waitingSendBtn.disabled === true && waitingSendBtn.getAttribute("aria-disabled") === "true",
  "waiting send button should disable while answerSubmitting is true");
assert(waitingResumeBtn.disabled === true && waitingResumeBtn.getAttribute("aria-disabled") === "true",
  "waiting resume button should also disable while answerSubmitting is true");
state.answerSubmitting = false;

// 4. Draft preservation (including leading newline and scrollTop) and focus/caret restoration across renderDrawer() re-renders
const waitingRun = {
  id: "run-wait-1",
  project: "lassie",
  workflow: "quick-fix",
  status: "waiting_for_user",
  metadata: { agent_name: "lassie-run-1" },
  task: { title: "Waiting run", slug: "waiting-run", input: "Prompt" },
  steps: []
};
state.runs = [waitingRun];
state.eventsByRun[waitingRun.id] = [
  { id: "ev-rec", type: "run_recovered", created_at: "2026-10-30T12:00:00Z", data: { reason: "restart_interrupted" } }
];
waitingTa.value = "\nDraft **markdown** reply";
waitingTa.scrollHeight = 460;
waitingTa.scrollTop = 140;
waitingTa.selectionStart = 7;
waitingTa.selectionEnd = 19;
document.activeElement = waitingTa;

// Simulate fresh DOM nodes created on renderDrawer innerHTML replacement (where browser HTML parser strips a leading newline from <textarea>)
let submitHandler = null;
let messageSubmitHandler = null;
let rerunSubmitHandler = null;
Object.defineProperty(elements["drawer-body"], "innerHTML", {
  get() { return this._html || ""; },
  set(html) {
    this._html = html;
    const status = state.runs[0] && state.runs[0].status;
    const selectedRun = state.runs[0];
    const settledWithAgent = Boolean(selectedRun && ["succeeded", "failed", "cancelled"].includes(selectedRun.status) && selectedRun.metadata && selectedRun.metadata.agent_name);
    if (status === "waiting_for_user") {
      const freshTa = {
        value: "Draft **markdown** reply", // HTML parser stripped leading \n
        scrollHeight: 460,
        scrollTop: 0,
        scrollLeft: 0,
        offsetWidth: 400,
        clientWidth: 400,
        selectionStart: 0,
        selectionEnd: 0,
        focused: false,
        style: {},
        addEventListener() {},
        focus() { this.focused = true; },
        setSelectionRange(s, e) { this.selectionStart = s; this.selectionEnd = e; }
      };
      elements["waiting-answer-input"] = freshTa;
      elements["waiting-answer-form"] = {
        addEventListener(ev, fn) {
          if (ev === "submit") submitHandler = fn;
        }
      };
    }
    if (status === "running" || settledWithAgent) {
      const freshMessageTa = {
        value: "",
        // A real textarea recomputes scrollHeight from its content, so model the empty node at 40px
        // and the restored draft at 300px; explicit assignments (resize clamp tests) override both.
        _scrollHeight: null,
        get scrollHeight() {
          if (this._scrollHeight !== null) return this._scrollHeight;
          return this.value ? 300 : 40;
        },
        set scrollHeight(v) { this._scrollHeight = v; },
        scrollTop: 0,
        scrollLeft: 0,
        offsetWidth: 400,
        clientWidth: 400,
        selectionStart: 0,
        selectionEnd: 0,
        focused: false,
        style: {},
        addEventListener() {},
        focus() { this.focused = true; },
        setSelectionRange(s, e) { this.selectionStart = s; this.selectionEnd = e; }
      };
      elements["running-message-input"] = freshMessageTa;
      elements["running-message-input-highlight"] = { innerHTML: "", scrollTop: 0, scrollLeft: 0, style: {} };
      elements["running-send-btn"] = makeButton();
      elements["running-message-form"] = {
        addEventListener(ev, fn) {
          if (ev === "submit") messageSubmitHandler = fn;
        }
      };
    }
    if (status === "failed") {
      const match = html.match(/id="failed-rerun-input"[^>]*>([\s\S]*?)<\/textarea>/);
      const rawDraft = match ? match[1] : "";
      const draft = rawDraft
        .replace(/&#39;/g, "'")
        .replace(/&quot;/g, '"')
        .replace(/&gt;/g, ">")
        .replace(/&lt;/g, "<")
        .replace(/&amp;/g, "&");
      elements["failed-rerun-input"] = {
        value: draft,
        _scrollHeight: null,
        get scrollHeight() {
          if (this._scrollHeight !== null) return this._scrollHeight;
          return this.value ? 300 : 40;
        },
        set scrollHeight(v) { this._scrollHeight = v; },
        scrollTop: 0,
        scrollLeft: 0,
        offsetWidth: 400,
        clientWidth: 400,
        selectionStart: 0,
        selectionEnd: 0,
        focused: false,
        style: {},
        addEventListener() {},
        focus() { this.focused = true; },
        setSelectionRange(s, e) { this.selectionStart = s; this.selectionEnd = e; }
      };
      elements["failed-rerun-input-highlight"] = { innerHTML: "", scrollTop: 0, scrollLeft: 0, style: {} };
      elements["failed-rerun-btn"] = makeButton();
      elements["failed-rerun-form"] = {
        addEventListener(ev, fn) {
          if (ev === "submit") rerunSubmitHandler = fn;
        }
      };
    }
  }
});

renderDrawer();
const drawerHTML = elements["drawer-body"].innerHTML;
const restoredTa = elements["waiting-answer-input"];
assert(drawerHTML.includes('id="waiting-answer-input-highlight" class="composer-highlight" aria-hidden="true"'),
  "renderDrawer should include waiting composer highlight layer");
assert(drawerHTML.includes('placeholder="Type your answer for the coordinator…"'),
  "a waiting run should render the coordinator answer placeholder: " + drawerHTML);
assert(drawerHTML.indexOf('id="waiting-answer-form"') < drawerHTML.indexOf("Step Pipeline Graph") &&
  drawerHTML.indexOf('id="waiting-answer-form"') < drawerHTML.indexOf("Events log"),
  "a waiting run should keep the answer composer above the step pipeline graph: " + drawerHTML);
assert(!drawerHTML.includes('requires coordinated run'),
  "a waiting run must not claim a coordinator-less run is possible: " + drawerHTML);
assert(restoredTa.value === "\nDraft **markdown** reply",
  "renderDrawer should programmatically restore leading-newline draft on new textarea element, got " + JSON.stringify(restoredTa.value));
assert(restoredTa.scrollTop === 140 && waitingHl.scrollTop === 140,
  "renderDrawer should restore saved scrollTop on textarea and highlight layer, got ta=" + restoredTa.scrollTop + " hl=" + waitingHl.scrollTop);
assert(waitingHl.innerHTML.includes('<span class="md-bold"><span class="md-syntax">**</span>markdown<span class="md-syntax">**</span></span>'),
  "renderDrawer should sync initial markdown highlight for preserved draft");
assert(restoredTa.focused === true && restoredTa.selectionStart === 7 && restoredTa.selectionEnd === 19,
  "renderDrawer should restore focus and selection range on #waiting-answer-input");

// Simulate drawer re-render while answer POST is in flight, then verify live #waiting-answer-input is cleared
const pendingFetches = [];
const fetch = (url, opts) => new Promise(resolve => { pendingFetches.push({ url, opts, resolve }); });
const toastMessages = [];
const showToast = (msg) => { toastMessages.push(msg); };
let pollAllCalls = 0;
const pollAll = async () => { pollAllCalls += 1; };
const selectedRunCalls = [];
const selectRun = async (id) => { selectedRunCalls.push(id); };
assert(typeof submitHandler === "function", "renderDrawer should bind submit handler on #waiting-answer-form");
(async () => {
  const submitPromise = submitHandler({ preventDefault() {} });
  assert(state.answerSubmitting === true, "answerSubmitting should be true while POST is in flight");

  // Trigger a poll re-render while POST is in flight (creates a new live #waiting-answer-input node)
  state.lastDrawerSig = "";
  renderDrawer();
  const liveTaDuringFlight = elements["waiting-answer-input"];
  assert(liveTaDuringFlight !== restoredTa, "re-render during flight should replace #waiting-answer-input element");
  assert(liveTaDuringFlight.value === "\nDraft **markdown** reply", "draft should still be present while in flight");

  pendingFetches.shift().resolve({ ok: true, json: async () => ({}) });
  await submitPromise;
  assert(elements["waiting-answer-input"].value === "" && elements["waiting-answer-input"].scrollTop === 0,
    "submitAnswer should clear the live #waiting-answer-input even if drawer re-rendered while POST was in flight");
})().catch(err => { console.error(err); process.exit(1); });

// 5. Running-run composer: rendered only for running runs, resize re-sync, draft/focus preservation, submit clears the live textarea, failure keeps the draft
const runningRun = {
  id: "run-run-1",
  project: "lassie",
  workflow: "quick-fix",
  status: "running",
  metadata: { agent_name: "lassie-run-1" },
  task: { title: "Running run", slug: "running-run", input: "Prompt" },
  steps: []
};
state.runs = [runningRun];
state.selectedRunId = runningRun.id;
state.eventsByRun[runningRun.id] = [];
document.activeElement = null;
state.lastDrawerSig = "";
renderDrawer();
const runningHTML = elements["drawer-body"].innerHTML;
assert(runningHTML.includes('id="running-message-form"') && runningHTML.includes('placeholder="Message the coordinator…"'),
  "a running run should render the inline message composer: " + runningHTML);
assert(!runningHTML.includes('id="waiting-answer-form"'),
  "a running run must not render the waiting answer composer");
assert(elements["running-send-btn"].disabled === true,
  "running message send button should start disabled on an empty composer");
assert(elements["running-message-input"].style.height === "64px" && elements["running-message-input-highlight"].style.height === "64px",
  "running message composer should start at a compact 64px");
assert(runningHTML.indexOf("Step Pipeline Graph") < runningHTML.indexOf('id="running-message-form"') &&
  runningHTML.indexOf('id="running-message-form"') < runningHTML.indexOf("Events log"),
  "a running run should render the message composer below the step pipeline graph: " + runningHTML);

// Window resize re-syncs the open running composer to the updated 40vh cap
elements["running-message-input"].scrollHeight = 300;
window.innerHeight = 500; // 40vh = 200px
handleComposerWindowResize();
assert(elements["running-message-input"].style.height === "200px" && elements["running-message-input-highlight"].style.height === "200px",
  "window resize should re-clamp the open running composer to updated 40vh (200px)");
window.innerHeight = 800;

const runningTa = elements["running-message-input"];
runningTa.value = "\nSkip the retry";
runningTa.scrollHeight = 300;
runningTa.scrollTop = 55;
runningTa.selectionStart = 3;
runningTa.selectionEnd = 8;
document.activeElement = runningTa;
state.lastDrawerSig = "";
renderDrawer();
const runningTa2 = elements["running-message-input"];
assert(runningTa2 !== runningTa, "re-render should replace #running-message-input element");
assert(runningTa2.value === "\nSkip the retry",
  "renderDrawer should restore the running message draft on the new textarea, got " + JSON.stringify(runningTa2.value));
assert(runningTa2.scrollTop === 55 && elements["running-message-input-highlight"].scrollTop === 55,
  "renderDrawer should restore saved scrollTop on the running message textarea and highlight layer");
assert(runningTa2.style.height === "300px",
  "running message composer should grow to fit its restored content, got " + JSON.stringify(runningTa2.style));
assert(runningTa2.focused === true && runningTa2.selectionStart === 3 && runningTa2.selectionEnd === 8,
  "renderDrawer should restore focus and selection range on #running-message-input");

assert(typeof messageSubmitHandler === "function", "renderDrawer should bind submit handler on #running-message-form");
(async () => {
  const submitPromise = messageSubmitHandler({ preventDefault() {} });
  assert(state.messageSubmitting === true, "messageSubmitting should be true while POST is in flight");
  assert(elements["running-send-btn"].disabled === true, "running send button should disable while messageSubmitting is true");

  // Trigger a poll re-render while POST is in flight (creates a new live #running-message-input node)
  state.lastDrawerSig = "";
  renderDrawer();
  const liveDuring = elements["running-message-input"];
  assert(liveDuring !== runningTa2, "re-render during flight should replace #running-message-input element");
  assert(liveDuring.value === "\nSkip the retry", "message draft should still be present while in flight");

  const request = pendingFetches.shift();
  assert(request && request.url === "/v1/runs/run-run-1/message" && JSON.parse(request.opts.body).message === "Skip the retry",
    "submitMessage should POST the trimmed message to the message endpoint, got " + JSON.stringify(request));
  request.resolve({ ok: true, json: async () => ({ status: "delivered" }) });
  await submitPromise;
  assert(elements["running-message-input"].value === "" && elements["running-message-input"].scrollTop === 0,
    "submitMessage should clear the live #running-message-input even if drawer re-rendered while POST was in flight");
  assert(state.messageSubmitting === false, "messageSubmitting should reset after delivery");

  // A failed delivery keeps the draft so the user can retry
  const retryTa = elements["running-message-input"];
  retryTa.value = "Second try";
  const failedSubmit = messageSubmitHandler({ preventDefault() {} });
  const failedRequest = pendingFetches.shift();
  failedRequest.resolve({ ok: false, status: 409, json: async () => ({ error: "conflict" }) });
  await failedSubmit;
  assert(elements["running-message-input"].value === "Second try",
    "a failed delivery should keep the message draft for retry");
  assert(state.messageSubmitting === false, "messageSubmitting should reset after a failed delivery");
  assert(elements["running-send-btn"].disabled === false, "running send button should re-enable after a failed delivery");

  // 6. Settled-run composer: rendered for a settled run with a coordinator session, settled wording, same submit path
  const settledRun = {
    id: "run-set-1",
    project: "lassie",
    workflow: "quick-fix",
    status: "succeeded",
    metadata: { agent_name: "lassie-run-1" },
    task: { title: "Settled run", slug: "settled-run", input: "Prompt" },
    steps: []
  };
  state.runs = [settledRun];
  state.selectedRunId = settledRun.id;
  state.eventsByRun[settledRun.id] = [];
  document.activeElement = null;
  state.lastDrawerSig = "";
  renderDrawer();
  const settledHTML = elements["drawer-body"].innerHTML;
  assert(settledHTML.includes('id="running-message-form"'),
    "a settled run with a coordinator session should render the message composer: " + settledHTML);
  assert(!settledHTML.includes("This run is settled as"),
    "a settled run should not render a settled-run banner above the composer: " + settledHTML);
  assert(!settledHTML.includes('class="waiting-reason"'),
    "a settled run should not render a waiting-reason div in the composer: " + settledHTML);
  assert(settledHTML.includes('placeholder="Ask about the finished run…"'),
    "a settled run should render the settled placeholder: " + settledHTML);
  assert(settledHTML.indexOf("Step Pipeline Graph") < settledHTML.indexOf('id="running-message-form"') &&
    settledHTML.indexOf('id="running-message-form"') < settledHTML.indexOf("Events log"),
    "a settled run should render the message composer below the step pipeline graph: " + settledHTML);
  assert(!settledHTML.includes('placeholder="Message the coordinator…"'),
    "a settled run must not render the running placeholder: " + settledHTML);
  assert(!settledHTML.includes('id="waiting-answer-form"'),
    "a settled run must not render the waiting answer composer");
  assert(!settledHTML.includes('id="failed-rerun-form"'),
    "a succeeded run must not render the failed-run re-run composer: " + settledHTML);
  assert(typeof messageSubmitHandler === "function", "renderDrawer should bind submit handler on a settled #running-message-form");

  const settledTa = elements["running-message-input"];
  settledTa.value = "\nWhy did the retry fail?";
  const settledSubmit = messageSubmitHandler({ preventDefault() {} });
  const settledRequest = pendingFetches.shift();
  assert(settledRequest && settledRequest.url === "/v1/runs/run-set-1/message" && JSON.parse(settledRequest.opts.body).message === "Why did the retry fail?",
    "submitMessage should POST the trimmed settled message to the message endpoint, got " + JSON.stringify(settledRequest));
  settledRequest.resolve({ ok: true, json: async () => ({ status: "delivered" }) });
  await settledSubmit;
  assert(elements["running-message-input"].value === "" && state.messageSubmitting === false,
    "a delivered settled message should clear the composer and reset messageSubmitting");

  const settledRetryTa = elements["running-message-input"];
  settledRetryTa.value = "Second try";
  const settledFailedSubmit = messageSubmitHandler({ preventDefault() {} });
  const settledFailedRequest = pendingFetches.shift();
  settledFailedRequest.resolve({ ok: false, status: 500, json: async () => ({ error: "delivery failed" }) });
  await settledFailedSubmit;
  assert(elements["running-message-input"].value === "Second try",
    "a failed delivery to a settled run should keep the message draft for retry");

  // A settled run without a coordinator session gets no composer
  const settledNoAgentRun = {
    id: "run-set-2",
    project: "lassie",
    workflow: "quick-fix",
    status: "cancelled",
    task: { title: "Settled run without session", slug: "settled-run-2", input: "Prompt" },
    steps: []
  };
  state.runs = [settledNoAgentRun];
  state.selectedRunId = settledNoAgentRun.id;
  state.eventsByRun[settledNoAgentRun.id] = [];
  document.activeElement = null;
  state.lastDrawerSig = "";
  renderDrawer();
  const settledNoAgentHTML = elements["drawer-body"].innerHTML;
  assert(!settledNoAgentHTML.includes("running-message-form"),
    "a settled run without a coordinator session must not render the message composer: " + settledNoAgentHTML);

  // A cancelled run with a coordinator session keeps the settled message composer and gets no re-run composer
  const cancelledRun = {
    id: "run-can-1",
    project: "lassie",
    workflow: "quick-fix",
    status: "cancelled",
    metadata: { agent_name: "lassie-run-1" },
    task: { title: "Cancelled run", slug: "cancelled-run", input: "Prompt" },
    steps: []
  };
  state.runs = [cancelledRun];
  state.selectedRunId = cancelledRun.id;
  state.eventsByRun[cancelledRun.id] = [];
  document.activeElement = null;
  state.lastDrawerSig = "";
  renderDrawer();
  const cancelledHTML = elements["drawer-body"].innerHTML;
  assert(cancelledHTML.includes('id="running-message-form"'),
    "a cancelled run with a coordinator session should keep the settled message composer: " + cancelledHTML);
  assert(!cancelledHTML.includes('id="failed-rerun-form"'),
    "a cancelled run must not render the failed-run re-run composer: " + cancelledHTML);

  // 7. Failed-run re-run composer: rendered instead of the settled message composer, prefilled with the task input,
  // auto-grows and highlights like the other drawer composers, keeps the draft on failure, toasts and selects the new run on success
  const failedRun = {
    id: "run-fail-1",
    project: "lassie",
    workflow: "quick-fix",
    status: "failed",
    metadata: { agent_name: "lassie-run-1" },
    task: { title: "Failed run", slug: "failed-run", input: "Original **task** prompt" },
    steps: []
  };
  state.runs = [failedRun];
  state.selectedRunId = failedRun.id;
  state.eventsByRun[failedRun.id] = [];
  document.activeElement = null;
  state.lastDrawerSig = "";
  renderDrawer();
  const failedHTML = elements["drawer-body"].innerHTML;
  assert(failedHTML.includes('id="failed-rerun-form"') && failedHTML.includes('id="failed-rerun-input"'),
    "a failed run should render the re-run composer: " + failedHTML);
  assert(failedHTML.includes("This run failed. Edit the prompt and re-run it as a new run."),
    "a failed run should explain the re-run composer: " + failedHTML);
  assert(elements["failed-rerun-input"].value === "Original **task** prompt",
    "the re-run composer should be prefilled with the run's task input, got " + JSON.stringify(elements["failed-rerun-input"].value));
  assert(!failedHTML.includes('id="running-message-form"'),
    "a failed run must not render the settled message composer even with a coordinator session: " + failedHTML);
  assert(failedHTML.indexOf("Step Pipeline Graph") < failedHTML.indexOf('id="failed-rerun-form"') &&
    failedHTML.indexOf('id="failed-rerun-form"') < failedHTML.indexOf("Events log"),
    "a failed run should render the re-run composer in the settled composer position: " + failedHTML);
  assert(elements["failed-rerun-btn"].disabled === false,
    "the re-run button should be enabled for a prefilled prompt");
  assert(elements["failed-rerun-input"].style.height === "300px" && elements["failed-rerun-input-highlight"].style.height === "300px",
    "the re-run composer should auto-grow to its content, got " + JSON.stringify(elements["failed-rerun-input"].style));
  assert(elements["failed-rerun-input-highlight"].innerHTML.includes('<span class="md-bold">'),
    "the re-run composer should render live Markdown highlighting for the prefilled prompt");

  // Slack keyboard semantics: Ctrl+Enter submits, Shift+Enter/Enter stay newlines, and the disabled button guards submit
  const rerunEnterEv = { key: "Enter", ctrlKey: true, preventDefault() { this.defaultPrevented = true; } };
  handleFailedRerunKeydown(rerunEnterEv);
  assert(rerunEnterEv.defaultPrevented, "Ctrl+Enter in the re-run composer should submit the form");
  const rerunShiftEv = { key: "Enter", shiftKey: true, preventDefault() { this.defaultPrevented = true; } };
  handleFailedRerunKeydown(rerunShiftEv);
  assert(!rerunShiftEv.defaultPrevented, "Shift+Enter in the re-run composer should insert a newline, not submit");
  const rerunPlainEv = { key: "Enter", preventDefault() { this.defaultPrevented = true; } };
  handleFailedRerunKeydown(rerunPlainEv);
  assert(!rerunPlainEv.defaultPrevented, "plain Enter in the re-run composer should insert a newline, not submit");

  // Window resize re-syncs the open re-run composer to the updated 40vh cap
  elements["failed-rerun-input"].scrollHeight = 460;
  window.innerHeight = 500; // 40vh = 200px
  handleComposerWindowResize();
  assert(elements["failed-rerun-input"].style.height === "200px" && elements["failed-rerun-input-highlight"].style.height === "200px",
    "window resize should re-clamp the open re-run composer to the updated 40vh (200px)");
  window.innerHeight = 800;

  // Draft, scroll, focus, and caret survive a drawer re-render
  const rerunTa = elements["failed-rerun-input"];
  rerunTa.value = "Edited **prompt** for retry";
  rerunTa.scrollHeight = 460;
  rerunTa.scrollTop = 90;
  rerunTa.selectionStart = 2;
  rerunTa.selectionEnd = 6;
  document.activeElement = rerunTa;
  state.lastDrawerSig = "";
  renderDrawer();
  const rerunTa2 = elements["failed-rerun-input"];
  assert(rerunTa2 !== rerunTa, "re-render should replace #failed-rerun-input element");
  assert(rerunTa2.value === "Edited **prompt** for retry",
    "renderDrawer should restore the re-run draft on the new textarea, got " + JSON.stringify(rerunTa2.value));
  assert(rerunTa2.scrollTop === 90 && elements["failed-rerun-input-highlight"].scrollTop === 90,
    "renderDrawer should restore saved scrollTop on the re-run textarea and highlight layer");
  assert(rerunTa2.focused === true && rerunTa2.selectionStart === 2 && rerunTa2.selectionEnd === 6,
    "renderDrawer should restore focus and selection range on #failed-rerun-input");

  assert(typeof rerunSubmitHandler === "function", "renderDrawer should bind submit handler on #failed-rerun-form");

  // Empty/whitespace-only input never posts
  const rerunTa3 = elements["failed-rerun-input"];
  rerunTa3.value = "  \n\t ";
  rerunSubmitHandler({ preventDefault() {} });
  assert(pendingFetches.length === 0, "a whitespace-only re-run prompt must not POST /v1/runs");

  // A failed request keeps the draft and toasts the error
  const rerunTa4 = elements["failed-rerun-input"];
  rerunTa4.value = "  Edited **prompt** for retry  ";
  const rerunSubmit = rerunSubmitHandler({ preventDefault() {} });
  assert(state.rerunSubmitting === true, "rerunSubmitting should be true while POST is in flight");
  assert(elements["failed-rerun-btn"].disabled === true, "the re-run button should disable while in flight");
  const rerunRequest = pendingFetches.shift();
  assert(rerunRequest && rerunRequest.url === "/v1/runs" && rerunRequest.opts.method === "POST",
    "the re-run composer should POST /v1/runs, got " + JSON.stringify(rerunRequest));
  const rerunPayload = JSON.parse(rerunRequest.opts.body);
  assert(rerunPayload.project === "lassie" && rerunPayload.input === "Edited **prompt** for retry" && rerunPayload.workflow === "quick-fix",
    "the re-run payload should carry project, trimmed input, and the run's workflow, got " + JSON.stringify(rerunPayload));
  rerunRequest.resolve({ ok: false, status: 500, json: async () => ({ error: "storage unavailable" }) });
  await rerunSubmit;
  assert(elements["failed-rerun-input"].value === "  Edited **prompt** for retry  ",
    "a failed re-run request should keep the draft, got " + JSON.stringify(elements["failed-rerun-input"].value));
  assert(state.rerunSubmitting === false, "rerunSubmitting should reset after a failed re-run request");
  assert(elements["failed-rerun-btn"].disabled === false, "the re-run button should re-enable after a failed re-run request");
  assert(toastMessages.includes("storage unavailable"),
    "a failed re-run request should toast the server error, got " + JSON.stringify(toastMessages));

  // A successful request clears the draft, toasts, polls, and selects the new run
  toastMessages.length = 0;
  const rerunTa5 = elements["failed-rerun-input"];
  rerunTa5.value = "Try again";
  const rerunSuccess = rerunSubmitHandler({ preventDefault() {} });
  const rerunSuccessRequest = pendingFetches.shift();
  rerunSuccessRequest.resolve({ ok: true, json: async () => ({ id: "run-new-1" }) });
  await rerunSuccess;
  assert(elements["failed-rerun-input"].value === "", "a started re-run should clear the draft");
  assert(toastMessages.includes("Re-run started as run-new-1"),
    "a started re-run should toast the new run id, got " + JSON.stringify(toastMessages));
  assert(pollAllCalls > 0, "a started re-run should poll for the new run");
  assert(selectedRunCalls.includes("run-new-1"),
    "a started re-run should select the new run, got " + JSON.stringify(selectedRunCalls));
  assert(state.rerunSubmitting === false, "rerunSubmitting should reset after a started re-run");

  // A run without a workflow posts no workflow field
  const failedNoWorkflowRun = {
    id: "run-fail-2",
    project: "lassie",
    workflow: "",
    status: "failed",
    task: { title: "Failed run without workflow", slug: "failed-run-2", input: "Prompt" },
    steps: []
  };
  state.runs = [failedNoWorkflowRun];
  state.selectedRunId = failedNoWorkflowRun.id;
  state.eventsByRun[failedNoWorkflowRun.id] = [];
  document.activeElement = null;
  state.lastDrawerSig = "";
  renderDrawer();
  const rerunNoWorkflowTa = elements["failed-rerun-input"];
  rerunNoWorkflowTa.value = "Retry without workflow";
  const rerunNoWorkflow = rerunSubmitHandler({ preventDefault() {} });
  const rerunNoWorkflowRequest = pendingFetches.shift();
  const rerunNoWorkflowPayload = JSON.parse(rerunNoWorkflowRequest.opts.body);
  assert(rerunNoWorkflowPayload.project === "lassie" && rerunNoWorkflowPayload.input === "Retry without workflow",
    "a re-run without a workflow should still carry project and input, got " + JSON.stringify(rerunNoWorkflowPayload));
  assert(!Object.prototype.hasOwnProperty.call(rerunNoWorkflowPayload, "workflow"),
    "a re-run of a run without a workflow must not send a workflow field, got " + JSON.stringify(rerunNoWorkflowPayload));
  rerunNoWorkflowRequest.resolve({ ok: true, json: async () => ({ id: "run-new-2" }) });
  await rerunNoWorkflow;
})().catch(err => { console.error(err); process.exit(1); });
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("composer markdown / auto-grow / disabled sync JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("task detail modal renders title in header, delete icon button, top badges, 30-line clamped prompt, click-to-view step details, collapsed events log, and inline event summary", func(t *testing.T) {
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			// Verify static HTML/CSS contracts in body
			if !strings.Contains(body, `id="drawer-cancel-btn" class="danger drawer-cancel-btn" aria-label="Cancel Run" title="Cancel Run" hidden`) {
				t.Errorf("expected #drawer-cancel-btn to carry class=\"danger drawer-cancel-btn\" aria-label=\"Cancel Run\" title=\"Cancel Run\" hidden")
			}
			cancelBtnIdx := strings.Index(body, `id="drawer-cancel-btn"`)
			if cancelBtnIdx < 0 {
				t.Fatalf("expected #drawer-cancel-btn in the UI source")
			}
			cancelBtnEndRel := strings.Index(body[cancelBtnIdx:], "</button>")
			if cancelBtnEndRel < 0 {
				t.Fatalf("expected closing </button> for #drawer-cancel-btn in the UI source")
			}
			cancelBtnSlice := body[cancelBtnIdx : cancelBtnIdx+cancelBtnEndRel+len("</button>")]
			if !strings.Contains(cancelBtnSlice, "<svg") || !strings.Contains(cancelBtnSlice, `r="6.5"`) || !strings.Contains(cancelBtnSlice, `M5.5 5.5l5 5M10.5 5.5l-5 5`) {
				t.Errorf("expected #drawer-cancel-btn to contain failed cross-in-circle <svg icon, got %q", cancelBtnSlice)
			}
			cancelBtnOpenCloseRel := strings.Index(cancelBtnSlice, ">")
			if cancelBtnOpenCloseRel < 0 {
				t.Fatalf("expected closing '>' on #drawer-cancel-btn opening tag, got %q", cancelBtnSlice)
			}
			cancelBtnInner := cancelBtnSlice[cancelBtnOpenCloseRel+1 : len(cancelBtnSlice)-len("</button>")]
			if strings.Contains(cancelBtnInner, "Cancel Run") {
				t.Errorf("expected #drawer-cancel-btn inner HTML not to contain 'Cancel Run' button text, got %q", cancelBtnInner)
			}
			if !strings.Contains(body, `id="drawer-delete-btn" class="danger drawer-delete-btn" aria-label="Delete Run"`) {
				t.Errorf("expected #drawer-delete-btn to carry aria-label=\"Delete Run\"")
			}
			deleteBtnIdx := strings.Index(body, `id="drawer-delete-btn"`)
			if deleteBtnIdx < 0 {
				t.Fatalf("expected #drawer-delete-btn in the UI source")
			}
			deleteBtnEndRel := strings.Index(body[deleteBtnIdx:], "</button>")
			if deleteBtnEndRel < 0 {
				t.Fatalf("expected closing </button> for #drawer-delete-btn in the UI source")
			}
			deleteBtnSlice := body[deleteBtnIdx : deleteBtnIdx+deleteBtnEndRel+len("</button>")]
			if !strings.Contains(deleteBtnSlice, "<svg") {
				t.Errorf("expected #drawer-delete-btn to contain <svg icon, got %q", deleteBtnSlice)
			}
			deleteBtnOpenCloseRel := strings.Index(deleteBtnSlice, ">")
			if deleteBtnOpenCloseRel < 0 {
				t.Fatalf("expected closing '>' on #drawer-delete-btn opening tag, got %q", deleteBtnSlice)
			}
			deleteBtnInner := deleteBtnSlice[deleteBtnOpenCloseRel+1 : len(deleteBtnSlice)-len("</button>")]
			if strings.Contains(deleteBtnInner, "Delete Run") {
				t.Errorf("expected #drawer-delete-btn inner HTML not to contain 'Delete Run' button text, got %q", deleteBtnInner)
			}
			for _, cssWant := range []string{
				"-webkit-line-clamp: 30;",
				"overflow-y: auto;",
				"margin-left: auto;",
				"margin-left: 0;",
				"text-transform: lowercase;",
				"display: inline-block;",
				"white-space: pre-wrap;",
			} {
				if !strings.Contains(body, cssWant) {
					t.Errorf("expected CSS rule %q in the UI source", cssWant)
				}
			}
			for _, cssUnwanted := range []string{
				"dag-node-sub",
				"height: min(92vh, 1080px);",
				"Event Ledger",
				"Run Details",
			} {
				if strings.Contains(body, cssUnwanted) {
					t.Errorf("expected %q to be removed from the UI source", cssUnwanted)
				}
			}

			var fnSources []string
			for _, fnName := range []string{
				"escapeHTML",
				"renderInlineMarkdownSegment",
				"renderMarkdownLine",
				"renderMarkdownOutsideFences",
				"renderComposerMarkdownHTML",
				"setButtonDisabledState",
				"autoGrowComposer",
				"syncWaitingAnswerComposer",
				"formatTimestamp",
				"formatDuration",
				"stateIconSVG",
				"statusBadgeHTML",
				"workflowBadgeHTML",
				"slugBadgeHTML",
				"displayTaskTitle",
				"renderDrawerTopBadgesHTML",
				"renderTaskPromptHTML",
				"computeStepDurations",
				"dagNodeHTML",
				"dagArrowHTML",
				"dagUnits",
				"dagUnitStatus",
				"dagUnitHTML",
				"renderDAGRowHTML",
				"renderSelectedStepDetailHTML",
				"toggleSelectedStep",
				"findLatestNeedsUserEvent",
				"formatEventDataBadges",
				"formatBytes",
				"artifactGroupLabel",
				"groupArtifacts",
				"artifactURL",
				"renderArtifactsHTML",
				"renderDrawer",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const longPromptLines = [];
for (let i = 1; i <= 40; i++) {
  longPromptLines.push("Line " + i + " of the task prompt");
}
const longPrompt = longPromptLines.join("\n");

const run = {
  id: "01a21e0c-bd67-7551-929c-f9fdf386a9ed",
  project: "lassie",
  workflow: "quick-fix",
  status: "succeeded",
  base_commit: "abc1234",
  created_at: "2026-10-30T12:00:00Z",
  completed_at: "2026-10-30T12:05:00Z",
  task: {
    title: "Improve task detail modal",
    slug: "Improve-Task-Detail-Modal",
    input: longPrompt
  },
  steps: [
    { step_id: "plan", status: "succeeded", attempts: 1, result_summary: "Planned all 5 UI tasks" },
    { step_id: "implement", status: "failed", attempts: 2, error: "build failed" },
    { step_id: "verify", status: "pending", attempts: 0 }
  ]
};

const events = [
  {
    id: "ev-1",
    type: "step_reported",
    created_at: "2026-10-30T12:04:00Z",
    data: { step: "plan", status: "succeeded", summary: "Line 1 summary\nLine 2 summary" }
  }
];

const state = {
  runs: [run],
  eventsByRun: { [run.id]: events },
  selectedRunId: run.id,
  lastDrawerSig: "",
  openDetailsKeys: new Set(),
  selectedStepByRun: {}
};

const elements = {
  "drawer": { hidden: true },
  "drawer-title": { textContent: "", title: "" },
  "drawer-cancel-btn": { hidden: false },
  "drawer-delete-btn": { hidden: true },
  "drawer-body": {
    innerHTML: "",
    scrollTop: 0,
    querySelectorAll() { return []; }
  },
  "waiting-answer-input": null,
  "waiting-answer-form": null,
  "drawer-task-box": null,
  "task-prompt-toggle": null
};

const document = {
  activeElement: null,
  getElementById(id) {
    return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null;
  }
};

// Initial render
renderDrawer();

// Task 1: Title in modal header, Delete button visible for settled run, top badges in body
assert(elements["drawer"].hidden === false, "drawer should be visible");
assert(elements["drawer-title"].textContent === "Improve task detail modal",
  "drawer-title should show task title, got: " + elements["drawer-title"].textContent);
assert(elements["drawer-delete-btn"].hidden === false, "delete button should be visible for succeeded run");
assert(elements["drawer-cancel-btn"].hidden === true, "cancel button should be hidden for succeeded run");

const bodyHTML = elements["drawer-body"].innerHTML;
assert(bodyHTML.startsWith("\n      <div class=\"drawer-top-badges\">"),
  "drawer-body should start with .drawer-top-badges: " + bodyHTML.slice(0, 160));
const topBadgesEnd = bodyHTML.indexOf("</div>");
const topBadgesSection = bodyHTML.slice(0, topBadgesEnd + 6);
assert(topBadgesSection.includes("<span class=\"chip\">lassie</span>"),
  "top badges should include project badge: " + topBadgesSection);
assert(topBadgesSection.includes("<span class=\"chip mono\">quick-fix</span>"),
  "top badges should include workflow badge: " + topBadgesSection);
assert(topBadgesSection.includes("class=\"chip slug\"") && topBadgesSection.includes(">improve-task-detail-modal<"),
  "top badges should include lowercase task slug badge: " + topBadgesSection);
assert(topBadgesSection.includes("id=\"drawer-run-id\"") && topBadgesSection.includes("data-copy=\"01a21e0c-bd67-7551-929c-f9fdf386a9ed\"") && topBadgesSection.includes(">01a21e0c</span>"),
  "top badges should show first UUID segment and copy full UUID on click: " + topBadgesSection);
assert(topBadgesSection.includes("id=\"drawer-status-badge\""), "top badges should include status badge");
const projPos = topBadgesSection.indexOf("<span class=\"chip\">lassie</span>");
const wfPos = topBadgesSection.indexOf("<span class=\"chip mono\">quick-fix</span>");
const slugPos = topBadgesSection.indexOf("class=\"chip slug\"");
const uuidPos = topBadgesSection.indexOf("id=\"drawer-run-id\"");
const statusPos = topBadgesSection.indexOf("id=\"drawer-status-badge\"");
assert(projPos < wfPos && wfPos < slugPos && slugPos < uuidPos && uuidPos < statusPos,
  "expected badge order: project, workflow, slug, short UUID, status");
assert(!topBadgesSection.includes("Source:"), "top badges should not show a source chip for a run without source");
const sourceBadges = renderDrawerTopBadgesHTML({ ...run, source: "github:kasappeal/lassie#12" });
assert(sourceBadges.includes("title=\"Source: github:kasappeal/lassie#12\">github:kasappeal/lassie#12</span>"),
  "top badges should show the run source: " + sourceBadges);

// No 'Task' section title or 'Run details & metadata' section
assert(!bodyHTML.includes("<span>Task</span>"), "drawer-body must not include Task heading");
assert(!bodyHTML.includes("Run Details"), "drawer-body must not include Run Details & Metadata section");
assert(!bodyHTML.includes("meta-grid"), "drawer-body must not include .meta-grid");

// Task 2: 30-line clamped prompt + Show all button toggle persisted via openDetailsKeys
assert(bodyHTML.includes("id=\"drawer-task-box\" class=\"task-box clamped\""),
  "long prompt should render with .task-box.clamped by default");
assert(bodyHTML.includes("id=\"task-prompt-toggle\"") && bodyHTML.includes(">Show all</button>"),
  "long prompt (>30 lines) should show 'Show all' button");
assert(!bodyHTML.includes("id=\"task-prompt-toggle\" class=\"task-prompt-toggle\" data-prompt-key=\"" + run.id + ":prompt\" aria-expanded=\"false\" hidden"),
  "Show all button should not be hidden when prompt has >30 lines");

// Simulate clicking 'Show all' (persisted in state.openDetailsKeys)
state.openDetailsKeys.add(run.id + ":prompt");
state.lastDrawerSig = "";
renderDrawer();
const expandedBodyHTML = elements["drawer-body"].innerHTML;
assert(expandedBodyHTML.includes("id=\"drawer-task-box\" class=\"task-box expanded\""),
  "expanded prompt should render with .task-box.expanded");
assert(expandedBodyHTML.includes(">Show less</button>"),
  "expanded prompt toggle button should say 'Show less'");

// Short prompt should hide 'Show all' button
const shortPromptHTML = renderTaskPromptHTML({ id: "run-short", task: { input: "Short 1-line prompt" } });
assert(shortPromptHTML.includes("class=\"task-box clamped\"") && shortPromptHTML.includes("hidden>Show all</button>"),
  "short prompt should be clamped and hide Show all button: " + shortPromptHTML);

// Task 3: DAG nodes without prompt/sub text; step details only shown on click, one at a time
assert(!bodyHTML.includes("dag-node-sub"), "DAG nodes must not include .dag-node-sub");
assert(!bodyHTML.includes("Planned all 5 UI tasks"), "Step result summary must not be shown when no step is selected");
assert(!bodyHTML.includes("build failed"), "Step error must not be shown when no step is selected");
assert(!bodyHTML.includes("step-detail-card"), "No .step-detail-card should be rendered when selectedStepByRun is null");
assert(bodyHTML.includes("role=\"button\" tabindex=\"0\" aria-pressed=\"false\" data-step-id=\"plan\""),
  "DAG step nodes should be keyboard-accessible buttons");

// Select step 'plan'
toggleSelectedStep(run.id, "plan");
const planSelectedHTML = elements["drawer-body"].innerHTML;
assert(state.selectedStepByRun[run.id] === "plan", "selectedStepByRun should be 'plan'");
assert((planSelectedHTML.match(/class="step-detail-card/g) || []).length === 1,
  "exactly one step detail card should render when a step is selected");
assert(planSelectedHTML.includes("data-step-detail=\"plan\"") && planSelectedHTML.includes("<pre>Planned all 5 UI tasks</pre>"),
  "selected step 'plan' should display its result summary");
assert(!planSelectedHTML.includes("build failed"),
  "unselected step 'implement' error must not be shown");

// Select step 'implement' -> replaces 'plan' detail card
toggleSelectedStep(run.id, "implement");
const implSelectedHTML = elements["drawer-body"].innerHTML;
assert(state.selectedStepByRun[run.id] === "implement", "selectedStepByRun should switch to 'implement'");
assert((implSelectedHTML.match(/class="step-detail-card/g) || []).length === 1,
  "still exactly one step detail card should render");
assert(implSelectedHTML.includes("data-step-detail=\"implement\"") && implSelectedHTML.includes("class=\"step-error-box\">build failed</div>"),
  "selected step 'implement' should display its error box");
assert(!implSelectedHTML.includes("Planned all 5 UI tasks"),
  "previous step 'plan' summary must not be shown");

// Select step 'verify' (neither error nor result_summary) -> shows faint status note
toggleSelectedStep(run.id, "verify");
const verifySelectedHTML = elements["drawer-body"].innerHTML;
assert(verifySelectedHTML.includes("class=\"step-status-note\""),
  "step without error or summary should render .step-status-note: " + verifySelectedHTML);

// Click 'verify' again -> deselects
toggleSelectedStep(run.id, "verify");
assert(state.selectedStepByRun[run.id] === null, "clicking selected step again should deselect to null");
assert(!elements["drawer-body"].innerHTML.includes("step-detail-card"),
  "no step detail card should render after deselection");

// Task 4: Events log wrapped in <details> collapsed by default, preserved via openDetailsKeys, and inline summary key/value
assert(bodyHTML.includes("<span class=\"ledger-summary-title\">Events log</span>"),
  "Events log heading should be rendered");
const defaultLedgerMatch = bodyHTML.match(/<details class="ledger-details" data-detail-key="[^"]+:ledger"([^>]*)>/);
assert(defaultLedgerMatch, "Events log should be wrapped in <details class=\"ledger-details\">");
assert(!defaultLedgerMatch[1].includes("open"),
  "Events log <details> must default to collapsed (no open attribute), got: " + defaultLedgerMatch[0]);

// Opening events log persists across render via state.openDetailsKeys
state.openDetailsKeys.add(run.id + ":ledger");
state.lastDrawerSig = "";
renderDrawer();
const openLedgerMatch = elements["drawer-body"].innerHTML.match(/<details class="ledger-details" data-detail-key="[^"]+:ledger"([^>]*)>/);
assert(openLedgerMatch && openLedgerMatch[1].includes("open"),
  "Events log <details> should preserve open state from state.openDetailsKeys");

// Verify formatEventDataBadges renders inline summary: key + value
const badgeHTML = formatEventDataBadges(events[0]);
assert(badgeHTML.includes("<span class=\"json-badge\"><span class=\"json-key\">summary:</span><span class=\"json-val\">Line 1 summary\nLine 2 summary</span></span>"),
  "summary badge should render inline .json-key and .json-val: " + badgeHTML);

// Waiting for user inline rendering (no 'Waiting for you' card/head/door/step chrome)
const waitingRun = Object.assign({}, run, {
  id: "01a21e0c-bd67-7551-929c-waiting00001",
  status: "waiting_for_user",
  metadata: { agent_name: "lassie-run-1" }
});
const waitingEvents = [
  {
    id: "ev-wait-1",
    type: "run_needs_user",
    created_at: "2026-10-30T12:06:00Z",
    data: { reason: "Which approach should we take?", step: "implement", door: "manager" }
  }
];
state.runs = [waitingRun];
state.eventsByRun[waitingRun.id] = waitingEvents;
state.selectedRunId = waitingRun.id;
state.lastDrawerSig = "";
renderDrawer();
const waitingBodyHTML = elements["drawer-body"].innerHTML;
assert(waitingBodyHTML.includes("Which approach should we take?"),
  "waiting drawer should include the question text: " + waitingBodyHTML);
assert(waitingBodyHTML.includes("id=\"waiting-answer-form\""),
  "waiting drawer should include waiting-answer-form");
assert(waitingBodyHTML.includes("id=\"waiting-answer-input\""),
  "waiting drawer should include waiting-answer-input");
assert(waitingBodyHTML.includes("id=\"waiting-send-btn\"") && waitingBodyHTML.includes(">Send Answer</button>"),
  "waiting drawer should include waiting-send-btn");
assert(!waitingBodyHTML.includes("id=\"waiting-resume-btn\""),
  "run_needs_user drawer should not include waiting-resume-btn");
for (const forbidden of ["Waiting for you", "waiting-card", "waiting-head", "waiting-title", "door-badge", "door: manager", "step: implement"]) {
  assert(!waitingBodyHTML.includes(forbidden),
    "waiting drawer should not contain " + JSON.stringify(forbidden) + ": " + waitingBodyHTML.split("<details class=\"ledger-details\"")[0]);
}

// run_recovered variant renders waiting-resume-btn alongside question, input, and Send Answer button
const recoveredEvents = [
  {
    id: "ev-rec-1",
    type: "run_recovered",
    created_at: "2026-10-30T12:07:00Z",
    data: { reason: "restart_interrupted" }
  }
];
state.eventsByRun[waitingRun.id] = recoveredEvents;
state.lastDrawerSig = "";
renderDrawer();
const recoveredBodyHTML = elements["drawer-body"].innerHTML;
assert(recoveredBodyHTML.includes("Run interrupted by service restart (restart_interrupted). Send an answer to resume the coordinator."),
  "recovered drawer should render recovery reason message: " + recoveredBodyHTML);
assert(recoveredBodyHTML.includes("id=\"waiting-resume-btn\"") && recoveredBodyHTML.includes(">Resume Run</button>"),
  "recovered drawer should render waiting-resume-btn");
assert(recoveredBodyHTML.includes("id=\"waiting-send-btn\""),
  "recovered drawer should render waiting-send-btn");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("task detail modal JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("theme toggle defaults to dark, persists in localStorage, and updates data-theme and color-scheme meta", func(t *testing.T) {
			indexHTML := uiFile(t, "index.html")
			headEnd := strings.Index(indexHTML, "</head>")
			styleLinkIdx := strings.Index(indexHTML, `<link rel="stylesheet" href="/ui/styles.css">`)
			earlyScriptIdx := strings.Index(indexHTML, `localStorage.getItem("lassie.theme")`)
			if headEnd < 0 || styleLinkIdx < 0 || earlyScriptIdx < 0 || earlyScriptIdx > styleLinkIdx || earlyScriptIdx > headEnd {
				t.Errorf(`expected early theme initialization script in <head> before <link rel="stylesheet" href="/ui/styles.css">`)
			}

			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			var fnSources []string
			for _, fnName := range []string{
				"loadStoredTheme",
				"saveStoredTheme",
				"applyTheme",
				"toggleTheme",
				"loadDesktopNotifPref",
				"saveDesktopNotifPref",
				"updateDesktopNotifButton",
				"updateSwimLanesButton",
				"getEnabledSettingsItems",
				"isSettingsMenuOpen",
				"openSettingsMenu",
				"closeSettingsMenu",
				"toggleSettingsMenu",
				"handleSettingsMenuKeydown",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			script := `const THEME_STORAGE_KEY = "lassie.theme";` + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const storage = new Map();
const localStorage = {
  getItem(k) { return storage.has(k) ? storage.get(k) : null; },
  setItem(k, v) { storage.set(k, String(v)); }
};

let window = {};
const docAttrs = new Map([["data-theme", "dark"]]);
const metaAttrs = new Map([["content", "dark"]]);

const makeElement = (id, initialHidden = false) => {
  const attrs = new Map();
  const classes = new Set();
  const el = {
    id,
    title: "",
    textContent: "",
    hidden: initialHidden,
    disabled: false,
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      contains(c) { return classes.has(c); }
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    focus() { document.activeElement = el; }
  };
  return el;
};

const settingsBtn = makeElement("settings-btn", false);
settingsBtn.setAttribute("aria-expanded", "false");
const settingsDropdown = makeElement("settings-dropdown", true);
const notifBtn = makeElement("desktop-notif-btn", true);
const notifText = makeElement("desktop-notif-text", false);
const themeBtn = makeElement("theme-toggle-btn", false);
const themeText = makeElement("theme-toggle-text", false);
const keybindingsBtn = makeElement("keybindings-btn", false);

const elements = {
  "settings-btn": settingsBtn,
  "settings-dropdown": settingsDropdown,
  "desktop-notif-btn": notifBtn,
  "desktop-notif-text": notifText,
  "theme-toggle-btn": themeBtn,
  "theme-toggle-text": themeText,
  "keybindings-btn": keybindingsBtn
};

const document = {
  activeElement: null,
  documentElement: {
    setAttribute(k, v) { docAttrs.set(k, String(v)); },
    getAttribute(k) { return docAttrs.get(k) || null; }
  },
  querySelector(sel) {
    if (sel === 'meta[name="color-scheme"]') {
      return {
        setAttribute(k, v) { metaAttrs.set(k, String(v)); },
        getAttribute(k) { return metaAttrs.get(k) || null; }
      };
    }
    return null;
  },
  getElementById(id) {
    return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null;
  }
};

const state = {
  theme: loadStoredTheme(),
  desktopNotifEnabled: loadDesktopNotifPref()
};
assert(state.theme === "dark", "default theme should be dark, got " + state.theme);
applyTheme(state.theme);
assert(docAttrs.get("data-theme") === "dark", "data-theme should be dark");
assert(metaAttrs.get("content") === "dark", "color-scheme meta should be dark");
assert(themeText.textContent === "Dark", "theme item value in dark mode should show current state Dark, got " + themeText.textContent);
assert(themeBtn.getAttribute("aria-pressed") === "false", "aria-pressed should be false in dark theme");

// Toggle to light
toggleTheme();
assert(state.theme === "light", "toggled theme should be light");
assert(localStorage.getItem("lassie.theme") === "light", "localStorage should persist light");
assert(docAttrs.get("data-theme") === "light", "data-theme should update to light");
assert(metaAttrs.get("content") === "light", "color-scheme meta should update to light");
assert(themeBtn.getAttribute("aria-pressed") === "true", "aria-pressed should be true in light theme");
assert(themeText.textContent === "Light", "theme item value in light mode should show current state Light, got " + themeText.textContent);

// Reloading from localStorage preserves light
assert(loadStoredTheme() === "light", "loadStoredTheme should read persisted light theme");

// Toggle back to dark
toggleTheme();
assert(state.theme === "dark", "second toggle should return to dark");
assert(localStorage.getItem("lassie.theme") === "dark", "localStorage should persist dark");
assert(docAttrs.get("data-theme") === "dark", "data-theme should return to dark");
assert(metaAttrs.get("content") === "dark", "color-scheme meta should return to dark");
assert(themeText.textContent === "Dark", "theme item value should return to Dark");

// Alerts states
// 1. Notification unsupported -> hidden
delete window.Notification;
updateDesktopNotifButton();
assert(notifBtn.hidden === true, "desktop-notif-btn should be hidden when Notification API is unsupported");

// 2. permission = "default" -> "Enable Alerts", enabled
let Notification = { permission: "default" };
window.Notification = Notification;
updateDesktopNotifButton();
assert(notifBtn.hidden === false, "desktop-notif-btn should be visible when Notification API is supported");
assert(notifBtn.disabled === false, "desktop-notif-btn should be enabled when permission is default");
assert(notifText.textContent === "Enable Alerts", "default permission should render 'Enable Alerts', got " + notifText.textContent);
assert(!notifBtn.classList.contains("active"), "default permission should not have active class");

// 3. permission = "granted" + enabled -> "Alerts On", active
Notification.permission = "granted";
state.desktopNotifEnabled = true;
updateDesktopNotifButton();
assert(notifBtn.disabled === false, "desktop-notif-btn should be enabled when permission is granted");
assert(notifText.textContent === "Alerts On", "granted+enabled should render 'Alerts On', got " + notifText.textContent);
assert(notifBtn.classList.contains("active"), "granted+enabled should have active class");

// 4. permission = "granted" + disabled -> "Alerts Off", not active
state.desktopNotifEnabled = false;
updateDesktopNotifButton();
assert(notifBtn.disabled === false, "desktop-notif-btn should be enabled when permission is granted and muted");
assert(notifText.textContent === "Alerts Off", "granted+disabled should render 'Alerts Off', got " + notifText.textContent);
assert(!notifBtn.classList.contains("active"), "granted+disabled should not have active class");

// 5. permission = "denied" -> "Alerts Blocked", disabled
Notification.permission = "denied";
updateDesktopNotifButton();
assert(notifBtn.hidden === false, "desktop-notif-btn should remain visible when permission is denied");
assert(notifBtn.disabled === true, "desktop-notif-btn should be disabled when permission is denied");
assert(notifText.textContent === "Alerts Blocked", "denied permission should render 'Alerts Blocked', got " + notifText.textContent);
assert(!notifBtn.classList.contains("active"), "denied permission should not have active class");

// Dropdown open/close, aria-expanded, focus first enabled item, Arrow keys, Escape focus return
// With permission = "denied", notifBtn is disabled so first enabled item is themeBtn
assert(!isSettingsMenuOpen(), "dropdown should start closed");
assert(settingsBtn.getAttribute("aria-expanded") === "false", "aria-expanded should start false");
toggleSettingsMenu();
assert(isSettingsMenuOpen(), "toggleSettingsMenu should open dropdown");
assert(settingsDropdown.hidden === false, "settingsDropdown.hidden should be false when open");
assert(settingsBtn.getAttribute("aria-expanded") === "true", "aria-expanded should be true when open");
assert(document.activeElement === themeBtn, "opening menu with alerts disabled should focus themeBtn");

// Close via toggleSettingsMenu
toggleSettingsMenu();
assert(!isSettingsMenuOpen() && settingsDropdown.hidden === true, "second toggleSettingsMenu should close dropdown");
assert(settingsBtn.getAttribute("aria-expanded") === "false", "aria-expanded should be false when closed");

// With permission = "default", all 3 items are enabled -> getEnabledSettingsItems returns keybindings-btn last, open focuses notifBtn, ArrowDown/ArrowUp cycle
Notification.permission = "default";
openSettingsMenu();
const enabledIds = getEnabledSettingsItems().map(el => el.id);
assert(JSON.stringify(enabledIds) === JSON.stringify(["desktop-notif-btn", "theme-toggle-btn", "keybindings-btn"]),
  "expected getEnabledSettingsItems to return desktop-notif-btn, theme-toggle-btn, keybindings-btn (last), got " + JSON.stringify(enabledIds));
assert(document.activeElement === notifBtn, "opening menu with alerts enabled should focus first enabled item (notifBtn)");

let downPrevented = false;
handleSettingsMenuKeydown({ key: "ArrowDown", preventDefault() { downPrevented = true; } });
assert(downPrevented && document.activeElement === themeBtn, "ArrowDown should move focus to themeBtn");

handleSettingsMenuKeydown({ key: "ArrowDown", preventDefault() {} });
assert(document.activeElement === keybindingsBtn, "ArrowDown should move focus to keybindingsBtn");

handleSettingsMenuKeydown({ key: "ArrowDown", preventDefault() {} });
assert(document.activeElement === notifBtn, "ArrowDown should wrap focus around to notifBtn");

let upPrevented = false;
handleSettingsMenuKeydown({ key: "ArrowUp", preventDefault() { upPrevented = true; } });
assert(upPrevented && document.activeElement === keybindingsBtn, "ArrowUp should cycle focus to keybindingsBtn");

handleSettingsMenuKeydown({ key: "ArrowUp", preventDefault() {} });
assert(document.activeElement === themeBtn, "ArrowUp should move focus to themeBtn");

// Escape closes menu, calls preventDefault, and returns focus to settings-btn
let escPrevented = false;
handleSettingsMenuKeydown({ key: "Escape", preventDefault() { escPrevented = true; } });
assert(escPrevented, "Escape in settings menu should call preventDefault");
assert(!isSettingsMenuOpen() && settingsDropdown.hidden === true, "Escape should close dropdown");
assert(settingsBtn.getAttribute("aria-expanded") === "false", "Escape should set aria-expanded=false");
assert(document.activeElement === settingsBtn, "Escape should return focus to settings-btn");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("theme toggle JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("swim lanes preference persists in localStorage and defaults to off", func(t *testing.T) {
			const swimKeyDecl = `const SWIM_LANES_STORAGE_KEY = "lassie.swimLanes";`
			if !strings.Contains(body, swimKeyDecl) {
				t.Fatalf("expected %q in the UI source", swimKeyDecl)
			}

			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			var fnSources []string
			for _, fnName := range []string{
				"loadStoredSwimLanesPref",
				"saveStoredSwimLanesPref",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			script := swimKeyDecl + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const storage = new Map();
const localStorage = {
  getItem(k) { return storage.has(k) ? storage.get(k) : null; },
  setItem(k, v) { storage.set(k, String(v)); }
};

assert(loadStoredSwimLanesPref() === false, "unset swim lanes preference should default to off");
assert(!storage.has("lassie.swimLanes"), "loading an unset preference should not write localStorage");

saveStoredSwimLanesPref(true);
assert(storage.get("lassie.swimLanes") === "on", "saving enabled should write 'on', got " + storage.get("lassie.swimLanes"));
assert(loadStoredSwimLanesPref() === true, "persisted 'on' should load as true");

saveStoredSwimLanesPref(false);
assert(storage.get("lassie.swimLanes") === "off", "saving disabled should write 'off', got " + storage.get("lassie.swimLanes"));
assert(loadStoredSwimLanesPref() === false, "persisted 'off' should load as false");

storage.set("lassie.swimLanes", "on");
assert(loadStoredSwimLanesPref() === true, "stored 'on' should load as true");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("swim lanes persistence JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("settings menu includes the swim lanes toggle, its state wiring, and click persistence", func(t *testing.T) {
			for _, want := range []string{
				`id="swim-lanes-btn" class="settings-item" role="menuitem" aria-pressed="false"`,
				`title="Group board cards into per-project lanes"`,
				`<span>Swim lanes</span>`,
				`id="swim-lanes-text" class="settings-item-value">Off</span>`,
				`document.getElementById("swim-lanes-btn").addEventListener("click"`,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("expected %q in the UI source", want)
				}
			}

			notifIdx := strings.Index(body, `id="desktop-notif-btn"`)
			swimIdx := strings.Index(body, `id="swim-lanes-btn"`)
			themeIdx := strings.Index(body, `id="theme-toggle-btn"`)
			if notifIdx < 0 || swimIdx < 0 || themeIdx < 0 || !(notifIdx < swimIdx && swimIdx < themeIdx) {
				t.Errorf("expected #swim-lanes-btn in #settings-dropdown after #desktop-notif-btn and before #theme-toggle-btn")
			}

			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			var fnSources []string
			for _, fnName := range []string{
				"getEnabledSettingsItems",
				"updateSwimLanesButton",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			listenerMarker := `document.getElementById("swim-lanes-btn").addEventListener("click", `
			listenerIdx := strings.Index(body, listenerMarker)
			if listenerIdx < 0 {
				t.Fatalf("swim lanes click listener not found")
			}
			listenerRest := body[listenerIdx+len(listenerMarker):]
			arrowStart := strings.Index(listenerRest, "() => {")
			if arrowStart < 0 {
				t.Fatalf("swim lanes click listener arrow function not found")
			}
			braceStart := arrowStart + strings.Index(listenerRest[arrowStart:], "{")
			depth := 0
			listenerCallback := ""
			for i := braceStart; i < len(listenerRest); i++ {
				switch listenerRest[i] {
				case '{':
					depth++
				case '}':
					depth--
					if depth == 0 {
						listenerCallback = listenerRest[arrowStart : i+1]
					}
				}
				if listenerCallback != "" {
					break
				}
			}
			if listenerCallback == "" {
				t.Fatalf("swim lanes click listener closing brace not found")
			}

			script := strings.Join(fnSources, "\n") + "\nconst swimLanesClick = " + listenerCallback + ";\n" + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

function makeEl(id, hidden = false) {
  const attrs = new Map();
  return {
    id,
    hidden,
    disabled: false,
    textContent: "",
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; }
  };
}
const notifBtn = makeEl("desktop-notif-btn");
const swimBtn = makeEl("swim-lanes-btn");
const themeBtn = makeEl("theme-toggle-btn");
const keybindingsBtn = makeEl("keybindings-btn");
const swimText = makeEl("swim-lanes-text");
const elements = {
  "desktop-notif-btn": notifBtn,
  "swim-lanes-btn": swimBtn,
  "theme-toggle-btn": themeBtn,
  "keybindings-btn": keybindingsBtn,
  "swim-lanes-text": swimText
};
const document = {
  getElementById(id) { return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null; }
};
const state = { swimLanes: false, lastBoardSig: "" };
const savedSwimPrefs = [];
let renderAllCalls = 0;
function saveStoredSwimLanesPref(enabled) { savedSwimPrefs.push(enabled); }
function renderAll() { renderAllCalls++; }

const ids = getEnabledSettingsItems().map(el => el.id);
assert(JSON.stringify(ids) === JSON.stringify(["desktop-notif-btn", "swim-lanes-btn", "theme-toggle-btn", "keybindings-btn"]),
  "expected getEnabledSettingsItems to include swim-lanes-btn after desktop-notif-btn, got " + JSON.stringify(ids));

updateSwimLanesButton();
assert(swimBtn.getAttribute("aria-pressed") === "false", "off swim lanes should set aria-pressed=false");
assert(swimText.textContent === "Off", "off swim lanes should show Off, got " + swimText.textContent);

state.swimLanes = true;
updateSwimLanesButton();
assert(swimBtn.getAttribute("aria-pressed") === "true", "on swim lanes should set aria-pressed=true");
assert(swimText.textContent === "On", "on swim lanes should show On, got " + swimText.textContent);

// Clicking the menu item while the settings menu stays open must refresh the item immediately.
state.swimLanes = false;
state.lastBoardSig = "sig";
updateSwimLanesButton();
assert(swimText.textContent === "Off" && swimBtn.getAttribute("aria-pressed") === "false",
  "expected menu item reset to Off/false before click test");
swimLanesClick();
assert(state.swimLanes === true, "click should turn swim lanes on");
assert(savedSwimPrefs.length === 1 && savedSwimPrefs[0] === true, "click should persist on");
assert(state.lastBoardSig === "", "click should reset board sig");
assert(renderAllCalls === 1, "click should render board");
assert(swimText.textContent === "On", "click should immediately update menu text to On while menu stays open, got " + swimText.textContent);
assert(swimBtn.getAttribute("aria-pressed") === "true", "click should immediately update aria-pressed=true while menu stays open, got " + swimBtn.getAttribute("aria-pressed"));
swimLanesClick();
assert(state.swimLanes === false, "second click should turn swim lanes off");
assert(savedSwimPrefs.length === 2 && savedSwimPrefs[1] === false, "second click should persist off");
assert(renderAllCalls === 2, "second click should render board");
assert(swimText.textContent === "Off", "second click should immediately update menu text to Off, got " + swimText.textContent);
assert(swimBtn.getAttribute("aria-pressed") === "false", "second click should immediately update aria-pressed=false, got " + swimBtn.getAttribute("aria-pressed"));
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("swim lanes settings JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("keyboard navigation handles shortcuts, 2D card navigation, guards, and focus restoration across re-renders", func(t *testing.T) {
			if !strings.Contains(body, ".kcard:focus, .kcard:focus-visible") {
				t.Errorf("expected .kcard:focus, .kcard:focus-visible CSS rule in the UI source")
			}

			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			columnsSource, err := extractJSConstArray(body, "COLUMNS")
			if err != nil {
				t.Fatalf("extract COLUMNS: %v", err)
			}
			var fnSources []string
			for _, fnName := range []string{
				"shortID",
				"escapeHTML",
				"relativeTime",
				"stateIconSVG",
				"workflowBadgeHTML",
				"displayTaskTitle",
				"renderStepProgressHTML",
				"artifactsBadgeHTML",
				"renderRunCardHTML",
				"isTypingElement",
				"isSettingsMenuOpen",
				"isKeybindingsModalOpen",
				"isNewRunModalOpen",
				"isCancellableRun",
				"isCancelRunModalOpen",
				"isDeletableRun",
				"isDeleteRunModalOpen",
				"findCardElementByRunId",
				"renderBoardView",
				"closeSettingsMenu",
				"openKeybindingsModal",
				"closeKeybindingsModal",
				"openCancelRunModal",
				"closeCancelRunModal",
				"openDeleteRunModal",
				"closeDeleteRunModal",
				"openNewRunModal",
				"closeNewRunModal",
				"getNonEmptyCardColumns",
				"navigateBoardCards",
				"handleBoardKeydown",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			script := columnsSource + "\n" + strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const state = {
  runs: [],
  selectedRunId: null,
  focusedRunId: null,
  cancelTargetRunId: null,
  deleteTargetRunId: null,
  projectFilter: "",
  lastBoardSig: ""
};

const document = {
  activeElement: null,
  getElementById(id) {
    return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null;
  }
};

function makeFocusable(tagName, extra) {
  const el = Object.assign({
    tagName,
    hidden: false,
    value: "",
    focusCalls: [],
    blurCount: 0,
    scrollIntoViewCalls: [],
    focus(opts) {
      this.focusCalls.push(opts || null);
      document.activeElement = this;
    },
    blur() {
      this.blurCount++;
      if (document.activeElement === this) {
        document.activeElement = null;
      }
    },
    scrollIntoView(opts) {
      this.scrollIntoViewCalls.push(opts || null);
    }
  }, extra || {});
  return el;
}

const searchInput = makeFocusable("INPUT", { id: "search-input" });
const newRunModal = { id: "new-run-modal", hidden: true };
const newRunError = { id: "new-run-error", hidden: true, textContent: "" };
const modalEl = newRunModal;
const errEl = newRunError;
const newRunProject = makeFocusable("SELECT", { id: "new-run-project" });
const newRunInput = makeFocusable("TEXTAREA", { id: "new-run-input" });
const newRunInputEl = newRunInput;
const headerBtn = makeFocusable("BUTTON", { id: "theme-toggle-btn" });
const settingsBtn = makeFocusable("BUTTON", { id: "settings-btn", setAttribute() {} });
const settingsDropdown = { id: "settings-dropdown", hidden: true };
const keybindingsModal = { id: "keybindings-modal", hidden: true };
const keybindingsModalCloseBtn = makeFocusable("BUTTON", { id: "keybindings-modal-close-btn", textContent: "✕" });
const cancelRunModal = { id: "cancel-run-modal", hidden: true };
const cancelModalMessage = { id: "cancel-modal-message", textContent: "" };
const cancelModalCancelBtn = makeFocusable("BUTTON", { id: "cancel-modal-cancel-btn", disabled: false, textContent: "NO" });
const cancelModalConfirmBtn = makeFocusable("BUTTON", { id: "cancel-modal-confirm-btn", disabled: false, textContent: "YES" });
const cancelModalCloseBtn = makeFocusable("BUTTON", { id: "cancel-modal-close-btn", disabled: false, textContent: "✕" });
const drawerCancelBtn = makeFocusable("BUTTON", { id: "drawer-cancel-btn", disabled: false, hidden: false });
const waitingAnswerInput = makeFocusable("TEXTAREA", { id: "waiting-answer-input" });
const deleteRunModal = { id: "delete-run-modal", hidden: true };
const deleteModalMessage = { id: "delete-modal-message", textContent: "" };
const deleteModalCancelBtn = makeFocusable("BUTTON", { id: "delete-modal-cancel-btn", disabled: false, textContent: "NO" });
const deleteModalConfirmBtn = makeFocusable("BUTTON", { id: "delete-modal-confirm-btn", disabled: false, textContent: "YES" });
const deleteModalCloseBtn = makeFocusable("BUTTON", { id: "delete-modal-close-btn", disabled: false, textContent: "✕" });
const drawerDeleteBtn = makeFocusable("BUTTON", { id: "drawer-delete-btn", hidden: false, disabled: false });

let cardNodesByCol = {};
let cardsByCol = {};
let allCardNodes = [];

const boardEl = {
  _html: "",
  get innerHTML() { return this._html; },
  set innerHTML(html) {
    this._html = html;
    cardNodesByCol = {};
    cardsByCol = {};
    allCardNodes = [];
    // Parse rendered columns/lane cells and cards so querySelectorAll works against renderBoardView output
    const scanRegex = /<div class="(?:col-body|lane-cell)" data-col="([^"]+)"|<article class="kcard[^"]*" data-run-id="([^"]+)"/g;
    let currentCol = null;
    let match;
    while ((match = scanRegex.exec(html)) !== null) {
      if (match[1]) {
        currentCol = match[1];
        if (!cardsByCol[currentCol]) cardsByCol[currentCol] = [];
      } else {
        const cardEl = makeFocusable("ARTICLE", { dataset: { runId: match[2] } });
        allCardNodes.push(cardEl);
        if (currentCol) cardsByCol[currentCol].push(cardEl);
      }
    }
    for (const colKey of Object.keys(cardsByCol)) {
      const cards = cardsByCol[colKey];
      cardNodesByCol[colKey] = {
        dataset: { col: colKey },
        scrollTop: 0,
        querySelectorAll(sel) {
          if (sel === ".kcard[data-run-id]") return cards;
          return [];
        }
      };
    }
    // Simulate DOM replacement clearing activeElement if the old card was destroyed
    if (document.activeElement && document.activeElement.dataset && document.activeElement.dataset.runId) {
      document.activeElement = null;
    }
  },
  querySelectorAll(sel) {
    const colMatch = /^\[data-col="([^"]+)"\] \.kcard\[data-run-id\]$/.exec(sel);
    if (colMatch) {
      return cardsByCol[colMatch[1]] || [];
    }
    if (sel === ".col-body[data-col]") {
      return Object.values(cardNodesByCol);
    }
    if (sel === ".kcard[data-run-id]") {
      return allCardNodes;
    }
    return [];
  }
};

const elements = {
  "board-view": boardEl,
  "search-input": searchInput,
  "new-run-modal": newRunModal,
  "new-run-error": newRunError,
  "new-run-project": newRunProject,
  "new-run-input": newRunInput,
  "settings-btn": settingsBtn,
  "settings-dropdown": settingsDropdown,
  "keybindings-modal": keybindingsModal,
  "keybindings-modal-close-btn": keybindingsModalCloseBtn,
  "cancel-run-modal": cancelRunModal,
  "cancel-modal-message": cancelModalMessage,
  "cancel-modal-cancel-btn": cancelModalCancelBtn,
  "cancel-modal-confirm-btn": cancelModalConfirmBtn,
  "cancel-modal-close-btn": cancelModalCloseBtn,
  "drawer-cancel-btn": drawerCancelBtn,
  "waiting-answer-input": waitingAnswerInput,
  "delete-run-modal": deleteRunModal,
  "delete-modal-message": deleteModalMessage,
  "delete-modal-cancel-btn": deleteModalCancelBtn,
  "delete-modal-confirm-btn": deleteModalConfirmBtn,
  "delete-modal-close-btn": deleteModalCloseBtn,
  "drawer-delete-btn": drawerDeleteBtn
};

const selectedRunCalls = [];
function selectRun(runId) {
  selectedRunCalls.push(runId);
  state.selectedRunId = runId;
}
let confirmCancelCalls = 0;
function confirmCancelRun() {
  confirmCancelCalls++;
}
let directCancelCalls = 0;
let directCancelIds = [];
function directCancelRun(runId) {
  directCancelCalls++;
  directCancelIds.push(runId);
}
let confirmDeleteCalls = 0;
function confirmDeleteRun() {
  confirmDeleteCalls++;
}
function syncNewRunComposer() {}

function makeKeyEvent(key, overrides) {
  let prevented = false;
  return Object.assign({
    key,
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    isComposing: false,
    target: document.activeElement || { tagName: "BODY" },
    preventDefault() { prevented = true; },
    get defaultPrevented() { return prevented; }
  }, overrides || {});
}

// 1. '/' focuses search input and calls preventDefault
const slashEv = makeKeyEvent("/");
handleBoardKeydown(slashEv);
assert(slashEv.defaultPrevented, "'/' should call preventDefault");
assert(document.activeElement === searchInput, "'/' should focus #search-input");

// 2. While typing in #search-input, board shortcuts ('n', 'j', '/', Space) are ignored
const jInSearch = makeKeyEvent("j", { target: searchInput });
handleBoardKeydown(jInSearch);
assert(!jInSearch.defaultPrevented && state.focusedRunId === null, "'j' inside #search-input must be ignored");

const nInSearch = makeKeyEvent("n", { target: searchInput });
handleBoardKeydown(nInSearch);
assert(!nInSearch.defaultPrevented && newRunModal.hidden === true, "'n' inside #search-input must be ignored");

// 3. Escape blurs #search-input
const escSearch = makeKeyEvent("Escape", { target: searchInput });
handleBoardKeydown(escSearch);
assert(document.activeElement === null && searchInput.blurCount === 1, "Escape should blur #search-input");

// 4. 'n' opens #new-run-modal and calls preventDefault
const nEv = makeKeyEvent("n");
handleBoardKeydown(nEv);
assert(nEv.defaultPrevented, "'n' should call preventDefault");
assert(newRunModal.hidden === false, "'n' should open #new-run-modal");
assert(document.activeElement === newRunInput, "openNewRunModal should focus #new-run-input");

// 5. While #new-run-modal is open, board shortcuts are suppressed; Escape closes modal
document.activeElement = null;
const jWhileModal = makeKeyEvent("j");
handleBoardKeydown(jWhileModal);
assert(!jWhileModal.defaultPrevented && state.focusedRunId === null, "navigation must be suppressed while modal is open");

const slashWhileModal = makeKeyEvent("/");
handleBoardKeydown(slashWhileModal);
assert(!slashWhileModal.defaultPrevented && document.activeElement !== searchInput, "'/' must be suppressed while modal is open");

const escModal = makeKeyEvent("Escape");
handleBoardKeydown(escModal);
assert(newRunModal.hidden === true, "Escape should close #new-run-modal");

// 6. Composing or modifier keys (Ctrl/Meta/Alt) suppress shortcuts
const ctrlN = makeKeyEvent("n", { ctrlKey: true });
handleBoardKeydown(ctrlN);
assert(!ctrlN.defaultPrevented && newRunModal.hidden === true, "Ctrl+n must be ignored");

const metaSlash = makeKeyEvent("/", { metaKey: true });
handleBoardKeydown(metaSlash);
assert(!metaSlash.defaultPrevented && document.activeElement !== searchInput, "Meta+/ must be ignored");

const altJ = makeKeyEvent("j", { altKey: true });
handleBoardKeydown(altJ);
assert(!altJ.defaultPrevented, "Alt+j must be ignored");

const composingN = makeKeyEvent("n", { isComposing: true });
handleBoardKeydown(composingN);
assert(!composingN.defaultPrevented && newRunModal.hidden === true, "composing event must be ignored");

// 6b. While the settings menu is open, board navigation is suppressed (the menu owns ArrowUp/ArrowDown)
settingsDropdown.hidden = false;
assert(isSettingsMenuOpen(), "harness: settings menu should read as open");
const jWhileSettings = makeKeyEvent("j", { target: headerBtn });
handleBoardKeydown(jWhileSettings);
assert(!jWhileSettings.defaultPrevented && state.focusedRunId === null,
  "board navigation must be suppressed while the settings menu is open");
settingsDropdown.hidden = true;

// 7. Navigation with no visible cards is a no-op
renderBoardView([]);
const jEmpty = makeKeyEvent("j");
handleBoardKeydown(jEmpty);
assert(jEmpty.defaultPrevented && state.focusedRunId === null && document.activeElement === null,
  "navigation on empty board should be a no-op");

// 8. 2D navigation across non-empty columns (skips empty columns, clamps at all 4 edges)
// Board layout:
// - queued: empty
// - running: [r1, r2, r3]
// - waiting_for_user: empty
// - succeeded: [s1]
// - failed: [f1, f2]
const boardRuns = [
  { id: "r1", project: "lassie", status: "running", task: { title: "Run 1" }, steps: [] },
  { id: "r2", project: "lassie", status: "running", task: { title: "Run 2" }, steps: [] },
  { id: "r3", project: "lassie", status: "running", task: { title: "Run 3" }, steps: [] },
  { id: "s1", project: "lassie", status: "succeeded", task: { title: "Succ 1" }, steps: [] },
  { id: "f1", project: "lassie", status: "failed", task: { title: "Fail 1" }, steps: [] },
  { id: "f2", project: "lassie", status: "cancelled", task: { title: "Cancel 2" }, steps: [] }
];
state.runs = boardRuns;
renderBoardView(boardRuns);

// Initial entry when nothing is focused: first card (row 0) of first non-empty column (r1 in running, skipping empty queued)
handleBoardKeydown(makeKeyEvent("j"));
assert(state.focusedRunId === "r1" && document.activeElement && document.activeElement.dataset.runId === "r1",
  "initial navigation should focus first card of first non-empty column (r1), got " + state.focusedRunId);
assert(document.activeElement.scrollIntoViewCalls.length === 1 &&
  document.activeElement.scrollIntoViewCalls[0].block === "nearest" &&
  document.activeElement.scrollIntoViewCalls[0].inline === "nearest",
  "key navigation should call scrollIntoView({block:'nearest', inline:'nearest'})");

// Clamp at top edge (k / ArrowUp on row 0 stays on r1)
handleBoardKeydown(makeKeyEvent("k"));
assert(state.focusedRunId === "r1", "k at top edge should clamp to r1");
handleBoardKeydown(makeKeyEvent("ArrowUp"));
assert(state.focusedRunId === "r1", "ArrowUp at top edge should clamp to r1");

// Clamp at left edge (h / ArrowLeft on first non-empty col stays on r1)
handleBoardKeydown(makeKeyEvent("h"));
assert(state.focusedRunId === "r1", "h at left edge should clamp to r1");
handleBoardKeydown(makeKeyEvent("ArrowLeft"));
assert(state.focusedRunId === "r1", "ArrowLeft at left edge should clamp to r1");

// Move down within running column: r1 -> r2 -> r3 -> clamped at r3
handleBoardKeydown(makeKeyEvent("j"));
assert(state.focusedRunId === "r2", "j should move from r1 to r2");
handleBoardKeydown(makeKeyEvent("ArrowDown"));
assert(state.focusedRunId === "r3", "ArrowDown should move from r2 to r3");
handleBoardKeydown(makeKeyEvent("j"));
assert(state.focusedRunId === "r3", "j at bottom edge should clamp to r3");

// Move right from r3 (row 2): skips empty waiting_for_user column, lands in succeeded (len 1) at min(2, 0) = s1
handleBoardKeydown(makeKeyEvent("l"));
assert(state.focusedRunId === "s1", "l from r3 should skip empty waiting_for_user and clamp row to s1, got " + state.focusedRunId);

// Move right from s1 (row 0) -> failed column row 0 (f1)
handleBoardKeydown(makeKeyEvent("ArrowRight"));
assert(state.focusedRunId === "f1", "ArrowRight from s1 should move to f1, got " + state.focusedRunId);

// Move down to f2 (row 1), then clamp at right edge (l / ArrowRight on last non-empty col stays on f2)
handleBoardKeydown(makeKeyEvent("j"));
assert(state.focusedRunId === "f2", "j should move from f1 to f2");
handleBoardKeydown(makeKeyEvent("l"));
assert(state.focusedRunId === "f2", "l at right edge should clamp to f2");

// Move left from f2 (row 1) -> succeeded column has length 1 -> clamps to row 0 (s1)
handleBoardKeydown(makeKeyEvent("h"));
assert(state.focusedRunId === "s1", "h from f2 (row 1) should clamp to s1 (row 0), got " + state.focusedRunId);

// Move left from s1 (row 0) -> skips empty waiting_for_user -> running column row 0 (r1)
handleBoardKeydown(makeKeyEvent("ArrowLeft"));
assert(state.focusedRunId === "r1", "ArrowLeft from s1 should skip empty waiting_for_user and focus r1, got " + state.focusedRunId);

// 9. Focus restored after renderBoardView re-render with focus({preventScroll: true})
state.lastBoardSig = "";
renderBoardView(boardRuns);
assert(document.activeElement && document.activeElement.dataset.runId === "r1",
  "renderBoardView should restore focus to state.focusedRunId (r1)");
const lastFocusOpts = document.activeElement.focusCalls[document.activeElement.focusCalls.length - 1];
assert(lastFocusOpts && lastFocusOpts.preventScroll === true,
  "renderBoardView focus restoration should pass { preventScroll: true }");

// 10. Space opens the focused run and calls preventDefault (Enter also works)
const spaceEv = makeKeyEvent(" ");
handleBoardKeydown(spaceEv);
assert(spaceEv.defaultPrevented, "Space on focused card must call preventDefault to prevent page scroll");
assert(state.selectedRunId === "r1" && selectedRunCalls[selectedRunCalls.length - 1] === "r1",
  "Space should call selectRun('r1')");

// 11. While drawer is open (state.selectedRunId set), board shortcuts are suppressed; Escape closes drawer and restores card focus
const jWhileDrawer = makeKeyEvent("j");
handleBoardKeydown(jWhileDrawer);
assert(!jWhileDrawer.defaultPrevented && state.focusedRunId === "r1", "navigation must be suppressed while drawer is open");

const nWhileDrawer = makeKeyEvent("n");
handleBoardKeydown(nWhileDrawer);
assert(!nWhileDrawer.defaultPrevented && newRunModal.hidden === true, "'n' must be suppressed while drawer is open");

document.activeElement = null;
const escDrawer = makeKeyEvent("Escape");
handleBoardKeydown(escDrawer);
assert(state.selectedRunId === null, "Escape should close drawer via selectRun(null)");
assert(document.activeElement && document.activeElement.dataset.runId === "r1",
  "closing drawer with Escape should restore focus to the visible focused card (r1)");

// Enter also opens the focused card
const enterEv = makeKeyEvent("Enter");
handleBoardKeydown(enterEv);
assert(enterEv.defaultPrevented && state.selectedRunId === "r1", "Enter on focused card should call selectRun('r1')");
handleBoardKeydown(makeKeyEvent("Escape"));
assert(state.selectedRunId === null, "Escape closes drawer again");

// 12. Space/Enter while focus is on a non-card element (header <button> or null/body) with state.focusedRunId set must NOT preventDefault or call selectRun
const selectCountBefore = selectedRunCalls.length;
headerBtn.focus();
assert(state.focusedRunId === "r1" && document.activeElement === headerBtn, "precondition: focusedRunId set while header button is activeElement");
const spaceOnBtn = makeKeyEvent(" ", { target: headerBtn });
handleBoardKeydown(spaceOnBtn);
assert(!spaceOnBtn.defaultPrevented && selectedRunCalls.length === selectCountBefore && state.selectedRunId === null,
  "Space on header button must not call preventDefault or selectRun");
const enterOnBtn = makeKeyEvent("Enter", { target: headerBtn });
handleBoardKeydown(enterOnBtn);
assert(!enterOnBtn.defaultPrevented && selectedRunCalls.length === selectCountBefore && state.selectedRunId === null,
  "Enter on header button must not call preventDefault or selectRun");

// renderBoardView while focus is on header button (and state.focusedRunId set) must not steal focus back to any card
state.lastBoardSig = "";
renderBoardView(boardRuns);
assert(document.activeElement === headerBtn, "renderBoardView must not move focus away from header button to a card");

// Same checks when document.activeElement is null/body while state.focusedRunId is set
document.activeElement = null;
const spaceOnBody = makeKeyEvent(" ");
handleBoardKeydown(spaceOnBody);
assert(!spaceOnBody.defaultPrevented && selectedRunCalls.length === selectCountBefore && state.selectedRunId === null,
  "Space on body/null activeElement must not call preventDefault or selectRun");
const enterOnBody = makeKeyEvent("Enter");
handleBoardKeydown(enterOnBody);
assert(!enterOnBody.defaultPrevented && selectedRunCalls.length === selectCountBefore && state.selectedRunId === null,
  "Enter on body/null activeElement must not call preventDefault or selectRun");
state.lastBoardSig = "";
renderBoardView(boardRuns);
assert(document.activeElement === null, "renderBoardView with null activeElement must not yank focus to a card");

// Refocus r1 card to test Escape on focused card
findCardElementByRunId("r1").focus();

// 13. Escape when a .kcard is focused blurs the card and clears state.focusedRunId
assert(document.activeElement && document.activeElement.dataset.runId === "r1", "r1 should be focused before card Escape");
const escCard = makeKeyEvent("Escape");
handleBoardKeydown(escCard);
assert(document.activeElement === null && state.focusedRunId === null,
  "Escape with focused card should blur card and clear state.focusedRunId");

// 14. state.focusedRunId is cleared when the focused run is no longer in the rendered board
handleBoardKeydown(makeKeyEvent("j"));
assert(state.focusedRunId === "r1", "r1 should be focused again");
state.lastBoardSig = "";
renderBoardView(boardRuns.filter(r => r.id !== "r1"));
assert(state.focusedRunId === null, "state.focusedRunId must be cleared when the focused run is no longer in the rendered board");

// 15. 'd' shortcut opens delete confirmation modal only for a focused settled card (succeeded, failed, cancelled)
const fullRuns = [
  { id: "q1", project: "lassie", status: "queued", task: { title: "Queue 1" }, steps: [] },
  { id: "r1", project: "lassie", status: "running", task: { title: "Run 1" }, steps: [] },
  { id: "w1", project: "lassie", status: "waiting_for_user", task: { title: "Wait 1" }, steps: [] },
  { id: "s1", project: "lassie", status: "succeeded", task: { title: "Succ 1" }, steps: [] },
  { id: "f1", project: "lassie", status: "failed", task: { title: "Fail 1" }, steps: [] },
  { id: "f2", project: "lassie", status: "cancelled", task: { title: "Cancel 2" }, steps: [] }
];
state.runs = fullRuns;
state.lastBoardSig = "";
renderBoardView(fullRuns);

// 15a. No-op when no card is focused (even if state.focusedRunId is stale) or when focus is on header button
state.focusedRunId = "s1";
document.activeElement = null;
const dUnfocused = makeKeyEvent("d");
handleBoardKeydown(dUnfocused);
assert(!dUnfocused.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null,
  "'d' with null activeElement and stale focusedRunId must be a no-op");

headerBtn.focus();
const dOnHeaderBtn = makeKeyEvent("d", { target: headerBtn });
handleBoardKeydown(dOnHeaderBtn);
assert(!dOnHeaderBtn.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null,
  "'d' with focus on a non-card button must be a no-op");

// 15b. No-op (and no preventDefault) when focused card is non-settled (queued, running, waiting_for_user)
for (const nonSettledId of ["q1", "r1", "w1"]) {
  findCardElementByRunId(nonSettledId).focus();
  state.focusedRunId = nonSettledId;
  const dNonSettled = makeKeyEvent("d");
  handleBoardKeydown(dNonSettled);
  assert(!dNonSettled.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null,
    "'d' on non-settled run " + nonSettledId + " must not preventDefault or open modal");
}

// 15c. No-op when typing, modifiers held, IME composing, settings menu open, keybindings modal open, new-run modal open, or non-settled drawer open
findCardElementByRunId("s1").focus();
state.focusedRunId = "s1";

const dTyping = makeKeyEvent("d", { target: searchInput });
handleBoardKeydown(dTyping);
assert(!dTyping.defaultPrevented && deleteRunModal.hidden === true, "'d' while typing must be ignored");

for (const mod of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }, { isComposing: true }]) {
  const dMod = makeKeyEvent("d", mod);
  handleBoardKeydown(dMod);
  assert(!dMod.defaultPrevented && deleteRunModal.hidden === true, "'d' with modifier/IME " + JSON.stringify(mod) + " must be ignored");
}

settingsDropdown.hidden = false;
const dSettingsOpen = makeKeyEvent("d");
handleBoardKeydown(dSettingsOpen);
assert(!dSettingsOpen.defaultPrevented && deleteRunModal.hidden === true, "'d' while settings menu is open must be ignored");
settingsDropdown.hidden = true;

keybindingsModal.hidden = false;
const dKeybindingsOpen = makeKeyEvent("d");
handleBoardKeydown(dKeybindingsOpen);
assert(!dKeybindingsOpen.defaultPrevented && deleteRunModal.hidden === true, "'d' while keybindings modal is open must be ignored");
keybindingsModal.hidden = true;

newRunModal.hidden = false;
const dNewRunOpen = makeKeyEvent("d");
handleBoardKeydown(dNewRunOpen);
assert(!dNewRunOpen.defaultPrevented && deleteRunModal.hidden === true, "'d' while new-run modal is open must be ignored");
newRunModal.hidden = true;

for (const nonSettledId of ["q1", "r1", "w1"]) {
  state.selectedRunId = nonSettledId;
  document.activeElement = null;
  cancelRunModal.hidden = true;
  state.cancelTargetRunId = null;
  const dNonSettledDrawer = makeKeyEvent("d");
  handleBoardKeydown(dNonSettledDrawer);
  assert(dNonSettledDrawer.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null &&
    cancelRunModal.hidden === false && state.cancelTargetRunId === nonSettledId,
    "'d' while non-settled drawer " + nonSettledId + " is open must open the cancel modal, not the delete modal");
  closeCancelRunModal();
}

// Typing in #waiting-answer-input, modifiers, IME, or overlay modals open suppress 'd' even when a settled drawer is open
state.selectedRunId = "s1";
waitingAnswerInput.focus();
const dInWaitingInput = makeKeyEvent("d", { target: waitingAnswerInput });
handleBoardKeydown(dInWaitingInput);
assert(!dInWaitingInput.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null,
  "'d' while typing in #waiting-answer-input must be ignored");
waitingAnswerInput.blur();

for (const mod of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }, { isComposing: true }]) {
  const dDrawerMod = makeKeyEvent("d", mod);
  handleBoardKeydown(dDrawerMod);
  assert(!dDrawerMod.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null,
    "'d' in drawer with modifier/IME " + JSON.stringify(mod) + " must be ignored");
}

settingsDropdown.hidden = false;
const dDrawerSettingsOpen = makeKeyEvent("d");
handleBoardKeydown(dDrawerSettingsOpen);
assert(!dDrawerSettingsOpen.defaultPrevented && deleteRunModal.hidden === true, "'d' in drawer while settings menu is open must be ignored");
settingsDropdown.hidden = true;

keybindingsModal.hidden = false;
const dDrawerKeybindingsOpen = makeKeyEvent("d");
handleBoardKeydown(dDrawerKeybindingsOpen);
assert(!dDrawerKeybindingsOpen.defaultPrevented && deleteRunModal.hidden === true, "'d' in drawer while keybindings modal is open must be ignored");
keybindingsModal.hidden = true;

newRunModal.hidden = false;
const dDrawerNewRunOpen = makeKeyEvent("d");
handleBoardKeydown(dDrawerNewRunOpen);
assert(!dDrawerNewRunOpen.defaultPrevented && deleteRunModal.hidden === true, "'d' in drawer while new-run modal is open must be ignored");
newRunModal.hidden = true;

state.selectedRunId = null;

// 15d. 'd' on focused settled cards (succeeded, failed, cancelled) opens delete modal, leaves drawer closed, focuses NO, and 'n' / Escape cancel and restore card focus
for (const settledId of ["s1", "f1", "f2"]) {
  const cardEl = findCardElementByRunId(settledId);
  cardEl.focus();
  const focusCallsBefore = cardEl.focusCalls.length;
  const dSettled = makeKeyEvent("d");
  handleBoardKeydown(dSettled);
  assert(dSettled.defaultPrevented, "'d' on settled card " + settledId + " should call preventDefault");
  assert(deleteRunModal.hidden === false, "'d' on settled card " + settledId + " should open #delete-run-modal");
  assert(state.deleteTargetRunId === settledId, "state.deleteTargetRunId should be " + settledId + ", got " + state.deleteTargetRunId);
  assert(state.selectedRunId === null, "'d' from board must leave drawer closed (state.selectedRunId === null)");
  assert(document.activeElement === deleteModalCancelBtn, "opening delete modal should focus NO (#delete-modal-cancel-btn)");

  // While delete modal is open, board shortcuts ('j', '/', 'd') are suppressed
  const jInDelModal = makeKeyEvent("j");
  handleBoardKeydown(jInDelModal);
  assert(!jInDelModal.defaultPrevented && state.focusedRunId === settledId, "'j' must be suppressed while delete modal is open");

  // Dismiss with 'n' for s1/f1 and 'Escape' for f2; verify focus restores to card with { preventScroll: true }
  const dismissKey = settledId === "f2" ? "Escape" : "n";
  const dismissEv = makeKeyEvent(dismissKey);
  handleBoardKeydown(dismissEv);
  assert(dismissEv.defaultPrevented, dismissKey + " in delete modal should call preventDefault");
  assert(deleteRunModal.hidden === true && state.deleteTargetRunId === null, dismissKey + " should close delete modal and clear deleteTargetRunId");
  assert(document.activeElement === cardEl, dismissKey + " should restore focus to card " + settledId);
  const restoredOpts = cardEl.focusCalls[cardEl.focusCalls.length - 1];
  assert(cardEl.focusCalls.length === focusCallsBefore + 1 && restoredOpts && restoredOpts.preventScroll === true,
    "closing delete modal from board should restore card focus with { preventScroll: true }");
}

// 15e. 'y' while delete modal is open calls preventDefault and triggers confirmDeleteRun()
findCardElementByRunId("s1").focus();
handleBoardKeydown(makeKeyEvent("d"));
assert(deleteRunModal.hidden === false, "delete modal should open for 'y' test");
const yEv = makeKeyEvent("y");
handleBoardKeydown(yEv);
assert(yEv.defaultPrevented && confirmDeleteCalls === 1, "'y' in delete modal should call preventDefault and confirmDeleteRun()");
closeDeleteRunModal();

// 15f. 'd' while a settled run drawer (s1, f1, f2) is open opens delete modal, keeps drawer open, focuses NO; 'n' / Escape cancel and restore focus to #drawer-delete-btn with { preventScroll: true }; 'd' then 'y' confirms
for (const settledId of ["s1", "f1", "f2"]) {
  state.selectedRunId = settledId;
  document.activeElement = null;
  drawerDeleteBtn.hidden = false;
  const focusCallsBefore = drawerDeleteBtn.focusCalls.length;
  const dDrawerSettled = makeKeyEvent("d");
  handleBoardKeydown(dDrawerSettled);
  assert(dDrawerSettled.defaultPrevented, "'d' with settled drawer " + settledId + " open should call preventDefault");
  assert(deleteRunModal.hidden === false, "'d' with settled drawer " + settledId + " open should open #delete-run-modal");
  assert(state.deleteTargetRunId === settledId, "state.deleteTargetRunId should be " + settledId + ", got " + state.deleteTargetRunId);
  assert(state.selectedRunId === settledId, "drawer must stay open while delete confirmation modal is open");
  assert(document.activeElement === deleteModalCancelBtn, "opening delete modal from drawer should focus NO (#delete-modal-cancel-btn)");

  const dismissKey = settledId === "f2" ? "Escape" : "n";
  const dismissEv = makeKeyEvent(dismissKey);
  handleBoardKeydown(dismissEv);
  assert(dismissEv.defaultPrevented, dismissKey + " in delete modal from drawer should call preventDefault");
  assert(deleteRunModal.hidden === true && state.deleteTargetRunId === null, dismissKey + " should close delete modal and clear deleteTargetRunId");
  assert(state.selectedRunId === settledId, dismissKey + " on delete modal must leave drawer open");
  assert(document.activeElement === drawerDeleteBtn, dismissKey + " should restore focus to #drawer-delete-btn");
  const restoredOpts = drawerDeleteBtn.focusCalls[drawerDeleteBtn.focusCalls.length - 1];
  assert(drawerDeleteBtn.focusCalls.length === focusCallsBefore + 1 && restoredOpts && restoredOpts.preventScroll === true,
    "closing delete modal with drawer open should restore #drawer-delete-btn focus with { preventScroll: true }");
}

state.selectedRunId = "s1";
document.activeElement = null;
handleBoardKeydown(makeKeyEvent("d"));
assert(deleteRunModal.hidden === false && state.deleteTargetRunId === "s1", "delete modal should open from drawer for 'd' then 'y' test");
const yFromDrawerEv = makeKeyEvent("y");
handleBoardKeydown(yFromDrawerEv);
assert(yFromDrawerEv.defaultPrevented && confirmDeleteCalls === 2, "'d' then 'y' from drawer should call preventDefault and confirmDeleteRun()");
closeDeleteRunModal();
// 16. Board 'c' is always a no-op when the detail modal is closed; board 'x' mirrors 'd'
state.runs = fullRuns;
state.selectedRunId = null;
state.cancelTargetRunId = null;
state.deleteTargetRunId = null;
cancelRunModal.hidden = true;
deleteRunModal.hidden = true;
for (const anyRunId of ["q1", "r1", "w1", "s1", "f1", "f2"]) {
  findCardElementByRunId(anyRunId).focus();
  state.focusedRunId = anyRunId;
  const beforeDirectCancel = directCancelCalls;
  const cBoard = makeKeyEvent("c");
  handleBoardKeydown(cBoard);
  assert(!cBoard.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
    state.cancelTargetRunId === null && state.deleteTargetRunId === null &&
    directCancelCalls === beforeDirectCancel,
    "'c' on board card " + anyRunId + " with drawer closed must be a no-op");
}

// 16b. Board 'x' on focused active cards opens cancel modal; on focused settled cards opens delete modal
for (const activeId of ["q1", "r1", "w1"]) {
  findCardElementByRunId(activeId).focus();
  state.focusedRunId = activeId;
  state.selectedRunId = null;
  cancelRunModal.hidden = true;
  deleteRunModal.hidden = true;
  state.cancelTargetRunId = null;
  state.deleteTargetRunId = null;
  const beforeDirectCancel = directCancelCalls;
  const xActive = makeKeyEvent("x");
  handleBoardKeydown(xActive);
  assert(xActive.defaultPrevented, "'x' on active card " + activeId + " should call preventDefault");
  assert(cancelRunModal.hidden === false && state.cancelTargetRunId === activeId,
    "'x' on active card " + activeId + " should open cancel modal for that run");
  assert(deleteRunModal.hidden === true && state.deleteTargetRunId === null,
    "'x' on active card " + activeId + " must not open delete modal");
  assert(state.selectedRunId === null, "'x' from board must leave drawer closed");
  assert(directCancelCalls === beforeDirectCancel, "'x' on active card must not directly cancel");
  assert(document.activeElement === cancelModalCancelBtn, "opening cancel modal via 'x' on board should focus NO");
  const dismissEv = makeKeyEvent(activeId === "w1" ? "Escape" : "n");
  handleBoardKeydown(dismissEv);
  assert(dismissEv.defaultPrevented && cancelRunModal.hidden === true && state.cancelTargetRunId === null,
    "dismissing cancel modal opened by board 'x' for " + activeId + " should close it");
  const restoredCard = findCardElementByRunId(activeId);
  assert(document.activeElement === restoredCard,
    "dismissing cancel modal opened by board 'x' should restore focus to card " + activeId);
}

for (const settledId of ["s1", "f1", "f2"]) {
  const cardEl = findCardElementByRunId(settledId);
  cardEl.focus();
  state.focusedRunId = settledId;
  state.selectedRunId = null;
  cancelRunModal.hidden = true;
  deleteRunModal.hidden = true;
  state.cancelTargetRunId = null;
  state.deleteTargetRunId = null;
  const xSettled = makeKeyEvent("x");
  handleBoardKeydown(xSettled);
  assert(xSettled.defaultPrevented, "'x' on settled card " + settledId + " should call preventDefault");
  assert(deleteRunModal.hidden === false && state.deleteTargetRunId === settledId,
    "'x' on settled card " + settledId + " should open delete modal for that run");
  assert(cancelRunModal.hidden === true && state.cancelTargetRunId === null,
    "'x' on settled card " + settledId + " must not open cancel modal");
  assert(state.selectedRunId === null, "'x' from board must leave drawer closed");
  assert(document.activeElement === deleteModalCancelBtn, "opening delete modal via 'x' on board should focus NO");
  const dismissEv = makeKeyEvent(settledId === "f2" ? "Escape" : "n");
  handleBoardKeydown(dismissEv);
  assert(dismissEv.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null,
    "dismissing delete modal opened by board 'x' for " + settledId + " should close it");
  assert(document.activeElement === cardEl, "dismissing delete modal opened by board 'x' should restore card focus");
}

// 17. Drawer open on active runs: 'c' cancels directly with no modal; 'd' and 'x' open cancel modal and focus NO
drawerCancelBtn.hidden = false;
drawerDeleteBtn.hidden = false;
for (const cancellableId of ["q1", "r1", "w1"]) {
  state.selectedRunId = cancellableId;
  state.focusedRunId = null;
  document.activeElement = null;
  cancelRunModal.hidden = true;
  deleteRunModal.hidden = true;
  state.cancelTargetRunId = null;
  state.deleteTargetRunId = null;
  const beforeDirectCancel = directCancelCalls;
  const cDirectEv = makeKeyEvent("c");
  handleBoardKeydown(cDirectEv);
  assert(cDirectEv.defaultPrevented, "'c' with drawer open for active run " + cancellableId + " should call preventDefault");
  assert(directCancelCalls === beforeDirectCancel + 1 && directCancelIds[directCancelIds.length - 1] === cancellableId,
    "'c' with drawer open for active run " + cancellableId + " should call directCancelRun with that id");
  assert(cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
    state.cancelTargetRunId === null && state.deleteTargetRunId === null,
    "'c' with drawer open for active run " + cancellableId + " must not open a modal");
  assert(state.selectedRunId === cancellableId, "'c' must leave the drawer open");

  for (const key of ["d", "x"]) {
    state.selectedRunId = cancellableId;
    document.activeElement = null;
    cancelRunModal.hidden = true;
    deleteRunModal.hidden = true;
    state.cancelTargetRunId = null;
    state.deleteTargetRunId = null;
    const beforeModalDirect = directCancelCalls;
    const ev = makeKeyEvent(key);
    handleBoardKeydown(ev);
    assert(ev.defaultPrevented, "'" + key + "' with drawer open for active run " + cancellableId + " should call preventDefault");
    assert(cancelRunModal.hidden === false && state.cancelTargetRunId === cancellableId,
      "'" + key + "' with drawer open for " + cancellableId + " should open #cancel-run-modal for that run");
    assert(deleteRunModal.hidden === true && state.deleteTargetRunId === null,
      "'" + key + "' in drawer for active run must not open delete modal");
    assert(directCancelCalls === beforeModalDirect, "'" + key + "' must not directly cancel");
    assert(document.activeElement === cancelModalCancelBtn,
      "opening cancel modal via '" + key + "' should focus NO (#cancel-modal-cancel-btn)");

    // Dismiss via 'n' or 'Escape' restores focus to #drawer-cancel-btn and keeps drawer open
    const dismissKey = (key === "x") ? (cancellableId === "r1" ? "Escape" : "n") : (cancellableId === "w1" ? "Escape" : "n");
    const dismissEv = makeKeyEvent(dismissKey);
    handleBoardKeydown(dismissEv);
    assert(dismissEv.defaultPrevented, dismissKey + " in cancel modal should call preventDefault");
    assert(cancelRunModal.hidden === true && state.cancelTargetRunId === null,
      dismissKey + " should close cancel modal and clear cancelTargetRunId");
    assert(state.selectedRunId === cancellableId, dismissKey + " on cancel modal must leave drawer open");
    assert(document.activeElement === drawerCancelBtn,
      dismissKey + " on cancel modal should restore focus to #drawer-cancel-btn");
  }
}

// 17b. Drawer open on settled runs: 'c' is a no-op; 'x' opens delete modal and focuses NO
for (const settledId of ["s1", "f1", "f2"]) {
  state.selectedRunId = settledId;
  state.focusedRunId = null;
  document.activeElement = null;
  cancelRunModal.hidden = true;
  deleteRunModal.hidden = true;
  state.cancelTargetRunId = null;
  state.deleteTargetRunId = null;
  const beforeDirectCancel = directCancelCalls;
  const cSettledEv = makeKeyEvent("c");
  handleBoardKeydown(cSettledEv);
  assert(!cSettledEv.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
    state.cancelTargetRunId === null && state.deleteTargetRunId === null &&
    directCancelCalls === beforeDirectCancel,
    "'c' with drawer open on settled run " + settledId + " must be a no-op");

  const xSettledEv = makeKeyEvent("x");
  handleBoardKeydown(xSettledEv);
  assert(xSettledEv.defaultPrevented, "'x' with drawer open on settled run " + settledId + " should call preventDefault");
  assert(deleteRunModal.hidden === false && state.deleteTargetRunId === settledId,
    "'x' with drawer open on settled run " + settledId + " should open delete modal for that run");
  assert(cancelRunModal.hidden === true && state.cancelTargetRunId === null,
    "'x' with drawer open on settled run " + settledId + " must not open cancel modal");
  assert(state.selectedRunId === settledId, "'x' with drawer open should keep drawer open");
  assert(document.activeElement === deleteModalCancelBtn,
    "opening delete modal via 'x' from drawer should focus NO (#delete-modal-cancel-btn)");

  const dismissKey = settledId === "f2" ? "Escape" : "n";
  const dismissEv = makeKeyEvent(dismissKey);
  handleBoardKeydown(dismissEv);
  assert(dismissEv.defaultPrevented, dismissKey + " in delete modal from drawer should call preventDefault");
  assert(deleteRunModal.hidden === true && state.deleteTargetRunId === null,
    dismissKey + " should close delete modal and clear deleteTargetRunId");
  assert(state.selectedRunId === settledId, dismissKey + " on delete modal must leave drawer open");
  assert(document.activeElement === drawerDeleteBtn,
    dismissKey + " on delete modal from drawer should restore focus to #drawer-delete-btn");
}

// 17c. 'c' and 'x' with drawer open are ignored while typing, with modifiers, during IME composition, or while overlays are open
for (const key of ["c", "x"]) {
  state.selectedRunId = "w1";
  cancelRunModal.hidden = true;
  deleteRunModal.hidden = true;
  state.cancelTargetRunId = null;
  state.deleteTargetRunId = null;
  waitingAnswerInput.focus();
  const beforeTypingDirect = directCancelCalls;
  const typingEv = makeKeyEvent(key, { target: waitingAnswerInput });
  handleBoardKeydown(typingEv);
  assert(!typingEv.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
    state.cancelTargetRunId === null && state.deleteTargetRunId === null &&
    directCancelCalls === beforeTypingDirect,
    "'" + key + "' while typing in #waiting-answer-input must be ignored");
  waitingAnswerInput.blur();
  document.activeElement = null;

  for (const mod of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }, { isComposing: true }]) {
    state.selectedRunId = "w1";
    cancelRunModal.hidden = true;
    deleteRunModal.hidden = true;
    state.cancelTargetRunId = null;
    state.deleteTargetRunId = null;
    const beforeModDirect = directCancelCalls;
    const modEv = makeKeyEvent(key, mod);
    handleBoardKeydown(modEv);
    assert(!modEv.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
      state.cancelTargetRunId === null && state.deleteTargetRunId === null &&
      directCancelCalls === beforeModDirect,
      "'" + key + "' with modifier/IME " + JSON.stringify(mod) + " must be ignored");
  }

  settingsDropdown.hidden = false;
  const beforeSettingsDirect = directCancelCalls;
  const settingsEv = makeKeyEvent(key);
  handleBoardKeydown(settingsEv);
  assert(!settingsEv.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
    directCancelCalls === beforeSettingsDirect,
    "'" + key + "' while settings menu is open must be ignored");
  settingsDropdown.hidden = true;

  keybindingsModal.hidden = false;
  const beforeKeybindingsDirect = directCancelCalls;
  const keybindingsEv = makeKeyEvent(key);
  handleBoardKeydown(keybindingsEv);
  assert(!keybindingsEv.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
    directCancelCalls === beforeKeybindingsDirect,
    "'" + key + "' while keybindings modal is open must be ignored");
  keybindingsModal.hidden = true;

  newRunModal.hidden = false;
  const beforeNewRunDirect = directCancelCalls;
  const newRunEv = makeKeyEvent(key);
  handleBoardKeydown(newRunEv);
  assert(!newRunEv.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
    directCancelCalls === beforeNewRunDirect,
    "'" + key + "' while new-run modal is open must be ignored");
  newRunModal.hidden = true;

  cancelRunModal.hidden = false;
  state.cancelTargetRunId = "w1";
  const beforeCancelModalDirect = directCancelCalls;
  const cancelModalEv = makeKeyEvent(key);
  handleBoardKeydown(cancelModalEv);
  assert(!cancelModalEv.defaultPrevented && cancelRunModal.hidden === false && state.cancelTargetRunId === "w1" &&
    deleteRunModal.hidden === true && directCancelCalls === beforeCancelModalDirect,
    "'" + key + "' while cancel modal is open must be ignored");
  cancelRunModal.hidden = true;
  state.cancelTargetRunId = null;

  deleteRunModal.hidden = false;
  state.deleteTargetRunId = "s1";
  const beforeDeleteModalDirect = directCancelCalls;
  const deleteModalEv = makeKeyEvent(key);
  handleBoardKeydown(deleteModalEv);
  assert(!deleteModalEv.defaultPrevented && deleteRunModal.hidden === false && state.deleteTargetRunId === "s1" &&
    cancelRunModal.hidden === true && directCancelCalls === beforeDeleteModalDirect,
    "'" + key + "' while delete modal is open must be ignored");
  deleteRunModal.hidden = true;
  state.deleteTargetRunId = null;
}
state.selectedRunId = null;

// 17d. Race guard: missing runs are no-ops; a run that settled since render gates 'x' as delete and 'c' as no-op
state.runs = fullRuns;
state.selectedRunId = "missing";
state.focusedRunId = null;
document.activeElement = null;
for (const key of ["c", "x"]) {
  cancelRunModal.hidden = true;
  deleteRunModal.hidden = true;
  state.cancelTargetRunId = null;
  state.deleteTargetRunId = null;
  const beforeMissingDirect = directCancelCalls;
  const missingEv = makeKeyEvent(key);
  handleBoardKeydown(missingEv);
  assert(!missingEv.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
    state.cancelTargetRunId === null && state.deleteTargetRunId === null &&
    directCancelCalls === beforeMissingDirect,
    "'" + key + "' for a run missing from state.runs must be a no-op");
}

state.lastBoardSig = "";
renderBoardView(fullRuns);
findCardElementByRunId("r1").focus();
state.focusedRunId = "r1";
state.selectedRunId = null;
state.runs = fullRuns.filter(r => r.id !== "r1");
const xMissingBoard = makeKeyEvent("x");
handleBoardKeydown(xMissingBoard);
assert(!xMissingBoard.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
  state.cancelTargetRunId === null && state.deleteTargetRunId === null,
  "'x' on a focused board card whose run disappeared from state.runs must be a no-op");

// Run was rendered as running, then settles in state.runs before keypress.
state.lastBoardSig = "";
state.runs = fullRuns;
renderBoardView(state.runs);
state.runs = state.runs.map(r => r.id === "r1" ? Object.assign({}, r, { status: "succeeded" }) : r);
state.selectedRunId = "r1";
document.activeElement = null;
cancelRunModal.hidden = true;
deleteRunModal.hidden = true;
state.cancelTargetRunId = null;
state.deleteTargetRunId = null;
const xSettledSinceRender = makeKeyEvent("x");
handleBoardKeydown(xSettledSinceRender);
assert(xSettledSinceRender.defaultPrevented, "'x' on a run settled since render should call preventDefault");
assert(deleteRunModal.hidden === false && state.deleteTargetRunId === "r1",
  "'x' on a run settled since render should open the delete modal");
assert(cancelRunModal.hidden === true && state.cancelTargetRunId === null,
  "'x' on a run settled since render must not open cancel modal");
const nAfterSettledSinceRender = makeKeyEvent("n");
handleBoardKeydown(nAfterSettledSinceRender);
assert(nAfterSettledSinceRender.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null,
  "dismissing delete modal opened after run settled since render should close it");

const beforeSettledSinceRenderDirect = directCancelCalls;
const cSettledSinceRender = makeKeyEvent("c");
handleBoardKeydown(cSettledSinceRender);
assert(!cSettledSinceRender.defaultPrevented && cancelRunModal.hidden === true && deleteRunModal.hidden === true &&
  directCancelCalls === beforeSettledSinceRenderDirect,
  "'c' on a run settled since render must be a no-op");

// Focused board card also switches to delete modal when its run settled since render.
state.selectedRunId = null;
state.lastBoardSig = "";
state.runs = fullRuns;
renderBoardView(state.runs);
state.runs = state.runs.map(r => r.id === "r1" ? Object.assign({}, r, { status: "succeeded" }) : r);
findCardElementByRunId("r1").focus();
state.focusedRunId = "r1";
deleteRunModal.hidden = true;
state.deleteTargetRunId = null;
const xBoardSettledSinceRender = makeKeyEvent("x");
handleBoardKeydown(xBoardSettledSinceRender);
assert(xBoardSettledSinceRender.defaultPrevented && deleteRunModal.hidden === false &&
  state.deleteTargetRunId === "r1" && cancelRunModal.hidden === true && state.cancelTargetRunId === null,
  "'x' on a focused board card settled since render should open the delete modal");
const nAfterBoardSettled = makeKeyEvent("n");
handleBoardKeydown(nAfterBoardSettled);
assert(nAfterBoardSettled.defaultPrevented && deleteRunModal.hidden === true && state.deleteTargetRunId === null,
  "dismissing board delete modal after run settled since render should close it");
state.runs = fullRuns;
state.selectedRunId = null;
state.focusedRunId = null;
document.activeElement = null;
cancelRunModal.hidden = true;
deleteRunModal.hidden = true;
state.cancelTargetRunId = null;
state.deleteTargetRunId = null;
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("keyboard navigation JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("cancel run confirmation modal handles open via click or d/x keys, direct c cancel, dismiss, busy state, error, and success keeping drawer open", func(t *testing.T) {
			for _, idWant := range []string{
				`id="cancel-run-modal"`,
				`id="cancel-modal-title"`,
				`id="cancel-modal-message"`,
				`id="cancel-modal-cancel-btn"`,
				`id="cancel-modal-confirm-btn"`,
				`id="cancel-modal-close-btn"`,
				`aria-label="No, keep run active"`,
				`title="Cancel (n / Esc)">NO</button>`,
				`aria-label="Yes, cancel run"`,
				`title="Confirm cancel (y)">YES</button>`,
			} {
				if !strings.Contains(body, idWant) {
					t.Errorf("expected %q in the UI source", idWant)
				}
			}

			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			var fnSources []string
			for _, fnName := range []string{
				"shortID",
				"isTypingElement",
				"isSettingsMenuOpen",
				"isKeybindingsModalOpen",
				"isNewRunModalOpen",
				"isCancellableRun",
				"isCancelRunModalOpen",
				"isDeletableRun",
				"isDeleteRunModalOpen",
				"findCardElementByRunId",
				"closeKeybindingsModal",
				"openCancelRunModal",
				"closeCancelRunModal",
				"confirmCancelRun",
				"directCancelRun",
				"openDeleteRunModal",
				"closeDeleteRunModal",
				"handleBoardKeydown",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			script := `
(async () => {
` + strings.Join(fnSources, "\n") + `
  const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

  const runId = "01a21e0c-bd67-7551-929c-f9fdf386a9ed";
  const expectedShort = "01a21e0c…a9ed";
  const expectedMessage = "Cancel run " + expectedShort + "?";

  const state = {
    runs: [
      { id: runId, status: "running" }
    ],
    selectedRunId: runId,
    focusedRunId: null,
    cancelTargetRunId: null,
    deleteTargetRunId: null
  };

  let focusedId = null;
  function makeBtn(id, text = "") {
    const el = {
      id,
      tagName: "BUTTON",
      hidden: false,
      disabled: false,
      textContent: text,
      focusCalls: [],
      focus(opts) {
        focusedId = id;
        this.focusCalls.push(opts || null);
        document.activeElement = el;
      }
    };
    return el;
  }

  const elements = {
    "cancel-run-modal": { hidden: true },
    "cancel-modal-message": { textContent: "" },
    "cancel-modal-confirm-btn": makeBtn("cancel-modal-confirm-btn", "YES"),
    "cancel-modal-cancel-btn": makeBtn("cancel-modal-cancel-btn", "NO"),
    "cancel-modal-close-btn": makeBtn("cancel-modal-close-btn", "✕"),
    "drawer-cancel-btn": makeBtn("drawer-cancel-btn", ""),
    "delete-run-modal": { hidden: true },
    "new-run-modal": { hidden: true },
    "keybindings-modal": { hidden: true },
    "settings-dropdown": { hidden: true },
    "search-input": makeBtn("search-input", ""),
    "board-view": { querySelectorAll() { return []; } }
  };

  const document = {
    activeElement: null,
    getElementById(id) {
      return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null;
    }
  };

  function makeKeyEvent(key, overrides) {
    let prevented = false;
    return Object.assign({
      key,
      ctrlKey: false,
      metaKey: false,
      altKey: false,
      isComposing: false,
      target: document.activeElement || { tagName: "BUTTON" },
      preventDefault() { prevented = true; },
      get defaultPrevented() { return prevented; }
    }, overrides || {});
  }

  let fetchCalls = [];
  let pendingFetchResolve = null;
  let fetchImpl = async (url, opts) => {
    fetchCalls.push({ url, opts });
    return new Promise((resolve) => {
      pendingFetchResolve = resolve;
    });
  };
  globalThis.fetch = (url, opts) => fetchImpl(url, opts);

  let toasts = [];
  function showToast(msg) { toasts.push(msg); }

  let pollCount = 0;
  async function pollAll() { pollCount++; }

  let selectRunCalls = [];
  function selectRun(id) {
    selectRunCalls.push(id);
    state.selectedRunId = id;
  }
  function closeNewRunModal() {
    elements["new-run-modal"].hidden = true;
  }

  // 1. Opening via click (MouseEvent) populates exact message, sets YES/NO, focuses NO button, and does not fetch
  openCancelRunModal({ type: "click" });
  assert(elements["cancel-run-modal"].hidden === false, "cancel modal should open");
  assert(state.cancelTargetRunId === runId, "cancelTargetRunId should fall back to selectedRunId when given MouseEvent");
  assert(elements["cancel-modal-message"].textContent === expectedMessage,
    "unexpected cancel modal message: " + elements["cancel-modal-message"].textContent);
  assert(elements["cancel-modal-confirm-btn"].textContent === "YES", "confirm button should read 'YES'");
  assert(elements["cancel-modal-cancel-btn"].textContent === "NO", "cancel button should read 'NO'");
  assert(focusedId === "cancel-modal-cancel-btn", "NO button should be focused on open, got: " + focusedId);
  assert(fetchCalls.length === 0, "opening modal must not trigger fetch");

  // 2. Dismiss via NO button / close button restores focus to #drawer-cancel-btn without clearing selectedRunId
  closeCancelRunModal();
  assert(elements["cancel-run-modal"].hidden === true, "modal should close on cancel");
  assert(state.cancelTargetRunId === null, "cancelTargetRunId should be cleared on cancel");
  assert(state.selectedRunId === runId, "selectedRunId should remain set after cancel");
  assert(fetchCalls.length === 0, "cancel must not trigger fetch");
  assert(focusedId === "drawer-cancel-btn", "focus should restore to drawer-cancel-btn on dismiss");

  // 3. Open via 'd' and dismiss via Escape; open via 'x' and dismiss via 'n'; open and dismiss via backdrop click
  const dOpenEv = makeKeyEvent("d");
  handleBoardKeydown(dOpenEv);
  assert(dOpenEv.defaultPrevented && elements["cancel-run-modal"].hidden === false, "'d' should open cancel modal");
  assert(focusedId === "cancel-modal-cancel-btn", "'d' open should focus NO");

  const escEv = makeKeyEvent("Escape");
  handleBoardKeydown(escEv);
  assert(escEv.defaultPrevented, "Escape on cancel modal should call preventDefault");
  assert(elements["cancel-run-modal"].hidden === true, "Escape should close cancel modal");
  assert(state.selectedRunId === runId && selectRunCalls.length === 0, "Escape with cancel modal open must leave drawer open");
  assert(focusedId === "drawer-cancel-btn", "Escape should restore focus to drawer-cancel-btn");

  const xOpenEv = makeKeyEvent("x");
  handleBoardKeydown(xOpenEv);
  assert(xOpenEv.defaultPrevented && elements["cancel-run-modal"].hidden === false, "'x' should open cancel modal");
  const nEv = makeKeyEvent("n");
  handleBoardKeydown(nEv);
  assert(nEv.defaultPrevented && elements["cancel-run-modal"].hidden === true, "'n' should close cancel modal");
  assert(state.selectedRunId === runId, "'n' with cancel modal open must leave drawer open");
  assert(focusedId === "drawer-cancel-btn", "'n' should restore focus to drawer-cancel-btn");

  openCancelRunModal();
  const handleBackdropClick = (e) => {
    if (e.target === elements["cancel-run-modal"]) closeCancelRunModal();
  };
  handleBackdropClick({ target: { id: "inner-dialog" } });
  assert(elements["cancel-run-modal"].hidden === false, "clicking inner dialog must not close cancel modal");
  handleBackdropClick({ target: elements["cancel-run-modal"] });
  assert(elements["cancel-run-modal"].hidden === true && focusedId === "drawer-cancel-btn",
    "backdrop click should close cancel modal and restore focus to drawer-cancel-btn");

  // 3b. Escape precedence: cancel modal closes before delete modal if both were marked open
  openCancelRunModal();
  elements["delete-run-modal"].hidden = false;
  const escPrecedenceEv = makeKeyEvent("Escape");
  handleBoardKeydown(escPrecedenceEv);
  assert(escPrecedenceEv.defaultPrevented && elements["cancel-run-modal"].hidden === true && elements["delete-run-modal"].hidden === false,
    "Escape must close cancel-run-modal before delete-run-modal");
  elements["delete-run-modal"].hidden = true;

  // 3c. While cancel modal is open, all keys other than 'y', 'n', and 'Escape' (and modified y/n) are suppressed
  openCancelRunModal();
  for (const key of ["/", "j", "k", "h", "l", "c", "d", "x", " ", "Enter"]) {
    const suppressedEv = makeKeyEvent(key);
    handleBoardKeydown(suppressedEv);
    assert(!suppressedEv.defaultPrevented && elements["cancel-run-modal"].hidden === false && fetchCalls.length === 0,
      "key " + JSON.stringify(key) + " must be suppressed while cancel modal is open");
  }
  for (const mod of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }]) {
    const modY = makeKeyEvent("y", mod);
    handleBoardKeydown(modY);
    assert(!modY.defaultPrevented && fetchCalls.length === 0, "modified 'y' must be ignored");
    const modN = makeKeyEvent("n", mod);
    handleBoardKeydown(modN);
    assert(!modN.defaultPrevented && elements["cancel-run-modal"].hidden === false, "modified 'n' must be ignored");
  }
  closeCancelRunModal();

  // 4. Confirm ('y' or YES click) sends POST /v1/runs/<id>/cancel, disables buttons with 'Cancelling…', and guards double-submit / dismiss while in flight
  openCancelRunModal();
  const yConfirmEv = makeKeyEvent("y");
  handleBoardKeydown(yConfirmEv);
  assert(yConfirmEv.defaultPrevented, "'y' should call preventDefault");
  assert(fetchCalls.length === 1, "'y' should trigger exactly one POST fetch");
  assert(fetchCalls[0].url === "/v1/runs/" + encodeURIComponent(runId) + "/cancel" && fetchCalls[0].opts.method === "POST",
    "unexpected fetch call: " + JSON.stringify(fetchCalls[0]));
  assert(elements["cancel-modal-confirm-btn"].disabled === true, "confirm button should be disabled while pending");
  assert(elements["cancel-modal-confirm-btn"].textContent === "Cancelling…", "confirm button should show 'Cancelling…'");
  assert(elements["cancel-modal-cancel-btn"].disabled === true, "cancel button should be disabled while pending");
  assert(elements["cancel-modal-close-btn"].disabled === true, "close button should be disabled while pending");
  assert(elements["drawer-cancel-btn"].disabled === true, "drawer cancel button should be disabled while pending");

  // Attempt y/n/Escape, confirmCancelRun, and closeCancelRunModal while in-flight -> neither refetch nor dismiss
  closeCancelRunModal();
  confirmCancelRun();
  const yInFlight = makeKeyEvent("y");
  handleBoardKeydown(yInFlight);
  assert(yInFlight.defaultPrevented && fetchCalls.length === 1, "'y' while in-flight should preventDefault and not refetch");
  const nInFlight = makeKeyEvent("n");
  handleBoardKeydown(nInFlight);
  assert(nInFlight.defaultPrevented && elements["cancel-run-modal"].hidden === false, "'n' while in-flight should preventDefault and not dismiss");
  const escInFlight = makeKeyEvent("Escape");
  handleBoardKeydown(escInFlight);
  assert(escInFlight.defaultPrevented && elements["cancel-run-modal"].hidden === false, "Escape while in-flight should preventDefault and not dismiss");

  // 5. Non-OK response restores buttons to 'YES', closes modal, keeps drawer open, and shows error toast
  pendingFetchResolve({
    ok: false,
    status: 409,
    async json() { return { error: "run already settled" }; }
  });
  await new Promise(r => setTimeout(r, 0));
  assert(elements["cancel-run-modal"].hidden === true, "modal should close on error response");
  assert(elements["cancel-modal-confirm-btn"].disabled === false, "confirm button re-enabled after error");
  assert(elements["cancel-modal-confirm-btn"].textContent === "YES", "confirm button text restored to 'YES' after error");
  assert(elements["cancel-modal-cancel-btn"].disabled === false, "cancel button re-enabled after error");
  assert(elements["cancel-modal-close-btn"].disabled === false, "close button re-enabled after error");
  assert(elements["drawer-cancel-btn"].disabled === false, "drawer cancel button re-enabled after error");
  assert(state.selectedRunId === runId, "selectedRunId should remain unchanged after error");
  assert(toasts[toasts.length - 1] === "run already settled", "expected error toast 'run already settled', got: " + toasts[toasts.length - 1]);

  // 5b. Network failure (rejected fetch) restores buttons to 'YES', closes modal, keeps drawer open, and shows network error toast
  openCancelRunModal();
  const prevFetchImpl = fetchImpl;
  fetchImpl = async (url, opts) => {
    fetchCalls.push({ url, opts });
    throw new Error("connection reset");
  };
  await confirmCancelRun();
  fetchImpl = prevFetchImpl;
  assert(fetchCalls.length === 2, "network failure confirm should trigger fetch");
  assert(elements["cancel-run-modal"].hidden === true, "modal should close on network failure");
  assert(elements["cancel-modal-confirm-btn"].disabled === false, "confirm button re-enabled after network failure");
  assert(elements["cancel-modal-confirm-btn"].textContent === "YES", "confirm button text restored to 'YES' after network failure");
  assert(elements["cancel-modal-cancel-btn"].disabled === false, "cancel button re-enabled after network failure");
  assert(elements["cancel-modal-close-btn"].disabled === false, "close button re-enabled after network failure");
  assert(elements["drawer-cancel-btn"].disabled === false, "drawer cancel button re-enabled after network failure");
  assert(state.selectedRunId === runId, "selectedRunId should remain unchanged after network failure");
  assert(toasts[toasts.length - 1] === "Network error cancelling run",
    "expected network error toast, got: " + toasts[toasts.length - 1]);

  // 6. Success re-enables buttons, closes modal, clears cancelTargetRunId, shows cancelled toast, awaits pollAll(), and keeps drawer open (selectedRunId intact)
  openCancelRunModal();
  const successPromise = confirmCancelRun();
  assert(fetchCalls.length === 3, "third confirm should trigger third fetch");
  pendingFetchResolve({
    ok: true,
    status: 200,
    async json() { return { status: "cancelled" }; }
  });
  await successPromise;
  assert(elements["cancel-run-modal"].hidden === true, "modal should close on success");
  assert(state.cancelTargetRunId === null, "cancelTargetRunId should be cleared on success");
  assert(elements["cancel-modal-confirm-btn"].disabled === false && elements["cancel-modal-confirm-btn"].textContent === "YES",
    "confirm button should be re-enabled and reset to YES on success");
  assert(elements["cancel-modal-cancel-btn"].disabled === false, "cancel button should be re-enabled on success");
  assert(elements["cancel-modal-close-btn"].disabled === false, "close button should be re-enabled on success");
  assert(elements["drawer-cancel-btn"].disabled === false, "drawer cancel button should be re-enabled on success");
  assert(selectRunCalls.length === 0 && state.selectedRunId === runId,
    "drawer must stay open on cancel success because the run still exists after cancellation");
  assert(toasts[toasts.length - 1] === "Run " + expectedShort + " cancelled",
    "expected cancelled toast, got: " + toasts[toasts.length - 1]);
  assert(pollCount === 1, "pollAll should be awaited on success");

  // 7. Direct cancel ('c' in drawer / directCancelRun) posts cancel, toasts, polls, and never opens the modal
  const prevDirectFetchImpl = fetchImpl;
  let directFetchCalls = [];
  fetchImpl = async (url, opts) => {
    directFetchCalls.push({ url, opts });
    return { ok: true, status: 200, async json() { return { status: "cancelled" }; } };
  };
  elements["cancel-run-modal"].hidden = true;
  state.cancelTargetRunId = null;
  state.selectedRunId = runId;
  const pollBeforeDirect = pollCount;
  const directKeyEv = makeKeyEvent("c");
  handleBoardKeydown(directKeyEv);
  await new Promise(r => setTimeout(r, 0));
  assert(directKeyEv.defaultPrevented, "'c' in drawer for active run should call preventDefault");
  assert(elements["cancel-run-modal"].hidden === true && state.cancelTargetRunId === null,
    "'c' direct cancel must not open the cancel modal");
  assert(directFetchCalls.length === 1 &&
    directFetchCalls[0].url === "/v1/runs/" + encodeURIComponent(runId) + "/cancel" &&
    directFetchCalls[0].opts.method === "POST",
    "direct cancel should POST /v1/runs/<id>/cancel, got: " + JSON.stringify(directFetchCalls));
  assert(toasts[toasts.length - 1] === "Run " + expectedShort + " cancelled",
    "expected direct cancel toast, got: " + toasts[toasts.length - 1]);
  assert(pollCount === pollBeforeDirect + 1, "direct cancel should await pollAll() on success");
  assert(elements["drawer-cancel-btn"].disabled === false, "drawer cancel button re-enabled after direct cancel");

  fetchImpl = async (url, opts) => {
    directFetchCalls.push({ url, opts });
    return { ok: false, status: 409, async json() { return { error: "run already settled" }; } };
  };
  const pollBeforeDirectError = pollCount;
  await directCancelRun(runId);
  assert(directFetchCalls.length === 2, "direct cancel error should trigger one fetch");
  assert(toasts[toasts.length - 1] === "run already settled",
    "expected direct cancel error toast 'run already settled', got: " + toasts[toasts.length - 1]);
  assert(pollCount === pollBeforeDirectError, "direct cancel error must not call pollAll()");
  assert(elements["cancel-run-modal"].hidden === true, "direct cancel error must not open modal");
  assert(elements["drawer-cancel-btn"].disabled === false, "drawer cancel button re-enabled after direct cancel error");

  fetchImpl = async (url, opts) => {
    directFetchCalls.push({ url, opts });
    throw new Error("connection reset");
  };
  await directCancelRun(runId);
  assert(toasts[toasts.length - 1] === "Network error cancelling run",
    "expected direct cancel network error toast, got: " + toasts[toasts.length - 1]);
  assert(elements["drawer-cancel-btn"].disabled === false, "drawer cancel button re-enabled after direct cancel network error");
  fetchImpl = prevDirectFetchImpl;
})().catch(err => { console.error(err); process.exit(1); });
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("cancel confirmation modal JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("delete run confirmation modal replaces window.confirm and handles open, cancel/escape, busy state, success, and error", func(t *testing.T) {
			if strings.Contains(body, "window.confirm") {
				t.Fatalf("expected the UI source not to use window.confirm")
			}
			for _, idWant := range []string{
				`id="delete-run-modal"`,
				`id="delete-modal-title"`,
				`id="delete-modal-message"`,
				`id="delete-modal-cancel-btn"`,
				`id="delete-modal-confirm-btn"`,
				`id="delete-modal-close-btn"`,
				`aria-label="No, cancel deletion"`,
				`title="Cancel (n / Esc)">NO</button>`,
				`aria-label="Yes, delete run"`,
				`title="Confirm delete (y)">YES</button>`,
				`.modal.confirm-modal { max-width: 440px; }`,
			} {
				if !strings.Contains(body, idWant) {
					t.Errorf("expected %q in the UI source", idWant)
				}
			}

			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			var fnSources []string
			for _, fnName := range []string{
				"shortID",
				"isTypingElement",
				"isSettingsMenuOpen",
				"isKeybindingsModalOpen",
				"isNewRunModalOpen",
				"isCancellableRun",
				"isCancelRunModalOpen",
				"isDeletableRun",
				"isDeleteRunModalOpen",
				"findCardElementByRunId",
				"closeKeybindingsModal",
				"openCancelRunModal",
				"closeCancelRunModal",
				"openDeleteRunModal",
				"closeDeleteRunModal",
				"confirmDeleteRun",
				"handleBoardKeydown",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			script := `
(async () => {
` + strings.Join(fnSources, "\n") + `
  const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

  const runId = "01a21e0c-bd67-7551-929c-f9fdf386a9ed";
  const expectedShort = "01a21e0c…a9ed";
  const expectedMessage = "Delete run " + expectedShort + " and its worktree, branch, artifacts, and workspace?";

  const boardRunId = "01a21e0c-bd67-7551-929c-000000000002";
  const expectedBoardShort = "01a21e0c…0002";

  const state = {
    runs: [
      { id: runId, status: "succeeded" },
      { id: boardRunId, status: "failed" }
    ],
    selectedRunId: runId,
    focusedRunId: null,
    deleteTargetRunId: null,
    eventsByRun: { [runId]: [{ id: "e1" }], [boardRunId]: [{ id: "e2" }] },
    selectedStepByRun: { [runId]: "plan", [boardRunId]: "build" },
    openDetailsKeys: new Set([runId + ":prompt", runId + ":ledger", boardRunId + ":prompt", "other:prompt"]),
    runStatuses: new Map([[runId, "succeeded"], [boardRunId, "failed"]])
  };

  let focusedId = null;
  function makeBtn(id, text = "") {
    const el = {
      id,
      tagName: "BUTTON",
      hidden: false,
      disabled: false,
      textContent: text,
      focusCalls: [],
      focus(opts) {
        focusedId = id;
        this.focusCalls.push(opts || null);
        document.activeElement = el;
      }
    };
    return el;
  }

  const boardCardEl = {
    id: "card-" + boardRunId,
    tagName: "ARTICLE",
    dataset: { runId: boardRunId },
    focusCalls: [],
    focus(opts) {
      focusedId = this.id;
      this.focusCalls.push(opts || null);
      document.activeElement = boardCardEl;
    }
  };

  const elements = {
    "delete-run-modal": { hidden: true },
    "delete-modal-message": { textContent: "" },
    "delete-modal-confirm-btn": makeBtn("delete-modal-confirm-btn", "YES"),
    "delete-modal-cancel-btn": makeBtn("delete-modal-cancel-btn", "NO"),
    "delete-modal-close-btn": makeBtn("delete-modal-close-btn", "✕"),
    "drawer-delete-btn": makeBtn("drawer-delete-btn", ""),
    "new-run-modal": { hidden: true },
    "settings-dropdown": { hidden: true },
    "search-input": makeBtn("search-input", ""),
    "board-view": {
      querySelectorAll(sel) {
        if (sel === ".kcard[data-run-id]") return [boardCardEl];
        return [];
      }
    }
  };

  const document = {
    activeElement: null,
    getElementById(id) {
      return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null;
    }
  };

  function makeKeyEvent(key, overrides) {
    let prevented = false;
    return Object.assign({
      key,
      ctrlKey: false,
      metaKey: false,
      altKey: false,
      isComposing: false,
      target: document.activeElement || { tagName: "BUTTON" },
      preventDefault() { prevented = true; },
      get defaultPrevented() { return prevented; }
    }, overrides || {});
  }

  let fetchCalls = [];
  let pendingFetchResolve = null;
  let fetchImpl = async (url, opts) => {
    fetchCalls.push({ url, opts });
    return new Promise((resolve) => {
      pendingFetchResolve = resolve;
    });
  };
  globalThis.fetch = (url, opts) => fetchImpl(url, opts);

  let toasts = [];
  function showToast(msg) { toasts.push(msg); }

  let pollCount = 0;
  async function pollAll() { pollCount++; }

  let selectRunCalls = [];
  function selectRun(id) {
    selectRunCalls.push(id);
    state.selectedRunId = id;
  }
  function closeNewRunModal() {
    elements["new-run-modal"].hidden = true;
  }

  // 1. Opening (including with a MouseEvent from click handler) populates exact message, sets YES/NO, focuses NO button, and does not fetch
  openDeleteRunModal({ type: "click" });
  assert(elements["delete-run-modal"].hidden === false, "modal should open");
  assert(state.deleteTargetRunId === runId, "deleteTargetRunId should fall back to selectedRunId when given MouseEvent");
  assert(elements["delete-modal-message"].textContent === expectedMessage,
    "unexpected modal message: " + elements["delete-modal-message"].textContent);
  assert(elements["delete-modal-confirm-btn"].textContent === "YES", "confirm button should read 'YES'");
  assert(elements["delete-modal-cancel-btn"].textContent === "NO", "cancel button should read 'NO'");
  assert(focusedId === "delete-modal-cancel-btn", "NO button should be focused on open, got: " + focusedId);
  assert(fetchCalls.length === 0, "opening modal must not trigger fetch");

  // 2. Cancel closes the modal without clearing selectedRunId and without fetch, restoring focus to drawer delete button with { preventScroll: true }
  closeDeleteRunModal();
  assert(elements["delete-run-modal"].hidden === true, "modal should close on cancel");
  assert(state.deleteTargetRunId === null, "deleteTargetRunId should be cleared on cancel");
  assert(state.selectedRunId === runId, "selectedRunId should remain set after cancel");
  assert(fetchCalls.length === 0, "cancel must not trigger fetch");
  assert(focusedId === "drawer-delete-btn", "focus should restore to drawer-delete-btn on dismiss");
  assert(elements["drawer-delete-btn"].focusCalls[elements["drawer-delete-btn"].focusCalls.length - 1] &&
    elements["drawer-delete-btn"].focusCalls[elements["drawer-delete-btn"].focusCalls.length - 1].preventScroll === true,
    "restoring focus to drawer-delete-btn should pass { preventScroll: true }");

  // 3. Pressing 'd' with drawer open opens modal; Escape and 'n' close the delete modal first and leave the run drawer open (selectedRunId intact)
  const dInDrawer = makeKeyEvent("d");
  handleBoardKeydown(dInDrawer);
  assert(dInDrawer.defaultPrevented && elements["delete-run-modal"].hidden === false && state.deleteTargetRunId === runId,
    "'d' with settled drawer open should open delete modal for selectedRunId");
  const escEv = makeKeyEvent("Escape");
  handleBoardKeydown(escEv);
  assert(escEv.defaultPrevented, "Escape on delete modal should call preventDefault");
  assert(elements["delete-run-modal"].hidden === true, "Escape should close delete modal");
  assert(state.selectedRunId === runId, "Escape with delete modal open must leave drawer open (selectedRunId intact)");
  assert(selectRunCalls.length === 0, "Escape on delete modal must not call selectRun(null)");
  assert(fetchCalls.length === 0, "Escape must not trigger fetch");
  assert(focusedId === "drawer-delete-btn", "Escape should restore focus to drawer-delete-btn when drawer is open");
  assert(elements["drawer-delete-btn"].focusCalls[elements["drawer-delete-btn"].focusCalls.length - 1] &&
    elements["drawer-delete-btn"].focusCalls[elements["drawer-delete-btn"].focusCalls.length - 1].preventScroll === true,
    "Escape restoring focus to drawer-delete-btn should pass { preventScroll: true }");

  handleBoardKeydown(makeKeyEvent("d"));
  const nEv = makeKeyEvent("n");
  handleBoardKeydown(nEv);
  assert(nEv.defaultPrevented, "'n' on delete modal should call preventDefault");
  assert(elements["delete-run-modal"].hidden === true, "'n' should close delete modal");
  assert(state.selectedRunId === runId, "'n' with delete modal open must leave drawer open");
  assert(fetchCalls.length === 0, "'n' must not trigger fetch");
  assert(focusedId === "drawer-delete-btn", "'n' should restore focus to drawer-delete-btn when drawer is open");
  assert(elements["drawer-delete-btn"].focusCalls[elements["drawer-delete-btn"].focusCalls.length - 1] &&
    elements["drawer-delete-btn"].focusCalls[elements["drawer-delete-btn"].focusCalls.length - 1].preventScroll === true,
    "'n' restoring focus to drawer-delete-btn should pass { preventScroll: true }");

  // 3b. Modifiers (Ctrl/Meta/Alt) with 'y' or 'n' are ignored while modal is open
  openDeleteRunModal();
  for (const mod of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }]) {
    const modY = makeKeyEvent("y", mod);
    handleBoardKeydown(modY);
    assert(!modY.defaultPrevented && fetchCalls.length === 0 && elements["delete-run-modal"].hidden === false,
      "modified 'y' must be ignored");
    const modN = makeKeyEvent("n", mod);
    handleBoardKeydown(modN);
    assert(!modN.defaultPrevented && elements["delete-run-modal"].hidden === false,
      "modified 'n' must be ignored");
  }
  closeDeleteRunModal();

  // 4. Confirm ('y' or click) sends DELETE /v1/runs/<id>, shows busy state while pending, and ignores y/n/Escape while in-flight
  openDeleteRunModal();
  const yConfirmEv = makeKeyEvent("y");
  handleBoardKeydown(yConfirmEv);
  assert(yConfirmEv.defaultPrevented, "'y' should call preventDefault");
  assert(fetchCalls.length === 1, "'y' should trigger exactly one DELETE fetch");
  assert(fetchCalls[0].url === "/v1/runs/" + encodeURIComponent(runId) && fetchCalls[0].opts.method === "DELETE",
    "unexpected fetch call: " + JSON.stringify(fetchCalls[0]));
  assert(elements["delete-modal-confirm-btn"].disabled === true, "confirm button should be disabled while pending");
  assert(elements["delete-modal-confirm-btn"].textContent === "Deleting…", "confirm button should show 'Deleting…'");
  assert(elements["delete-modal-cancel-btn"].disabled === true, "cancel button should be disabled while pending");
  assert(elements["delete-modal-close-btn"].disabled === true, "close button should be disabled while pending");
  assert(elements["drawer-delete-btn"].disabled === true, "drawer delete button should be disabled while pending");

  // Attempt y/n/Escape and closeDeleteRunModal while in-flight -> preventDefault on keys, neither refetch nor dismiss
  closeDeleteRunModal();
  const yInFlight = makeKeyEvent("y");
  handleBoardKeydown(yInFlight);
  assert(yInFlight.defaultPrevented && fetchCalls.length === 1, "'y' while in-flight should preventDefault and not refetch");
  const nInFlight = makeKeyEvent("n");
  handleBoardKeydown(nInFlight);
  assert(nInFlight.defaultPrevented && elements["delete-run-modal"].hidden === false, "'n' while in-flight should preventDefault and not dismiss");
  const escInFlight = makeKeyEvent("Escape");
  handleBoardKeydown(escInFlight);
  assert(escInFlight.defaultPrevented && elements["delete-run-modal"].hidden === false, "Escape while in-flight should preventDefault and not dismiss");

  // 5. Non-OK response restores buttons to 'YES', closes modal, keeps selectedRunId, and shows error toast
  pendingFetchResolve({
    ok: false,
    status: 409,
    async json() { return { error: "run is active" }; }
  });
  await new Promise(r => setTimeout(r, 0));
  assert(elements["delete-run-modal"].hidden === true, "modal should close on error response");
  assert(elements["delete-modal-confirm-btn"].disabled === false, "confirm button re-enabled after error");
  assert(elements["delete-modal-confirm-btn"].textContent === "YES", "confirm button text restored to 'YES' after error");
  assert(elements["delete-modal-cancel-btn"].disabled === false, "cancel button re-enabled after error");
  assert(elements["delete-modal-close-btn"].disabled === false, "close button re-enabled after error");
  assert(elements["drawer-delete-btn"].disabled === false, "drawer delete button re-enabled after error");
  assert(state.selectedRunId === runId, "selectedRunId should remain unchanged after error");
  assert(toasts[toasts.length - 1] === "run is active", "expected error toast 'run is active', got: " + toasts[toasts.length - 1]);

  // 5b. Network failure (rejected fetch) restores buttons to 'YES', closes modal, keeps selectedRunId, and shows network error toast
  openDeleteRunModal();
  const prevFetchImpl = fetchImpl;
  fetchImpl = async (url, opts) => {
    fetchCalls.push({ url, opts });
    throw new Error("connection reset");
  };
  await confirmDeleteRun();
  fetchImpl = prevFetchImpl;
  assert(fetchCalls.length === 2, "network failure confirm should trigger fetch");
  assert(elements["delete-run-modal"].hidden === true, "modal should close on network failure");
  assert(elements["delete-modal-confirm-btn"].disabled === false, "confirm button re-enabled after network failure");
  assert(elements["delete-modal-confirm-btn"].textContent === "YES", "confirm button text restored to 'YES' after network failure");
  assert(elements["delete-modal-cancel-btn"].disabled === false, "cancel button re-enabled after network failure");
  assert(elements["delete-modal-close-btn"].disabled === false, "close button re-enabled after network failure");
  assert(elements["drawer-delete-btn"].disabled === false, "drawer delete button re-enabled after network failure");
  assert(state.selectedRunId === runId, "selectedRunId should remain unchanged after network failure");
  assert(toasts[toasts.length - 1] === "Network error deleting run",
    "expected network error toast, got: " + toasts[toasts.length - 1]);

  // 6. Success (opened via 'd' in drawer and confirmed via 'y') closes modal, cleans run state, calls selectRun(null), shows deleted toast, and awaits pollAll()
  const dConfirmFromDrawer = makeKeyEvent("d");
  handleBoardKeydown(dConfirmFromDrawer);
  assert(dConfirmFromDrawer.defaultPrevented && elements["delete-run-modal"].hidden === false && state.deleteTargetRunId === runId,
    "'d' in drawer should open delete confirmation modal before 'y' confirm");
  const yConfirmFromDrawer = makeKeyEvent("y");
  handleBoardKeydown(yConfirmFromDrawer);
  assert(yConfirmFromDrawer.defaultPrevented && fetchCalls.length === 3, "third confirm via 'y' should trigger third fetch");
  pendingFetchResolve({
    ok: true,
    status: 200,
    async json() { return { status: "deleted" }; }
  });
  await new Promise(r => setTimeout(r, 0));
  assert(elements["delete-run-modal"].hidden === true, "modal should close on success");
  assert(state.deleteTargetRunId === null, "deleteTargetRunId should be cleared on success");
  assert(!(runId in state.eventsByRun), "eventsByRun entry should be deleted");
  assert(!(runId in state.selectedStepByRun), "selectedStepByRun entry should be deleted");
  assert(!state.openDetailsKeys.has(runId + ":prompt") && !state.openDetailsKeys.has(runId + ":ledger"),
    "openDetailsKeys for run should be deleted");
  assert(state.openDetailsKeys.has("other:prompt"), "unrelated openDetailsKeys should be preserved");
  assert(!state.runStatuses.has(runId), "runStatuses entry should be deleted");
  assert(selectRunCalls.length === 1 && selectRunCalls[0] === null && state.selectedRunId === null,
    "selectRun(null) should be called on success");
  assert(toasts[toasts.length - 1] === "Run " + expectedShort + " deleted",
    "expected deleted toast, got: " + toasts[toasts.length - 1]);
  assert(pollCount === 1, "pollAll should be awaited on success");

  // 7. Board card 'd' -> 'n' restores focus to card with { preventScroll: true }; 'd' -> 'y' deletes targetRunId when selectedRunId is null
  boardCardEl.focus();
  state.focusedRunId = boardRunId;
  const dFromCard = makeKeyEvent("d");
  handleBoardKeydown(dFromCard);
  assert(dFromCard.defaultPrevented, "'d' on focused settled card should call preventDefault");
  assert(elements["delete-run-modal"].hidden === false, "modal should open from board card 'd'");
  assert(state.deleteTargetRunId === boardRunId && state.selectedRunId === null,
    "deleteTargetRunId should be set to board card runId while selectedRunId stays null");
  assert(focusedId === "delete-modal-cancel-btn", "NO button should be focused");

  const nFromCard = makeKeyEvent("n");
  handleBoardKeydown(nFromCard);
  assert(nFromCard.defaultPrevented && elements["delete-run-modal"].hidden === true, "'n' should close modal");
  assert(document.activeElement === boardCardEl, "'n' should restore focus to the board card");
  assert(boardCardEl.focusCalls[boardCardEl.focusCalls.length - 1] &&
    boardCardEl.focusCalls[boardCardEl.focusCalls.length - 1].preventScroll === true,
    "restoring focus to board card should pass { preventScroll: true }");

  // Reopen with 'd' and confirm with 'y'
  handleBoardKeydown(makeKeyEvent("d"));
  handleBoardKeydown(makeKeyEvent("y"));
  assert(fetchCalls.length === 4 && fetchCalls[3].url === "/v1/runs/" + encodeURIComponent(boardRunId),
    "'y' should DELETE boardRunId when opened from board card");
  pendingFetchResolve({
    ok: true,
    status: 200,
    async json() { return { status: "deleted" }; }
  });
  await new Promise(r => setTimeout(r, 0));
  assert(elements["delete-run-modal"].hidden === true, "modal should close after board card delete");
  assert(state.focusedRunId === null, "focusedRunId matching deleted run should be cleared");
  assert(toasts[toasts.length - 1] === "Run " + expectedBoardShort + " deleted",
    "expected deleted toast for board card run, got: " + toasts[toasts.length - 1]);
})().catch(err => { console.error(err); process.exit(1); });
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("delete confirmation modal JS check failed: %v\n%s", err, string(out))
			}
		})

		t.Run("keybindings modal opens from settings menu, closes via button, backdrop, or Escape, restores focus to settings button, and suppresses board shortcuts", func(t *testing.T) {
			for _, want := range []string{
				`id="keybindings-btn" class="settings-item" role="menuitem" aria-label="Keybindings" title="Keybindings"`,
				`<span>Keybindings</span>`,
				`<div id="keybindings-modal" class="modal-backdrop" hidden>`,
				`<div class="modal keybindings-modal" role="dialog" aria-modal="true" aria-labelledby="keybindings-modal-title">`,
				`<span id="keybindings-modal-title">Keybindings</span>`,
				`<button type="button" id="keybindings-modal-close-btn" class="ghost" aria-label="Close (Esc)" title="Close (Esc)">✕</button>`,
				`.modal.keybindings-modal { max-width: 520px; }`,
				`<div class="kb-group-title">Navigation</div>`,
				`<div class="kb-group-title">Actions</div>`,
				`<div class="kb-group-title">Overlays</div>`,
				`<kbd>j</kbd><kbd>ArrowDown</kbd>`,
				`<kbd>k</kbd><kbd>ArrowUp</kbd>`,
				`<kbd>h</kbd><kbd>ArrowLeft</kbd>`,
				`<kbd>l</kbd><kbd>ArrowRight</kbd>`,
				`<kbd>/</kbd>`,
				`<kbd>n</kbd>`,
				`<kbd>Space</kbd><kbd>Enter</kbd>`,
				`<span class="kb-desc">Delete focused or open settled run or cancel open active run</span>`,
				`<kbd>d</kbd>`,
				`<span class="kb-desc">Cancel open run immediately</span>`,
				`<span class="kb-desc">Confirm cancel (active) or delete (settled) run</span>`,
				`<kbd>c</kbd>`,
				`<kbd>x</kbd>`,
				`<kbd>Esc</kbd>`,
				`Confirm or cancel run deletion or cancellation`,
				`<kbd>y</kbd><kbd>n</kbd><kbd>Esc</kbd>`,
				`<kbd>Ctrl+Enter</kbd><kbd>⌘+Enter</kbd>`,
			} {
				if !strings.Contains(body, want) {
					t.Errorf("expected %q in the UI source", want)
				}
			}

			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			var fnSources []string
			for _, fnName := range []string{
				"updateDesktopNotifButton",
				"updateSwimLanesButton",
				"getEnabledSettingsItems",
				"isSettingsMenuOpen",
				"openSettingsMenu",
				"closeSettingsMenu",
				"isTypingElement",
				"isKeybindingsModalOpen",
				"isNewRunModalOpen",
				"isCancellableRun",
				"isCancelRunModalOpen",
				"isDeletableRun",
				"isDeleteRunModalOpen",
				"findCardElementByRunId",
				"openKeybindingsModal",
				"closeKeybindingsModal",
				"openNewRunModal",
				"closeNewRunModal",
				"openCancelRunModal",
				"closeCancelRunModal",
				"openDeleteRunModal",
				"closeDeleteRunModal",
				"getNonEmptyCardColumns",
				"navigateBoardCards",
				"handleBoardKeydown",
			} {
				src, err := extractJSFunction(body, fnName)
				if err != nil {
					t.Fatalf("extract %s: %v", fnName, err)
				}
				fnSources = append(fnSources, src)
			}

			script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

const window = {};
const state = {
  runs: [{ id: "s1", status: "succeeded" }],
  selectedRunId: null,
  focusedRunId: "s1",
  deleteTargetRunId: null,
  projectFilter: ""
};

function makeEl(id, tagName = "BUTTON", initialHidden = false) {
  const attrs = new Map();
  const el = {
    id,
    tagName,
    hidden: initialHidden,
    disabled: false,
    textContent: "",
    focusCalls: 0,
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    focus() {
      this.focusCalls++;
      document.activeElement = this;
    },
    blur() {
      if (document.activeElement === this) document.activeElement = null;
    }
  };
  return el;
}

const settingsBtn = makeEl("settings-btn", "BUTTON", false);
settingsBtn.setAttribute("aria-expanded", "false");
const settingsDropdown = makeEl("settings-dropdown", "DIV", true);
const notifBtn = makeEl("desktop-notif-btn", "BUTTON", true);
const themeBtn = makeEl("theme-toggle-btn", "BUTTON", false);
const keybindingsBtn = makeEl("keybindings-btn", "BUTTON", false);
const keybindingsModal = makeEl("keybindings-modal", "DIV", true);
const keybindingsModalCloseBtn = makeEl("keybindings-modal-close-btn", "BUTTON", false);
const searchInput = makeEl("search-input", "INPUT", false);
const newRunModal = makeEl("new-run-modal", "DIV", true);
const deleteRunModal = makeEl("delete-run-modal", "DIV", true);
const cardEl = makeEl("card-s1", "ARTICLE", false);
cardEl.dataset = { runId: "s1" };

const boardEl = {
  querySelectorAll(sel) {
    if (sel === ".col-body[data-col]") {
      return [{
        querySelectorAll(s) { return s === ".kcard[data-run-id]" ? [cardEl] : []; }
      }];
    }
    if (/^\[data-col="[^"]+"\] \.kcard\[data-run-id\]$/.test(sel)) return [cardEl];
    if (sel === ".kcard[data-run-id]") return [cardEl];
    return [];
  }
};

const elements = {
  "board-view": boardEl,
  "settings-btn": settingsBtn,
  "settings-dropdown": settingsDropdown,
  "desktop-notif-btn": notifBtn,
  "theme-toggle-btn": themeBtn,
  "keybindings-btn": keybindingsBtn,
  "keybindings-modal": keybindingsModal,
  "keybindings-modal-close-btn": keybindingsModalCloseBtn,
  "search-input": searchInput,
  "new-run-modal": newRunModal,
  "delete-run-modal": deleteRunModal
};

const document = {
  activeElement: null,
  getElementById(id) {
    return Object.prototype.hasOwnProperty.call(elements, id) ? elements[id] : null;
  }
};

let selectRunCalls = 0;
function selectRun() { selectRunCalls++; }
function confirmDeleteRun() {}

function makeKeyEvent(key, extra) {
  let prevented = false;
  return Object.assign({
    key,
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    shiftKey: false,
    isComposing: false,
    target: document.activeElement,
    preventDefault() { prevented = true; },
    get defaultPrevented() { return prevented; }
  }, extra || {});
}

// 1. Open settings menu, then open keybindings modal -> closes menu without focusing settings-btn, opens modal, focuses close btn
openSettingsMenu();
assert(isSettingsMenuOpen() && settingsDropdown.hidden === false, "settings menu should be open");
assert(settingsBtn.getAttribute("aria-expanded") === "true", "settings-btn aria-expanded should be true");
const settingsBtnFocusBeforeOpen = settingsBtn.focusCalls;

openKeybindingsModal();
assert(!isSettingsMenuOpen() && settingsDropdown.hidden === true, "openKeybindingsModal should close settings menu");
assert(settingsBtn.getAttribute("aria-expanded") === "false", "settings-btn aria-expanded should reset to false");
assert(settingsBtn.focusCalls === settingsBtnFocusBeforeOpen, "closing menu to open modal must not focus settings-btn yet");
assert(isKeybindingsModalOpen() && keybindingsModal.hidden === false, "keybindings modal should be open");
assert(document.activeElement === keybindingsModalCloseBtn, "openKeybindingsModal should focus #keybindings-modal-close-btn");

// 2. While keybindings modal is open, all board shortcuts are suppressed
cardEl.focus();
for (const key of ["/", "n", "j", "k", "h", "l", "ArrowDown", "ArrowUp", "ArrowLeft", "ArrowRight", "d", "c", "x", " ", "Enter"]) {
  const ev = makeKeyEvent(key, { target: cardEl });
  handleBoardKeydown(ev);
  assert(!ev.defaultPrevented, "board shortcut " + JSON.stringify(key) + " must not preventDefault while keybindings modal is open");
}
assert(document.activeElement === cardEl, "search input should not steal focus while keybindings modal is open");
assert(newRunModal.hidden === true, "new-run modal must stay closed while keybindings modal is open");
assert(deleteRunModal.hidden === true, "delete-run modal must stay closed while keybindings modal is open");
assert(selectRunCalls === 0, "selectRun must not be called while keybindings modal is open");

// 3. Close button closes modal and restores focus to #settings-btn
closeKeybindingsModal();
assert(!isKeybindingsModalOpen() && keybindingsModal.hidden === true, "closeKeybindingsModal should hide modal");
assert(document.activeElement === settingsBtn, "closeKeybindingsModal should restore focus to #settings-btn");

// 4. Backdrop click closes modal and restores focus to #settings-btn (clicking inner dialog does not)
openKeybindingsModal();
assert(isKeybindingsModalOpen(), "modal reopened for backdrop test");
const handleBackdropClick = (e) => {
  if (e.target === keybindingsModal) closeKeybindingsModal();
};
handleBackdropClick({ target: { id: "inner-dialog" } });
assert(isKeybindingsModalOpen(), "clicking inside modal dialog must not close keybindings modal");
handleBackdropClick({ target: keybindingsModal });
assert(!isKeybindingsModalOpen() && keybindingsModal.hidden === true, "clicking backdrop should close keybindings modal");
assert(document.activeElement === settingsBtn, "backdrop close should restore focus to #settings-btn");

// 5. Escape closes keybindings modal first (before run detail modal or card focus) and restores focus to #settings-btn
state.selectedRunId = "s1";
openKeybindingsModal();
const escEv = makeKeyEvent("Escape");
handleBoardKeydown(escEv);
assert(escEv.defaultPrevented, "Escape on keybindings modal should call preventDefault");
assert(!isKeybindingsModalOpen() && keybindingsModal.hidden === true, "Escape should close keybindings modal");
assert(document.activeElement === settingsBtn, "Escape should restore focus to #settings-btn");
assert(state.selectedRunId === "s1" && selectRunCalls === 0, "Escape should close keybindings modal before run detail modal");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("keybindings modal JS check failed: %v\n%s", err, string(out))
			}
		})

		unknownRecorder := httptest.NewRecorder()
		unknownRequest := httptest.NewRequest(http.MethodGet, "/unknown", nil)
		server.Handler().ServeHTTP(unknownRecorder, unknownRequest)

		if unknownRecorder.Code != http.StatusNotFound {
			t.Errorf("GET /unknown status = %d, want %d", unknownRecorder.Code, http.StatusNotFound)
		}
	})

	t.Run("context flows to dependencies", func(t *testing.T) {
		runs := &fakeRuns{runs: map[string]domain.TaskRun{"run-1": submittingRun}}
		server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/v1/runs/run-1", nil).WithContext(ctx)
		server.Handler().ServeHTTP(recorder, request)

		if runs.lastContext != ctx {
			t.Error("the request context did not reach the storage dependency")
		}
	})

	t.Run("POST /v1/reload handles 200, 400, and 503", func(t *testing.T) {
		t.Run("503 when no reloader is wired", func(t *testing.T) {
			server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, projects, nil, nil)
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/reload", nil)
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusServiceUnavailable {
				t.Fatalf("POST /v1/reload status = %d, want 503 (body: %s)", recorder.Code, recorder.Body.String())
			}
			if !jsonContains(recorder.Body.String(), `{"error":"config reload is not enabled"}`) {
				t.Errorf("POST /v1/reload body = %s", recorder.Body.String())
			}
		})

		t.Run("200 returns sorted projects and workflows", func(t *testing.T) {
			server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, projects, nil, nil)
			server.SetReloader(&fakeReloader{
				outcome: app.ReloadOutcome{
					MaxParallelRuns: 4,
					Projects:        []string{"website", "lassie"},
					Workflows:       []string{"quick-fix", "bug-hunt"},
				},
			})

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/reload", nil)
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusOK {
				t.Fatalf("POST /v1/reload status = %d, want 200 (body: %s)", recorder.Code, recorder.Body.String())
			}
			want := `{"status":"reloaded","max_parallel_runs":4,"projects":["lassie","website"],"workflows":["bug-hunt","quick-fix"]}`
			if !jsonContains(recorder.Body.String(), want) {
				t.Errorf("POST /v1/reload body = %s, want %s", recorder.Body.String(), want)
			}
		})

		t.Run("400 on reload validation error", func(t *testing.T) {
			server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, projects, nil, nil)
			server.SetReloader(&fakeReloader{
				err: errors.New(`validate config "/etc/lassie/config.yaml": max_parallel_runs must be at least 1, got 0`),
			})

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/reload", nil)
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("POST /v1/reload status = %d, want 400 (body: %s)", recorder.Code, recorder.Body.String())
			}
			if !strings.Contains(recorder.Body.String(), "max_parallel_runs must be at least 1") {
				t.Errorf("POST /v1/reload body = %s", recorder.Body.String())
			}
		})
	})
}

func TestUIServesBrandMark(t *testing.T) {
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)

	t.Run("favicon serves the brand mark", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/favicon.svg", nil))

		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /favicon.svg status = %d, want %d", recorder.Code, http.StatusOK)
		}
		if contentType := recorder.Header().Get("Content-Type"); contentType != "image/svg+xml" {
			t.Errorf("Content-Type = %q, want image/svg+xml", contentType)
		}
		if body := recorder.Body.String(); !strings.Contains(body, "<svg") || strings.Contains(body, "<metadata>") {
			t.Errorf("GET /favicon.svg body = %s, want an SVG without the C2PA metadata block", body)
		}
	})

	t.Run("ui links the favicon and the brand to the board", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))

		if recorder.Code != http.StatusOK {
			t.Fatalf("GET / status = %d, want %d", recorder.Code, http.StatusOK)
		}
		body := uiSource(t)
		for _, want := range []string{
			`<link rel="icon" type="image/svg+xml" href="/favicon.svg">`,
			`<a class="brand" href="#/">`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("GET / body is missing %q", want)
			}
		}
	})
}

func TestUIDAGRendersParallelBranches(t *testing.T) {
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want %d", recorder.Code, http.StatusOK)
	}
	body := uiSource(t)

	t.Run("css adds the branch container without touching row scrolling", func(t *testing.T) {
		for _, want := range []string{
			".dag-branch {",
			"flex: 0 0 185px;",
			"flex-direction: column;",
			".dag-branch .dag-node {",
			".dag-branch-head {",
			"overflow-x: auto;",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("expected CSS %q in the UI source", want)
			}
		}
	})

	t.Run("group children stack in one branch while groupless runs keep the flat row", func(t *testing.T) {
		nodePath, err := exec.LookPath("node")
		if err != nil {
			t.Skip("node not found in PATH; skipping JS execution check")
		}

		var fnSources []string
		for _, fnName := range []string{
			"escapeHTML",
			"formatDuration",
			"stateIconSVG",
			"computeStepDurations",
			"dagNodeHTML",
			"dagArrowHTML",
			"dagUnits",
			"dagUnitStatus",
			"dagUnitHTML",
			"renderDAGRowHTML",
		} {
			src, err := extractJSFunction(body, fnName)
			if err != nil {
				t.Fatalf("extract %s: %v", fnName, err)
			}
			fnSources = append(fnSources, src)
		}

		script := strings.Join(fnSources, "\n") + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };
const state = { selectedStepByRun: {}, eventsByRun: {} };

// Groupless run: node, arrow, node -- no branch container.
const flat = renderDAGRowHTML({ id: "run-flat", status: "succeeded", steps: [
  { step_id: "plan", status: "succeeded" },
  { step_id: "implement", status: "succeeded" }
] });
assert(!flat.includes("dag-branch"), "groupless run must not render a branch container: " + flat);
assert((flat.match(/class="dag-arrow done"/g) || []).length === 1,
  "groupless run keeps one arrow between its steps: " + flat);
assert(flat.indexOf('data-step-id="plan"') < flat.indexOf('class="dag-arrow') &&
  flat.indexOf('class="dag-arrow') < flat.indexOf('data-step-id="implement"'),
  "groupless run keeps node, arrow, node order: " + flat);

// Parallel group: one branch container holding both children, one arrow each side.
const parallel = renderDAGRowHTML({ id: "run-par", status: "running", steps: [
  { step_id: "plan", status: "succeeded" },
  { step_id: "api", status: "succeeded", group: "fanout" },
  { step_id: "web", status: "running", group: "fanout" },
  { step_id: "verify", status: "pending" }
] });
assert((parallel.match(/class="dag-branch"/g) || []).length === 1,
  "one branch container for one parallel group: " + parallel);
assert(parallel.includes('<div class="dag-branch" data-group="fanout">'),
  "branch container carries the group id: " + parallel);
assert(parallel.includes('<span class="dag-step-id" title="fanout">fanout</span>'),
  "branch is labelled with the group id: " + parallel);

const apiIdx = parallel.indexOf('data-step-id="api"');
const webIdx = parallel.indexOf('data-step-id="web"');
const verifyIdx = parallel.indexOf('data-step-id="verify"');
assert(apiIdx > 0 && apiIdx < webIdx && webIdx < verifyIdx,
  "group children stay together and before the next step: " + parallel);
assert(!parallel.slice(apiIdx, webIdx).includes("dag-arrow"),
  "children inside a branch are not chained by arrows: " + parallel);
assert(parallel.slice(webIdx, verifyIdx).includes("dag-arrow"),
  "the branch is followed by an arrow to the next step: " + parallel);
assert((parallel.match(/class="dag-arrow /g) || []).length === 2,
  "one arrow before and one after the branch: " + parallel);
assert(parallel.includes('class="dag-arrow done"') && parallel.includes('class="dag-arrow active"'),
  "branch arrows use the aggregated child status (done before, active after): " + parallel);

// All children succeeded: the branch behaves as a done pseudo-node.
const allDone = renderDAGRowHTML({ id: "run-done", status: "succeeded", steps: [
  { step_id: "api", status: "succeeded", group: "g" },
  { step_id: "web", status: "succeeded", group: "g" },
  { step_id: "verify", status: "pending" }
] });
assert(allDone.includes('class="dag-arrow done"'),
  "all-succeeded branch colours its trailing arrow done: " + allDone);
`
		cmd := exec.CommandContext(context.Background(), nodePath, "-e", script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("DAG parallel branch JS check failed: %v\n%s", err, string(out))
		}
	})
}

func extractJSConstArray(htmlSource, constName string) (string, error) {
	sig := "const " + constName + " ="
	start := strings.Index(htmlSource, sig)
	if start < 0 {
		return "", fmt.Errorf("const %s not found", constName)
	}
	bracketStart := strings.Index(htmlSource[start:], "[")
	if bracketStart < 0 {
		return "", fmt.Errorf("opening bracket for %s not found", constName)
	}
	depth := 0
	for i := start + bracketStart; i < len(htmlSource); i++ {
		switch htmlSource[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				end := i + 1
				if end < len(htmlSource) && htmlSource[end] == ';' {
					end++
				}
				return htmlSource[start:end], nil
			}
		}
	}
	return "", fmt.Errorf("closing bracket for %s not found", constName)
}

func extractJSFunction(htmlSource, funcName string) (string, error) {
	sig := "function " + funcName + "("
	start := strings.Index(htmlSource, sig)
	if start < 0 {
		return "", fmt.Errorf("function %s not found", funcName)
	}
	if start >= 6 && htmlSource[start-6:start] == "async " {
		start -= 6
	}
	braceStart := strings.Index(htmlSource[start:], "{")
	if braceStart < 0 {
		return "", fmt.Errorf("opening brace for %s not found", funcName)
	}
	depth := 0
	for i := start + braceStart; i < len(htmlSource); i++ {
		switch htmlSource[i] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return htmlSource[start : i+1], nil
			}
		}
	}
	return "", fmt.Errorf("closing brace for %s not found", funcName)
}

func jsonContains(body, fragment string) bool {
	return bytes.Contains(
		[]byte(stripWhitespace(body)),
		[]byte(stripWhitespace(fragment)),
	)
}

func stripWhitespace(text string) string {
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\n' || r == '\t' || r == '\r' {
			return -1
		}
		return r
	}, text)
}

type fakeSubmitter struct {
	run        domain.TaskRun
	err        error
	lastTitle  string
	lastSource string
	lastInput  string
	// lastArtifacts maps each uploaded file name to its content.
	lastArtifacts     map[string]string
	lastArtifactsFrom string
}

func (f *fakeSubmitter) SubmitRun(ctx context.Context, req app.SubmitRequest) (app.Submission, error) {
	f.lastTitle = req.Title
	f.lastSource = req.Source
	f.lastInput = req.Input
	f.lastArtifactsFrom = req.ArtifactsFrom
	f.lastArtifacts = map[string]string{}
	for _, upload := range req.Artifacts {
		content, _ := io.ReadAll(upload.Content)
		f.lastArtifacts[upload.Name] = string(content)
	}
	return app.Submission{Run: f.run}, f.err
}

type fakeRuns struct {
	runs            map[string]domain.TaskRun
	list            []domain.TaskRun
	events          []domain.Event
	err             error
	lastContext     context.Context
	lastEventsRunID string
}

func (f *fakeRuns) ListTaskRuns(ctx context.Context) ([]domain.TaskRun, error) {
	f.lastContext = ctx
	if f.err != nil {
		return nil, f.err
	}
	return f.list, nil
}

func (f *fakeRuns) GetTaskRun(ctx context.Context, id string) (domain.TaskRun, error) {
	f.lastContext = ctx
	if f.err != nil {
		return domain.TaskRun{}, f.err
	}
	run, ok := f.runs[id]
	if !ok {
		return domain.TaskRun{}, fmt.Errorf("%w: %s", app.ErrTaskRunNotFound, id)
	}
	return run, nil
}

func (f *fakeRuns) TaskRunEvents(ctx context.Context, taskRunID string) ([]domain.Event, error) {
	f.lastEventsRunID = taskRunID
	return f.events, nil
}

type fakeWorkflows struct {
	names []string
	err   error
}

func (f *fakeWorkflows) Resolve(name string) (domain.WorkflowSnapshot, error) {
	return domain.WorkflowSnapshot{}, nil
}

func (f *fakeWorkflows) List() ([]string, error) {
	return f.names, f.err
}

type fakeReloader struct {
	outcome app.ReloadOutcome
	err     error
	calls   int
}

func (f *fakeReloader) Reload(ctx context.Context) (app.ReloadOutcome, error) {
	f.calls++
	return f.outcome, f.err
}
