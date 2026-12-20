// Package httpapi exposes Lassie's HTTP API over a Unix socket listener. It
// maps HTTP requests onto application use cases and defines its own wire
// format so domain types stay transport-agnostic.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// RunSubmitter is the slice of run submission the API needs.
type RunSubmitter interface {
	SubmitRun(ctx context.Context, req app.SubmitRequest) (app.Submission, error)
}

// RunReader is the slice of run storage the API needs.
type RunReader interface {
	ListTaskRuns(ctx context.Context) ([]domain.TaskRun, error)
	GetTaskRun(ctx context.Context, id string) (domain.TaskRun, error)
	TaskRunEvents(ctx context.Context, taskRunID string) ([]domain.Event, error)
}

// RunStarter is the slice of the scheduler the API needs: newly submitted
// runs must be offered capacity immediately, because nothing else triggers
// the scheduler.
type RunStarter interface {
	ProcessQueued(ctx context.Context) error
}

// Reloader reloads configuration and workflow files on disk.
type Reloader interface {
	Reload(ctx context.Context) (app.ReloadOutcome, error)
}

// Doctor reviews the setup on disk.
type Doctor interface {
	Run(ctx context.Context) app.DoctorReport
}

type Server struct {
	submitter      RunSubmitter
	runs           RunReader
	workflows      app.WorkflowSource
	workflowEditor *app.WorkflowEditor
	projectEditor  *app.ProjectEditor
	projects       domain.Config
	config         *app.ConfigSource
	chatLaunchArgs app.LaunchArgsFunc
	attacher       app.SessionAttacher
	starter        RunStarter
	coordinator    RunCoordinatorAPI
	reloader       Reloader
	doctor         Doctor
	doctorMu       sync.Mutex
	doctorRun      *doctorFlight
	events         EventFeed
	http           *http.Server

	// artifactsDir holds each run's artifact files under <run-id>/.
	artifactsDir string

	// done ends open event streams on shutdown: http.Server.Shutdown waits
	// for active requests and never cancels them.
	done    chan struct{}
	closing sync.Once
}

