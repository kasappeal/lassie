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
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// testProjects mirrors the server_test config: one lassie project.
func testProjects() domain.Config {
	return domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/home/kas/Projects/Lassie"},
		},
	}
}

type fakeCoordinator struct {
	briefing       app.CoordinatorBriefing
	selected       []string
	selectedTitles []string
	selectErr      error
	startedSteps   []string
	startSession   app.StepSession
	startErr       error
	startCommand   bool
	commandExit    int
	commandSummary string
	lastPrompt     string
	waitState      string
	waitedSteps    []string
	waitErr        error
	reports        []reportCall
	reportErr      error
	requests       []userRequestCall
	requestErr     error
	answers        []string
	answerErr      error
	messages       []string
	messageErr     error
	cancelled      []string
	cancelErr      error
	deleted        []string
	deleteErr      error
	artifactSteps  []string
	artifactFiles  map[string]string
	artifactErr    error
}

type reportCall struct {
	runID    string
	stepID   string
	status   string
	summary  string
	rewindTo string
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

func (f *fakeCoordinator) Delete(ctx context.Context, runID string) error {
	f.deleted = append(f.deleted, runID)
	return f.deleteErr
}

func (f *fakeCoordinator) SelectWorkflow(ctx context.Context, runID, workflow, reason string, title ...string) error {
	f.selected = append(f.selected, workflow)
	if len(title) > 0 {
		f.selectedTitles = append(f.selectedTitles, title[0])
	} else {
		f.selectedTitles = append(f.selectedTitles, "")
	}
	return f.selectErr
}

func (f *fakeCoordinator) Briefing(ctx context.Context, runID string) (app.CoordinatorBriefing, error) {
	return f.briefing, nil
}

func (f *fakeCoordinator) StartStep(ctx context.Context, runID, stepID, prompt string) (app.StepStart, error) {
	f.startedSteps = append(f.startedSteps, stepID)
	f.lastPrompt = prompt
	if f.startCommand {
		return app.StepStart{Kind: "command", ExitCode: f.commandExit, Summary: f.commandSummary}, f.startErr
	}
	return app.StepStart{Kind: "agent", Session: &f.startSession}, f.startErr
}

func (f *fakeCoordinator) WaitStep(ctx context.Context, runID, stepID string) (app.WaitOutcome, error) {
	return app.WaitOutcome{Step: stepID, State: f.waitState}, f.waitErr
}

func (f *fakeCoordinator) WaitSteps(ctx context.Context, runID string, stepIDs []string) (app.WaitOutcome, error) {
	f.waitedSteps = stepIDs
	return app.WaitOutcome{Step: stepIDs[len(stepIDs)-1], State: f.waitState}, f.waitErr
}

func (f *fakeCoordinator) ReportStep(ctx context.Context, runID, stepID, status, summary, rewindTo string) error {
	f.reports = append(f.reports, reportCall{runID, stepID, status, summary, rewindTo})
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

func (f *fakeCoordinator) Message(ctx context.Context, runID, message string) error {
	f.messages = append(f.messages, message)
	return f.messageErr
}

func (f *fakeCoordinator) AddArtifacts(ctx context.Context, runID, stepID string, uploads []app.ArtifactUpload) ([]app.Artifact, error) {
	f.artifactSteps = append(f.artifactSteps, stepID)
	if f.artifactFiles == nil {
		f.artifactFiles = map[string]string{}
	}
	artifacts := []app.Artifact{}
	for _, upload := range uploads {
		content, _ := io.ReadAll(upload.Content)
		f.artifactFiles[upload.Name] = string(content)
		artifacts = append(artifacts, app.Artifact{ID: "a-" + upload.Name, Origin: app.ArtifactOriginStep, Step: stepID, Attempt: 1, Name: upload.Name, Size: int64(len(content))})
	}
	return artifacts, f.artifactErr
}

func TestCoordinatorEndpoints(t *testing.T) {
	coordinator := &fakeCoordinator{}
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, testProjects(), nil, coordinator)

	t.Run("workflow selection carries the body", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/workflow",
			bytes.NewReader([]byte(`{"workflow":"quick-fix","reason":"smallest change","title":"Fix validation bug"}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK || len(coordinator.selected) != 1 || coordinator.selected[0] != "quick-fix" {
			t.Fatalf("status = %d body %s selected = %v", recorder.Code, recorder.Body.String(), coordinator.selected)
		}
		if len(coordinator.selectedTitles) != 1 || coordinator.selectedTitles[0] != "Fix validation bug" {
			t.Errorf("selectedTitles = %v, want [Fix validation bug]", coordinator.selectedTitles)
		}
	})

	t.Run("workflow selection returns the step intents", func(t *testing.T) {
		coordinator.briefing = app.CoordinatorBriefing{Steps: []app.CoordinatorStepBriefing{
			{ID: "plan", Prompt: "Plan it."},
			{ID: "proof", Prompt: "Prove it."},
		}}
		defer func() { coordinator.briefing = app.CoordinatorBriefing{} }()

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/workflow",
			bytes.NewReader([]byte(`{"workflow":"quick-fix"}`)))
		server.Handler().ServeHTTP(recorder, request)

		var got struct {
			Status, Workflow string
			Steps            []struct{ ID, Intent string }
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &got); err != nil || recorder.Code != http.StatusOK {
			t.Fatalf("status = %d body = %s (decode err %v)", recorder.Code, recorder.Body.String(), err)
		}
		if got.Status != "selected" || got.Workflow != "quick-fix" || len(got.Steps) != 2 ||
			got.Steps[0].ID != "plan" || got.Steps[0].Intent != "Plan it." ||
			got.Steps[1].ID != "proof" || got.Steps[1].Intent != "Prove it." {
			t.Errorf("response = %+v, want selected quick-fix with the plan and proof intents", got)
		}
	})

	t.Run("step start returns the session and carries the prompt", func(t *testing.T) {
		coordinator.startSession = app.StepSession{AgentName: "lassie-run1", WorkspaceID: "w1"}
		defer func() { coordinator.startSession = app.StepSession{} }()

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/steps/implement/start",
			bytes.NewReader([]byte(`{"prompt":"Fix the validation error"}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
		}
		var start app.StepStart
		if err := json.Unmarshal(recorder.Body.Bytes(), &start); err != nil {
			t.Fatalf("decode start: %v", err)
		}
		if start.Kind != "agent" || start.Session.AgentName != "lassie-run1" || start.Session.WorkspaceID != "w1" {
			t.Errorf("start = %+v, want the spawned agent session", start)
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
		if report.stepID != "implement" || report.status != "succeeded" || report.summary != "Fixed it" || report.rewindTo != "" {
			t.Errorf("report = %+v, want the reported outcome", report)
		}

		recorder = httptest.NewRecorder()
		request = httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/steps/review/report",
			bytes.NewReader([]byte(`{"status":"failed","summary":"Tests broken","rewind_to":"implement"}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK || len(coordinator.reports) != 2 {
			t.Fatalf("status = %d body %s reports = %+v", recorder.Code, recorder.Body.String(), coordinator.reports)
		}
		rewindReport := coordinator.reports[1]
		if rewindReport.stepID != "review" || rewindReport.status != "failed" || rewindReport.rewindTo != "implement" {
			t.Errorf("rewind report = %+v, want rewind_to implement", rewindReport)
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

	t.Run("message delivers to the coordinator without changing the run", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/message",
			bytes.NewReader([]byte(`{"message":"hi"}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK || len(coordinator.messages) != 1 || coordinator.messages[0] != "hi" {
			t.Fatalf("status = %d body %s messages = %v", recorder.Code, recorder.Body.String(), coordinator.messages)
		}
		var response map[string]string
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode message response: %v", err)
		}
		if response["status"] != "delivered" {
			t.Errorf("status = %q, want delivered", response["status"])
		}

		for _, body := range []string{`{}`, `{"message":""}`} {
			recorder = httptest.NewRecorder()
			request = httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/message", bytes.NewReader([]byte(body)))
			server.Handler().ServeHTTP(recorder, request)
			if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "message is required") {
				t.Errorf("body %s: status = %d body %s, want 400 with message is required", body, recorder.Code, recorder.Body.String())
			}
		}

		coordinator.messageErr = fmt.Errorf("%w: status %q", app.ErrRunNotRunning, "queued")
		defer func() { coordinator.messageErr = nil }()
		recorder = httptest.NewRecorder()
		request = httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/message",
			bytes.NewReader([]byte(`{"message":"hi"}`)))
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusConflict {
			t.Errorf("status = %d body %s, want 409 for a non-running run", recorder.Code, recorder.Body.String())
		}

		coordinator.messageErr = nil
		recorder = httptest.NewRecorder()
		request = httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/message",
			bytes.NewReader([]byte(`{"message":"why did it fail?"}`)))
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || len(coordinator.messages) != 3 || coordinator.messages[2] != "why did it fail?" {
			t.Fatalf("status = %d body %s messages = %v, want a settled run accepted", recorder.Code, recorder.Body.String(), coordinator.messages)
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
			t.Fatalf("decode settled message response: %v", err)
		}
		if response["status"] != "delivered" {
			t.Errorf("status = %q, want delivered", response["status"])
		}
	})

	t.Run("delete run calls coordinator and returns deleted status", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodDelete, "/v1/runs/run-1", nil)
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK || len(coordinator.deleted) != 1 || coordinator.deleted[0] != "run-1" {
			t.Fatalf("status = %d body %s deleted = %v", recorder.Code, recorder.Body.String(), coordinator.deleted)
		}
		var body map[string]string
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode delete response: %v", err)
		}
		if body["status"] != "deleted" {
			t.Errorf("status = %q, want deleted", body["status"])
		}
	})

	t.Run("a command step start carries the outcome", func(t *testing.T) {
		coordinator.startCommand = true
		coordinator.commandExit = 0
		coordinator.commandSummary = "3 tests passed"
		defer func() { coordinator.startCommand = false }()

		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/steps/check/start",
			bytes.NewReader([]byte(`{"prompt":""}`)))
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
		}
		var start app.StepStart
		if err := json.Unmarshal(recorder.Body.Bytes(), &start); err != nil {
			t.Fatalf("decode start: %v", err)
		}
		if start.Kind != "command" || start.ExitCode != 0 || start.Summary != "3 tests passed" {
			t.Errorf("start = %+v, want the executed command outcome", start)
		}
	})

	t.Run("waiting on several steps passes them all and needs at least one", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/wait?step=code_review&step=security_review", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body)
		}
		if strings.Join(coordinator.waitedSteps, ",") != "code_review,security_review" {
			t.Errorf("waited steps = %v, want both query steps in order", coordinator.waitedSteps)
		}

		recorder = httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/wait", nil))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("status without step = %d, want 400", recorder.Code)
		}
	})

	t.Run("malformed bodies are rejected", func(t *testing.T) {
		for _, path := range []string{
			"/v1/runs/run-1/workflow", "/v1/runs/run-1/steps/implement/start",
			"/v1/runs/run-1/steps/implement/report",
			"/v1/runs/run-1/user-request", "/v1/runs/run-1/answer",
			"/v1/runs/run-1/message",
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
			{fmt.Errorf("%w: busy", app.ErrRunNotSettled), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrWorkflowAlreadySelected), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrWorkflowNotAllowed), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrStepNotPending), http.StatusConflict},
			{fmt.Errorf("%w: busy", app.ErrStepNotRunning), http.StatusConflict},
			{fmt.Errorf("%w: bad", app.ErrWorkflowUndescribed), http.StatusBadRequest},
			{fmt.Errorf("%w: bad", app.ErrWorkflowNotSelected), http.StatusBadRequest},
			{fmt.Errorf("%w: bad", app.ErrInvalidRewindTarget), http.StatusBadRequest},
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
