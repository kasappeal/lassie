package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/Collie/internal/adapters/httpapi"
	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

func TestServerRoutes(t *testing.T) {
	ctx := context.Background()

	submittingRun := domain.TaskRun{
		ID:         "run-1",
		Project:    "collie",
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
			"collie": {Name: "collie", Path: "/home/kas/Projects/Collie"},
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
			wantBody:   `[{"name":"collie","path":"/home/kas/Projects/Collie","worktree":"auto"}]`,
		},
		{
			name: "workflows list available names", method: http.MethodGet, path: "/v1/workflows",
			wantStatus: http.StatusOK, wantBody: `["quick-fix","review"]`,
		},
		{
			name: "submit creates a run", method: http.MethodPost, path: "/v1/runs",
			body:       `{"project":"collie","workflow":"quick-fix","input":"Fix the validation error"}`,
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
			{errors.New("boom"), http.StatusInternalServerError},
		}
		for _, errorCase := range errorCases {
			submitter := &fakeSubmitter{err: errorCase.err}
			runs, workflows := &fakeRuns{}, &fakeWorkflows{}
			server := httpapi.New(submitter, runs, workflows, projects, nil, nil)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/runs",
				bytes.NewReader([]byte(`{"project":"collie","workflow":"quick-fix","input":"x"}`)))
			server.Handler().ServeHTTP(recorder, request)

			if recorder.Code != errorCase.wantStatus {
				t.Errorf("error %v status = %d, want %d", errorCase.err, recorder.Code, errorCase.wantStatus)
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
			request := httptest.NewRequest(http.MethodGet, "/v1/runs?project=collie", nil)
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
			request := httptest.NewRequest(http.MethodGet, "/v1/runs?project=collie&status=running", nil)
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
		running.Metadata = map[string]string{"executor": "herdr", "agent_name": "collie-run-1"}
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
		if response.Metadata["agent_name"] != "collie-run-1" {
			t.Errorf("metadata = %v, want the persisted session identifiers", response.Metadata)
		}
		if len(response.Steps) != 1 || response.Steps[0].Status != "succeeded" || response.Steps[0].ResultSummary != "finished step implement" {
			t.Errorf("steps = %v, want one succeeded implement step", response.Steps)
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
			Data:      json.RawMessage(`{"project":"collie"}`),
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
			Data:      json.RawMessage(`{"project":"collie"}`),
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
		body := recorder.Body.String()
		for _, want := range []string{
			"<!doctype html>",
			"<title>Collie</title>",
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
			"collie-waiting-",
			"run_recovered",
			"user_answered",
			"restart_interrupted",
			"Resume Run",
			`id="waiting-resume-btn"`,
			"max-width: 960px;",
			"min-height: 360px;",
			`<span id="modal-title">New Run</span>`,
			`<div class="field-row">`,
			"grid-template-columns: 1fr 1fr;",
			`<textarea id="new-run-input" rows="18" aria-label="Task prompt"`,
			`title="Submit run (Ctrl+Enter / ⌘+Enter)"`,
			"handleNewRunInputKeydown",
			`aria-label="Delete Run"`,
			`id="drawer-delete-btn"`,
			`[data-theme="light"]`,
			`id="settings-btn"`,
			`id="settings-dropdown"`,
			`aria-haspopup="true"`,
			`aria-expanded="false"`,
			`aria-controls="settings-dropdown"`,
			`id="theme-toggle-btn"`,
			`collie.theme`,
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
			"<span>Waiting for you</span>",
			"waiting-card",
			"waiting-action-card",
			"waiting-head",
			"waiting-title",
			"door-badge",
			"--door-text",
			`id="theme-icon-sun"`,
			`id="theme-icon-moon"`,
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
		if dropdownStart < 0 || notifBtnIdx < dropdownStart || themeBtnIdx < notifBtnIdx || newRunBtnIdx < themeBtnIdx {
			t.Errorf("expected #desktop-notif-btn and #theme-toggle-btn inside #settings-dropdown before #new-run-btn")
		}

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
				"renderRunCardHTML",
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
  { id: "run-q1", project: "collie", status: "queued", task: { title: "Queued task" }, steps: [] },
  { id: "run-r1", project: "collie", status: "running", task: { title: "Running task" }, steps: [] },
  { id: "run-w1", project: "collie", status: "waiting_for_user", task: { title: "Waiting task" }, steps: [] },
  { id: "run-s1", project: "collie", status: "succeeded", task: { title: "Succeeded task" }, steps: [] },
  { id: "run-f1", project: "collie", status: "failed", task: { title: "Failed task" }, steps: [] },
  { id: "run-c1", project: "collie", status: "cancelled", task: { title: "Cancelled task" }, steps: [] }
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
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("findLatestNeedsUserEvent failed: %v\n%s", err, string(out))
			}
		})

		t.Run("renderStepProgressHTML and renderRunCardHTML render title first, project and workflow badges, and linked colored step dots", func(t *testing.T) {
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

// 1. Empty steps
assert(renderStepProgressHTML([]) === '<span class="rel-time">no steps yet</span>', "empty array should render no steps yet");
assert(renderStepProgressHTML(null) === '<span class="rel-time">no steps yet</span>', "null steps should render no steps yet");

// 2. Multiple steps with linked colored dots
const steps = [
  { step_id: "plan", status: "succeeded", attempts: 1 },
  { step_id: "implement", status: "running", attempts: 2 },
  { step_id: "verify", status: "pending", attempts: 0 }
];
const progressHTML = renderStepProgressHTML(steps);
const expectedProgress = '<div class="step-dots">' +
  '<span class="step-dot s-succeeded" title="plan: succeeded (#1)"></span>' +
  '<span class="step-link done" aria-hidden="true"></span>' +
  '<span class="step-dot s-running" title="implement: running (#2)"></span>' +
  '<span class="step-link active" aria-hidden="true"></span>' +
  '<span class="step-dot s-pending" title="verify: pending"></span>' +
  '</div>';
assert(progressHTML === expectedProgress, "unexpected progressHTML: " + progressHTML);
assert(!progressHTML.includes("step-pill"), "progressHTML should not include .step-pill");
assert(!progressHTML.includes(">plan<") && !progressHTML.includes(">implement<"), "progressHTML should not render visible step_id text labels");

// 3. renderRunCardHTML layout: title -> badges (project + workflow) -> foot (steps + rel-time)
const run = {
  id: "01a21e0c-bd67-7551-929c-f9fdf386a9ed",
  project: "collie",
  workflow: "quick-fix",
  status: "running",
  task: { title: "Redesign card", slug: "redesign-card", input: "Redesign UI card" },
  steps: steps,
  created_at: new Date().toISOString()
};
const cardHTML = renderRunCardHTML(run);
assert(!cardHTML.includes('class="badge'), "cardHTML should not include statusBadgeHTML/.badge");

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
assert(badgesMatch[1].includes('<span class="chip">collie</span>'),
  "card-badges should include project chip: " + badgesMatch[1]);
assert(badgesMatch[1].includes('<span class="chip mono">quick-fix</span>'),
  "card-badges should include workflow chip: " + badgesMatch[1]);

// .card-foot renders steps graph and .rel-time
const footMatch = cardHTML.match(/<div class="card-foot">([\s\S]*?)<\/div>\s*<\/article>/);
assert(footMatch, "card-foot not found: " + cardHTML);
assert(footMatch[1].includes(expectedProgress),
  "card-foot should include steps graph: " + footMatch[1]);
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

		t.Run("handleNewRunInputKeydown submits form on Ctrl+Enter and Cmd+Enter", func(t *testing.T) {
			fnSource, err := extractJSFunction(body, "handleNewRunInputKeydown")
			if err != nil {
				t.Fatalf("extract handleNewRunInputKeydown: %v", err)
			}
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}
			script := fnSource + `
const assert = (cond, msg) => { if (!cond) { console.error(msg); process.exit(1); } };

let submitCount = 0;
const submitBtn = { disabled: false };
const form = {
  requestSubmit() { submitCount++; }
};
const document = {
  getElementById(id) {
    if (id === "modal-submit-btn") return submitBtn;
    if (id === "new-run-form") return form;
    return null;
  }
};

function makeEvent(overrides) {
  let prevented = false;
  return Object.assign({
    key: "Enter",
    ctrlKey: false,
    metaKey: false,
    isComposing: false,
    preventDefault() { prevented = true; },
    get defaultPrevented() { return prevented; }
  }, overrides);
}

// 1. Plain Enter does not submit
const plainEnter = makeEvent({});
handleNewRunInputKeydown(plainEnter);
assert(submitCount === 0 && !plainEnter.defaultPrevented, "plain Enter should not submit");

// 2. Ctrl+Enter submits
const ctrlEnter = makeEvent({ ctrlKey: true });
handleNewRunInputKeydown(ctrlEnter);
assert(submitCount === 1 && ctrlEnter.defaultPrevented, "Ctrl+Enter should submit");

// 3. Cmd+Enter (metaKey) submits
const cmdEnter = makeEvent({ metaKey: true });
handleNewRunInputKeydown(cmdEnter);
assert(submitCount === 2 && cmdEnter.defaultPrevented, "Cmd+Enter should submit");

// 4. IME composition does not submit
const composingEnter = makeEvent({ ctrlKey: true, isComposing: true });
handleNewRunInputKeydown(composingEnter);
assert(submitCount === 2 && !composingEnter.defaultPrevented, "composing Ctrl+Enter should not submit");

// 5. Disabled submit button ignores shortcut
submitBtn.disabled = true;
const disabledEnter = makeEvent({ ctrlKey: true });
handleNewRunInputKeydown(disabledEnter);
assert(submitCount === 2 && disabledEnter.defaultPrevented, "disabled submit button should not trigger form submit");
`
			cmd := exec.CommandContext(ctx, nodePath, "-e", script)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("handleNewRunInputKeydown failed: %v\n%s", err, string(out))
			}
		})

		t.Run("task detail modal renders title in header, delete icon button, top badges, 30-line clamped prompt, click-to-view step details, collapsed events log, and inline event summary", func(t *testing.T) {
			nodePath, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node not found in PATH; skipping JS execution check")
			}

			// Verify static HTML/CSS contracts in body
			if !strings.Contains(body, `id="drawer-delete-btn" class="danger drawer-delete-btn" aria-label="Delete Run"`) {
				t.Errorf("expected #drawer-delete-btn to carry aria-label=\"Delete Run\"")
			}
			if strings.Contains(body, `>Delete Run</button>`) {
				t.Errorf("expected #drawer-delete-btn not to use 'Delete Run' button text")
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
					t.Errorf("expected CSS rule %q in ui.html", cssWant)
				}
			}
			for _, cssUnwanted := range []string{
				"dag-node-sub",
				"height: min(92vh, 1080px);",
				"Event Ledger",
				"Run Details",
			} {
				if strings.Contains(body, cssUnwanted) {
					t.Errorf("expected %q to be removed from ui.html", cssUnwanted)
				}
			}

			var fnSources []string
			for _, fnName := range []string{
				"escapeHTML",
				"formatTimestamp",
				"stateIconSVG",
				"statusBadgeHTML",
				"workflowBadgeHTML",
				"slugBadgeHTML",
				"displayTaskTitle",
				"renderDrawerTopBadgesHTML",
				"renderTaskPromptHTML",
				"renderDAGRowHTML",
				"renderSelectedStepDetailHTML",
				"toggleSelectedStep",
				"findLatestNeedsUserEvent",
				"formatEventDataBadges",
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
  project: "collie",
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
assert(topBadgesSection.includes("<span class=\"chip\">collie</span>"),
  "top badges should include project badge: " + topBadgesSection);
assert(topBadgesSection.includes("<span class=\"chip mono\">quick-fix</span>"),
  "top badges should include workflow badge: " + topBadgesSection);
assert(topBadgesSection.includes("class=\"chip slug\"") && topBadgesSection.includes(">improve-task-detail-modal<"),
  "top badges should include lowercase task slug badge: " + topBadgesSection);
assert(topBadgesSection.includes("id=\"drawer-run-id\"") && topBadgesSection.includes("data-copy=\"01a21e0c-bd67-7551-929c-f9fdf386a9ed\"") && topBadgesSection.includes(">01a21e0c</span>"),
  "top badges should show first UUID segment and copy full UUID on click: " + topBadgesSection);
assert(topBadgesSection.includes("id=\"drawer-status-badge\""), "top badges should include status badge");
const projPos = topBadgesSection.indexOf("<span class=\"chip\">collie</span>");
const wfPos = topBadgesSection.indexOf("<span class=\"chip mono\">quick-fix</span>");
const slugPos = topBadgesSection.indexOf("class=\"chip slug\"");
const uuidPos = topBadgesSection.indexOf("id=\"drawer-run-id\"");
const statusPos = topBadgesSection.indexOf("id=\"drawer-status-badge\"");
assert(projPos < wfPos && wfPos < slugPos && slugPos < uuidPos && uuidPos < statusPos,
  "expected badge order: project, workflow, slug, short UUID, status");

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
  metadata: { role: "coordinator" }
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
			headEnd := strings.Index(body, "</head>")
			styleStart := strings.Index(body, "<style>")
			earlyScriptIdx := strings.Index(body, `localStorage.getItem("collie.theme")`)
			if headEnd < 0 || styleStart < 0 || earlyScriptIdx < 0 || earlyScriptIdx > styleStart || earlyScriptIdx > headEnd {
				t.Errorf("expected early theme initialization script in <head> before <style>")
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

			script := `const THEME_STORAGE_KEY = "collie.theme";` + "\n" + strings.Join(fnSources, "\n") + `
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

const elements = {
  "settings-btn": settingsBtn,
  "settings-dropdown": settingsDropdown,
  "desktop-notif-btn": notifBtn,
  "desktop-notif-text": notifText,
  "theme-toggle-btn": themeBtn,
  "theme-toggle-text": themeText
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
assert(localStorage.getItem("collie.theme") === "light", "localStorage should persist light");
assert(docAttrs.get("data-theme") === "light", "data-theme should update to light");
assert(metaAttrs.get("content") === "light", "color-scheme meta should update to light");
assert(themeBtn.getAttribute("aria-pressed") === "true", "aria-pressed should be true in light theme");
assert(themeText.textContent === "Light", "theme item value in light mode should show current state Light, got " + themeText.textContent);

// Reloading from localStorage preserves light
assert(loadStoredTheme() === "light", "loadStoredTheme should read persisted light theme");

// Toggle back to dark
toggleTheme();
assert(state.theme === "dark", "second toggle should return to dark");
assert(localStorage.getItem("collie.theme") === "dark", "localStorage should persist dark");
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

// With permission = "default", both items are enabled -> open focuses notifBtn, ArrowDown/ArrowUp cycle
Notification.permission = "default";
openSettingsMenu();
assert(document.activeElement === notifBtn, "opening menu with alerts enabled should focus first enabled item (notifBtn)");

let downPrevented = false;
handleSettingsMenuKeydown({ key: "ArrowDown", preventDefault() { downPrevented = true; } });
assert(downPrevented && document.activeElement === themeBtn, "ArrowDown should move focus to themeBtn");

handleSettingsMenuKeydown({ key: "ArrowDown", preventDefault() {} });
assert(document.activeElement === notifBtn, "ArrowDown should wrap focus around to notifBtn");

let upPrevented = false;
handleSettingsMenuKeydown({ key: "ArrowUp", preventDefault() { upPrevented = true; } });
assert(upPrevented && document.activeElement === themeBtn, "ArrowUp should cycle focus to themeBtn");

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
	run       domain.TaskRun
	err       error
	lastTitle string
}

func (f *fakeSubmitter) Submit(ctx context.Context, project, workflowName, taskInput string, title ...string) (app.Submission, error) {
	if len(title) > 0 {
		f.lastTitle = title[0]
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