// New wires the API. Pass a RunStarter in production so submissions reach the
// scheduler immediately, and a RunCoordinatorAPI to enable the coordinator
// control endpoints; tests may omit both.
func New(submitter RunSubmitter, runs RunReader, workflows app.WorkflowSource, projects domain.Config, starter RunStarter, coordinator RunCoordinatorAPI) *Server {
	server := &Server{
		submitter:   submitter,
		runs:        runs,
		workflows:   workflows,
		projects:    projects,
		config:      app.NewConfigSource(projects),
		starter:     starter,
		coordinator: coordinator,
		done:        make(chan struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", server.handleUI)
	mux.HandleFunc("GET /ui/{file}", server.handleUIAsset)
	mux.HandleFunc("GET /favicon.svg", server.handleFavicon)
	mux.HandleFunc("GET /v1/health", server.handleHealth)
	mux.HandleFunc("POST /v1/reload", server.handleReload)
	mux.HandleFunc("GET /v1/doctor", server.handleDoctor)
	mux.HandleFunc("GET /v1/projects", server.handleProjects)
	mux.HandleFunc("GET /v1/projects/{name}", server.handleGetProject)
	mux.HandleFunc("POST /v1/projects", server.handleCreateProject)
	mux.HandleFunc("PUT /v1/projects/{name}", server.handleUpdateProject)
	mux.HandleFunc("DELETE /v1/projects/{name}", server.handleDeleteProject)
	mux.HandleFunc("GET /v1/harnesses", server.handleHarnesses)
	mux.HandleFunc("GET /v1/chat/terminal", server.handleChatTerminal)
	mux.HandleFunc("GET /v1/runs/{id}/terminal", server.handleRunTerminal)
	mux.HandleFunc("GET /assets/xterm/{file}", server.handleXtermAsset)
	mux.HandleFunc("GET /v1/workflows", server.handleWorkflows)
	mux.HandleFunc("GET /v1/workflows/{name}", server.handleGetWorkflow)
	mux.HandleFunc("POST /v1/workflows", server.handleCreateWorkflow)
	mux.HandleFunc("PUT /v1/workflows/{name}", server.handleUpdateWorkflow)
	mux.HandleFunc("DELETE /v1/workflows/{name}", server.handleDeleteWorkflow)
	mux.HandleFunc("GET /v1/events/stream", server.handleEventStream)
	mux.HandleFunc("GET /v1/runs", server.handleListRuns)
	mux.HandleFunc("POST /v1/runs", server.handleSubmitRun)
	mux.HandleFunc("GET /v1/runs/{id}", server.handleGetRun)
	mux.HandleFunc("DELETE /v1/runs/{id}", server.handleDeleteRun)
	mux.HandleFunc("GET /v1/runs/{id}/events", server.handleGetRunEvents)
	mux.HandleFunc("GET /v1/runs/{id}/artifacts", server.handleListArtifacts)
	mux.HandleFunc("POST /v1/runs/{id}/artifacts", server.handleAddArtifacts)
	mux.HandleFunc("GET /v1/runs/{id}/artifacts/{artifact}", server.handleGetArtifact)
	mux.HandleFunc("POST /v1/runs/{id}/cancel", server.handleCancel)
	mux.HandleFunc("POST /v1/runs/{id}/workflow", server.handleSelectWorkflow)
	mux.HandleFunc("POST /v1/runs/{id}/steps/{step}/start", server.handleStartStep)
	mux.HandleFunc("GET /v1/runs/{id}/steps/{step}/wait", server.handleWaitStep)
	mux.HandleFunc("GET /v1/runs/{id}/wait", server.handleWaitSteps)
	mux.HandleFunc("POST /v1/runs/{id}/steps/{step}/report", server.handleReportStep)
	mux.HandleFunc("POST /v1/runs/{id}/user-request", server.handleUserRequest)
	mux.HandleFunc("POST /v1/runs/{id}/answer", server.handleAnswer)
	mux.HandleFunc("POST /v1/runs/{id}/message", server.handleMessage)

	server.http = &http.Server{Handler: mux}
	return server
}

// SetConfigSource attaches a shared configuration source so GET /v1/projects
// serves the active configuration after reloads.
func (s *Server) SetConfigSource(config *app.ConfigSource) {
	s.config = config
}

// SetReloader enables the POST /v1/reload endpoint.
func (s *Server) SetReloader(reloader Reloader) {
	s.reloader = reloader
}

// SetDoctor enables the GET /v1/doctor endpoint.
func (s *Server) SetDoctor(doctor Doctor) {
	s.doctor = doctor
}

// SetWorkflowEditor enables the workflow catalog and editing endpoints.
func (s *Server) SetWorkflowEditor(editor *app.WorkflowEditor) {
	s.workflowEditor = editor
}

// SetProjectEditor enables the project catalog and editing endpoints.
func (s *Server) SetProjectEditor(editor *app.ProjectEditor) {
	s.projectEditor = editor
}

// SetSessionAttacher enables attaching a browser terminal to a run's live
// agent sessions.
func (s *Server) SetSessionAttacher(attacher app.SessionAttacher) {
	s.attacher = attacher
}

// attachable reports whether the executor's sessions can be attached.
func (s *Server) attachable() bool {
	if s.attacher == nil {
		return false
	}
	_, err := s.attacher.AttachCommand("probe")
	return err == nil
}

// SetChatLaunchArgs enables the chat terminal. The function is the launch
// adapter that turns a profile's model and thinking level into flags.
func (s *Server) SetChatLaunchArgs(launchArgs app.LaunchArgsFunc) {
	s.chatLaunchArgs = launchArgs
}

func (s *Server) currentConfig() domain.Config {
	if s.config != nil {
		return s.config.Current()
	}
	return s.projects
}

// Handler exposes the routed HTTP handler, mainly for tests.
func (s *Server) Handler() http.Handler {
	return s.http.Handler
}

// Serve blocks until the listener closes or the service shuts down.
func (s *Server) Serve(ln net.Listener) error {
	return s.http.Serve(ln)
}

// Shutdown gracefully drains in-flight requests.
func (s *Server) Shutdown(ctx context.Context) error {
	s.closing.Do(func() { close(s.done) })
	return s.http.Shutdown(ctx)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

type harnessProfileResponse struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

type harnessesResponse struct {
	Default   string                   `json:"default"`
	Harnesses []harnessProfileResponse `json:"harnesses"`
}

func (s *Server) handleHarnesses(w http.ResponseWriter, r *http.Request) {
	cfg := s.currentConfig()
	profiles := []harnessProfileResponse{}
	for _, name := range cfg.ProfileNames() {
		profile := cfg.Harnesses[name]
		profiles = append(profiles, harnessProfileResponse{Name: name, Type: profile.Type, Model: profile.Model, Thinking: profile.Thinking})
	}
	writeJSON(w, http.StatusOK, harnessesResponse{Default: cfg.Defaults.Harness, Harnesses: profiles})
}

type reloadResponse struct {
	Status          string   `json:"status"`
	MaxParallelRuns int      `json:"max_parallel_runs"`
	Projects        []string `json:"projects"`
	Workflows       []string `json:"workflows"`
}

func (s *Server) handleReload(w http.ResponseWriter, r *http.Request) {
	if s.reloader == nil {
		writeMessage(w, http.StatusServiceUnavailable, "config reload is not enabled")
		return
	}
	outcome, err := s.reloader.Reload(r.Context())
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	projects := append([]string(nil), outcome.Projects...)
	sort.Strings(projects)
	if projects == nil {
		projects = []string{}
	}
	workflows := append([]string(nil), outcome.Workflows...)
	sort.Strings(workflows)
	if workflows == nil {
		workflows = []string{}
	}
	writeJSON(w, http.StatusOK, reloadResponse{
		Status:          "reloaded",
		MaxParallelRuns: outcome.MaxParallelRuns,
		Projects:        projects,
		Workflows:       workflows,
	})
}

type projectResponse struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Worktree string `json:"worktree"`
}

type projectCatalogResponse struct {
	Name        string   `json:"name"`
	Path        string   `json:"path"`
	Worktree    string   `json:"worktree"`
	Coordinator string   `json:"coordinator"`
	Allowlist   []string `json:"allowlist"`
	Valid       bool     `json:"valid"`
	Diagnostics []string `json:"diagnostics"`
	ActiveRuns  int      `json:"active_runs"`
	Revision    string   `json:"revision"`
	ConfigPath  string   `json:"config_path"`
}

type projectInheritedDefaultsResponse struct {
	SetupScript    string `json:"setup_script"`
	StepScript     string `json:"step_script"`
	TeardownScript string `json:"teardown_script"`
	Coordinator    string `json:"coordinator"`
	Worktree       string `json:"worktree"`
}

type projectAllowlistDetailResponse struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

type projectDetailResponse struct {
	Name              string                           `json:"name"`
	Path              string                           `json:"path"`
	Worktree          string                           `json:"worktree"`
	Coordinator       string                           `json:"coordinator"`
	Allowlist         []string                         `json:"allowlist"`
	SetupScript       string                           `json:"setup_script"`
	StepScript        string                           `json:"step_script"`
	TeardownScript    string                           `json:"teardown_script"`
	InheritedDefaults projectInheritedDefaultsResponse `json:"inherited_defaults"`
	AllowlistDetails  []projectAllowlistDetailResponse `json:"allowlist_details"`
	Valid             bool                             `json:"valid"`
	Diagnostics       []string                         `json:"diagnostics"`
	ActiveRuns        int                              `json:"active_runs"`
	Revision          string                           `json:"revision"`
	Modified          string                           `json:"modified"`
	ConfigPath        string                           `json:"config_path"`
}

func (s *Server) handleProjects(w http.ResponseWriter, r *http.Request) {
	if s.projectEditor != nil {
		details, err := s.projectEditor.Catalog(r.Context())
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		projects := make([]projectCatalogResponse, 0, len(details))
		for _, detail := range details {
			projects = append(projects, projectCatalogResponse{
				Name:        detail.Name,
				Path:        detail.Path,
				Worktree:    detail.WorktreeMode,
				Coordinator: detail.Coordinator,
				Allowlist:   nonNilStrings(detail.Workflows),
				Valid:       detail.Valid,
				Diagnostics: nonNilStrings(detail.Diagnostics),
				ActiveRuns:  detail.ActiveRuns,
				Revision:    detail.Revision,
				ConfigPath:  detail.ConfigPath,
			})
		}
		writeJSON(w, http.StatusOK, projects)
		return
	}

	cfg := s.currentConfig()
	names := make([]string, 0, len(cfg.Projects))
	for name := range cfg.Projects {
		names = append(names, name)
	}
	sort.Strings(names)

	projects := make([]projectResponse, 0, len(names))
	for _, name := range names {
		project := cfg.Projects[name]
		projects = append(projects, projectResponse{
			Name:     name,
			Path:     project.Path,
			Worktree: worktreeModeString(project.WorktreeMode()),
		})
	}
	writeJSON(w, http.StatusOK, projects)
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	if s.projectEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "project editing is not enabled")
		return
	}
	detail, err := s.projectEditor.Get(r.Context(), r.PathValue("name"))
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, projectDetailResponseFrom(detail))
}

