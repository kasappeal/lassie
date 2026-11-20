package herdr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

// promptTimeout bounds one agent interaction. A hung agent must not hold a
// capacity slot forever; the constant is deliberate until a real need for
// configuration appears.
const promptTimeout = 15 * time.Minute

var _ app.RunExecutor = Executor{}
var _ app.StepAgentSpawner = Executor{}
var _ app.AgentMessenger = Executor{}
var _ app.StepWatcher = Executor{}

// Executor runs task runs through pi sessions inside Herdr tabs. Direct runs
// drive their steps themselves; coordinated runs spawn a coordinator session
// and supervise it while the coordinator drives through Collie's API.
type Executor struct {
	client       Client
	repos        app.TaskRunRepository
	artifactsDir string
	projects     domain.Config
	configDir    string
	socket       string
	binaryPath   string
}

func NewExecutor(client Client, repos app.TaskRunRepository, artifactsDir string, projects domain.Config, configDir, socket, binaryPath string) Executor {
	return Executor{
		client:       client,
		repos:        repos,
		artifactsDir: artifactsDir,
		projects:     projects,
		configDir:    configDir,
		socket:       socket,
		binaryPath:   binaryPath,
	}
}

// Execute starts or reuses the run's pi session, then works through the
// remaining agent steps. Infrastructure failures return an error (the run
// fails); agent-level ambiguity returns NeedsUser (the run waits for its
// user). Prompts are never sent twice: an existing session is only observed.
func (e Executor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	if run.Workflow.Name == "" {
		return e.coordinateRun(ctx, run, runDir)
	}

	session, err := e.session(ctx, run, runDir)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}

	outcome := app.ExecutionOutcome{}
	for position := run.CurrentStep; position < len(run.Steps); position++ {
		step := &run.Steps[position]
		definition := e.stepDefinition(run, step.StepID)

		stepOutcome, needsUser, err := e.executeStep(ctx, run, session, definition)
		if err != nil {
			return app.ExecutionOutcome{}, err
		}
		if needsUser != nil {
			outcome.NeedsUser = needsUser
			return outcome, nil
		}
		outcome.Steps = append(outcome.Steps, *stepOutcome)
		run.CurrentStep = position + 1
	}
	return outcome, nil
}

