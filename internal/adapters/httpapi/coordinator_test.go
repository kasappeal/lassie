package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/kasappeal/Collie/internal/adapters/httpapi"
	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

// testProjects mirrors the server_test config: one collie project.
func testProjects() domain.Config {
	return domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"collie": {Name: "collie", Path: "/home/kas/Projects/Collie"},
		},
	}
}

type fakeCoordinator struct {
	briefing     app.CoordinatorBriefing
	briefingErr  error
	selected     []string
	selectErr    error
	startedSteps []string
	startSession app.StepSession
	startErr     error
	lastPrompt   string
	waitState    string
	waitErr      error
	reports      []reportCall
	reportErr    error
	requests     []userRequestCall
	requestErr   error
	answers      []string
	answerErr    error
	cancelled    []string
	cancelErr    error
}

type reportCall struct {
	runID   string
	stepID  string
	status  string
	summary string
}

type userRequestCall struct {
	runID    string
	question string
	step     string
}

func (f *fakeCoordinator) Cancel(ctx context.Context, runID string) error {
	f.cancelled = append(f.cancelled, runID)
	return f.cancelErr
}

func (f *fakeCoordinator) Briefing(ctx context.Context, runID string) (app.CoordinatorBriefing, error) {
	return f.briefing, f.briefingErr
}

func (f *fakeCoordinator) SelectWorkflow(ctx context.Context, runID, workflow, reason string) error {
	f.selected = append(f.selected, workflow)
	return f.selectErr
}

func (f *fakeCoordinator) StartStep(ctx context.Context, runID, stepID, prompt string) (app.StepSession, error) {
	f.startedSteps = append(f.startedSteps, stepID)
	f.lastPrompt = prompt
	return f.startSession, f.startErr
}

func (f *fakeCoordinator) WaitStep(ctx context.Context, runID, stepID string) (app.WaitOutcome, error) {
	return app.WaitOutcome{Step: stepID, State: f.waitState}, f.waitErr
}

func (f *fakeCoordinator) ReportStep(ctx context.Context, runID, stepID, status, summary string) error {
	f.reports = append(f.reports, reportCall{runID, stepID, status, summary})
	return f.reportErr
}

func (f *fakeCoordinator) RequestUser(ctx context.Context, runID, question, stepID string) error {
	f.requests = append(f.requests, userRequestCall{runID, question, stepID})
	return f.requestErr
}

func (f *fakeCoordinator) Answer(ctx context.Context, runID, answer string) error {
	f.answers = append(f.answers, answer)
	return f.answerErr
}

