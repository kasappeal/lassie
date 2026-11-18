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
var ErrRunNotClaimed = errors.New("run not claimed")
var ErrWorkflowNotFound = errors.New("workflow not found")
var ErrProjectActiveRun = errors.New("project already has an active run")

type TaskRunRepository interface {
	CreateTaskRun(context.Context, domain.TaskRun, domain.Event) error
	// StartTaskRun atomically claims a queued run: it transitions the run to
	// running together with the run_started event and reports whether the
	// claim succeeded, so concurrent schedulers cannot start the same run
	// twice.
	StartTaskRun(context.Context, domain.TaskRun) (domain.TaskRun, error)
	GetTaskRun(context.Context, string) (domain.TaskRun, error)
	SaveTaskRun(context.Context, domain.TaskRun, domain.Event) error
	TaskRunEvents(context.Context, string) ([]domain.Event, error)
	HasActiveTaskRun(context.Context, string) (bool, error)
	ListTaskRunsByStatus(context.Context, domain.RunStatus) ([]domain.TaskRun, error)
	CountActiveTaskRuns(context.Context) (int, error)
}

// Git operates on the source repository and the Collie-owned worktrees of a
// registered project.
type Git interface {
	Inspect(ctx context.Context, projectPath string) (domain.GitInfo, error)
	GetWorktree(ctx context.Context, runID, worktreesDir string) (domain.WorktreeInfo, error)
	CreateWorktree(ctx context.Context, projectPath, baseCommit, runID, worktreesDir string) (domain.WorktreeInfo, error)
}

// WorkflowSource resolves named workflows into immutable snapshots for new
// runs and lists the available workflow names.
type WorkflowSource interface {
	Resolve(name string) (domain.WorkflowSnapshot, error)
	List() ([]string, error)
}

// RunExecutor settles one task run. Execute blocks the caller's goroutine
// until the run is done, failed, or interrupted, so the caller can react to
// the result immediately.
type RunExecutor interface {
	Execute(ctx context.Context, run domain.TaskRun, runDir string) (ExecutionOutcome, error)
}
