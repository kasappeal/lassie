package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
)

// RunStatusPayload events carry one structured fact about a run.
type WorkflowSelectedEvent struct {
	Workflow string `json:"workflow"`
	Reason   string `json:"reason,omitempty"`
	Title    string `json:"title,omitempty"`
	Slug     string `json:"slug,omitempty"`
}

type StepStartedEvent struct {
	Step string `json:"step"`
}

type StepAgentStartedEvent struct {
	Step      string `json:"step"`
	AgentName string `json:"agent_name"`
}

type StepReportedEvent struct {
	Step    string `json:"step"`
	Status  string `json:"status"`
	Summary string `json:"summary,omitempty"`
}

type StepRewoundEvent struct {
	FromStep    string `json:"from_step"`
	ToStep      string `json:"to_step"`
	Attempt     int    `json:"attempt"`
	MaxAttempts int    `json:"max_attempts"`
	Summary     string `json:"summary,omitempty"`
}

type UserAnsweredEvent struct {
	Answer string `json:"answer"`
}

// UserMessagedEvent records a user message delivered to a running
// coordinator session. The run state does not change.
type UserMessagedEvent struct {
	Message string `json:"message"`
}

// CoordinatorBriefing is the run facts layer of a coordinator briefing, plus
// everything a fresh coordinator needs to take over an existing run: the
// step states and the event history.
type CoordinatorBriefing struct {
	RunID       string                    `json:"run_id"`
	Project     string                    `json:"project"`
	ProjectPath string                    `json:"project_path"`
	TaskInput   string                    `json:"task_input"`
	Status      string                    `json:"status"`
	Workflow    string                    `json:"workflow,omitempty"`
	Steps       []CoordinatorStepBriefing `json:"steps"`
	Workflows   []WorkflowBriefing        `json:"workflows"`
	Events      []domain.Event            `json:"events"`
	// Artifacts are the run's visible artifacts.
	Artifacts []Artifact `json:"artifacts"`
}

