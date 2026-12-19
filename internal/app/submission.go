package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/kasappeal/lassie/internal/domain"
)

// RunCreatedEvent carries the submission facts of a run in its event payload.
type RunCreatedEvent struct {
	Project    string `json:"project"`
	Workflow   string `json:"workflow"`
	Worktree   bool   `json:"worktree"`
	BaseCommit string `json:"base_commit,omitempty"`
	// Artifacts are the task artifacts attached at submission.
	Artifacts []Artifact `json:"artifacts,omitempty"`
}

type RunSubmitter struct {
	repos        TaskRunRepository
	git          Git
	workflows    WorkflowSource
	projects     domain.Config
	config       *ConfigSource
	worktreesDir string
	artifactsDir string
	newID        func() string
}

// NewRunSubmitter wires the dependencies of run submission. newID defaults to
// UUID v7; tests inject deterministic identifiers.
func NewRunSubmitter(
	repos TaskRunRepository,
	git Git,
	workflows WorkflowSource,
	projects domain.Config,
	worktreesDir string,
	newID func() string,
) RunSubmitter {
	if newID == nil {
		newID = defaultNewID
	}
	return RunSubmitter{
		repos:        repos,
		git:          git,
		workflows:    workflows,
		projects:     projects,
		config:       NewConfigSource(projects),
		worktreesDir: worktreesDir,
		newID:        newID,
	}
}

// SetConfigSource attaches a shared configuration source so live reloads reach
// subsequent submissions.
func (s *RunSubmitter) SetConfigSource(config *ConfigSource) {
	s.config = config
}

// WithConfigSource returns a copy of the submitter wired to config.
func (s RunSubmitter) WithConfigSource(config *ConfigSource) RunSubmitter {
	s.config = config
	return s
}

// WithArtifactsDir returns a copy of the submitter that stores task artifacts
// under dir/<run-id>/.
func (s RunSubmitter) WithArtifactsDir(dir string) RunSubmitter {
	s.artifactsDir = dir
	return s
}

func (s RunSubmitter) currentConfig() domain.Config {
	if s.config != nil {
		return s.config.Current()
	}
	return s.projects
}

func defaultNewID() string {
	id, err := uuid.NewV7()
	if err != nil {
		// Version 7 fails only without usable system randomness. Version 4
		// degrades gracefully in that situation.
		id = uuid.New()
	}
	return id.String()
}

// Submission is the created run plus anything the developer should know
// that does not belong in the ledger, such as allowlist warnings.
type Submission struct {
	Run      domain.TaskRun
	Warnings []string
}

// SubmitRequest carries the arguments to create a new run.
type SubmitRequest struct {
	Project  string
	Workflow string
	Title    string
	Input    string
	// Source is stored with the run as is; empty means no source.
	Source string
	// Artifacts are files attached to the task.
	Artifacts []ArtifactUpload
	// ArtifactsFrom names a run whose task artifacts are copied to the new
	// run, as when a failed run is submitted again.
	ArtifactsFrom string
}

// Submit resolves the workflow, prepares the execution environment declared by
// the project's worktree mode, and stores the run. An empty workflow name is
// a coordinated run: no workflow is selected, the run's coordinator triages
// among the project's allowlisted workflows. A named workflow is preselected
// at submission and the run is still coordinated; the coordinator skips
// triage. The worktree is created during submission so the run starts from
// the captured base commit.
func (s RunSubmitter) Submit(ctx context.Context, project, workflowName, taskInput string, title ...string) (Submission, error) {
	explicitTitle := ""
	if len(title) > 0 {
		explicitTitle = title[0]
	}
	return s.SubmitRun(ctx, SubmitRequest{
		Project:  project,
		Workflow: workflowName,
		Title:    explicitTitle,
		Input:    taskInput,
	})
}

