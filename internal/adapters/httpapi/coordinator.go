package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/kasappeal/lassie/internal/app"
)

// RunCoordinatorAPI is the slice of coordinator control the API exposes.
// Implemented by app.CoordinatorService; tests provide fakes.
type RunCoordinatorAPI interface {
	Cancel(ctx context.Context, runID string) error
	Delete(ctx context.Context, runID string) error
	SelectWorkflow(ctx context.Context, runID, workflow, reason string, title ...string) error
	Briefing(ctx context.Context, runID string) (app.CoordinatorBriefing, error)
	StartStep(ctx context.Context, runID, stepID, prompt string) (app.StepStart, error)
	WaitStep(ctx context.Context, runID, stepID string) (app.WaitOutcome, error)
	WaitSteps(ctx context.Context, runID string, stepIDs []string) (app.WaitOutcome, error)
	ReportStep(ctx context.Context, runID, stepID, status, summary, rewindTo string) error
	RequestUser(ctx context.Context, runID, question, stepID string) error
	Answer(ctx context.Context, runID, answer string) error
	Message(ctx context.Context, runID, message string) error
	AddArtifacts(ctx context.Context, runID, stepID string, uploads []app.ArtifactUpload) ([]app.Artifact, error)
}

func (s *Server) coordinatorAvailable(w http.ResponseWriter, r *http.Request) bool {
	if s.coordinator == nil {
		writeMessage(w, http.StatusServiceUnavailable, "coordinator control is not enabled")
		return false
	}
	return true
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	if err := s.coordinator.Cancel(r.Context(), r.PathValue("id")); err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelled"})
}

func (s *Server) handleDeleteRun(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	if err := s.coordinator.Delete(r.Context(), r.PathValue("id")); err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleWaitStep(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	outcome, err := s.coordinator.WaitStep(r.Context(), r.PathValue("id"), r.PathValue("step"))
	if err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

// handleWaitSteps waits for the first of several steps: ?step=a&step=b.
func (s *Server) handleWaitSteps(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	steps := r.URL.Query()["step"]
	if len(steps) == 0 {
		writeMessage(w, http.StatusBadRequest, "at least one step query parameter is required")
		return
	}
	outcome, err := s.coordinator.WaitSteps(r.Context(), r.PathValue("id"), steps)
	if err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, outcome)
}

type selectWorkflowRequest struct {
	Workflow string `json:"workflow"`
	Reason   string `json:"reason"`
	Title    string `json:"title"`
}

func (s *Server) handleSelectWorkflow(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	var body selectWorkflowRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMessage(w, http.StatusBadRequest, "decode request: "+err.Error())
		return
	}
	if body.Workflow == "" {
		writeMessage(w, http.StatusBadRequest, "workflow is required")
		return
	}
	if err := s.coordinator.SelectWorkflow(r.Context(), r.PathValue("id"), body.Workflow, body.Reason, body.Title); err != nil {
		writeCoordinatorError(w, err)
		return
	}
	// A triaged coordinator was briefed before any workflow existed: hand it
	// the step intents now, as a preselected run's briefing already has them.
	briefing, err := s.coordinator.Briefing(r.Context(), r.PathValue("id"))
	if err != nil {
		writeCoordinatorError(w, err)
		return
	}
	steps := make([]selectedStep, 0, len(briefing.Steps))
	for _, step := range briefing.Steps {
		steps = append(steps, selectedStep{ID: step.ID, Intent: step.Prompt, Group: step.Group})
	}
	writeJSON(w, http.StatusOK, selectWorkflowResponse{Status: "selected", Workflow: body.Workflow, Steps: steps})
}

type selectWorkflowResponse struct {
	Status   string         `json:"status"`
	Workflow string         `json:"workflow"`
	Steps    []selectedStep `json:"steps"`
}

type selectedStep struct {
	ID     string `json:"id"`
	Intent string `json:"intent"`
	Group  string `json:"group,omitempty"`
}

type startStepRequest struct {
	Prompt string `json:"prompt"`
}

func (s *Server) handleStartStep(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	var body startStepRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMessage(w, http.StatusBadRequest, "decode request: "+err.Error())
		return
	}
	start, err := s.coordinator.StartStep(r.Context(), r.PathValue("id"), r.PathValue("step"), body.Prompt)
	if err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, start)
}

type reportStepRequest struct {
	Status   string `json:"status"`
	Summary  string `json:"summary"`
	RewindTo string `json:"rewind_to"`
}

func (s *Server) handleReportStep(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	var body reportStepRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMessage(w, http.StatusBadRequest, "decode request: "+err.Error())
		return
	}
	if err := s.coordinator.ReportStep(r.Context(), r.PathValue("id"), r.PathValue("step"), body.Status, body.Summary, body.RewindTo); err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "reported"})
}

type userRequestRequest struct {
	Question string `json:"question"`
	Step     string `json:"step"`
}

func (s *Server) handleUserRequest(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	var body userRequestRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMessage(w, http.StatusBadRequest, "decode request: "+err.Error())
		return
	}
	if body.Question == "" {
		writeMessage(w, http.StatusBadRequest, "question is required")
		return
	}
	if err := s.coordinator.RequestUser(r.Context(), r.PathValue("id"), body.Question, body.Step); err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "waiting_for_user"})
}

type answerRequest struct {
	Answer string `json:"answer"`
}

func (s *Server) handleAnswer(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	var body answerRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMessage(w, http.StatusBadRequest, "decode request: "+err.Error())
		return
	}
	if body.Answer == "" {
		writeMessage(w, http.StatusBadRequest, "answer is required")
		return
	}
	if err := s.coordinator.Answer(r.Context(), r.PathValue("id"), body.Answer); err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "running"})
}

type messageRequest struct {
	Message string `json:"message"`
}

func (s *Server) handleMessage(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	var body messageRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeMessage(w, http.StatusBadRequest, "decode request: "+err.Error())
		return
	}
	if body.Message == "" {
		writeMessage(w, http.StatusBadRequest, "message is required")
		return
	}
	if err := s.coordinator.Message(r.Context(), r.PathValue("id"), body.Message); err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "delivered"})
}

// writeCoordinatorError maps coordinator contract violations to HTTP
// semantics: missing things are 404, state violations are 409, malformed
// requests are 400.
func writeCoordinatorError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, app.ErrTaskRunNotFound), errors.Is(err, app.ErrWorkflowNotFound), errors.Is(err, app.ErrStepNotFound),
		errors.Is(err, app.ErrArtifactNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, app.ErrRunNotRunning), errors.Is(err, app.ErrRunNotWaiting),
		errors.Is(err, app.ErrRunNotSettled),
		errors.Is(err, app.ErrWorkflowAlreadySelected), errors.Is(err, app.ErrWorkflowNotAllowed),
		errors.Is(err, app.ErrStepNotPending), errors.Is(err, app.ErrStepNotRunning),
		errors.Is(err, app.ErrStepNotStarted):
		writeError(w, http.StatusConflict, err)
	case errors.Is(err, app.ErrWorkflowUndescribed), errors.Is(err, app.ErrWorkflowNotSelected),
		errors.Is(err, app.ErrInvalidRewindTarget), errors.Is(err, app.ErrNoArtifactFiles):
		writeError(w, http.StatusBadRequest, err)
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}