// session reuses a persisted Herdr session when the run already has one, or
// creates the project workspace, the tab, and the pi agent and persists their
// identifiers before the first prompt ever is sent.
func (e Executor) session(ctx context.Context, run domain.TaskRun, runDir string) (sessionInfo, error) {
	if agentName, ok := run.Metadata["agent_name"]; ok && agentName != "" {
		return sessionInfo{agentName: agentName, reused: true}, nil
	}

	workspace, err := e.client.FindOrCreateWorkspace(ctx, "collie/"+run.Project, runDir)
	if err != nil {
		return sessionInfo{}, fmt.Errorf("find workspace for project %q: %w", run.Project, err)
	}

	paneID, err := e.client.CreateTab(ctx, workspace.ID, runDir, "collie: "+run.ID, map[string]string{
		"COLLIE_RUN_ID": run.ID,
	})
	if err != nil {
		return sessionInfo{}, fmt.Errorf("create tab for run %q: %w", run.ID, err)
	}

	agentName := agentNameFor(run.ID)
	if err := e.client.StartAgent(ctx, agentName, paneID); err != nil {
		return sessionInfo{}, fmt.Errorf("start agent %q: %w", agentName, err)
	}

	// The identifiers survive restarts, so a crashed run can always be
	// attached to; prompts are never replayed.
	run.Metadata = map[string]string{
		"executor":     "herdr",
		"workspace_id": workspace.ID,
		"agent_name":   agentName,
	}
	if err := e.repos.SaveTaskRun(ctx, run, domain.Event{
		ID:        "execution-" + run.ID,
		TaskRunID: run.ID,
		Type:      "execution_started",
		Data:      []byte(`{}`),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return sessionInfo{}, fmt.Errorf("persist session identifiers: %w", err)
	}
	return sessionInfo{agentName: agentName}, nil
}

func (e Executor) executeStep(ctx context.Context, run domain.TaskRun, session sessionInfo, definition domain.WorkflowStep) (*app.StepOutcome, *app.NeedsUser, error) {
	rendered, err := domain.RenderPrompt(definition.Prompt, e.promptContext(run))
	if err != nil {
		return nil, nil, fmt.Errorf("render prompt for step %q: %w", definition.ID, err)
	}
	prompt := rendered + resultMarkerProtocol

	state, err := e.interact(ctx, session, prompt)
	if err != nil {
		return nil, nil, err
	}
	if state == "blocked" || state == "unknown" {
		return nil, &app.NeedsUser{
			Reason:    fmt.Sprintf("agent state %q while running step %q", state, definition.ID),
			AgentName: session.agentName,
			Door:      "agent",
		}, nil
	}

	transcript, err := e.client.Read(ctx, session.agentName, 60)
	if err != nil {
		return nil, nil, fmt.Errorf("read transcript of step %q: %w", definition.ID, err)
	}
	result, ok := ReadTranscriptResult(transcript)
	if !ok {
		return nil, &app.NeedsUser{
			Reason:    fmt.Sprintf("step %q ended with state %q but the agent never declared an outcome (no COLLIE-RESULT line)", definition.ID, state),
			AgentName: session.agentName,
			Door:      "result",
		}, nil
	}
	if err := app.WriteResultArtifact(e.artifactsDir, run.ID, definition.ID, result.Status, result.Summary); err != nil {
		return nil, nil, fmt.Errorf("record result of step %q: %w", definition.ID, err)
	}

	if result.Status == "failed" {
		return nil, nil, fmt.Errorf("step %q failed: %s", definition.ID, result.Summary)
	}

	return &app.StepOutcome{
		StepID:  definition.ID,
		Summary: result.Summary,
	}, nil, nil
}

// interact sends the prompt to a fresh session or re-observes an existing
// one. The prompt timeout bounds a hung agent.
func (e Executor) interact(ctx context.Context, session sessionInfo, prompt string) (string, error) {
	interactCtx, cancel := context.WithTimeout(ctx, promptTimeout)
	defer cancel()

	var state string
	var err error
	// pi settles a finished prompt into the "done" state; idle covers agents
	// that report readiness instead, and blocked/unknown surface trouble.
	if session.reused {
		state, err = e.client.Wait(interactCtx, session.agentName, "done", "idle", "blocked", "unknown")
	} else {
		state, err = e.client.Prompt(interactCtx, session.agentName, prompt, "done", "idle", "blocked", "unknown")
	}
	return state, err
}

func (e Executor) stepDefinition(run domain.TaskRun, stepID string) domain.WorkflowStep {
	for _, definition := range run.Workflow.Steps {
		if definition.ID == stepID {
			return definition
		}
	}
	return domain.WorkflowStep{ID: stepID}
}

func (e Executor) promptContext(run domain.TaskRun) domain.PromptContext {
	summaries := map[string]string{}
	for _, step := range run.Steps {
		if step.ResultSummary != "" {
			summaries[step.StepID] = step.ResultSummary
		}
	}
	return domain.PromptContext{
		TaskInput:     run.Task.Input,
		ProjectName:   run.Project,
		StepSummaries: summaries,
	}
}

// agentNameFor derives the Herdr agent name for a run: lowercase letters,
// digits, and hyphens only, at most 32 characters. The UUID dashes are
// dropped and the digits truncated to fit; version 7 UUIDs are time-ordered,
// so truncation stays practically collision-free.
func agentNameFor(runID string) string {
	name := "collie-" + strings.ReplaceAll(runID, "-", "")
	if len(name) > 32 {
		name = name[:32]
	}
	return name
}

// resultMarkerProtocol is this executor's conversation protocol: the agent
// declares its outcome in plain text at the end of its final message. No
// file writes, no special tooling — every harness can end a message with a
// line, which keeps the contract guardrail-proof across pi, claude, codex,
// and friends.
const resultMarkerProtocol = `

When you finish this step, end your final message with exactly one line:
COLLIE-RESULT: succeeded
or
COLLIE-RESULT: failed
Use succeeded when the step's goal is achieved, failed when it is not.
Always print the line, even when blocked or unsuccessful.`

// readTranscriptResult settles a finished step from the agent's own voice:
// the last outcome marker names the status, the transcript tail is the
// summary. Identity needs no verification: the transcript is read from the
// exact session the executor spawned for this step.
func ReadTranscriptResult(transcript string) (Result, bool) {
	const marker = "COLLIE-RESULT:"
	lines := strings.Split(transcript, "\n")
	status := ""
	markerAt := -1
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, marker) {
			// Whatever follows the marker is the agent's claim; the caller
			// decides whether the value is acceptable. An unknown value must
			// reach the user, not silently count as missing.
			status = strings.TrimSpace(strings.TrimPrefix(line, marker))
			markerAt = i
			break
		}
	}
	if markerAt < 0 {
		return Result{}, false
	}
	var summary []string
	for _, line := range lines[:markerAt] {
		// Earlier marker lines are protocol noise, never part of the story.
		if strings.HasPrefix(strings.TrimSpace(line), marker) {
			continue
		}
		trimmed := strings.TrimRight(line, " \t")
		if trimmed != "" || len(summary) > 0 {
			summary = append(summary, trimmed)
		}
	}
	text := strings.TrimSpace(strings.Join(summary, "\n"))
	if len(text) > 800 {
		text = text[len(text)-800:]
	}
	return Result{Status: status, Summary: text}, true
}

