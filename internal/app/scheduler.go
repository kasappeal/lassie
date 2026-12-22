package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
)

// ExecutionOutcome reports what the executor did for a run. The scheduler
// stays in control of lifecycle transitions; the executor only reports facts.
type ExecutionOutcome struct {
	Steps []StepOutcome
	// NeedsUser marks ambiguity a human must resolve: the agent is blocked,
	// disappeared, or produced no valid result. The scheduler drafts the run
	// into waiting_for_user instead of failing it.
	NeedsUser *NeedsUser
}

// NeedsUser explains why a run waits for its user.
type NeedsUser struct {
	Reason string
	// AgentName names the attachable session, empty when the run never
	// reached a session.
	AgentName string
	// Door records where the ambiguity came from: "agent" (the agent's
	// state) or "manager" (the coordinator asked). Empty in legacy producers.
	Door string
}

// RunNeedsUserEvent explains a waiting_for_user transition in its payload.
// Door records where the block came from: "manager" when the coordinator
// judged the situation, "agent" when the executor port reported the agent's
// blocked state, or "max_retries" for the step rewind circuit breaker.
type RunNeedsUserEvent struct {
	Reason    string `json:"reason"`
	AgentName string `json:"agent_name,omitempty"`
	Step      string `json:"step,omitempty"`
	Door      string `json:"door,omitempty"`
}

// StepOutcome is a single workflow step as the executor observed it.
type StepOutcome struct {
	StepID  string
	Summary string
}

// RunFailedEvent explains why a run failed in its event payload.
type RunFailedEvent struct {
	Error string `json:"error"`
}

// RunRecoveredEvent explains an ambiguous restart state in its event payload.
type RunRecoveredEvent struct {
	Reason string `json:"reason"`
}

// RunReconnectedEvent explains why a running run was reattached on restart.
type RunReconnectedEvent struct {
	Reason string `json:"reason"`
}

type RunScheduler struct {
	repos        TaskRunRepository
	executor     RunExecutor
	projects     domain.Config
	config       *ConfigSource
	worktreesDir string
	newID        func() string

	// Hooks executes a project's setup_script before a run starts, and
	// teardown_script when setup_script fails. Optional.
	Hooks LifecycleHookRunner

	maxParallel int

	mu          sync.Mutex
	wg          sync.WaitGroup
	supervisors map[string]*runSupervisor
}

// runSupervisor tracks the one supervisor owned for a run. While it is
// winding down after Execute returned, another Execute must wait; restart is
// remembered and honoured once the settlement finishes.
type runSupervisor struct {
	windingDown bool
	restart     bool
}

// NewRunScheduler wires the run lifecycle. newID names events only; runs get
// their identifiers at submission. Tests inject deterministic identifiers.
func NewRunScheduler(
	repos TaskRunRepository,
	executor RunExecutor,
	projects domain.Config,
	worktreesDir string,
	newID func() string,
) *RunScheduler {
	if newID == nil {
		newID = defaultNewID
	}
	return &RunScheduler{
		repos:        repos,
		executor:     executor,
		projects:     projects,
		config:       NewConfigSource(projects),
		worktreesDir: worktreesDir,
		newID:        newID,
		maxParallel:  projects.Limits.MaxParallelRuns,
		supervisors:  make(map[string]*runSupervisor),
	}
}

// addSupervisorLocked registers a supervisor for runID. The caller holds s.mu.
func (s *RunScheduler) addSupervisorLocked(runID string) *runSupervisor {
	if s.supervisors == nil {
		s.supervisors = make(map[string]*runSupervisor)
	}
	state, ok := s.supervisors[runID]
	if !ok {
		state = &runSupervisor{}
		s.supervisors[runID] = state
	}
	return state
}

func (s *RunScheduler) dropSupervisor(runID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.supervisors, runID)
}

// SetConfigSource attaches a shared configuration source so the scheduler pins
// and releases per-run snapshots from the active configuration.
func (s *RunScheduler) SetConfigSource(config *ConfigSource) {
	s.config = config
	if config != nil {
		s.SetMaxParallelRuns(config.Current().Limits.MaxParallelRuns)
	}
}

// SetMaxParallelRuns updates the capacity ceiling for future scheduling claims.
// Runs already executing keep running.
func (s *RunScheduler) SetMaxParallelRuns(maxParallel int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.maxParallel = maxParallel
}

func (s *RunScheduler) configForRun(runID string) domain.Config {
	if s.config != nil {
		return s.config.Snapshot(runID)
	}
	return s.projects
}

func (s *RunScheduler) releaseRunConfig(runID string) {
	if s.config != nil {
		s.config.Release(runID)
	}
}