type projectRequest struct {
	Name           *string  `json:"name"`
	Revision       string   `json:"revision"`
	Path           string   `json:"path"`
	Worktree       string   `json:"worktree"`
	Coordinator    string   `json:"coordinator"`
	Allowlist      []string `json:"allowlist"`
	SetupScript    string   `json:"setup_script"`
	StepScript     string   `json:"step_script"`
	TeardownScript string   `json:"teardown_script"`
}

const maxProjectRequestBodyBytes = 1 << 20

func decodeProjectBody(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxProjectRequestBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeMessage(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		writeMessage(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func projectCandidateFromRequest(name string, request projectRequest) (app.ProjectCandidate, []domain.FieldError) {
	candidate := app.ProjectCandidate{
		Name:           name,
		Path:           request.Path,
		Coordinator:    request.Coordinator,
		Workflows:      request.Allowlist,
		SetupScript:    request.SetupScript,
		StepScript:     request.StepScript,
		TeardownScript: request.TeardownScript,
	}
	var errs []domain.FieldError
	switch request.Worktree {
	case "", "auto":
		candidate.Worktree = nil
	case "always":
		value := true
		candidate.Worktree = &value
	case "never":
		value := false
		candidate.Worktree = &value
	default:
		errs = append(errs, domain.FieldError{
			Field:   fmt.Sprintf("projects.%s.worktree", name),
			Message: fmt.Sprintf("worktree must be auto, always, or never, got %q", request.Worktree),
		})
	}
	return candidate, errs
}

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	if s.projectEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "project editing is not enabled")
		return
	}
	var request projectRequest
	if !decodeProjectBody(w, r, &request) {
		return
	}
	name := ""
	if request.Name != nil {
		name = *request.Name
	}
	candidate, fieldErrs := projectCandidateFromRequest(name, request)
	if len(fieldErrs) > 0 {
		writeProjectError(w, &app.ValidationError{Fields: fieldErrs})
		return
	}
	detail, err := s.projectEditor.Create(r.Context(), candidate)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, projectDetailResponseFrom(detail))
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	if s.projectEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "project editing is not enabled")
		return
	}
	var request projectRequest
	if !decodeProjectBody(w, r, &request) {
		return
	}
	name := r.PathValue("name")
	if request.Name != nil && *request.Name != name {
		writeMessage(w, http.StatusBadRequest, "project name cannot be changed on update")
		return
	}
	if request.Revision == "" {
		writeMessage(w, http.StatusBadRequest, "revision is required")
		return
	}
	candidate, fieldErrs := projectCandidateFromRequest(name, request)
	if len(fieldErrs) > 0 {
		writeProjectError(w, &app.ValidationError{Fields: fieldErrs})
		return
	}
	detail, err := s.projectEditor.Update(r.Context(), candidate, request.Revision)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, projectDetailResponseFrom(detail))
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	if s.projectEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "project editing is not enabled")
		return
	}
	revision, ok := projectDeleteRevision(w, r)
	if !ok {
		return
	}
	if err := s.projectEditor.Delete(r.Context(), r.PathValue("name"), revision); err != nil {
		writeProjectError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func projectDeleteRevision(w http.ResponseWriter, r *http.Request) (string, bool) {
	if revision := r.URL.Query().Get("revision"); revision != "" {
		return revision, true
	}
	if r.Body == nil {
		writeMessage(w, http.StatusBadRequest, "revision is required")
		return "", false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxProjectRequestBodyBytes)
	var body struct {
		Revision string `json:"revision"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if errors.Is(err, io.EOF) {
			writeMessage(w, http.StatusBadRequest, "revision is required")
			return "", false
		}
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeMessage(w, http.StatusRequestEntityTooLarge, "request body too large")
			return "", false
		}
		writeMessage(w, http.StatusBadRequest, "invalid JSON body")
		return "", false
	}
	if body.Revision == "" {
		writeMessage(w, http.StatusBadRequest, "revision is required")
		return "", false
	}
	return body.Revision, true
}

func projectDetailResponseFrom(detail app.ProjectDetail) projectDetailResponse {
	allowlistDetails := make([]projectAllowlistDetailResponse, 0, len(detail.AllowlistDetails))
	for _, item := range detail.AllowlistDetails {
		allowlistDetails = append(allowlistDetails, projectAllowlistDetailResponse{Name: item.Name, Description: item.Description})
	}
	return projectDetailResponse{
		Name:           detail.Name,
		Path:           detail.Path,
		Worktree:       detail.WorktreeMode,
		Coordinator:    detail.Coordinator,
		Allowlist:      nonNilStrings(detail.Workflows),
		SetupScript:    detail.Scripts.SetupScript,
		StepScript:     detail.Scripts.StepScript,
		TeardownScript: detail.Scripts.TeardownScript,
		InheritedDefaults: projectInheritedDefaultsResponse{
			SetupScript:    detail.InheritedDefaults.SetupScript,
			StepScript:     detail.InheritedDefaults.StepScript,
			TeardownScript: detail.InheritedDefaults.TeardownScript,
			Coordinator:    detail.InheritedDefaults.Coordinator,
			Worktree:       detail.InheritedDefaults.WorktreeMode,
		},
		AllowlistDetails: allowlistDetails,
		Valid:            detail.Valid,
		Diagnostics:      nonNilStrings(detail.Diagnostics),
		ActiveRuns:       detail.ActiveRuns,
		Revision:         detail.Revision,
		Modified:         detail.Modified,
		ConfigPath:       detail.ConfigPath,
	}
}

func writeProjectError(w http.ResponseWriter, err error) {
	var validationErr *app.ValidationError
	if errors.As(err, &validationErr) {
		fields := make([]workflowFieldError, 0, len(validationErr.Fields))
		for _, field := range validationErr.Fields {
			fields = append(fields, workflowFieldError{Field: field.Field, Message: field.Message})
		}
		writeJSON(w, http.StatusBadRequest, workflowValidationErrorResponse{
			Error:  "project validation failed",
			Fields: fields,
		})
		return
	}
	switch {
	case errors.Is(err, app.ErrProjectNameInvalid):
		writeError(w, http.StatusBadRequest, err)
	case errors.Is(err, app.ErrProjectNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, app.ErrProjectExists), errors.Is(err, app.ErrProjectStale):
		writeError(w, http.StatusConflict, err)
	case errors.Is(err, app.ErrReloadNotEnabled):
		writeMessage(w, http.StatusServiceUnavailable, "config reload is not enabled")
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}

type workflowCatalogResponse struct {
	Name             string   `json:"name"`
	Description      string   `json:"description"`
	StepSummary      string   `json:"step_summary"`
	Valid            bool     `json:"valid"`
	Diagnostics      []string `json:"diagnostics"`
	AllowingProjects []string `json:"allowing_projects"`
	Revision         string   `json:"revision"`
	Modified         string   `json:"modified"`
	Path             string   `json:"path"`
}

type workflowDetailResponse struct {
	Name             string                 `json:"name"`
	Description      string                 `json:"description"`
	Steps            []workflowStepResponse `json:"steps"`
	StepSummary      string                 `json:"step_summary"`
	Valid            bool                   `json:"valid"`
	Diagnostics      []string               `json:"diagnostics"`
	AllowingProjects []string               `json:"allowing_projects"`
	Revision         string                 `json:"revision"`
	Modified         string                 `json:"modified"`
	Path             string                 `json:"path"`
}

type workflowStepResponse struct {
	ID          string                 `json:"id"`
	Type        string                 `json:"type"`
	Harness     string                 `json:"harness,omitempty"`
	Prompt      string                 `json:"prompt,omitempty"`
	PromptFile  string                 `json:"prompt_file,omitempty"`
	Title       string                 `json:"title,omitempty"`
	Message     string                 `json:"message,omitempty"`
	Run         string                 `json:"run,omitempty"`
	MaxAttempts *int                   `json:"max_attempts,omitempty"`
	Steps       []workflowStepResponse `json:"steps,omitempty"`
}

type workflowFieldError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type workflowValidationErrorResponse struct {
	Error  string               `json:"error"`
	Fields []workflowFieldError `json:"fields"`
}

func (s *Server) handleWorkflows(w http.ResponseWriter, r *http.Request) {
	if s.workflowEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "workflow editing is not enabled")
		return
	}
	details, err := s.workflowEditor.Catalog(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	responses := make([]workflowCatalogResponse, 0, len(details))
	for _, detail := range details {
		responses = append(responses, workflowCatalogResponse{
			Name:             detail.Name,
			Description:      detail.Description,
			StepSummary:      detail.StepSummary,
			Valid:            detail.Valid,
			Diagnostics:      nonNilStrings(detail.Diagnostics),
			AllowingProjects: nonNilStrings(detail.AllowingProjects),
			Revision:         detail.Revision,
			Modified:         detail.Modified,
			Path:             detail.Path,
		})
	}
	writeJSON(w, http.StatusOK, responses)
}

func (s *Server) handleGetWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.workflowEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "workflow editing is not enabled")
		return
	}
	detail, err := s.workflowEditor.Get(r.Context(), r.PathValue("name"))
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, workflowDetailResponseFrom(detail))
}

type workflowStepRequest struct {
	ID          string                `json:"id"`
	Type        string                `json:"type"`
	Harness     string                `json:"harness"`
	Prompt      string                `json:"prompt"`
	PromptFile  string                `json:"prompt_file"`
	Title       string                `json:"title"`
	Message     string                `json:"message"`
	Run         string                `json:"run"`
	MaxAttempts *int                  `json:"max_attempts"`
	Steps       []workflowStepRequest `json:"steps"`
}

type createWorkflowRequest struct {
	Name        string                `json:"name"`
	Description string                `json:"description"`
	Steps       []workflowStepRequest `json:"steps"`
}

type updateWorkflowRequest struct {
	Revision    string                `json:"revision"`
	Name        json.RawMessage       `json:"name"`
	Description string                `json:"description"`
	Steps       []workflowStepRequest `json:"steps"`
}

const maxWorkflowRequestBodyBytes = 1 << 20

func decodeWorkflowBody(w http.ResponseWriter, r *http.Request, out any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxWorkflowRequestBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(out); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeMessage(w, http.StatusRequestEntityTooLarge, "request body too large")
			return false
		}
		writeMessage(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func (s *Server) handleCreateWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.workflowEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "workflow editing is not enabled")
		return
	}
	var request createWorkflowRequest
	if !decodeWorkflowBody(w, r, &request) {
		return
	}
	candidate, fieldErrs := workflowCandidateFromRequest(request.Name, request.Description, request.Steps)
	if len(fieldErrs) > 0 {
		writeWorkflowError(w, &app.ValidationError{Fields: fieldErrs})
		return
	}
	detail, err := s.workflowEditor.Create(r.Context(), candidate)
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, workflowDetailResponseFrom(detail))
}

func (s *Server) handleUpdateWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.workflowEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "workflow editing is not enabled")
		return
	}
	var request updateWorkflowRequest
	if !decodeWorkflowBody(w, r, &request) {
		return
	}
	if len(request.Name) > 0 {
		writeMessage(w, http.StatusBadRequest, "workflow name cannot be changed on update")
		return
	}
	if request.Revision == "" {
		writeMessage(w, http.StatusBadRequest, "revision is required")
		return
	}
	candidate, fieldErrs := workflowCandidateFromRequest(r.PathValue("name"), request.Description, request.Steps)
	if len(fieldErrs) > 0 {
		writeWorkflowError(w, &app.ValidationError{Fields: fieldErrs})
		return
	}
	detail, err := s.workflowEditor.Update(r.Context(), candidate, request.Revision)
	if err != nil {
		writeWorkflowError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, workflowDetailResponseFrom(detail))
}

func (s *Server) handleDeleteWorkflow(w http.ResponseWriter, r *http.Request) {
	if s.workflowEditor == nil {
		writeMessage(w, http.StatusServiceUnavailable, "workflow editing is not enabled")
		return
	}
	if err := s.workflowEditor.Delete(r.Context(), r.PathValue("name")); err != nil {
		writeWorkflowError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func workflowCandidateFromRequest(name, description string, rawSteps []workflowStepRequest) (app.WorkflowCandidate, []domain.FieldError) {
	steps, fieldErrs := workflowStepsFromRequest(rawSteps, "steps")
	return app.WorkflowCandidate{Name: name, Description: description, Steps: steps}, fieldErrs
}

func workflowStepsFromRequest(raw []workflowStepRequest, prefix string) ([]domain.WorkflowStep, []domain.FieldError) {
	steps := make([]domain.WorkflowStep, 0, len(raw))
	var errs []domain.FieldError
	for index, rawStep := range raw {
		base := fmt.Sprintf("%s[%d]", prefix, index)
		step := domain.WorkflowStep{
			ID:          rawStep.ID,
			Type:        domain.StepType(rawStep.Type),
			Harness:     rawStep.Harness,
			Prompt:      rawStep.Prompt,
			PromptFile:  rawStep.PromptFile,
			Title:       rawStep.Title,
			Message:     rawStep.Message,
			Run:         rawStep.Run,
			MaxAttempts: domain.DefaultMaxStepAttempts,
		}
		if step.Type == domain.StepTypeParallel {
			if rawStep.MaxAttempts != nil {
				errs = append(errs, domain.FieldError{
					Field:   base + ".max_attempts",
					Message: fmt.Sprintf("step %q: max_attempts belongs on the group's children, not on the group", rawStep.ID),
				})
			}
			step.MaxAttempts = 0
		} else if rawStep.MaxAttempts != nil {
			if *rawStep.MaxAttempts < 1 {
				errs = append(errs, domain.FieldError{
					Field:   base + ".max_attempts",
					Message: fmt.Sprintf("step %q: max_attempts must be at least 1, got %d", rawStep.ID, *rawStep.MaxAttempts),
				})
			} else {
				step.MaxAttempts = *rawStep.MaxAttempts
			}
		}
		if len(rawStep.Steps) > 0 {
			children, childErrs := workflowStepsFromRequest(rawStep.Steps, base+".steps")
			step.Steps = children
			errs = append(errs, childErrs...)
		}
		steps = append(steps, step)
	}
	return steps, errs
}

func workflowDetailResponseFrom(detail app.WorkflowDetail) workflowDetailResponse {
	return workflowDetailResponse{
		Name:             detail.Name,
		Description:      detail.Description,
		Steps:            workflowStepsResponse(detail.Steps),
		StepSummary:      detail.StepSummary,
		Valid:            detail.Valid,
		Diagnostics:      nonNilStrings(detail.Diagnostics),
		AllowingProjects: nonNilStrings(detail.AllowingProjects),
		Revision:         detail.Revision,
		Modified:         detail.Modified,
		Path:             detail.Path,
	}
}

func workflowStepsResponse(steps []domain.WorkflowStep) []workflowStepResponse {
	responses := make([]workflowStepResponse, 0, len(steps))
	for _, step := range steps {
		response := workflowStepResponse{
			ID:         step.ID,
			Type:       string(step.Type),
			Harness:    step.Harness,
			Prompt:     step.Prompt,
			PromptFile: step.PromptFile,
			Title:      step.Title,
			Message:    step.Message,
			Run:        step.Run,
		}
		if step.Type != domain.StepTypeParallel && step.MaxAttempts > domain.DefaultMaxStepAttempts {
			attempts := step.MaxAttempts
			response.MaxAttempts = &attempts
		}
		if len(step.Steps) > 0 {
			response.Steps = workflowStepsResponse(step.Steps)
		}
		responses = append(responses, response)
	}
	return responses
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

func writeWorkflowError(w http.ResponseWriter, err error) {
	var validationErr *app.ValidationError
	if errors.As(err, &validationErr) {
		fields := make([]workflowFieldError, 0, len(validationErr.Fields))
		for _, field := range validationErr.Fields {
			fields = append(fields, workflowFieldError{Field: field.Field, Message: field.Message})
		}
		writeJSON(w, http.StatusBadRequest, workflowValidationErrorResponse{
			Error:  "workflow validation failed",
			Fields: fields,
		})
		return
	}
	switch {
	case errors.Is(err, app.ErrWorkflowNameInvalid):
		writeError(w, http.StatusBadRequest, err)
	case errors.Is(err, app.ErrWorkflowNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, app.ErrWorkflowExists), errors.Is(err, app.ErrWorkflowStale), errors.Is(err, app.ErrWorkflowAllowlisted):
		writeError(w, http.StatusConflict, err)
	case errors.Is(err, app.ErrReloadNotEnabled):
		writeMessage(w, http.StatusServiceUnavailable, "config reload is not enabled")
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}

type submitRunRequest struct {
	Project  string `json:"project"`
	Workflow string `json:"workflow"`
	Title    string `json:"title"`
	Input    string `json:"input"`
	Source   string `json:"source"`
	// ArtifactsFrom names a run whose task artifacts the new run copies.
	ArtifactsFrom string `json:"artifacts_from"`
}

// handleSubmitRun accepts a JSON body, or a multipart form with the same
// fields plus task artifacts as "file" parts.
func (s *Server) handleSubmitRun(w http.ResponseWriter, r *http.Request) {
	var request submitRunRequest
	var uploads []app.ArtifactUpload
	if isMultipart(r) {
		parsed, cleanup, err := artifactUploads(r)
		if err != nil {
			writeMessage(w, http.StatusBadRequest, err.Error())
			return
		}
		defer cleanup()
		uploads = parsed
		request = submitRunRequest{
			Project:       r.FormValue("project"),
			Workflow:      r.FormValue("workflow"),
			Title:         r.FormValue("title"),
			Input:         r.FormValue("input"),
			Source:        r.FormValue("source"),
			ArtifactsFrom: r.FormValue("artifacts_from"),
		}
	} else if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeMessage(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	submission, err := s.submitter.SubmitRun(r.Context(), app.SubmitRequest{
		Project:       request.Project,
		Workflow:      request.Workflow,
		Title:         request.Title,
		Input:         request.Input,
		Source:        request.Source,
		Artifacts:     uploads,
		ArtifactsFrom: request.ArtifactsFrom,
	})
	if err != nil {
		writeSubmitError(w, err)
		return
	}

	if s.starter != nil {
		if err := s.starter.ProcessQueued(r.Context()); err != nil {
			// The run is stored and queued; a later trigger can still start
			// it, so the submission itself stays successful.
			log.Printf("start queued runs after submission: %v", err)
		}
	}
	response, err := s.runResponse(r.Context(), submission.Run)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	response.Warnings = submission.Warnings
	writeJSON(w, http.StatusCreated, response)
}

func writeSubmitError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, app.ErrProjectNotFound), errors.Is(err, app.ErrWorkflowNotFound), errors.Is(err, app.ErrTaskRunNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, app.ErrProjectActiveRun):
		writeError(w, http.StatusConflict, err)
	case errors.Is(err, app.ErrNotAGitRepository), errors.Is(err, app.ErrTaskInputRequired):
		writeError(w, http.StatusBadRequest, err)
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	runs, err := s.runs.ListTaskRuns(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	projectFilter := r.URL.Query().Get("project")
	statusFilter := r.URL.Query().Get("status")
	sourceFilter := r.URL.Query().Get("source")

	responses := make([]runResponse, 0, len(runs))
	for _, run := range runs {
		if projectFilter != "" && run.Project != projectFilter {
			continue
		}
		if statusFilter != "" && string(run.Status) != statusFilter {
			continue
		}
		if sourceFilter != "" && run.Source != sourceFilter {
			continue
		}
		response, err := s.runResponse(r.Context(), run)
		if err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		responses = append(responses, response)
	}
	writeJSON(w, http.StatusOK, responses)
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.runs.GetTaskRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeGetRunError(w, err)
		return
	}
	response, err := s.runResponse(r.Context(), run)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func writeGetRunError(w http.ResponseWriter, err error) {
	if errors.Is(err, app.ErrTaskRunNotFound) {
		writeError(w, http.StatusNotFound, err)
		return
	}
	writeError(w, http.StatusInternalServerError, err)
}

func (s *Server) handleGetRunEvents(w http.ResponseWriter, r *http.Request) {
	run, err := s.runs.GetTaskRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeGetRunError(w, err)
		return
	}

	events, err := s.runs.TaskRunEvents(r.Context(), run.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	responses := make([]eventResponse, 0, len(events))
	for _, event := range events {
		responses = append(responses, eventResponse{
			ID:        event.ID,
			TaskRunID: event.TaskRunID,
			Type:      event.Type,
			Source:    event.Source,
			Data:      event.Data,
			CreatedAt: event.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, responses)
}

type runResponse struct {
	ID         string            `json:"id"`
	Status     string            `json:"status"`
	Project    string            `json:"project"`
	BaseCommit string            `json:"base_commit,omitempty"`
	Source     string            `json:"source,omitempty"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	// Attachable reports that the executor's live sessions can be opened as a
	// terminal through GET /v1/runs/{id}/terminal.
	Attachable  bool               `json:"attachable,omitempty"`
	Workflow    string             `json:"workflow"`
	Task        taskResponse       `json:"task"`
	Steps       []stepResponse     `json:"steps"`
	Artifacts   []artifactResponse `json:"artifacts"`
	CreatedAt   time.Time          `json:"created_at"`
	CompletedAt *time.Time         `json:"completed_at,omitempty"`
	// Warnings travel to the developer, never into the ledger: they are
	// advisory, like the out-of-allowlist note on preselected workflows.
	Warnings []string `json:"warnings,omitempty"`
}

type taskResponse struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Slug      string    `json:"slug"`
	Input     string    `json:"input"`
	CreatedAt time.Time `json:"created_at"`
}

type stepResponse struct {
	ID            string `json:"id"`
	StepID        string `json:"step_id"`
	Status        string `json:"status"`
	Attempts      int    `json:"attempts,omitempty"`
	ResultSummary string `json:"result_summary,omitempty"`
	Error         string `json:"error,omitempty"`
	Group         string `json:"group,omitempty"`
}

// runResponse is runResponseFrom plus the run's artifacts, which are read
// from its ledger events.
func (s *Server) runResponse(ctx context.Context, run domain.TaskRun) (runResponse, error) {
	artifacts, err := s.runArtifacts(ctx, run)
	if err != nil {
		return runResponse{}, err
	}
	response := runResponseFrom(run)
	response.Artifacts = artifactResponsesFrom(artifacts)
	response.Attachable = s.attachable()
	return response, nil
}

func runResponseFrom(run domain.TaskRun) runResponse {
	steps := make([]stepResponse, 0, len(run.Steps))
	for _, step := range run.Steps {
		resp := stepResponse{
			ID:            step.ID,
			StepID:        step.StepID,
			Status:        string(step.Status),
			Attempts:      step.Attempts,
			ResultSummary: step.ResultSummary,
			Error:         step.Error,
		}
		if group, ok := run.Workflow.GroupOf(step.StepID); ok {
			resp.Group = group.ID
		}
		steps = append(steps, resp)
	}

	return runResponse{
		ID:         run.ID,
		Status:     string(run.Status),
		Project:    run.Project,
		BaseCommit: run.BaseCommit,
		Source:     run.Source,
		Metadata:   run.Metadata,
		Workflow:   run.Workflow.Name,
		Task: taskResponse{
			ID:        run.Task.ID,
			Title:     taskTitleFrom(run.Task),
			Slug:      taskSlugFrom(run.Task),
			Input:     run.Task.Input,
			CreatedAt: run.Task.CreatedAt,
		},
		Steps:       steps,
		CreatedAt:   run.CreatedAt,
		CompletedAt: run.CompletedAt,
	}
}

func taskTitleFrom(task domain.Task) string {
	if task.Title != "" {
		return task.Title
	}
	return domain.DeriveTaskTitle(task.Input)
}

func taskSlugFrom(task domain.Task) string {
	if task.Slug != "" {
		return task.Slug
	}
	return domain.DeriveTaskSlug(taskTitleFrom(task))
}

type eventResponse struct {
	ID        string          `json:"id"`
	TaskRunID string          `json:"task_run_id"`
	Type      string          `json:"type"`
	Source    string          `json:"source,omitempty"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
}

func worktreeModeString(mode domain.WorktreeMode) string {
	switch mode {
	case domain.WorktreeAlways:
		return "always"
	case domain.WorktreeNever:
		return "never"
	default:
		return "auto"
	}
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	_ = encoder.Encode(body)
}

type errorResponse struct {
	Error string `json:"error"`
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeMessage(w, status, err.Error())
}

func writeMessage(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, errorResponse{Error: message})
}
