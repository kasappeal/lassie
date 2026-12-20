// Package app contains Lassie's application use cases and ports.
package app

import (
	"context"
	"errors"

	"github.com/kasappeal/lassie/internal/domain"
)

var ErrTaskRunNotFound = errors.New("task run not found")
var ErrTaskInputRequired = errors.New("task input is required")
var ErrProjectNotFound = errors.New("project not found")
var ErrProjectExists = errors.New("project already exists")
var ErrProjectNameInvalid = errors.New("project name is invalid")
var ErrProjectStale = errors.New("was modified since it was read")
var ErrNotAGitRepository = errors.New("not a git repository")
var ErrRunNotClaimed = errors.New("run not claimed")
var ErrWorkflowNotFound = errors.New("workflow not found")
var ErrProjectActiveRun = errors.New("project already has an active run")
var ErrRunNotRunning = errors.New("run is not running")
var ErrRunNotWaiting = errors.New("run is not waiting for user")
var ErrWorkflowAlreadySelected = errors.New("workflow already selected")
var ErrWorkflowNotAllowed = errors.New("workflow is not in the project allowlist")
var ErrWorkflowUndescribed = errors.New("workflow has no description")
var ErrWorkflowExists = errors.New("workflow already exists")
var ErrWorkflowStale = errors.New("was modified since it was read")
var ErrWorkflowAllowlisted = errors.New("is allowlisted by projects")
var ErrWorkflowNameInvalid = errors.New("workflow name is invalid")
var ErrReloadNotEnabled = errors.New("config reload is not enabled")
var ErrStepNotFound = errors.New("step not found")
var ErrWorkflowNotSelected = errors.New("run has no workflow selected yet")
var ErrStepNotPending = errors.New("step is not pending")
var ErrStepNotRunning = errors.New("step is not running")
var ErrInvalidRewindTarget = errors.New("invalid rewind target")
var ErrRunNotSettled = errors.New("run is not in a settled state")

// ErrAgentSessionGone reports that a named agent session no longer exists in
// the executor: the agent exited, was closed, or the executor lost it. A
// session whose name is gone can never be prompted again; callers deliver
// the fact to the user instead of offering a retry into the void.
var ErrAgentSessionGone = errors.New("agent session no longer exists")

type TaskRunRepository interface {
	CreateTaskRun(context.Context, domain.TaskRun, domain.Event) error
	// StartTaskRun atomically claims a queued run: it transitions the run to
	// running together with the run_started event and reports whether the
	// claim succeeded, so concurrent schedulers cannot start the same run
	// twice.
	StartTaskRun(context.Context, domain.TaskRun) (domain.TaskRun, error)
	GetTaskRun(context.Context, string) (domain.TaskRun, error)
	SaveTaskRun(context.Context, domain.TaskRun, domain.Event) error
	// DeleteTaskRun removes a run with its history and stores the given
	// run_deleted event in the same transaction; that event stays in the
	// ledger so event stream clients learn about the deletion.
	DeleteTaskRun(context.Context, string, domain.Event) error
	TaskRunEvents(context.Context, string) ([]domain.Event, error)
	HasActiveTaskRun(context.Context, string) (bool, error)
	ListTaskRuns(context.Context) ([]domain.TaskRun, error)
	ListTaskRunsByStatus(context.Context, domain.RunStatus) ([]domain.TaskRun, error)
	CountActiveTaskRuns(context.Context) (int, error)
}

// Git operates on the source repository and the Lassie-owned worktrees of a
// registered project.
type Git interface {
	Inspect(ctx context.Context, projectPath string) (domain.GitInfo, error)
	GetWorktree(ctx context.Context, runID, worktreesDir string) (domain.WorktreeInfo, error)
	CreateWorktree(ctx context.Context, projectPath, baseCommit, runID, worktreesDir string) (domain.WorktreeInfo, error)
	RemoveWorktree(ctx context.Context, projectPath, runID, worktreesDir string) error
}

// WorkflowSource resolves named workflows into immutable snapshots for new
// runs and lists the available workflow names.
type WorkflowSource interface {
	Resolve(name string) (domain.WorkflowSnapshot, error)
	List() ([]string, error)
}

// WorkflowStore is the file-truth workflow catalog and editor port.
type WorkflowStore interface {
	Catalog() ([]WorkflowFileEntry, error)
	Get(name string) (WorkflowFileEntry, error)
	Create(candidate WorkflowCandidate) (WorkflowFileEntry, error)
	Update(candidate WorkflowCandidate, revision string) (WorkflowFileEntry, error)
	Delete(name string) error
}

// WorkflowCandidate is a workflow definition proposed for create or update.
type WorkflowCandidate struct {
	Name        string
	Description string
	Steps       []domain.WorkflowStep
}

// WorkflowFileEntry describes one workflow file as found on disk.
type WorkflowFileEntry struct {
	Name             string
	Description      string
	Path             string
	Revision         string
	Modified         string
	Valid            bool
	Diagnostics      []string
	AllowingProjects []string
	Steps            []domain.WorkflowStep
}

// WorkflowDetail is a workflow file plus derived catalog information.
type WorkflowDetail struct {
	WorkflowFileEntry
	StepSummary string
}

// ProjectStore is the file-truth project catalog and editor port.
type ProjectStore interface {
	Catalog() ([]ProjectFileEntry, error)
	Get(name string) (ProjectFileEntry, error)
	Create(candidate ProjectCandidate) (ProjectFileEntry, error)
	Update(candidate ProjectCandidate, revision string) (ProjectFileEntry, error)
	Delete(name, revision string) error
}