// ProcessQueued starts queued runs until capacity is full or the queue is
// empty. Each started run executes in its own goroutine; the reactive triggers
// are the submission point and, internally, every settlement, so no timer is
// needed.
func (s *RunScheduler) ProcessQueued(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for {
		if err := ctx.Err(); err != nil {
			return ctx.Err()
		}

		active, err := s.repos.CountActiveTaskRuns(ctx)
		if err != nil {
			return err
		}
		if active >= s.maxParallel {
			return nil
		}

		queued, err := s.repos.ListTaskRunsByStatus(ctx, domain.RunQueued)
		if err != nil {
			return err
		}
		if len(queued) == 0 {
			return nil
		}

		claimed, err := s.repos.StartTaskRun(ctx, queued[0])
		if errors.Is(err, ErrRunNotClaimed) {
			// Another claimant was faster; the queue moved on.
			continue
		}
		if err != nil {
			return err
		}

		if s.config != nil {
			s.config.Snapshot(claimed.ID)
		}

		s.addSupervisorLocked(claimed.ID)
		s.wg.Add(1)
		go s.executeRun(context.WithoutCancel(ctx), claimed)
	}
}

// Reconcile reattaches runs that were executing when the service stopped when
// their coordinator session was persisted, and otherwise drafts them into
// waiting_for_user. Reattached runs are observed from the ledger, never
// re-briefed: the executor resumes supervision of the existing session. A run
// interrupted before any coordinator session existed is ambiguous, so it waits
// for the user.
func (s *RunScheduler) Reconcile(ctx context.Context) error {
	interrupted, err := s.repos.ListTaskRunsByStatus(ctx, domain.RunRunning)
	if err != nil {
		return err
	}
	for _, run := range interrupted {
		if run.Metadata["agent_name"] != "" {
			reason, err := json.Marshal(RunReconnectedEvent{Reason: "restart_reattached"})
			if err != nil {
				return fmt.Errorf("encode run reconnected event: %w", err)
			}
			if err := s.saveRun(ctx, run, "run_reconnected", reason); err != nil {
				return err
			}
			s.mu.Lock()
			s.addSupervisorLocked(run.ID)
			s.wg.Add(1)
			s.mu.Unlock()
			go s.resumeRun(context.WithoutCancel(ctx), run)
			continue
		}
		if err := run.TransitionTo(domain.RunWaitingForUser); err != nil {
			return err
		}
		reason, err := json.Marshal(RunRecoveredEvent{Reason: "restart_interrupted"})
		if err != nil {
			return fmt.Errorf("encode run recovered event: %w", err)
		}
		if err := s.saveRun(ctx, run, "run_recovered", reason); err != nil {
			return err
		}
	}
	return nil
}

// Supervise makes sure one supervisor watches runID. A live supervisor is
// left alone; a restart requested while one is winding down is honoured after
// its settlement finishes; a run whose supervisor was lost gets a new one.
func (s *RunScheduler) Supervise(ctx context.Context, runID string) error {
	// The run is read under the lock: a supervisor deletes its entry only
	// after its settlement is saved, so an entry-less run read here is never
	// one that a departing supervisor just settled.
	s.mu.Lock()
	run, err := s.repos.GetTaskRun(ctx, runID)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if run.Status != domain.RunRunning {
		s.mu.Unlock()
		return nil
	}
	if state, ok := s.supervisors[run.ID]; ok {
		if state.windingDown {
			state.restart = true
		}
		s.mu.Unlock()
		return nil
	}
	s.addSupervisorLocked(run.ID)
	s.wg.Add(1)
	s.mu.Unlock()

	go s.superviseExisting(context.WithoutCancel(ctx), run)
	return nil
}

// Wait blocks until every run the scheduler started has settled, including
// runs started by settlement-driven processing. Shutdown and tests use it to
// observe the system fully settled.
func (s *RunScheduler) Wait() {
	s.wg.Wait()
}

// executeRun settles one claimed run (status is already running) and, being
// the only observer of settlement, immediately offers the freed capacity back
// to the queue.
func (s *RunScheduler) executeRun(ctx context.Context, run domain.TaskRun) {
	defer s.wg.Done()

	runCfg := s.configForRun(run.ID)
	runDir, err := s.runDir(run, runCfg)
	if err != nil {
		s.settleRunAsFailed(ctx, run, fmt.Errorf("resolve run directory: %w", err))
		s.dropSupervisor(run.ID)
		return
	}

	if err := s.saveRun(ctx, run, "run_started", nil); err != nil {
		s.settleRunAsFailed(ctx, run, err)
		s.dropSupervisor(run.ID)
		return
	}

	if err := runSetupHook(ctx, s.Hooks, runCfg, run, runDir); err != nil {
		// No session exists yet, so cleaning partial setup is safe.
		_ = runTeardownHook(ctx, s.Hooks, runCfg, s.worktreesDir, run)
		s.settleRunAsFailed(ctx, run, fmt.Errorf("run setup_script: %w", err))
		s.dropSupervisor(run.ID)
		return
	}

	s.superviseRun(ctx, run, runDir)
}

