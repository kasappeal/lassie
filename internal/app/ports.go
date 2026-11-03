// Package app contains Collie's application use cases and ports.
package app

import (
	"context"
	"errors"

	"github.com/kasappeal/Collie/internal/domain"
)

var ErrTaskRunNotFound = errors.New("task run not found")
var ErrProjectNotFound = errors.New("project not found")
var ErrNotAGitRepository = errors.New("not a git repository")
var ErrWorkflowNotFound = errors.New("workflow not found")
var ErrProjectActiveRun = errors.New("project already has an active run")

type TaskRunRepository interface {
	CreateTaskRun(context.Context, domain.TaskRun, domain.Event) error
	GetTaskRun(context.Context, string) (domain.TaskRun, error)
	SaveTaskRun(context.Context, domain.TaskRun, domain.Event) error
	TaskRunEvents(context.Context, string) ([]domain.Event, error)
	HasActiveTaskRun(context.Context, string) (bool, error)
}

// Git operates on the source repository and the Collie-owned worktrees of a
// registered project.
type Git interface {
	Inspect(ctx context.Context, projectPath string) (domain.GitInfo, error)
	GetWorktree(ctx context.Context, runID, worktreesDir string) (domain.WorktreeInfo, error)
	CreateWorktree(ctx context.Context, projectPath, baseCommit, runID, worktreesDir string) (domain.WorktreeInfo, error)
}

// WorkflowSource resolves named workflows into immutable snapshots for new
// runs.
type WorkflowSource interface {
	Resolve(name string) (domain.WorkflowSnapshot, error)
}
