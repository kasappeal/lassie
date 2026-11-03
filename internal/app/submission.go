package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/kasappeal/Collie/internal/domain"
)

// RunCreatedEvent carries the submission facts of a run in its event payload.
type RunCreatedEvent struct {
	Project    string `json:"project"`
	Workflow   string `json:"workflow"`
	Worktree   bool   `json:"worktree"`
	BaseCommit string `json:"base_commit,omitempty"`
}

type RunSubmitter struct {
	repos        TaskRunRepository
	git          Git
	workflows    WorkflowSource
	projects     domain.Config
	worktreesDir string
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
		worktreesDir: worktreesDir,
		newID:        newID,
	}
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

// Submit resolves the workflow, prepares the execution environment declared by
// the project's worktree mode, and stores the run. The worktree is created
// during submission so the run starts from the captured base commit.
func (s RunSubmitter) Submit(ctx context.Context, project, workflowName, taskInput string) (domain.TaskRun, error) {
	if taskInput == "" {
		return domain.TaskRun{}, fmt.Errorf("task input is required")
	}

	configured, ok := s.projects.Projects[project]
	if !ok {
		return domain.TaskRun{}, fmt.Errorf("%w: %q", ErrProjectNotFound, project)
	}

	snapshot, err := s.workflows.Resolve(workflowName)
	if err != nil {
		return domain.TaskRun{}, err
	}

	runID := s.newID()
	worktree, worktreeInfo, err := s.prepareWorktree(ctx, configured, runID)
	if err != nil {
		return domain.TaskRun{}, err
	}
	if !worktree {
		active, err := s.repos.HasActiveTaskRun(ctx, project)
		if err != nil {
			return domain.TaskRun{}, err
		}
		if active {
			return domain.TaskRun{}, fmt.Errorf(
				"%w: %q runs directly in its path, so only one run at a time is possible",
				ErrProjectActiveRun, project,
			)
		}
	}

	var baseCommit string
	if worktree {
		baseCommit = worktreeInfo.CommitSHA
	}

	createdAt := time.Now().UTC()
	run := domain.TaskRun{
		ID: runID,
		Task: domain.Task{
			ID:        s.newID(),
			Input:     taskInput,
			CreatedAt: createdAt,
		},
		Project:    project,
		BaseCommit: baseCommit,
		Workflow:   snapshot,
		Status:     domain.RunQueued,
		CreatedAt:  createdAt,
	}
	for _, step := range snapshot.Steps {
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
	})
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("encode run created event: %w", err)
	}
	event := domain.Event{
		ID:        s.newID(),
		TaskRunID: run.ID,
		Type:      "run_created",
		Data:      data,
		CreatedAt: createdAt,
	}

	if err := s.repos.CreateTaskRun(ctx, run, event); err != nil {
		return domain.TaskRun{}, fmt.Errorf("store run: %w", err)
	}
	return run, nil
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