// resumeRun reattaches the executor to a run that was already running when
// the service stopped. It pins the restart's configuration snapshot and skips
// run_started and setup_script: the run already crossed those steps.
func (s *RunScheduler) resumeRun(ctx context.Context, run domain.TaskRun) {
	defer s.wg.Done()

	runCfg := s.configForRun(run.ID)
	runDir, err := s.runDir(run, runCfg)
	if err != nil {
		s.settleRunAsFailed(ctx, run, fmt.Errorf("resolve run directory: %w", err))
		s.dropSupervisor(run.ID)
		return
	}
	s.superviseRun(ctx, run, runDir)
}

// superviseExisting starts supervision for a run whose supervisor was lost.
// Its state entry is already registered by Supervise.
func (s *RunScheduler) superviseExisting(ctx context.Context, run domain.TaskRun) {
	defer s.wg.Done()

	runDir, err := s.runDir(run, s.configForRun(run.ID))
	if err != nil {
		s.settleRunAsFailed(ctx, run, fmt.Errorf("resolve run directory: %w", err))
		s.dropSupervisor(run.ID)
		return
	}
	s.superviseRun(ctx, run, runDir)
}

// superviseRun owns the single supervisor of one run: it runs the executor,
// settles the outcome the ledger does not already hold, and honours a restart
// requested while it was winding down before yielding the run.
func (s *RunScheduler) superviseRun(ctx context.Context, run domain.TaskRun, runDir string) {
	for {
		outcome, execErr := s.executor.Execute(ctx, run, runDir)

		s.mu.Lock()
		if state := s.supervisors[run.ID]; state != nil {
			state.windingDown = true
		}
		s.mu.Unlock()

		s.settleOutcome(ctx, run, outcome, execErr)

		for {
			s.mu.Lock()
			state := s.supervisors[run.ID]
			if state == nil || !state.restart {
				delete(s.supervisors, run.ID)
				s.mu.Unlock()
				return
			}
			state.restart = false
			// Stay winding down while the run is reloaded, so an answer
			// arriving meanwhile requests another restart instead of being
			// dropped when this supervisor exits.
			s.mu.Unlock()

			current, err := s.repos.GetTaskRun(ctx, run.ID)
			if err != nil || current.Status != domain.RunRunning {
				s.mu.Lock()
				state = s.supervisors[run.ID]
				if state != nil && state.restart {
					s.mu.Unlock()
					continue
				}
				delete(s.supervisors, run.ID)
				s.mu.Unlock()
				return
			}
			nextDir, err := s.runDir(current, s.configForRun(run.ID))
			if err != nil {
				s.settleRunAsFailed(ctx, current, fmt.Errorf("resolve run directory: %w", err))
				s.dropSupervisor(run.ID)
				return
			}
			s.mu.Lock()
			state = s.supervisors[run.ID]
			if state != nil {
				state.windingDown = false
				state.restart = false
			}
			s.mu.Unlock()
			run = current
			runDir = nextDir
			break
		}
	}
}

// settleOutcome records what the executor reported for one Execute call.
func (s *RunScheduler) settleOutcome(ctx context.Context, run domain.TaskRun, outcome ExecutionOutcome, execErr error) {
	// Coordinated runs settle through the socket handlers; when the executor
	// reports a run that already left running, the ledger is the truth and
	// the scheduler must not settle again.
	current, err := s.repos.GetTaskRun(ctx, run.ID)
	if err == nil && current.Status != domain.RunRunning {
		return
	}
	// The coordinator may have selected a workflow, started steps, or replaced
	// its session during execution; settle the ledger's run so that progress
	// is kept instead of the copy taken before execution.
	if err == nil {
		run = current
	}
	if execErr != nil {
		s.settleRunAsFailed(ctx, run, execErr)
		return
	}
	if err != nil {
		s.settleRunAsFailed(ctx, run, fmt.Errorf("reload run after execution: %w", err))
		return
	}

	if outcome.NeedsUser != nil {
		s.settleRunAsWaiting(ctx, run, *outcome.NeedsUser)
		return
	}
	s.settleRunAsSucceeded(ctx, run, outcome)
}