func TestCoordinatorEndpoints(t *testing.T) {
	coordinator := &fakeCoordinator{}
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, testProjects(), nil, coordinator)

	t.Run("briefing returns the payload", func(t *testing.T) {
		coordinator.briefing = app.CoordinatorBriefing{
			RunID: "run-1", Project: "collie", ProjectPath: "/project",
			TaskInput: "Fix it", Status: "running",
			Workflows: []app.WorkflowBriefing{{ID: "quick-fix", Description: "Small fixes"}},
		}

		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/briefing", nil))

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
		}
		var briefing app.CoordinatorBriefing
		if err := json.Unmarshal(recorder.Body.Bytes(), &briefing); err != nil {
			t.Fatalf("decode briefing: %v", err)
		}
		if briefing.RunID != "run-1" || len(briefing.Workflows) != 1 || briefing.Workflows[0].Description != "Small fixes" {
			t.Errorf("briefing = %+v, want the run facts with the catalog", briefing)
		}
	})

	t.Run("workflow selection carries the body", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/workflow",
			bytes.NewReader([]byte(`{"workflow":"quick-fix","reason":"smallest change"}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK || len(coordinator.selected) != 1 || coordinator.selected[0] != "quick-fix" {
			t.Fatalf("status = %d body %s selected = %v", recorder.Code, recorder.Body.String(), coordinator.selected)
		}
	})

	t.Run("step start returns the session and carries the prompt", func(t *testing.T) {
		coordinator.startSession = app.StepSession{AgentName: "collie-run1", WorkspaceID: "w1"}

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/steps/implement/start",
			bytes.NewReader([]byte(`{"prompt":"Fix the validation error"}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
		}
		var session app.StepSession
		if err := json.Unmarshal(recorder.Body.Bytes(), &session); err != nil {
			t.Fatalf("decode session: %v", err)
		}
		if session.AgentName != "collie-run1" || session.WorkspaceID != "w1" {
			t.Errorf("session = %+v, want the spawned session", session)
		}
		if coordinator.lastPrompt != "Fix the validation error" {
			t.Errorf("prompt = %q, want the coordinator's briefing", coordinator.lastPrompt)
		}
	})

	t.Run("step report carries the judgment", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/steps/implement/report",
			bytes.NewReader([]byte(`{"status":"succeeded","summary":"Fixed it"}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK || len(coordinator.reports) != 1 {
			t.Fatalf("status = %d body %s reports = %+v", recorder.Code, recorder.Body.String(), coordinator.reports)
		}
		report := coordinator.reports[0]
		if report.stepID != "implement" || report.status != "succeeded" || report.summary != "Fixed it" {
			t.Errorf("report = %+v, want the reported outcome", report)
		}
	})

	t.Run("user request and answer flow through", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/user-request",
			bytes.NewReader([]byte(`{"question":"Which approach?"}`)))
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || len(coordinator.requests) != 1 || coordinator.requests[0].question != "Which approach?" {
			t.Fatalf("status = %d body %s requests = %+v", recorder.Code, recorder.Body.String(), coordinator.requests)
		}

		recorder = httptest.NewRecorder()
		request = httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/answer",
			bytes.NewReader([]byte(`{"answer":"Approach B"}`)))
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || len(coordinator.answers) != 1 || coordinator.answers[0] != "Approach B" {
			t.Fatalf("status = %d body %s answers = %v", recorder.Code, recorder.Body.String(), coordinator.answers)
		}
	})

	t.Run("malformed bodies are rejected", func(t *testing.T) {
		for _, path := range []string{
			"/v1/runs/run-1/workflow", "/v1/runs/run-1/steps/implement/start",
			"/v1/runs/run-1/steps/implement/report",
			"/v1/runs/run-1/user-request", "/v1/runs/run-1/answer",
		} {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader([]byte(`{broken`)))
			server.Handler().ServeHTTP(recorder, request)
			if recorder.Code != http.StatusBadRequest {
				t.Errorf("POST %s status = %d, want 400", path, recorder.Code)
			}
		}
	})

	t.Run("contract violations map to status codes", func(t *testing.T) {
		errorCases := []struct {
			err        error
			wantStatus int
		}{
			{fmt.Errorf("%w: gone", app.ErrTaskRunNotFound), http.StatusNotFound},
			{fmt.Errorf("%w: gone", app.ErrWorkflowNotFound), http.StatusNotFound},
			{fmt.Errorf("%w: gone", app.ErrStepNotFound), http.StatusNotFound},
			{fmt.Errorf("%w: busy", app.ErrRunNotRunning), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrRunNotWaiting), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrWorkflowAlreadySelected), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrWorkflowNotAllowed), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrStepNotPending), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrStepNotRunning), http.StatusConflict},
			{fmt.Errorf("%w: bad", app.ErrWorkflowUndescribed), http.StatusBadRequest},
			{fmt.Errorf("%w: bad", app.ErrWorkflowNotSelected), http.StatusBadRequest},
			{errors.New("boom"), http.StatusInternalServerError},
		}
		for _, errorCase := range errorCases {
			probe := &fakeCoordinator{selectErr: errorCase.err}
			probeServer := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, testProjects(), nil, probe)

			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/workflow",
				bytes.NewReader([]byte(`{"workflow":"quick-fix"}`)))
			probeServer.Handler().ServeHTTP(recorder, request)

			if recorder.Code != errorCase.wantStatus {
				t.Errorf("error %v: status = %d, want %d (body %s)",
					errorCase.err, recorder.Code, errorCase.wantStatus, recorder.Body.String())
			}
		}
	})

	t.Run("without a coordinator the endpoints are unavailable", func(t *testing.T) {
		bare := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, testProjects(), nil, nil)

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/answer", bytes.NewReader([]byte(`{"answer":"x"}`)))
		bare.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("status = %d, want 503", recorder.Code)
		}
	})
}