// CoordinatorStepBriefing is one step as the coordinator sees it, including
// the workflow's own prompt for it: the plan's intent the coordinator bases
// its worker briefings on.
type CoordinatorStepBriefing struct {
	ID          string `json:"id"`
	Status      string `json:"status"`
	Attempts    int    `json:"attempts"`
	MaxAttempts int    `json:"max_attempts"`
	Error       string `json:"error,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Prompt      string `json:"prompt,omitempty"`
	// Group is the id of the parallel group the step belongs to, if any.
	Group string `json:"group,omitempty"`
}

// WaitOutcome is the answer to a step wait: the executor-reported state of
// the step's agent and, when the environment can read it, the agent's last
// output.
type WaitOutcome struct {
	Step   string `json:"step"`
	State  string `json:"state"`
	Output string `json:"output,omitempty"`
}

// WorkflowBriefing is one workflow of the triage catalog: the coordinator
// chooses by description, never by reading step definitions.
type WorkflowBriefing struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

// CoordinatorService executes the socket operations of the coordinator
// contract: every call is validated against the run state machine and
// recorded as exactly one event. Settlements (succeeded, failed) happen
// here, so the OnSettled hook must trigger the scheduler to offer the freed
// capacity back to the queue.
type CoordinatorService struct {
	repos     TaskRunRepository
	workflows WorkflowSource
	projects  domain.Config
	config    *ConfigSource
	spawner   StepAgentSpawner
	commander StepCommandRunner
	messenger AgentMessenger
	watcher   StepWatcher
	artifacts string
	newID     func() string

	// runLocks holds one mutex per run ID. Every change to a run happens
	// under its lock on a freshly loaded copy, so parallel steps settling
	// at the same time never overwrite each other's results.
	runLocks sync.Map

	// OnSettled runs after a run reached a terminal state. Optional; serve.go
	// wires it to the scheduler so the queue keeps flowing.
	OnSettled func(ctx context.Context) error

	// OnResumed runs after a waiting run was answered, or after a message to
	// a running run, so the scheduler makes sure one supervisor watches it.
	// Optional; serve.go wires it to the scheduler.
	OnResumed func(ctx context.Context, runID string) error

	// Workspaces renames a run's execution workspace when triage refines the
	// title. Optional and display-only: a failed rename never fails triage.
	Workspaces RunWorkspaceNamer

	// WorkspaceCloser closes a settled run's execution workspace when the run
	// is deleted. Optional; missing or already closed workspaces are ignored.
	WorkspaceCloser RunWorkspaceCloser

	// Tabs closes a step's execution tab once the step succeeds. Optional and
	// best-effort: a failed close never fails the step or the run.
	Tabs StepTabCloser

	// Git and Worktrees clean up a deleted run's worktree directory and
	// lassie/<runID> branch when configured.
	Git       Git
	Worktrees string

	// Hooks executes a project's teardown_script when a run is deleted, and
	// setup_script again before an answer or a settled-run message. Optional.
	Hooks LifecycleHookRunner
}

// NewCoordinatorService wires coordinator control. Spawner and messenger are
// the executor-side seams; tests provide fakes.
func NewCoordinatorService(
	repos TaskRunRepository,
	workflows WorkflowSource,
	projects domain.Config,
	artifactsDir string,
	spawner StepAgentSpawner,
	commander StepCommandRunner,
	messenger AgentMessenger,
	watcher StepWatcher,
) *CoordinatorService {
	return &CoordinatorService{
		repos:     repos,
		workflows: workflows,
		projects:  projects,
		config:    NewConfigSource(projects),
		spawner:   spawner,
		commander: commander,
		messenger: messenger,
		watcher:   watcher,
		artifacts: artifactsDir,
		newID:     defaultNewID,
	}
}

// SetConfigSource attaches a shared configuration source so the coordinator
// service reads and releases per-run snapshots from the active configuration.
func (s *CoordinatorService) SetConfigSource(config *ConfigSource) {
	s.config = config
}

func (s *CoordinatorService) configForRun(runID string) domain.Config {
	if s.config != nil {
		return s.config.Snapshot(runID)
	}
	return s.projects
}

func (s *CoordinatorService) currentConfig() domain.Config {
	if s.config != nil {
		return s.config.Current()
	}
	return s.projects
}

func (s *CoordinatorService) releaseRunConfig(runID string) {
	if s.config != nil {
		s.config.Release(runID)
	}
}

// BuildBriefing assembles the run facts any coordinator needs: shared by the
// socket API and by the executors that inject them straight into the
// briefing prompt.
func BuildBriefing(ctx context.Context, repos TaskRunRepository, workflows WorkflowSource, projects domain.Config, runID string) (CoordinatorBriefing, error) {
	run, err := loadRunFor(ctx, repos, runID)
	if err != nil {
		return CoordinatorBriefing{}, err
	}
	projectPath, err := projectPathFor(projects, run.Project)
	if err != nil {
		return CoordinatorBriefing{}, err
	}

	events, err := repos.TaskRunEvents(ctx, run.ID)
	if err != nil {
		return CoordinatorBriefing{}, fmt.Errorf("read run events: %w", err)
	}

	briefing := CoordinatorBriefing{
		RunID:       run.ID,
		Project:     run.Project,
		ProjectPath: projectPath,
		TaskInput:   run.Task.Input,
		Status:      string(run.Status),
		Workflow:    run.Workflow.Name,
		Steps:       make([]CoordinatorStepBriefing, 0, len(run.Steps)),
		Workflows:   make([]WorkflowBriefing, 0),
		Events:      events,
		Artifacts:   RunArtifacts(run, events),
	}
	// Step prompts travel rendered: the coordinator sees exactly the intent
	// the executor would act on, with the task already filled in.
	definitions := map[string]string{}
	maxAttempts := map[string]int{}
	summaries := map[string]string{}
	for _, step := range run.Steps {
		if step.ResultSummary != "" {
			summaries[step.StepID] = step.ResultSummary
		}
	}
	for _, definition := range run.Workflow.RunSteps() {
		rendered, err := domain.RenderPrompt(definition.Prompt, domain.PromptContext{
			TaskInput:     run.Task.Input,
			ProjectName:   run.Project,
			StepSummaries: summaries,
		})
		if err != nil {
			rendered = definition.Prompt // fall back to the author's template
		}
		// Command steps carry their command as intent: the coordinator
		// must not brief a worker for them, only know what they are.
		if definition.Type == domain.StepTypeCommand {
			rendered, err = domain.RenderPrompt(definition.Run, domain.PromptContext{
				TaskInput:     run.Task.Input,
				ProjectName:   run.Project,
				StepSummaries: summaries,
			})
			if err != nil {
				rendered = definition.Run
			}
			rendered = "shell: " + rendered
		}
		definitions[definition.ID] = rendered
		maxAttempts[definition.ID] = definition.EffectiveMaxAttempts()
	}
	for _, step := range run.Steps {
		limit := maxAttempts[step.StepID]
		if limit < 1 {
			limit = domain.DefaultMaxStepAttempts
		}
		briefing.Steps = append(briefing.Steps, CoordinatorStepBriefing{
			ID:          step.StepID,
			Status:      string(step.Status),
			Attempts:    step.Attempts,
			MaxAttempts: limit,
			Error:       step.Error,
			Summary:     step.ResultSummary,
			Prompt:      definitions[step.StepID],
			Group:       groupID(run.Workflow, step.StepID),
		})
	}
	for _, name := range triageCatalog(projects, workflows, run.Project) {
		snapshot, err := workflows.Resolve(name)
		if err != nil {
			return CoordinatorBriefing{}, fmt.Errorf("resolve workflow %q for briefing: %w", name, err)
		}
		briefing.Workflows = append(briefing.Workflows, WorkflowBriefing{
			ID:          name,
			Description: snapshot.Description,
		})
	}
	return briefing, nil
}

// groupID returns the id of the parallel group holding stepID, or "".
func groupID(workflow domain.WorkflowSnapshot, stepID string) string {
	group, _ := workflow.GroupOf(stepID)
	return group.ID
}

// SelectWorkflow performs triage: exactly once per run, only while running,
// only within the project allowlist, and only for described workflows.
func (s *CoordinatorService) SelectWorkflow(ctx context.Context, runID, name, reason string, title ...string) error {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()
	if run.Workflow.Name != "" {
		return fmt.Errorf("%w: %q", ErrWorkflowAlreadySelected, run.Workflow.Name)
	}
	if run.Status != domain.RunRunning {
		return fmt.Errorf("%w: status %q", ErrRunNotRunning, run.Status)
	}

	allowlist := s.configForRun(run.ID).Projects[run.Project].Workflows
	if len(allowlist) > 0 {
		allowed := false
		for _, candidate := range allowlist {
			if candidate == name {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf("%w: %q not in %v", ErrWorkflowNotAllowed, name, allowlist)
		}
		if err := s.requireDescription(name); err != nil {
			return err
		}
	}

	snapshot, err := s.workflows.Resolve(name)
	if err != nil {
		return fmt.Errorf("%w: %q", ErrWorkflowNotFound, name)
	}

	if len(title) > 0 {
		if cleanedTitle := domain.DeriveTaskTitle(title[0]); cleanedTitle != "" {
			run.Task.Title = cleanedTitle
			run.Task.Slug = domain.DeriveTaskSlug(cleanedTitle)
		}
	}
	if run.Task.Title == "" {
		run.Task.Title = domain.DeriveTaskTitle(run.Task.Input)
	}
	if run.Task.Slug == "" {
		run.Task.Slug = domain.DeriveTaskSlug(run.Task.Title)
	}

	run.Workflow = snapshot
	run.Steps = nil
	for _, step := range snapshot.RunSteps() {
		run.Steps = append(run.Steps, domain.StepRun{
			ID:     s.newID(),
			RunID:  run.ID,
			StepID: step.ID,
			Status: domain.StepPending,
		})
	}
	run.CurrentStep = 0

	payload, err := json.Marshal(WorkflowSelectedEvent{
		Workflow: name,
		Reason:   reason,
		Title:    run.Task.Title,
		Slug:     run.Task.Slug,
	})
	if err != nil {
		return fmt.Errorf("encode workflow selected event: %w", err)
	}
	if err := s.saveRun(ctx, run, "workflow_selected", payload); err != nil {
		return err
	}
	s.renameRunWorkspace(ctx, run)
	return nil
}

func (s *CoordinatorService) renameRunWorkspace(ctx context.Context, run domain.TaskRun) {
	if s.Workspaces == nil {
		return
	}
	// The triage already happened and is saved; naming the workspace after it
	// must not turn a display failure into a failed triage.
	_ = s.Workspaces.RenameRunWorkspace(ctx, run)
}

// StartStep brings a pending step into execution: the state moves first and
// is saved before the agent session exists, so a crash between the two
// leaves a reconcilable run instead of a lost one. The run is locked only
// while its state changes, never while a session starts or a command runs,
// so the children of a parallel group can run side by side.
func (s *CoordinatorService) StartStep(ctx context.Context, runID, stepID, prompt string) (StepStart, error) {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return StepStart{}, err
	}
	run, err = s.markStepStarted(ctx, run, stepID)
	unlock()
	if err != nil {
		return StepStart{}, err
	}

	// Command steps are deterministic: Lassie executes and settles them
	// itself — no worker, no briefing, no coordinator judgment.
	if definition := s.commandDefinition(run, stepID); definition != nil {
		if s.commander == nil {
			return StepStart{}, errors.New("no step command runner configured")
		}
		if _, grouped := run.Workflow.GroupOf(stepID); grouped {
			// A parallel child must not hold up its siblings: the command
			// runs on in the background, Lassie settles it, and wait-step
			// reports when it is done.
			background := context.WithoutCancel(ctx)
			go func() {
				exitCode, summary, err := s.commander.RunStepCommand(background, run, *definition)
				_, _ = s.settleCommand(background, run.ID, stepID, exitCode, summary, err)
			}()
			return StepStart{Kind: "command", Background: true}, nil
		}
		exitCode, summary, err := s.commander.RunStepCommand(ctx, run, *definition)
		return s.settleCommand(ctx, run.ID, stepID, exitCode, summary, err)
	}

	if s.spawner == nil {
		return StepStart{}, errors.New("no step agent spawner configured")
	}
	if s.messenger == nil {
		return StepStart{}, errors.New("no agent messenger configured")
	}
	session, err := s.spawner.StartStepAgent(ctx, run, stepID)
	if err != nil {
		cause := fmt.Errorf("start agent for step %q: %w", stepID, err)
		if failErr := s.failRunLocked(ctx, run.ID, cause); failErr != nil {
			return StepStart{}, failErr
		}
		return StepStart{}, cause
	}
	if err := s.recordStepAgent(ctx, run.ID, stepID, session); err != nil {
		return StepStart{}, err
	}

	// The coordinator's briefing is the step's instructions; the agent is
	// already recorded, so a failed delivery is an infrastructure failure of
	// a known session, not a lost one.
	if prompt != "" {
		if err := s.messenger.Deliver(ctx, session.AgentName, prompt); err != nil {
			return StepStart{}, s.failRunLocked(ctx, run.ID, fmt.Errorf("brief step %q agent: %w", stepID, err))
		}
	}
	return StepStart{Kind: "agent", Session: &session}, nil
}

// markStepStarted moves a pending step to running and records step_started.
// The caller holds the run lock.
func (s *CoordinatorService) markStepStarted(ctx context.Context, run domain.TaskRun, stepID string) (domain.TaskRun, error) {
	if err := s.checkCoordinated(ctx, run); err != nil {
		return run, err
	}
	step, err := s.stepByID(run, stepID)
	if err != nil {
		return run, err
	}
	if step.Status != domain.StepPending {
		return run, fmt.Errorf("%w: %q is %q", ErrStepNotPending, stepID, step.Status)
	}
	if err := step.TransitionTo(domain.StepRunning); err != nil {
		return run, err
	}
	payload, err := json.Marshal(StepStartedEvent{Step: stepID})
	if err != nil {
		return run, fmt.Errorf("encode step started event: %w", err)
	}
	return run, s.saveRun(ctx, run, "step_started", payload)
}

// recordStepAgent saves a started step agent's session identifiers.
func (s *CoordinatorService) recordStepAgent(ctx context.Context, runID, stepID string, session StepSession) error {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()

	run.Metadata[metadataAgentKey(stepID)] = session.AgentName
	if session.PaneID != "" {
		run.Metadata[metadataPaneKey(stepID)] = session.PaneID
	}
	if session.WorkspaceID != "" {
		run.Metadata["workspace_id"] = session.WorkspaceID
	}
	payload, err := json.Marshal(StepAgentStartedEvent{Step: stepID, AgentName: session.AgentName})
	if err != nil {
		return fmt.Errorf("encode step agent started event: %w", err)
	}
	return s.saveRun(ctx, run, "step_agent_started", payload)
}

// commandDefinition returns the snapshot's definition when the step is a
// command step, nil otherwise.
func (s *CoordinatorService) commandDefinition(run domain.TaskRun, stepID string) *domain.WorkflowStep {
	for _, definition := range run.Workflow.RunSteps() {
		if definition.ID == stepID {
			if definition.Type == domain.StepTypeCommand {
				definition := definition
				return &definition
			}
			return nil
		}
	}
	return nil
}

// settleCommand lands a finished command step in the ledger: step result first,
// then the step transition and the event. It works on a fresh copy of the
// run, since siblings may have settled while the command ran; a run or step
// that moved on meanwhile (for example a cancelled run) keeps its state.
func (s *CoordinatorService) settleCommand(ctx context.Context, runID, stepID string, exitCode int, summary string, runErr error) (StepStart, error) {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return StepStart{}, err
	}
	defer unlock()

	if runErr != nil {
		cause := fmt.Errorf("run command for step %q: %w", stepID, runErr)
		if run.Status == domain.RunRunning {
			if err := s.failRun(ctx, run, cause); err != nil {
				return StepStart{}, err
			}
		}
		return StepStart{}, cause
	}

	result := StepStart{Kind: "command", ExitCode: exitCode, Summary: summary}
	step, err := s.stepByID(run, stepID)
	if err != nil {
		return StepStart{}, err
	}
	if run.Status != domain.RunRunning || step.Status != domain.StepRunning {
		return result, nil
	}

	status := "succeeded"
	next := domain.StepSucceeded
	if exitCode != 0 {
		status = "failed"
		next = domain.StepFailed
	}
	if err := WriteStepResult(s.artifacts, run.ID, stepID, status, summary); err != nil {
		return StepStart{}, err
	}
	if err := step.TransitionTo(next); err != nil {
		return StepStart{}, err
	}
	step.ResultSummary = summary
	if exitCode != 0 {
		step.Error = summary
	}
	advance(&run)
	payload, err := json.Marshal(StepReportedEvent{Step: stepID, Status: status, Summary: summary})
	if err != nil {
		return StepStart{}, fmt.Errorf("encode step reported event: %w", err)
	}
	if err := s.saveRun(ctx, run, "step_reported", payload); err != nil {
		return StepStart{}, err
	}

	var failure error
	if exitCode != 0 {
		failure = fmt.Errorf("step %q failed (exit %d): %s", stepID, exitCode, summary)
	}
	return result, s.continueRun(ctx, run, stepID, failure)
}

// WaitStep long-polls until the step settles. For an agent step it returns
// the executor-reported state of the agent; for a command step, which Lassie
// settles itself, it returns the step status once the command has finished.
func (s *CoordinatorService) WaitStep(ctx context.Context, runID, stepID string) (WaitOutcome, error) {
	run, err := s.loadRun(ctx, runID)
	if err != nil {
		return WaitOutcome{}, err
	}
	step, err := s.stepByID(run, stepID)
	if err != nil {
		return WaitOutcome{}, err
	}
	if s.commandDefinition(run, stepID) != nil {
		return s.waitCommand(ctx, run.ID, stepID)
	}
	if s.watcher == nil {
		return WaitOutcome{}, errors.New("no step watcher configured")
	}
	agentName := run.Metadata[metadataAgentKey(stepID)]
	if agentName == "" {
		return WaitOutcome{}, fmt.Errorf("step %q has no agent session yet", stepID)
	}
	state, err := s.watcher.WaitStep(ctx, run, stepID)
	if err != nil {
		return WaitOutcome{}, fmt.Errorf("wait for step %q agent: %w", stepID, err)
	}
	outcome := WaitOutcome{State: state, Step: step.StepID}
	if reader, ok := s.watcher.(StepOutputReader); ok {
		// The state is the answer; a failed read only loses the output, and
		// the coordinator is told so instead of seeing nothing.
		output, err := reader.StepOutput(ctx, run, stepID)
		if err != nil {
			output = fmt.Sprintf("(worker output unavailable: %v)", err)
		}
		outcome.Output = output
	}
	return outcome, nil
}

// WaitSteps long-polls until the first of the given steps settles and
// returns its outcome, as WaitStep would. The waits on the other steps are
// cancelled. A coordinator driving a parallel group waits on all its open
// steps at once and handles whichever finishes first.
func (s *CoordinatorService) WaitSteps(ctx context.Context, runID string, stepIDs []string) (WaitOutcome, error) {
	if len(stepIDs) == 0 {
		return WaitOutcome{}, fmt.Errorf("%w: no step to wait for", ErrStepNotFound)
	}
	// Unknown steps fail at once, before any wait starts.
	run, err := s.loadRun(ctx, runID)
	if err != nil {
		return WaitOutcome{}, err
	}
	for _, stepID := range stepIDs {
		if _, err := s.stepByID(run, stepID); err != nil {
			return WaitOutcome{}, err
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		outcome WaitOutcome
		err     error
	}
	results := make(chan result, len(stepIDs))
	for _, stepID := range stepIDs {
		go func() {
			outcome, err := s.WaitStep(ctx, run.ID, stepID)
			results <- result{outcome, err}
		}()
	}
	first := <-results
	return first.outcome, first.err
}

// commandPollInterval is how often waitCommand reads the ledger.
const commandPollInterval = 250 * time.Millisecond

// waitCommand polls the ledger until a started command step is no longer
// running. Reading the ledger, not an in-memory signal, keeps the wait
// truthful across service restarts.
func (s *CoordinatorService) waitCommand(ctx context.Context, runID, stepID string) (WaitOutcome, error) {
	for {
		run, err := s.loadRun(ctx, runID)
		if err != nil {
			return WaitOutcome{}, err
		}
		step, err := s.stepByID(run, stepID)
		if err != nil {
			return WaitOutcome{}, err
		}
		switch step.Status {
		case domain.StepPending:
			return WaitOutcome{}, fmt.Errorf("step %q has not started", stepID)
		case domain.StepRunning:
		default:
			return WaitOutcome{State: string(step.Status), Step: stepID}, nil
		}
		select {
		case <-ctx.Done():
			return WaitOutcome{}, ctx.Err()
		case <-time.After(commandPollInterval):
		}
	}
}

// ReportStep records the coordinator's judgment of a finished step. The
// step result is written before any state change: the durable outcome
// must exist even if the transaction fails. The last report settles the run.
// A child of a parallel group only moves the run once all its siblings have
// settled, so a rewind is accepted only on the report of the group's last
// open child.
func (s *CoordinatorService) ReportStep(ctx context.Context, runID, stepID, status, summary, rewindTo string) error {
	if status != "succeeded" && status != "failed" {
		return fmt.Errorf("report status must be succeeded or failed, got %q", status)
	}
	if rewindTo != "" && status != "failed" {
		return fmt.Errorf("%w: rewind_to is only valid when status is failed", ErrInvalidRewindTarget)
	}

	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()
	if err := s.checkCoordinated(ctx, run); err != nil {
		return err
	}
	step, err := s.stepByID(run, stepID)
	if err != nil {
		return err
	}
	if step.Status != domain.StepRunning {
		return fmt.Errorf("%w: %q is %q", ErrStepNotRunning, stepID, step.Status)
	}

	fromIndex := s.stepIndex(run, stepID)
	toIndex := -1
	if rewindTo != "" {
		if group, grouped := run.Workflow.GroupOf(stepID); grouped {
			if !onlyOpenChild(run, group, stepID) {
				return fmt.Errorf("%w: other steps of parallel group %q are still open; report them first and rewind with the group's last report", ErrInvalidRewindTarget, group.ID)
			}
			// The whole group runs again, so the rewind reaches its last child.
			fromIndex = s.stepIndex(run, group.Steps[len(group.Steps)-1].ID)
		}
		toIndex, err = s.rewindTargetIndex(run, rewindTo)
		if err != nil {
			return err
		}
		if toIndex > fromIndex {
			return fmt.Errorf("%w: %q is after %q in the workflow", ErrInvalidRewindTarget, rewindTo, stepID)
		}
	}

	if err := WriteStepResult(s.artifacts, run.ID, stepID, status, summary); err != nil {
		return err
	}

	next := domain.StepSucceeded
	if status == "failed" {
		next = domain.StepFailed
	}
	if err := step.TransitionTo(next); err != nil {
		return err
	}
	step.ResultSummary = summary
	if status == "failed" {
		step.Error = summary
	}
	advance(&run)

	payload, err := json.Marshal(StepReportedEvent{Step: stepID, Status: status, Summary: summary})
	if err != nil {
		return fmt.Errorf("encode step reported event: %w", err)
	}
	if err := s.saveRun(ctx, run, "step_reported", payload); err != nil {
		return err
	}

	if status == "succeeded" {
		s.closeStepTab(ctx, run, stepID)
	}
	if rewindTo != "" {
		return s.rewindStep(ctx, run, stepID, rewindTo, fromIndex, toIndex, summary)
	}
	var failure error
	if status == "failed" {
		failure = fmt.Errorf("step %q failed: %s", stepID, summary)
	}
	return s.continueRun(ctx, run, stepID, failure)
}

// continueRun decides what a settled step means for the run. A child of a
// parallel group counts only once all its siblings have settled; then any
// failed child fails the group. A failure fails the run; the last success
// settles it. The caller holds the run lock.
func (s *CoordinatorService) continueRun(ctx context.Context, run domain.TaskRun, stepID string, failure error) error {
	if group, grouped := run.Workflow.GroupOf(stepID); grouped {
		settled, groupFailure := groupOutcome(run, group)
		if !settled {
			return nil
		}
		failure = groupFailure
	}
	if failure != nil {
		return s.failRun(ctx, run, failure)
	}
	if run.CurrentStep >= len(run.Steps) {
		return s.settleSucceeded(ctx, run)
	}
	return nil
}

// groupOutcome reports whether every child of the group has settled and,
// if any failed, an error naming the failed children.
func groupOutcome(run domain.TaskRun, group domain.WorkflowStep) (bool, error) {
	var failed []string
	for _, child := range group.Steps {
		for _, step := range run.Steps {
			if step.StepID != child.ID {
				continue
			}
			switch step.Status {
			case domain.StepSucceeded:
			case domain.StepFailed:
				failed = append(failed, fmt.Sprintf("step %q: %s", step.StepID, step.Error))
			default:
				return false, nil
			}
		}
	}
	if len(failed) > 0 {
		return true, fmt.Errorf("parallel group %q failed: %s", group.ID, strings.Join(failed, "; "))
	}
	return true, nil
}

// onlyOpenChild reports whether every sibling of stepID in the group has
// already succeeded or failed.
func onlyOpenChild(run domain.TaskRun, group domain.WorkflowStep, stepID string) bool {
	for _, child := range group.Steps {
		if child.ID == stepID {
			continue
		}
		for _, step := range run.Steps {
			if step.StepID == child.ID && step.Status != domain.StepSucceeded && step.Status != domain.StepFailed {
				return false
			}
		}
	}
	return true
}

// rewindTargetIndex resolves a rewind target to the first run step it
// resets: a top-level step, or the first child of a parallel group. A
// single child of a group is not a valid target.
func (s *CoordinatorService) rewindTargetIndex(run domain.TaskRun, target string) (int, error) {
	if group, ok := run.Workflow.Group(target); ok {
		return s.stepIndex(run, group.Steps[0].ID), nil
	}
	if group, ok := run.Workflow.GroupOf(target); ok {
		return -1, fmt.Errorf("%w: %q is inside parallel group %q; rewind to the group", ErrInvalidRewindTarget, target, group.ID)
	}
	if _, err := s.stepByID(run, target); err != nil {
		return -1, err
	}
	return s.stepIndex(run, target), nil
}

// advance points CurrentStep at the first step that has not succeeded, or
// past the end when every step has.
func advance(run *domain.TaskRun) {
	run.CurrentStep = len(run.Steps)
	for position, step := range run.Steps {
		if step.Status != domain.StepSucceeded {
			run.CurrentStep = position
			return
		}
	}
}

func (s *CoordinatorService) closeStepTab(ctx context.Context, run domain.TaskRun, stepID string) {
	if s.Tabs == nil || !s.projects.CloseTabsFor(run.Project) {
		return
	}
	_ = s.Tabs.CloseStepTab(ctx, run, stepID)
}

// rewindStep resets the plan from the rewind target through the failed step
// back to pending, incrementing attempts across the rewound range so re-run
// steps spawn distinct sessions. The deterministic circuit breaker counts
// attempts on the target step (for a parallel group, on the child closest
// to its own max_attempts) and halts in waiting_for_user when the limit is
// reached.
func (s *CoordinatorService) rewindStep(ctx context.Context, run domain.TaskRun, fromStepID, targetID string, fromIndex, toIndex int, summary string) error {
	for position := toIndex; position <= fromIndex; position++ {
		run.Steps[position].Attempts++
		if run.Steps[position].Status != domain.StepPending {
			if err := run.Steps[position].TransitionTo(domain.StepPending); err != nil {
				return err
			}
		}
		delete(run.Metadata, metadataAgentKey(run.Steps[position].StepID))
		delete(run.Metadata, metadataPaneKey(run.Steps[position].StepID))
	}
	attempts, maxAttempts := s.rewindBudget(run, targetID)
	run.CurrentStep = toIndex

	if attempts >= maxAttempts {
		if err := run.TransitionTo(domain.RunWaitingForUser); err != nil {
			return err
		}
		reason := fmt.Sprintf("step %q exceeded max_attempts (%d/%d) on rewind from %q: %s",
			targetID, attempts, maxAttempts, fromStepID, summary)
		payload, err := json.Marshal(RunNeedsUserEvent{
			Reason: reason,
			Step:   targetID,
			Door:   "max_retries",
		})
		if err != nil {
			return fmt.Errorf("encode run needs user event: %w", err)
		}
		return s.saveRun(ctx, run, "run_needs_user", payload)
	}

	payload, err := json.Marshal(StepRewoundEvent{
		FromStep:    fromStepID,
		ToStep:      targetID,
		Attempt:     attempts,
		MaxAttempts: maxAttempts,
		Summary:     summary,
	})
	if err != nil {
		return fmt.Errorf("encode step rewound event: %w", err)
	}
	return s.saveRun(ctx, run, "step_rewound", payload)
}

// rewindBudget returns the attempts and max_attempts the circuit breaker
// compares for a rewind target. For a parallel group it is the child with
// the fewest attempts left, since each child keeps its own budget.
func (s *CoordinatorService) rewindBudget(run domain.TaskRun, targetID string) (int, int) {
	ids := []string{targetID}
	if group, ok := run.Workflow.Group(targetID); ok {
		ids = ids[:0]
		for _, child := range group.Steps {
			ids = append(ids, child.ID)
		}
	}
	attempts, maxAttempts := 0, 0
	for position, id := range ids {
		step, err := s.stepByID(run, id)
		if err != nil {
			continue
		}
		limit := s.stepMaxAttempts(run, id)
		if position == 0 || limit-step.Attempts < maxAttempts-attempts {
			attempts, maxAttempts = step.Attempts, limit
		}
	}
	return attempts, maxAttempts
}

func (s *CoordinatorService) stepIndex(run domain.TaskRun, stepID string) int {
	for position := range run.Steps {
		if run.Steps[position].StepID == stepID {
			return position
		}
	}
	return -1
}

func (s *CoordinatorService) stepMaxAttempts(run domain.TaskRun, stepID string) int {
	for _, definition := range run.Workflow.RunSteps() {
		if definition.ID == stepID {
			return definition.EffectiveMaxAttempts()
		}
	}
	return domain.DefaultMaxStepAttempts
}

// RequestUser is the manager-detected blocked door: the coordinator judged
// the situation and needs the human. The run waits; the current step keeps
// its place.
func (s *CoordinatorService) RequestUser(ctx context.Context, runID, question, stepID string) error {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()
	if run.Status != domain.RunRunning {
		return fmt.Errorf("%w: status %q", ErrRunNotRunning, run.Status)
	}
	if err := run.TransitionTo(domain.RunWaitingForUser); err != nil {
		return err
	}

	payload, err := json.Marshal(RunNeedsUserEvent{Reason: question, Step: stepID, Door: "manager"})
	if err != nil {
		return fmt.Errorf("encode run needs user event: %w", err)
	}
	return s.saveRun(ctx, run, "run_needs_user", payload)
}

// CancelledEvent records a user-initiated cancellation in the payload.
type CancelledEvent struct {
	By string `json:"by"`
}

// Cancel stops a run at the user's request. The state change is recorded
// immediately; a coordinator still mid-turn observes the cancellation when
// the executor reloads the run after its prompt settles, and its worker
// sessions are left for the user to close.
func (s *CoordinatorService) Cancel(ctx context.Context, runID string) error {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()
	if run.Status != domain.RunQueued && run.Status != domain.RunRunning && run.Status != domain.RunWaitingForUser {
		return fmt.Errorf("run %s is %q and cannot be cancelled", run.ID, run.Status)
	}
	if err := run.TransitionTo(domain.RunCancelled); err != nil {
		return err
	}
	now := time.Now().UTC()
	run.CompletedAt = &now

	payload, err := json.Marshal(CancelledEvent{By: "user"})
	if err != nil {
		return fmt.Errorf("encode cancelled event: %w", err)
	}
	if err := s.saveRun(ctx, run, "run_cancelled", payload); err != nil {
		return err
	}
	s.releaseRunConfig(run.ID)
	if s.OnSettled != nil {
		return s.OnSettled(ctx)
	}
	return nil
}

// Delete removes a settled run and its worktree, branch, artifacts, and Herdr
// workspace. Active runs (queued, running, waiting_for_user) must be settled
// or cancelled first.
func (s *CoordinatorService) Delete(ctx context.Context, runID string) error {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()
	if !run.Status.IsFinal() {
		return fmt.Errorf("%w: run %s is %q", ErrRunNotSettled, run.ID, run.Status)
	}
	defer s.releaseRunConfig(run.ID)

	// A message or answer may have re-run setup_script after settlement.
	_ = runTeardownHook(ctx, s.Hooks, s.configForRun(run.ID), s.Worktrees, run)
	if s.WorkspaceCloser != nil {
		_ = s.WorkspaceCloser.CloseRunWorkspace(ctx, run)
	}
	if s.Git != nil {
		project := s.currentConfig().Projects[run.Project]
		if err := s.Git.RemoveWorktree(ctx, project.Path, run.ID, s.Worktrees); err != nil {
			return fmt.Errorf("remove worktree for run %s: %w", run.ID, err)
		}
	}
	if s.artifacts != "" {
		if err := os.RemoveAll(filepath.Join(s.artifacts, run.ID)); err != nil {
			return fmt.Errorf("remove artifacts for run %s: %w", run.ID, err)
		}
	}
	deleted := domain.Event{
		ID:        s.newID(),
		TaskRunID: run.ID,
		Type:      "run_deleted",
		CreatedAt: time.Now().UTC(),
	}
	if err := s.repos.DeleteTaskRun(ctx, run.ID, deleted); err != nil {
		return fmt.Errorf("delete run %s: %w", run.ID, err)
	}
	return nil
}

// Briefing assembles the run facts a coordinator reads: the same briefing the
// socket API serves, usable in-process by drivers of the coordinator contract.
func (s *CoordinatorService) Briefing(ctx context.Context, runID string) (CoordinatorBriefing, error) {
	return BuildBriefing(ctx, s.repos, s.workflows, s.configForRun(runID), runID)
}

// Answer resumes a waiting run: the answer is delivered to the coordinator
// session before the state changes, so a failed delivery leaves the run
// waiting and the user can retry.
func (s *CoordinatorService) Answer(ctx context.Context, runID, answer string) error {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()
	if run.Status != domain.RunWaitingForUser {
		return fmt.Errorf("%w: status %q", ErrRunNotWaiting, run.Status)
	}

	if s.messenger == nil {
		return fmt.Errorf("no agent messenger configured")
	}
	agentName := run.Metadata["agent_name"]
	if agentName == "" {
		return fmt.Errorf("run %s has no coordinator session to answer", run.ID)
	}
	// A restart may have undone what setup_script prepared, and the
	// coordinator resumes with shell commands: re-run it first.
	if err := s.rerunSetup(ctx, run); err != nil {
		return err
	}
	if err := s.messenger.Deliver(ctx, agentName, answerMessage(answer)); err != nil {
		if errors.Is(err, ErrAgentSessionGone) {
			return fmt.Errorf("%w: the run's coordinator session %q is gone, the run cannot be resumed through it — cancel the run and submit a new one", ErrAgentSessionGone, agentName)
		}
		return fmt.Errorf("deliver answer to coordinator: %w", err)
	}

	if err := run.TransitionTo(domain.RunRunning); err != nil {
		return err
	}
	for position := range run.Steps {
		step := &run.Steps[position]
		if step.Status == domain.StepWaitingForUser {
			if err := step.TransitionTo(domain.StepRunning); err != nil {
				return err
			}
		}
	}
	payload, err := json.Marshal(UserAnsweredEvent{Answer: answer})
	if err != nil {
		return fmt.Errorf("encode user answered event: %w", err)
	}
	if err := s.saveRun(ctx, run, "user_answered", payload); err != nil {
		return err
	}
	if s.OnResumed != nil {
		return s.OnResumed(ctx, run.ID)
	}
	return nil
}

// Message delivers a user message to a running or settled coordinator session.
// Unlike Answer it does not change the run state: the message is prompt
// delivery into the live session, recorded as one user_messaged event.
func (s *CoordinatorService) Message(ctx context.Context, runID, message string) error {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()
	if !(run.Status == domain.RunRunning || run.Status.IsFinal()) {
		hint := ""
		if run.Status == domain.RunWaitingForUser {
			hint = " (use /answer)"
		}
		return fmt.Errorf("%w: status %q%s", ErrRunNotRunning, run.Status, hint)
	}

	if s.messenger == nil {
		return fmt.Errorf("no agent messenger configured")
	}
	agentName := run.Metadata["agent_name"]
	if agentName == "" {
		return fmt.Errorf("run %s has no coordinator session to message", run.ID)
	}
	prompt := userMessagePrompt(message)
	if run.Status.IsFinal() {
		prompt = settledMessagePrompt(run.Status, message)
		// A restart may have undone what setup_script prepared; the
		// coordinator needs its shell again, e.g. to submit new work.
		if err := s.rerunSetup(ctx, run); err != nil {
			return err
		}
	}
	if err := s.messenger.Deliver(ctx, agentName, prompt); err != nil {
		if errors.Is(err, ErrAgentSessionGone) {
			return fmt.Errorf("%w: the run's coordinator session %q is gone, the message cannot be delivered — cancel or delete the run as its state allows and submit a new one", ErrAgentSessionGone, agentName)
		}
		return fmt.Errorf("deliver message to coordinator: %w", err)
	}

	payload, err := json.Marshal(UserMessagedEvent{Message: message})
	if err != nil {
		return fmt.Errorf("encode user messaged event: %w", err)
	}
	if err := s.saveRun(ctx, run, "user_messaged", payload); err != nil {
		return err
	}
	if run.Status == domain.RunRunning && s.OnResumed != nil {
		return s.OnResumed(ctx, run.ID)
	}
	return nil
}

// rerunSetup re-runs the project's setup_script for a run whose setup may
// have been undone. setup_script must therefore be safe to run again.
func (s *CoordinatorService) rerunSetup(ctx context.Context, run domain.TaskRun) error {
	cfg := s.configForRun(run.ID)
	_, runDir, err := resolveRunDir(cfg, s.Worktrees, run)
	if err != nil {
		return fmt.Errorf("re-run setup_script: %w", err)
	}
	// Detached from the request: a client giving up must not kill the
	// script halfway.
	if err := runSetupHook(context.WithoutCancel(ctx), s.Hooks, cfg, run, runDir); err != nil {
		return fmt.Errorf("re-run setup_script: %w", err)
	}
	return nil
}

// loadLockedRun resolves runID (an ID, slug, or ID prefix), locks the run,
// and loads it again under the lock, so the caller changes the latest state.
// The caller must call the returned unlock.
func (s *CoordinatorService) loadLockedRun(ctx context.Context, runID string) (domain.TaskRun, func(), error) {
	run, err := s.loadRun(ctx, runID)
	if err != nil {
		return domain.TaskRun{}, nil, err
	}
	value, _ := s.runLocks.LoadOrStore(run.ID, &sync.Mutex{})
	lock := value.(*sync.Mutex)
	lock.Lock()
	run, err = s.loadRun(ctx, run.ID)
	if err != nil {
		lock.Unlock()
		return domain.TaskRun{}, nil, err
	}
	return run, lock.Unlock, nil
}

// failRunLocked fails the latest state of a run, under its lock.
func (s *CoordinatorService) failRunLocked(ctx context.Context, runID string, cause error) error {
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return err
	}
	defer unlock()
	return s.failRun(ctx, run, cause)
}

func (s *CoordinatorService) loadRun(ctx context.Context, runID string) (domain.TaskRun, error) {
	run, err := loadRunFor(ctx, s.repos, runID)
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("load run %q: %w", runID, err)
	}
	return run, nil
}

// checkCoordinated ensures the operations that only make sense on a
// coordinator-driven run find one: the workflow must be selected and the run
// must be actively running.
func (s *CoordinatorService) checkCoordinated(ctx context.Context, run domain.TaskRun) error {
	if run.Workflow.Name == "" {
		return fmt.Errorf("%w: run %s", ErrWorkflowNotSelected, run.ID)
	}
	if run.Status != domain.RunRunning {
		return fmt.Errorf("%w: status %q", ErrRunNotRunning, run.Status)
	}
	return nil
}

func (s *CoordinatorService) stepByID(run domain.TaskRun, stepID string) (*domain.StepRun, error) {
	for position := range run.Steps {
		if run.Steps[position].StepID == stepID {
			return &run.Steps[position], nil
		}
	}
	return nil, fmt.Errorf("%w: %q", ErrStepNotFound, stepID)
}

// triageCatalog is the workflow names the coordinator may choose from: the
// project allowlist when declared, every registered workflow otherwise.
func triageCatalog(projects domain.Config, workflows WorkflowSource, project string) []string {
	allowlist := projects.Projects[project].Workflows
	if len(allowlist) > 0 {
		return allowlist
	}
	names, err := workflows.List()
	if err != nil {
		// A briefing with an unreadable catalog is better than no briefing.
		return nil
	}
	return names
}

// requireDescription enforces that allowlisted workflows are describable:
// triage chooses by description, so an undescribed workflow must never reach
// the coordinator's menu.
func (s *CoordinatorService) requireDescription(name string) error {
	snapshot, err := s.workflows.Resolve(name)
	if err != nil {
		return fmt.Errorf("%w: %q", ErrWorkflowNotFound, name)
	}
	if snapshot.Description == "" {
		return fmt.Errorf("%w: %q must declare a description to be triaged", ErrWorkflowUndescribed, name)
	}
	return nil
}

// loadRunFor loads a run and guarantees its metadata map exists.
func loadRunFor(ctx context.Context, repos TaskRunRepository, runID string) (domain.TaskRun, error) {
	run, err := repos.GetTaskRun(ctx, runID)
	if err != nil {
		return domain.TaskRun{}, fmt.Errorf("load run %q: %w", runID, err)
	}
	if run.Metadata == nil {
		run.Metadata = map[string]string{}
	}
	return run, nil
}

// failRun settles an infrastructure failure: the step and the run fail
// together, the cause is recorded on both.
func (s *CoordinatorService) failRun(ctx context.Context, run domain.TaskRun, cause error) error {
	defer s.releaseRunConfig(run.ID)

	if err := run.TransitionTo(domain.RunFailed); err != nil {
		return err
	}
	now := time.Now().UTC()
	run.CompletedAt = &now
	for position := range run.Steps {
		step := &run.Steps[position]
		if step.Status == domain.StepRunning {
			_ = step.TransitionTo(domain.StepFailed)
			step.Error = cause.Error()
		}
	}
	payload, err := json.Marshal(RunFailedEvent{Error: cause.Error()})
	if err != nil {
		return err
	}
	if err := s.saveRun(ctx, run, "run_failed", payload); err != nil {
		return err
	}
	if s.OnSettled != nil {
		return s.OnSettled(ctx)
	}
	return nil
}

func (s *CoordinatorService) settleSucceeded(ctx context.Context, run domain.TaskRun) error {
	defer s.releaseRunConfig(run.ID)

	if err := run.TransitionTo(domain.RunSucceeded); err != nil {
		return err
	}
	now := time.Now().UTC()
	run.CompletedAt = &now
	if err := s.saveRun(ctx, run, "run_succeeded", nil); err != nil {
		return err
	}
	if s.OnSettled != nil {
		return s.OnSettled(ctx)
	}
	return nil
}

func projectPathFor(projects domain.Config, name string) (string, error) {
	project, ok := projects.Projects[name]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrProjectNotFound, name)
	}
	return project.Path, nil
}

func (s *CoordinatorService) saveRun(ctx context.Context, run domain.TaskRun, eventType string, data []byte) error {
	event := domain.Event{
		ID:        s.newID(),
		TaskRunID: run.ID,
		Type:      eventType,
		Data:      data,
		CreatedAt: time.Now().UTC(),
	}
	if err := s.repos.SaveTaskRun(ctx, run, event); err != nil {
		return fmt.Errorf("save run %s: %w", run.ID, err)
	}
	return nil
}

// NeedsUserOutcome is the outcome form of "a human must look at this": the
// executor reports the fact, the scheduler drafts the run into waiting.
func NeedsUserOutcome(reason, agentName, door string) ExecutionOutcome {
	return ExecutionOutcome{NeedsUser: &NeedsUser{Reason: reason, AgentName: agentName, Door: door}}
}

// answerMessage frames the user's reply so the coordinator understands what
// arrived and why: resume is prompt delivery, so context travels with it.
func answerMessage(answer string) string {
	return "The user answered your question: " + answer
}

// userMessagePrompt frames a mid-run user message so the coordinator
// understands what arrived: prompt delivery with context, no state change.
func userMessagePrompt(message string) string {
	return "The user sent you a message: " + message
}

// settledMessagePrompt frames a message to a settled run's coordinator: the
// session is still open and shell commands work, but the run is finished —
// answer questions from what you already know, and submit new work as a new
// run. The settled worktree stays read-only for the coordinator.
func settledMessagePrompt(status domain.RunStatus, message string) string {
	return fmt.Sprintf("The run has settled as %s. The user sent you a message about the finished run: %s\nAnswer questions about the finished run from what you already know: do not run shell commands against it or edit its worktree; the settled worktree must not be edited. If the message asks for new work, submit it yourself as a new run:\nlassie run --project <the project of this settled run, shown in the run facts> [-w <workflow>] [--title \"...\"] \"<task>\"\nThen tell the user the new run is queued.", status, message)
}

// metadataAgentKey namespaces per-step agent sessions in the run metadata.
func metadataAgentKey(stepID string) string {
	return "agent_name." + stepID
}

// metadataPaneKey namespaces per-step execution panes in the run metadata.
func metadataPaneKey(stepID string) string {
	return "pane_id." + stepID
}

// WriteStepResult persists the structured outcome of a step. The file
// contract stays the control plane's durable record of what concluded; the
// executors write it server-side, so agents never need filesystem access.
func WriteStepResult(artifactsDir, runID, stepID, status, summary string) error {
	dir := filepath.Join(artifactsDir, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create artifacts directory for run %s: %w", runID, err)
	}
	payload, err := json.Marshal(map[string]string{
		"run_id":  runID,
		"step_id": stepID,
		"status":  status,
		"summary": summary,
	})
	if err != nil {
		return fmt.Errorf("encode result for step %q: %w", stepID, err)
	}
	path := filepath.Join(dir, "result-"+stepID+".json")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		return fmt.Errorf("write result for step %q: %w", stepID, err)
	}
	return nil
}