// Result is the outcome an agent declared in its transcript. Status is the
// agent's own word; callers decide whether it is acceptable.
type Result struct {
	Status  string
	Summary string
}

type sessionInfo struct {
	agentName string
	reused    bool
}

// coordinatorProtocol is the protocol layer of the coordinator briefing:
// code-owned, never overridable, and the only place that teaches the agent
// how to drive Collie. It travels with every coordinator message.
func coordinatorProtocol() string {
	return `
## Protocol

You control the run with the collie CLI (the binary is at $COLLIE_BIN). Your
run id is already set in $COLLIE_RUN_ID, so the commands need no arguments
beyond what they show:

$COLLIE_BIN coordinator briefing
      Your facts: task input, project, step states, event history. Load it first.

$COLLIE_BIN coordinator select-workflow <workflow> --reason "<why this plan>"
      Once, before any step.

$COLLIE_BIN coordinator start-step <step> --prompt "<your briefing for the worker>"
      Spawns the step's agent and delivers your prompt to it.

$COLLIE_BIN coordinator wait-step <step>
      Blocks until the worker settles; prints its state. Use it to monitor
      before judging the work.

$COLLIE_BIN coordinator report-step <step> --status succeeded --summary "<what happened>"
      Your judgment of the step. The last report finishes the run.
      --status failed ends the run as failed; tell the user why in the summary.

$COLLIE_BIN coordinator request-user "<question>"
      The run waits for the user; you will receive the answer as a new
      message. You can then continue.

Sequence: briefing, select-workflow, then for each step in order: start-step,
wait-step, inspect the work (read the diff, run the checks), report-step.
The run must end through a report. Do not stop early: when you have nothing
pending, the run is either reported or asked for.`
}

// coordinatorBriefing assembles one coordinator message: protocol, persona,
// and the situation. Replacements and reused sessions get the handoff note,
// because their memory is the event history, not their own.
func (e Executor) coordinatorBriefing(persona string, handoff bool) string {
	if handoff {
		return coordinatorProtocol() + "\n## Handoff\n\nYour predecessor ended before the run settled." +
			" Reload the briefing through the protocol, read the event history," +
			" and continue exactly where the history says.\n\n" + persona
	}
	return coordinatorProtocol() + "\n" + persona
}