// ProjectCandidate is a project definition proposed for create or update.
type ProjectCandidate struct {
	Name           string
	Path           string
	Worktree       *bool
	Coordinator    string
	Workflows      []string
	SetupScript    string
	StepScript     string
	TeardownScript string
}

// ProjectScripts are the raw script values as written in config.yaml; empty
// means the project inherits the corresponding default.
type ProjectScripts struct {
	SetupScript    string
	StepScript     string
	TeardownScript string
}

// ProjectFileEntry describes one project mapping as found in config.yaml.
type ProjectFileEntry struct {
	Name         string
	Path         string
	WorktreeMode string
	Coordinator  string
	Workflows    []string
	Scripts      ProjectScripts
	Valid        bool
	Diagnostics  []string
	Revision     string
	Modified     string
	ConfigPath   string
	ActiveRuns   int
}

// ActiveRunCounter counts a project's active runs (queued, running, or waiting
// for user input).
type ActiveRunCounter interface {
	CountActiveRunsByProject(ctx context.Context, project string) (int, error)
}

// ValidationError reports field-level workflow validation failures.
type ValidationError struct {
	Fields []domain.FieldError
}

func (e *ValidationError) Error() string {
	return "workflow validation failed"
}

// Reloader validates and applies configuration and workflow files on disk.
type Reloader interface {
	Reload(ctx context.Context) (ReloadOutcome, error)
}

// RunExecutor settles one task run. Execute blocks the caller's goroutine
// until the run is done, failed, or interrupted, so the caller can react to
// the result immediately.
type RunExecutor interface {
	Execute(ctx context.Context, run domain.TaskRun, runDir string) (ExecutionOutcome, error)
}

// StepAgentSpawner starts one step's agent session in the run environment.
// The coordinator service persists the returned session identifiers before
// anything is sent to the agent, so a crash never loses the ability to
// reattach.
type StepAgentSpawner interface {
	StartStepAgent(ctx context.Context, run domain.TaskRun, stepID string) (StepSession, error)
}

// ErrAttachUnsupported is returned by an executor whose sessions cannot be
// attached from outside its own tool.
var ErrAttachUnsupported = errors.New("attach is not supported by this executor")

// SessionAttacher returns the command that connects a terminal to a live agent
// session by its name (the run's `agent_name` for the coordinator, or
// `agent_name.<step>` for a step worker). Closing the command's terminal must
// only detach the client, never stop the agent. An executor without
// attachable sessions returns ErrAttachUnsupported.
type SessionAttacher interface {
	AttachCommand(session string) ([]string, error)
}

// StepSession identifies an agent session spawned for one step.
type StepSession struct {
	AgentName   string
	WorkspaceID string
	PaneID      string
}

// StepStart is what starting a step yields: an agent session, or the
// recorded outcome of an executed command.
type StepStart struct {
	Kind     string       // "agent" or "command"
	Session  *StepSession // agent steps only
	ExitCode int          // command steps only
	Summary  string       // command steps only
	// Background is true for a command step inside a parallel group: the
	// command runs on after StartStep returns, and Lassie settles it.
	Background bool
}

// AgentMessenger submits a message to a named agent session without waiting
// for the agent to finish processing it. The coordinator's answers and the
// step briefings both travel this way: delivery is submission, never a
// blocking conversation.
type AgentMessenger interface {
	Deliver(ctx context.Context, agentName, message string) error
}

// StepCommandRunner executes one command step in the run environment: the
// command is rendered from the definition, made visible in a terminal, and
// judged by its exit code. No agent, no judgment.
type StepCommandRunner interface {
	RunStepCommand(ctx context.Context, run domain.TaskRun, definition domain.WorkflowStep) (exitCode int, summary string, err error)
}

// StepWatcher waits until the agent session of a step settles and reports
// its state. The coordinator monitors step agents through this port instead
// of reaching into the execution environment.
type StepWatcher interface {
	WaitStep(ctx context.Context, run domain.TaskRun, stepID string) (string, error)
}

// StepOutputReader reads what a settled step agent last showed — its final
// answer, as the execution environment presents it — so the coordinator can
// judge work that lives only in the worker's reply. Optional: a StepWatcher
// that cannot read output simply does not implement it.
type StepOutputReader interface {
	StepOutput(ctx context.Context, run domain.TaskRun, stepID string) (string, error)
}

// RunWorkspaceNamer renames a run's execution workspace after triage refines
// the task title. Display-only: the run never waits on it.
type RunWorkspaceNamer interface {
	RenameRunWorkspace(ctx context.Context, run domain.TaskRun) error
}

// RunWorkspaceCloser closes a settled run's execution workspace when the run
// is deleted.
type RunWorkspaceCloser interface {
	CloseRunWorkspace(ctx context.Context, run domain.TaskRun) error
}

// StepTabCloser closes a step's execution tab once the step succeeds.
// Cleanup is best-effort: a failed close never fails the step or the run.
type StepTabCloser interface {
	CloseStepTab(ctx context.Context, run domain.TaskRun, stepID string) error
}

// LifecycleHookEnv carries the run facts passed to setup_script and
// teardown_script as environment variables.
type LifecycleHookEnv struct {
	RunID       string
	Project     string
	ProjectPath string
	RunDir      string
}

// LifecycleHookRunner executes a project's configured setup_script and
// teardown_script in the run directory.
type LifecycleHookRunner interface {
	RunHook(ctx context.Context, scriptPath, workDir string, env LifecycleHookEnv) error
}