// SubmitRun submits a task run from a structured request.
func (s RunSubmitter) SubmitRun(ctx context.Context, req SubmitRequest) (Submission, error) {
	project := req.Project
	workflowName := req.Workflow
	taskInput := req.Input
	if taskInput == "" {
		return Submission{}, fmt.Errorf("%w", ErrTaskInputRequired)
	}

	taskTitle := domain.DeriveTaskTitle(req.Title)
	if taskTitle == "" {
		taskTitle = domain.DeriveTaskTitle(taskInput)
	}
	taskSlug := domain.DeriveTaskSlug(taskTitle)

	configured, ok := s.currentConfig().Projects[project]
	if !ok {
		return Submission{}, fmt.Errorf("%w: %q", ErrProjectNotFound, project)
	}

	warnings := []string(nil)
	snapshot := domain.WorkflowSnapshot{}
	if workflowName != "" {
		resolved, err := s.workflows.Resolve(workflowName)
		if err != nil {
			return Submission{}, err
		}
		snapshot = resolved
		if len(configured.Workflows) > 0 {
			allowlisted := false
			for _, candidate := range configured.Workflows {
				if candidate == workflowName {
					allowlisted = true
					break
				}
			}
			if !allowlisted {
				warnings = append(warnings, fmt.Sprintf(
					"workflow %q is outside project %q's allowlist; triage among the allowlist could not choose it",
					workflowName, project))
			}
		}
	}

	// Opened before the worktree exists, so an unknown run fails cleanly.
	uploads := req.Artifacts
	if req.ArtifactsFrom != "" {
		copies, closeAll, err := s.taskArtifactsOf(ctx, req.ArtifactsFrom)
		if err != nil {
			return Submission{}, err
		}
		defer closeAll()
		uploads = append(copies, uploads...)
	}

	runID := s.newID()
	worktree, worktreeInfo, err := s.prepareWorktree(ctx, configured, runID)
	if err != nil {
		return Submission{}, err
	}
	if !worktree {
		active, err := s.repos.HasActiveTaskRun(ctx, project)
		if err != nil {
			return Submission{}, err
		}
		if active {
			return Submission{}, fmt.Errorf(
				"%w: %q runs directly in its path, so only one run at a time is possible",
				ErrProjectActiveRun, project,
			)
		}
	}

	var baseCommit string
	if worktree {
		baseCommit = worktreeInfo.CommitSHA
	}

	artifacts, err := s.storeTaskArtifacts(runID, uploads)
	if err != nil {
		return Submission{}, err
	}

	createdAt := time.Now().UTC()
	run := domain.TaskRun{
		ID: runID,
		Task: domain.Task{
			ID:        s.newID(),
			Title:     taskTitle,
			Slug:      taskSlug,
			Input:     taskInput,
			CreatedAt: createdAt,
		},
		Project:    project,
		BaseCommit: baseCommit,
		Source:     req.Source,
		Workflow:   snapshot,
		Status:     domain.RunQueued,
		CreatedAt:  createdAt,
	}
	for _, step := range snapshot.RunSteps() {
		run.Steps = append(run.Steps, domain.StepRun{
			ID:     s.newID(),
			RunID:  run.ID,
			StepID: step.ID,
			Status: domain.StepPending,
		})
	}

	data, err := json.Marshal(RunCreatedEvent{
		Project:    project,
		Workflow:   snapshot.Name,
		Worktree:   worktree,
		BaseCommit: baseCommit,
		Artifacts:  artifacts,
	})
	if err != nil {
		return Submission{}, fmt.Errorf("encode run created event: %w", err)
	}
	event := domain.Event{
		ID:        s.newID(),
		TaskRunID: run.ID,
		Type:      "run_created",
		Data:      data,
		CreatedAt: createdAt,
	}

	if err := s.repos.CreateTaskRun(ctx, run, event); err != nil {
		if len(artifacts) > 0 {
			os.RemoveAll(filepath.Join(s.artifactsDir, run.ID))
		}
		return Submission{}, fmt.Errorf("store run: %w", err)
	}
	return Submission{Run: run, Warnings: warnings}, nil
}

// storeTaskArtifacts stores the task artifacts of a new run.
func (s RunSubmitter) storeTaskArtifacts(runID string, uploads []ArtifactUpload) ([]Artifact, error) {
	if len(uploads) == 0 {
		return nil, nil
	}
	if s.artifactsDir == "" {
		return nil, fmt.Errorf("artifacts are not enabled")
	}
	template := Artifact{Origin: ArtifactOriginTask}
	return storeArtifacts(filepath.Join(s.artifactsDir, runID), filepath.Join("files", "task"), template, uploads, s.newID)
}

// taskArtifactsOf opens the visible task artifacts of a run as uploads. The
// caller must call the returned function to close the files.
func (s RunSubmitter) taskArtifactsOf(ctx context.Context, runID string) ([]ArtifactUpload, func(), error) {
	source, err := s.repos.GetTaskRun(ctx, runID)
	if err != nil {
		return nil, nil, fmt.Errorf("copy artifacts from run %q: %w", runID, err)
	}
	events, err := s.repos.TaskRunEvents(ctx, source.ID)
	if err != nil {
		return nil, nil, fmt.Errorf("read events of run %q: %w", runID, err)
	}
	var uploads []ArtifactUpload
	var files []*os.File
	closeAll := func() {
		for _, file := range files {
			file.Close()
		}
	}
	for _, artifact := range RunArtifacts(source, events) {
		if artifact.Origin != ArtifactOriginTask {
			continue
		}
		file, err := os.Open(filepath.Join(s.artifactsDir, source.ID, artifact.Path))
		if err != nil {
			closeAll()
			return nil, nil, fmt.Errorf("copy artifact %q from run %q: %w", artifact.Name, runID, err)
		}
		files = append(files, file)
		uploads = append(uploads, ArtifactUpload{Name: artifact.Name, Content: file})
	}
	return uploads, closeAll, nil
}

// prepareWorktree applies the project's worktree mode. It reports whether the
// run will use a worktree and, for worktree runs, the created worktree.
func (s RunSubmitter) prepareWorktree(ctx context.Context, project domain.Project, runID string) (bool, domain.WorktreeInfo, error) {
	switch project.WorktreeMode() {
	case domain.WorktreeNever:
		return false, domain.WorktreeInfo{}, nil

	case domain.WorktreeAlways:
		info, err := s.git.Inspect(ctx, project.Path)
		if err != nil {
			return false, domain.WorktreeInfo{}, fmt.Errorf(
				"project %q has worktree: true, and worktrees require a git repository: %w", project.Name, err)
		}
		created, err := s.git.CreateWorktree(ctx, project.Path, info.CommitSHA, runID, s.worktreesDir)
		if err != nil {
			return false, domain.WorktreeInfo{}, fmt.Errorf("create run worktree: %w", err)
		}
		return true, created, nil

	default: // WorktreeAuto
		info, err := s.git.Inspect(ctx, project.Path)
		if err != nil {
			if errors.Is(err, ErrNotAGitRepository) {
				return false, domain.WorktreeInfo{}, nil
			}
			return false, domain.WorktreeInfo{}, fmt.Errorf("inspect project %q: %w", project.Name, err)
		}
		created, err := s.git.CreateWorktree(ctx, project.Path, info.CommitSHA, runID, s.worktreesDir)
		if err != nil {
			return false, domain.WorktreeInfo{}, fmt.Errorf("create run worktree: %w", err)
		}
		return true, created, nil
	}
}