// coordinatorFor resolves the persona and replacement budget of a run's
// coordinator: the referenced registry entry, or Collie's built-in default.
func (e Executor) coordinatorFor(run domain.TaskRun) (string, int, error) {
	project, ok := e.projects.Projects[run.Project]
	if !ok {
		return "", 0, fmt.Errorf("%w: %q", app.ErrProjectNotFound, run.Project)
	}
	if project.Coordinator == "" {
		return app.DefaultCoordinatorPersona, e.projects.Defaults.Coordinator.MaxDeaths, nil
	}
	coordinator, ok := e.projects.Coordinators[project.Coordinator]
	if !ok {
		return "", 0, fmt.Errorf("project %q references unknown coordinator %q", run.Project, project.Coordinator)
	}
	persona := coordinator.Prompt
	if coordinator.PromptFile != "" {
		content, err := os.ReadFile(filepath.Join(e.configDir, coordinator.PromptFile))
		if err != nil {
			return "", 0, fmt.Errorf("read coordinator prompt file: %w", err)
		}
		persona = string(content)
	}
	return persona, coordinator.MaxDeaths, nil
}

// coordinatorAgentName derives the Herdr agent name for the coordinator of a
// run, staying within the CLI's 32-character limit; replacements get an
// attempt suffix carved out of the identifier digits.
func coordinatorAgentName(runID string, attempt int) string {
	digits := strings.ReplaceAll(runID, "-", "")
	if len(digits) > 22 {
		digits = digits[:22]
	}
	if attempt > 0 {
		if len(digits) > 20 {
			digits = digits[:20]
		}
		return "collie-" + digits + fmt.Sprintf("-a%d", attempt)
	}
	return "collie-" + digits
}

// stepAgentName derives the Herdr agent name for one step's worker.
func stepAgentName(runID, stepID string) string {
	digits := strings.ReplaceAll(runID, "-", "")
	if len(digits) > 20 {
		digits = digits[:20]
	}
	suffix := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return '-'
		}
	}, stepID)
	suffix = strings.Trim(suffix, "-")
	for len("collie-"+digits+"-"+suffix) > 32 {
		suffix = suffix[:len(suffix)-1]
	}
	return "collie-" + digits + "-" + suffix
}

// coordinateRun spawns the run's coordinator and supervises it: the
// coordinator drives through Collie's API while this goroutine watches its
// session. A coordinator that dies or stops early is replaced, briefed from
// the event history; past the budget the run waits for its user. There is no
// per-turn timer: a coordinator turn spans the whole run, and the state
// transitions themselves are the progress signal.
func (e Executor) coordinateRun(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	persona, maxDeaths, err := e.coordinatorFor(run)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}

	session, err := e.coordinatorSession(ctx, run, runDir)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}

	deaths := 0
	for {
		state, err := e.client.Prompt(ctx, session.agentName, e.coordinatorBriefing(persona, session.reused || deaths > 0), "done", "idle", "blocked", "unknown")
		if err != nil {
			deaths++
			if deaths > maxDeaths {
				return app.NeedsUserOutcome(
					fmt.Sprintf("coordinator ended %d times in a row; last error: %v", deaths, err),
					session.agentName, "manager"), nil
			}
			session, err = e.replaceCoordinator(ctx, run, deaths)
			if err != nil {
				return app.ExecutionOutcome{}, err
			}
			continue
		}
		if state == "blocked" {
			return app.NeedsUserOutcome(
				"the coordinator agent is blocked and asks for input",
				session.agentName, "agent"), nil
		}

		current, err := e.repos.GetTaskRun(ctx, run.ID)
		if err != nil {
			return app.ExecutionOutcome{}, fmt.Errorf("reload run %s: %w", run.ID, err)
		}
		switch current.Status {
		case domain.RunSucceeded, domain.RunFailed:
			return outcomeFromRun(current), nil
		case domain.RunWaitingForUser:
			return app.NeedsUserOutcome(
				"the coordinator requested the user", session.agentName, "manager"), nil
		}

		deaths++
		if deaths > maxDeaths {
			return app.NeedsUserOutcome(
				fmt.Sprintf("the coordinator ended its turn %d times without settling the run", deaths),
				session.agentName, "manager"), nil
		}
		session, err = e.replaceCoordinator(ctx, run, deaths)
		if err != nil {
			return app.ExecutionOutcome{}, err
		}
	}
}