// runDir resolves the checkout the run executes in: the run's worktree when
// one was created at submission, the project path otherwise. A non-empty base
// commit marks worktree runs; submission guarantees the invariant.
func (s *RunScheduler) runDir(run domain.TaskRun, projects domain.Config) (string, error) {
	if run.BaseCommit != "" {
		return filepath.Join(s.worktreesDir, run.ID), nil
	}

	project, ok := projects.Projects[run.Project]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrProjectNotFound, run.Project)
	}
	return project.Path, nil
}

func (s *RunScheduler) settleRunAsSucceeded(ctx context.Context, run domain.TaskRun, outcome ExecutionOutcome) {
	for position := range run.Steps {
		step := &run.Steps[position]
		// A resumed run may already have completed steps or a step in
		// flight; settle only the steps not yet succeeded.
		if step.Status != domain.StepSucceeded {
			if step.Status != domain.StepRunning {
				if err := step.TransitionTo(domain.StepRunning); err != nil {
					s.settleRunAsFailed(ctx, run, fmt.Errorf("settle step %q: %w", step.StepID, err))
					return
				}
			}
			if err := step.TransitionTo(domain.StepSucceeded); err != nil {
				s.settleRunAsFailed(ctx, run, fmt.Errorf("settle step %q: %w", step.StepID, err))
				return
			}
		}

		summary := outcomeSummary(outcome, step.StepID)
		if summary == "" && step.ResultSummary == "" {
			summary = fmt.Sprintf("finished step %s", step.StepID)
		}
		if summary != "" {
			step.ResultSummary = summary
		}
		run.CurrentStep = position + 1
	}

	if err := run.TransitionTo(domain.RunSucceeded); err != nil {
		s.settleRunAsFailed(ctx, run, err)
		return
	}
	now := time.Now().UTC()
	run.CompletedAt = &now

	defer func() {
		s.releaseRunConfig(run.ID)
	}()

	if err := s.saveRun(ctx, run, "run_succeeded", nil); err != nil {
		return
	}
	s.ProcessQueued(ctx)
}

func (s *RunScheduler) settleRunAsFailed(ctx context.Context, run domain.TaskRun, cause error) {
	defer s.releaseRunConfig(run.ID)

	if err := run.TransitionTo(domain.RunFailed); err != nil {
		return
	}
	now := time.Now().UTC()
	run.CompletedAt = &now

	if step := s.currentStep(run); step != nil {
		if err := step.TransitionTo(domain.StepFailed); err != nil {
			if step.Status == domain.StepPending {
				_ = step.TransitionTo(domain.StepRunning)
				_ = step.TransitionTo(domain.StepFailed)
			}
		}
		step.Error = cause.Error()
	}

	payload, err := json.Marshal(RunFailedEvent{Error: cause.Error()})
	if err != nil {
		return
	}
	if err := s.saveRun(ctx, run, "run_failed", payload); err != nil {
		return
	}
	s.ProcessQueued(ctx)
}

// settleRunAsWaiting drafts the run into waiting_for_user: a running current
// step moves with it, a pending step stays pending so it can still be started
// after the answer, no completion time is recorded, and the payload names the
// attachable session when one exists.
func (s *RunScheduler) settleRunAsWaiting(ctx context.Context, run domain.TaskRun, needsUser NeedsUser) {
	if err := run.TransitionTo(domain.RunWaitingForUser); err != nil {
		return
	}
	if step := s.currentStep(run); step != nil && step.Status == domain.StepRunning {
		_ = step.TransitionTo(domain.StepWaitingForUser)
	}

	payload, err := json.Marshal(RunNeedsUserEvent{
		Reason:    needsUser.Reason,
		AgentName: needsUser.AgentName,
		Door:      needsUser.Door,
	})
	if err != nil {
		return
	}
	if err := s.saveRun(ctx, run, "run_needs_user", payload); err != nil {
		return
	}
	s.ProcessQueued(ctx)
}

func (s *RunScheduler) currentStep(run domain.TaskRun) *domain.StepRun {
	if run.CurrentStep >= len(run.Steps) {
		return nil
	}
	return &run.Steps[run.CurrentStep]
}

// saveRun persists one lifecycle movement: the new run state, the touched
// steps, and the event describing the change, in a single transaction.
func (s *RunScheduler) saveRun(ctx context.Context, run domain.TaskRun, eventType string, data []byte) error {
	event := domain.Event{
		ID:        s.newID(),
		TaskRunID: run.ID,
		Type:      eventType,
		Data:      data,
		CreatedAt: time.Now().UTC(),
	}
	return s.repos.SaveTaskRun(ctx, run, event)
}

func outcomeSummary(outcome ExecutionOutcome, stepID string) string {
	for _, step := range outcome.Steps {
		if step.StepID == stepID {
			return step.Summary
		}
	}
	return ""
}