// ensureCoordinatorPane places the coordinator in the workspace's root pane
// when that pane is a free shell, and only opens a tab otherwise. The root
// pane is the coordinator's desk: always visible, never lost among tabs.
func (e Executor) ensureCoordinatorPane(ctx context.Context, run domain.TaskRun, runDir string) (Workspace, string, error) {
	workspace, err := e.client.FindOrCreateWorkspace(ctx, "collie/"+run.Project, runDir)
	if err != nil {
		return Workspace{}, "", fmt.Errorf("find workspace for project %q: %w", run.Project, err)
	}
	if workspace.RootPane != "" && e.client.PaneAvailable(ctx, workspace.RootPane) {
		return workspace, workspace.RootPane, nil
	}
	paneID, err := e.client.CreateTab(ctx, workspace.ID, runDir, "collie coordinator: "+run.ID, e.coordinatorEnv(run))
	if err != nil {
		return Workspace{}, "", fmt.Errorf("create coordinator tab for run %q: %w", run.ID, err)
	}
	return workspace, paneID, nil
}

// coordinatorEnv is the environment every coordinator session needs.
func (e Executor) coordinatorEnv(run domain.TaskRun) map[string]string {
	return map[string]string{
		"COLLIE_RUN_ID": run.ID,
		"COLLIE_SOCKET": e.socket,
		"COLLIE_BIN":    e.binaryPath,
	}
}

// coordinatorSession reuses the persisted coordinator session after a
// restart, or creates the workspace, tab, and agent and persists their
// identifiers before the briefing is ever sent.
func (e Executor) coordinatorSession(ctx context.Context, run domain.TaskRun, runDir string) (sessionInfo, error) {
	if agentName, ok := run.Metadata["agent_name"]; ok && agentName != "" {
		return sessionInfo{agentName: agentName, reused: true}, nil
	}

	workspace, paneID, err := e.ensureCoordinatorPane(ctx, run, runDir)
	if err != nil {
		return sessionInfo{}, err
	}
	agentName := coordinatorAgentName(run.ID, 0)
	if err := e.client.StartAgent(ctx, agentName, paneID); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", agentName, err)
	}

	run.Metadata["executor"] = "herdr"
	run.Metadata["role"] = "coordinator"
	run.Metadata["workspace_id"] = workspace.ID
	run.Metadata["agent_name"] = agentName
	if err := e.repos.SaveTaskRun(ctx, run, domain.Event{
		ID:        "execution-" + run.ID,
		TaskRunID: run.ID,
		Type:      "execution_started",
		Data:      []byte(`{}`),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return sessionInfo{}, fmt.Errorf("persist coordinator session identifiers: %w", err)
	}
	return sessionInfo{agentName: agentName}, nil
}

// replaceCoordinator spawns a fresh coordinator after the previous one died,
// recording the replacement in the ledger before anything is sent.
func (e Executor) replaceCoordinator(ctx context.Context, run domain.TaskRun, deaths int) (sessionInfo, error) {
	runDir := e.stepRunDir(run)

	workspace, paneID, err := e.ensureCoordinatorPane(ctx, run, runDir)
	if err != nil {
		return sessionInfo{}, err
	}
	agentName := coordinatorAgentName(run.ID, deaths)
	if err := e.client.StartAgent(ctx, agentName, paneID); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", agentName, err)
	}

	run.Metadata["workspace_id"] = workspace.ID
	run.Metadata["agent_name"] = agentName
	payload, err := json.Marshal(CoordinatorReplacedEvent{Attempt: deaths, AgentName: agentName})
	if err != nil {
		return sessionInfo{}, fmt.Errorf("encode coordinator replaced event: %w", err)
	}
	if err := e.repos.SaveTaskRun(ctx, run, domain.Event{
		ID:        fmt.Sprintf("coordinator-replaced-%s-%d", run.ID, deaths),
		TaskRunID: run.ID,
		Type:      "coordinator_replaced",
		Data:      payload,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return sessionInfo{}, fmt.Errorf("persist coordinator replacement: %w", err)
	}
	return sessionInfo{agentName: agentName}, nil
}

// CoordinatorReplacedEvent records a coordinator death in the ledger.
type CoordinatorReplacedEvent struct {
	Attempt   int    `json:"attempt"`
	AgentName string `json:"agent_name"`
}

// worktreesDir is derived from the artifacts directory's parent (the data
// dir), keeping the executor's path knowledge in one place.
func (e Executor) worktreesDir() string {
	return filepath.Join(filepath.Dir(e.artifactsDir), "worktrees")
}

// outcomeFromRun rebuilds the execution outcome from the settled run the
// ledger holds: the coordinator path never settles the run itself, so the
// facts come from the store.
func outcomeFromRun(run domain.TaskRun) app.ExecutionOutcome {
	outcome := app.ExecutionOutcome{}
	for _, step := range run.Steps {
		outcome.Steps = append(outcome.Steps, app.StepOutcome{
			StepID:  step.StepID,
			Summary: step.ResultSummary,
		})
	}
	return outcome
}

// StartStepAgent spawns the worker session for one step: project workspace,
// tab in the run's directory, pi agent. Session identifiers go back to the
// coordinator service, which persists them before the briefing is sent.
func (e Executor) StartStepAgent(ctx context.Context, run domain.TaskRun, stepID string) (app.StepSession, error) {
	workspace, err := e.client.FindOrCreateWorkspace(ctx, "collie/"+run.Project, e.stepRunDir(run))
	if err != nil {
		return app.StepSession{}, fmt.Errorf("find workspace for project %q: %w", run.Project, err)
	}
	paneID, err := e.client.CreateTab(ctx, workspace.ID, e.stepRunDir(run), "collie: "+run.ID+" / "+stepID, map[string]string{
		"COLLIE_RUN_ID":  run.ID,
		"COLLIE_STEP_ID": stepID,
	})
	if err != nil {
		return app.StepSession{}, fmt.Errorf("create tab for step %q: %w", stepID, err)
	}
	agentName := stepAgentName(run.ID, stepID)
	if err := e.client.StartAgent(ctx, agentName, paneID); err != nil {
		return app.StepSession{}, fmt.Errorf("start agent %q: %w", agentName, err)
	}
	return app.StepSession{AgentName: agentName, WorkspaceID: workspace.ID}, nil
}

// stepRunDir resolves the directory the step's agent works in: the run's
// worktree when one exists, the project path otherwise.
func (e Executor) stepRunDir(run domain.TaskRun) string {
	if run.BaseCommit != "" {
		return filepath.Join(e.worktreesDir(), run.ID)
	}
	if project, ok := e.projects.Projects[run.Project]; ok {
		return project.Path
	}
	return ""
}

// Deliver submits a message to a named agent session without waiting.
func (e Executor) Deliver(ctx context.Context, agentName, message string) error {
	return e.client.Submit(ctx, agentName, message)
}

// WaitStep waits until the step's agent settles and reports its state.
func (e Executor) WaitStep(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	agentName := run.Metadata["agent_name."+stepID]
	if agentName == "" {
		return "", fmt.Errorf("step %q has no agent session", stepID)
	}
	return e.client.Wait(ctx, agentName, "done", "idle", "blocked", "unknown")
}
