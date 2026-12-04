package herdr

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
	"github.com/kasappeal/Collie/internal/prompts"
)

// promptTimeout bounds one agent interaction. A hung agent must not hold a
// capacity slot forever; the constant is deliberate until a real need for
// configuration appears.
const promptTimeout = 15 * time.Minute

var _ app.RunExecutor = Executor{}
var _ app.StepAgentSpawner = Executor{}
var _ app.AgentMessenger = Executor{}
var _ app.StepWatcher = Executor{}
var _ app.StepCommandRunner = Executor{}
var _ app.RunWorkspaceNamer = Executor{}
var _ app.RunWorkspaceCloser = Executor{}
var _ app.StepTabCloser = Executor{}

// Executor runs task runs through pi sessions inside Herdr tabs. Direct runs
// drive their steps themselves; coordinated runs spawn a coordinator session
// and supervise it while the coordinator drives through Collie's API.
type Executor struct {
	client       Client
	repos        app.TaskRunRepository
	artifactsDir string
	projects     domain.Config
	config       *app.ConfigSource
	workflows    app.WorkflowSource
	configDir    string
	socket       string
	binaryPath   string
}

func NewExecutor(client Client, repos app.TaskRunRepository, artifactsDir string, projects domain.Config, workflows app.WorkflowSource, configDir, socket, binaryPath string) Executor {
	return Executor{
		client:       client,
		repos:        repos,
		artifactsDir: artifactsDir,
		projects:     projects,
		config:       app.NewConfigSource(projects),
		workflows:    workflows,
		configDir:    configDir,
		socket:       socket,
		binaryPath:   binaryPath,
	}
}

// WithConfigSource returns a copy of the executor wired to config so per-run
// reads consult the run's pinned snapshot.
func (e Executor) WithConfigSource(config *app.ConfigSource) Executor {
	e.config = config
	return e
}

func (e Executor) configForRun(runID string) domain.Config {
	if e.config != nil {
		return e.config.Snapshot(runID)
	}
	return e.projects
}

// Execute starts or reuses the run's pi session, then works through the
// remaining agent steps. Infrastructure failures return an error (the run
// fails); agent-level ambiguity returns NeedsUser (the run waits for its
// user). Prompts are never sent twice: an existing session is only observed.
func (e Executor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	if run.Workflow.Name == "" {
		return e.coordinateRun(ctx, run, runDir)
	}
	if run.Metadata == nil {
		run.Metadata = map[string]string{}
	}

	outcome := app.ExecutionOutcome{}
	for position := run.CurrentStep; position < len(run.Steps); position++ {
		step := &run.Steps[position]
		definition := e.stepDefinition(run, step.StepID)

		// Agent steps run in a session that matches the step's harness
		// settings — a model or thinking change splits the conversation,
		// because a running pi session cannot be retuned remotely. Command
		// steps run without any session at all.
		stepOutcome, needsUser, err := e.executeStep(ctx, run, runDir, definition)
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

// session reuses the persisted Herdr session when it matches the step's
// harness settings, or creates a fresh one: the workspace, the tab, and the
// pi agent, launched through the harness adapter. Identifiers and settings
// are persisted before the first prompt ever is sent.
func (e Executor) session(ctx context.Context, run domain.TaskRun, runDir string, definition domain.WorkflowStep) (sessionInfo, error) {
	if run.Metadata == nil {
		run.Metadata = map[string]string{}
	}
	model, thinking := e.stepSettings(run, definition)
	if agentName, ok := run.Metadata["agent_name"]; ok && agentName != "" &&
		run.Metadata["session_model"] == model && run.Metadata["session_thinking"] == thinking {
		return sessionInfo{
			agentName: agentName,
			paneID:    run.Metadata["pane_id"],
			reused:    true,
			model:     model,
			thinking:  thinking,
		}, nil
	}

	launchArgs, err := HarnessLaunchArgs("pi", model, thinking)
	if err != nil {
		return sessionInfo{}, fmt.Errorf("resolve launch settings for step %q: %w", definition.ID, err)
	}

	// Split sessions need their own agent name while the previous session's
	// agent may still be alive: names are unique among live agents.
	sessionCount := 0
	if count := run.Metadata["session_count"]; count != "" {
		sessionCount, _ = strconv.Atoi(count)
	}
	sessionCount++
	run.Metadata["session_count"] = strconv.Itoa(sessionCount)
	agentName := agentNameFor(run.ID)
	if sessionCount > 1 {
		digits := strings.ReplaceAll(run.ID, "-", "")
		if len(digits) > 20 {
			digits = digits[:20]
		}
		agentName = "collie-" + digits + fmt.Sprintf("-s%d", sessionCount)
	}

	env, err := e.workerEnv(run, runDir, "")
	if err != nil {
		return sessionInfo{}, err
	}
	workspace, paneID, err := e.runPane(ctx, run, runDir, definition.ID, env)
	if err != nil {
		return sessionInfo{}, err
	}

	if err := e.startAgent(ctx, run, agentName, paneID, launchArgs); err != nil {
		return sessionInfo{}, fmt.Errorf("start agent %q: %w", agentName, err)
	}

	// The identifiers survive restarts, so a crashed run can always be
	// attached to; prompts are never replayed. The session settings ride
	// along, so a later step with different settings knows to split.
	run.Metadata["executor"] = "herdr"
	run.Metadata["workspace_id"] = workspace.ID
	run.Metadata["agent_name"] = agentName
	run.Metadata["pane_id"] = paneID
	run.Metadata["session_model"] = model
	run.Metadata["session_thinking"] = thinking
	run.Metadata["session_count"] = strconv.Itoa(sessionCount)
	if err := e.repos.SaveTaskRun(ctx, run, domain.Event{
		ID:        fmt.Sprintf("session-%s-%d", run.ID, sessionCount),
		TaskRunID: run.ID,
		Type:      "execution_started",
		Data:      []byte(`{}`),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return sessionInfo{}, fmt.Errorf("persist session identifiers: %w", err)
	}
	return sessionInfo{agentName: agentName, paneID: paneID}, nil
}

func (e Executor) executeStep(ctx context.Context, run domain.TaskRun, runDir string, definition domain.WorkflowStep) (*app.StepOutcome, *app.NeedsUser, error) {
	if definition.Type == domain.StepTypeCommand {
		return e.executeCommandStep(ctx, run, definition)
	}

	session, err := e.session(ctx, run, runDir, definition)
	if err != nil {
		return nil, nil, err
	}

	rendered, err := domain.RenderPrompt(definition.Prompt, e.promptContext(run))
	if err != nil {
		return nil, nil, fmt.Errorf("render prompt for step %q: %w", definition.ID, err)
	}
	state, err := e.interact(ctx, session, rendered)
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

	// The agent's own words are the outcome: no marker, no file, no extra
	// contract for guardrailed harnesses to trip over. Judging success or
	// failure from the work is the coordinator's job (and the user's, when
	// watching a direct run); a settled turn here means the step concluded.
	transcript, err := e.client.Read(ctx, session.agentName, 60)
	if err != nil {
		return nil, nil, fmt.Errorf("read transcript of step %q: %w", definition.ID, err)
	}
	summary := TranscriptSummary(transcript)
	if summary == "" {
		return nil, &app.NeedsUser{
				Reason:    fmt.Sprintf("step %q ended with state %q but the transcript is empty", definition.ID, state),
				AgentName: session.agentName,
				Door:      "result",
			},
			nil
	}
	if err := app.WriteResultArtifact(e.artifactsDir, run.ID, definition.ID, "succeeded", summary); err != nil {
		return nil, nil, fmt.Errorf("record result of step %q: %w", definition.ID, err)
	}
	delete(run.Metadata, "agent_name")
	delete(run.Metadata, "pane_id")
	if e.projects.CloseTabsFor(run.Project) && session.paneID != "" {
		_ = e.client.ClosePane(ctx, session.paneID)
	}

	return &app.StepOutcome{
		StepID:  definition.ID,
		Summary: summary,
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

// stepSettings resolves a step's harness settings: the step's own values,
// with the configured default model and thinking level as fallbacks.
func (e Executor) stepSettings(run domain.TaskRun, definition domain.WorkflowStep) (string, string) {
	cfg := e.configForRun(run.ID)
	model := definition.Model
	if model == "" {
		model = cfg.Defaults.Model
	}
	thinking := definition.Thinking
	if thinking == "" {
		thinking = cfg.Defaults.Thinking
	}
	return model, thinking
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

// runTitle resolves the human-readable title for a run's tabs: the explicit or
// coordinator-refined task title first, then the deterministic derivation from
// the task input, and finally the run ID.
func runTitle(run domain.TaskRun) string {
	if title := strings.TrimSpace(run.Task.Title); title != "" {
		return title
	}
	if title := strings.TrimSpace(domain.DeriveTaskTitle(run.Task.Input)); title != "" {
		return title
	}
	return run.ID
}

// runWorkspaceLabel is the Herdr label of one run: the dog and the run's
// human-readable title. Triage may refine the title; the coordinator service
// renames the workspace when it does.
func runWorkspaceLabel(run domain.TaskRun) string {
	return "🐶 " + runTitle(run)
}

// commandTimeout bounds one command step. A hung command must not hold a
// capacity slot forever; the constant is deliberate until a real need for
// configuration appears.
const commandTimeout = 15 * time.Minute

// executeCommandStep runs a command step in a fresh shell tab of the run's
// workspace: visible in the terminal, exit code decides, output is the
// summary. No agent, no judgment.
func (e Executor) executeCommandStep(ctx context.Context, run domain.TaskRun, definition domain.WorkflowStep) (*app.StepOutcome, *app.NeedsUser, error) {
	exitCode, summary, err := e.RunStepCommand(ctx, run, definition)
	if err != nil {
		return nil, nil, err
	}

	status := "succeeded"
	if exitCode != 0 {
		status = "failed"
	}
	if err := app.WriteResultArtifact(e.artifactsDir, run.ID, definition.ID, status, summary); err != nil {
		return nil, nil, fmt.Errorf("record result of step %q: %w", definition.ID, err)
	}

	if exitCode != 0 {
		return nil, nil, fmt.Errorf("step %q failed (exit %d): %s", definition.ID, exitCode, summary)
	}
	return &app.StepOutcome{StepID: definition.ID, Summary: summary}, nil, nil
}

// RunStepCommand runs one command step in a fresh shell tab: the workspace
// and tab are created, the (templated) command is submitted with the exit
// sentinel, and the wait yields the exit code plus the visible output.
func (e Executor) RunStepCommand(ctx context.Context, run domain.TaskRun, definition domain.WorkflowStep) (int, string, error) {
	rendered, err := domain.RenderPrompt(definition.Run, e.promptContext(run))
	if err != nil {
		return 0, "", fmt.Errorf("render command for step %q: %w", definition.ID, err)
	}

	runDir := e.stepRunDir(run)
	env, err := e.workerEnv(run, runDir, definition.ID)
	if err != nil {
		return 0, "", err
	}
	_, paneID, err := e.runPane(ctx, run, runDir, definition.ID, env)
	if err != nil {
		return 0, "", err
	}

	commandTimeoutCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	// Trim before concatenating: the submitted text travels as a bracketed
	// paste, and a trailing newline would push the sentinel onto its own
	// line, where a leading `;` is a syntax error that eats the whole
	// buffer and leaves the wait waiting forever.
	command := strings.TrimSpace(rendered)
	if script := env["COLLIE_STEP_SCRIPT"]; script != "" {
		// The step script launches command steps too, so they run wherever
		// the project's agent sessions run.
		command = shellQuote(script) + " /bin/bash -c " + shellQuote(command)
	}
	submission := command + "; printf '\nCOLLIE-EXIT:%s\n' \"$?\""
	if err := e.client.RunPaneCommand(commandTimeoutCtx, paneID, submission); err != nil {
		return 0, "", fmt.Errorf("submit command for step %q: %w", definition.ID, err)
	}
	exitCode, output, err := e.client.PaneExit(commandTimeoutCtx, paneID, commandTimeout)
	if err != nil {
		return 0, "", fmt.Errorf("await command for step %q: %w", definition.ID, err)
	}

	summary := CommandSummary(output, exitCode)
	if summary == "" {
		summary = fmt.Sprintf("command exited %d with no output", exitCode)
	}
	if exitCode == 0 && e.projects.CloseTabsFor(run.Project) {
		_ = e.client.ClosePane(ctx, paneID)
	}
	return exitCode, summary, nil
}

// shellQuote wraps s in single quotes so a POSIX shell reads it as one word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// TranscriptSummary extracts the agent's final message from the terminal
// transcript: the readable text above the trailing shell prompt. Identity is
// not a concern — the transcript is read from the exact session the executor
// spawned for this step.
func TranscriptSummary(transcript string) string {
	out := strings.Join(summaryLines(transcript), "\n")
	if len(out) > summaryMaxBytes {
		out = out[len(out)-summaryMaxBytes:]
	}
	return out
}

const (
	// summaryMaxBytes bounds a step summary: the verdict fits, the event stays readable.
	summaryMaxBytes = 800
	// commandTailLines is how many trailing output lines a command summary keeps.
	commandTailLines = 12
)

// CommandSummary builds a command step's summary from its visible output. A
// failed command also keeps the earlier lines that name what broke (a test
// log's FAIL lines): a plain tail would cut the failing package off the log.
func CommandSummary(output string, exitCode int) string {
	lines := summaryLines(output)
	if len(lines) == 0 {
		return ""
	}
	start := len(lines) - commandTailLines
	if start < 0 {
		start = 0
	}
	tail := strings.Join(lines[start:], "\n")
	if len(tail) > summaryMaxBytes {
		tail = tail[len(tail)-summaryMaxBytes:]
	}
	if exitCode == 0 {
		return tail
	}
	var signals []string
	for _, line := range lines[:start] {
		if strings.Contains(line, "FAIL") || strings.HasPrefix(strings.TrimSpace(line), "panic:") {
			signals = append(signals, line)
		}
	}
	if len(signals) == 0 {
		return tail
	}
	prefix := strings.Join(signals, "\n")
	if len(prefix) > summaryMaxBytes {
		prefix = prefix[len(prefix)-summaryMaxBytes:]
	}
	return prefix + "\n" + tail
}

// summaryLines drops blank lines and trailing whitespace from a transcript.
func summaryLines(transcript string) []string {
	var text []string
	for _, line := range strings.Split(strings.TrimSpace(transcript), "\n") {
		trimmed := strings.TrimRight(line, " \t")
		if strings.TrimSpace(trimmed) == "" {
			continue
		}
		text = append(text, trimmed)
	}
	return text
}

type sessionInfo struct {
	agentName string
	paneID    string
	reused    bool
	// model and thinking are the settings this session was launched with;
	// empty strings mean the harness defaults.
	model    string
	thinking string
}

// coordinatorBriefing assembles one coordinator message: the protocol with
// concrete commands, the run facts injected directly (nothing to fetch, no
// environment to trust), and the persona last. Replacements and reused
// sessions get the handoff note, because their memory is the event history,
// not their own.
func (e Executor) coordinatorBriefing(ctx context.Context, run domain.TaskRun, persona string, handoff bool) string {
	protocol := prompts.CoordinatorProtocol(e.binaryPath, run.ID)
	facts, err := e.briefingFacts(ctx, run)
	if err != nil {
		// A prompt without facts is worse than a failed run start: surface it.
		return protocol + "\n## Handoff\n\nYour predecessor ended before the run settled." +
			" Read the event history and continue exactly where the history says.\n\n" + persona
	}
	text := protocol + "\n## Run facts\n\n" + facts + "\n" + persona
	if handoff {
		text += "\n## Handoff\n\nYour predecessor ended before the run settled." +
			" The run facts above already include the event history:" +
			" continue exactly where it says."
	}
	return text
}

// briefingFacts renders the run's situation as readable text for the prompt.
func (e Executor) briefingFacts(ctx context.Context, run domain.TaskRun) (string, error) {
	briefing, err := app.BuildBriefing(ctx, e.repos, e.workflows, e.configForRun(run.ID), run.ID)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Task: %s\n", briefing.TaskInput)
	fmt.Fprintf(&text, "Project: %s (%s)\n", briefing.Project, briefing.ProjectPath)
	if briefing.Workflow != "" {
		fmt.Fprintf(&text, "Workflow: %s (already selected)\n", briefing.Workflow)
	} else {
		text.WriteString("Workflow: none selected yet — you choose it now from the catalog below.\n")
	}
	if len(briefing.Workflows) > 0 {
		text.WriteString("Workflow catalog:\n")
		for _, workflow := range briefing.Workflows {
			fmt.Fprintf(&text, "- %s: %s\n", workflow.ID, workflow.Description)
		}
	}
	text.WriteString("Steps:\n")
	for _, step := range briefing.Steps {
		fmt.Fprintf(&text, "- %s [%s, attempts %d/%d]", step.ID, step.Status, step.Attempts, step.MaxAttempts)
		if step.Summary != "" {
			fmt.Fprintf(&text, " — %s", step.Summary)
		}
		if step.Error != "" {
			fmt.Fprintf(&text, " (error: %s)", step.Error)
		}
		text.WriteString("\n")
		if step.Prompt != "" {
			fmt.Fprintf(&text, "  intent: %s\n", step.Prompt)
		}
	}
	if len(briefing.Events) > 0 {
		text.WriteString("Event history (most recent last):\n")
		for _, event := range briefing.Events {
			data := strings.ReplaceAll(string(event.Data), "\n", " ")
			if len(data) > 200 {
				data = data[:200] + "…"
			}
			fmt.Fprintf(&text, "- %s %s\n", event.Type, data)
		}
	}
	return text.String(), nil
}

// coordinatorFor resolves the persona and replacement budget of a run's
// coordinator: the referenced registry entry, or Collie's built-in default.
func (e Executor) coordinatorFor(run domain.TaskRun) (string, int, error) {
	cfg := e.configForRun(run.ID)
	project, ok := cfg.Projects[run.Project]
	if !ok {
		return "", 0, fmt.Errorf("%w: %q", app.ErrProjectNotFound, run.Project)
	}
	if project.Coordinator == "" {
		return app.DefaultCoordinatorPersona, cfg.Defaults.Coordinator.MaxDeaths, nil
	}
	coordinator, ok := cfg.Coordinators[project.Coordinator]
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

// stepAgentName derives the Herdr agent name for one step's worker; rewound
// attempts get an attempt suffix so live previous worker tabs never collide.
func stepAgentName(runID, stepID string, attempts int) string {
	digits := strings.ReplaceAll(runID, "-", "")
	if len(digits) > 20 {
		digits = digits[:20]
	}
	attemptSuffix := ""
	if attempts > 0 {
		attemptSuffix = fmt.Sprintf("-a%d", attempts)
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
	for len(suffix) > 0 && len("collie-"+digits+"-"+suffix+attemptSuffix) > 32 {
		suffix = suffix[:len(suffix)-1]
	}
	for len(digits) > 0 && len("collie-"+digits+"-"+suffix+attemptSuffix) > 32 {
		digits = digits[:len(digits)-1]
	}
	return "collie-" + digits + "-" + suffix + attemptSuffix
}

func stepAttemptsFor(run domain.TaskRun, stepID string) int {
	for _, step := range run.Steps {
		if step.StepID == stepID {
			return step.Attempts
		}
	}
	return 0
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
		state, err := e.client.Prompt(ctx, session.agentName, e.coordinatorBriefing(ctx, run, persona, session.reused || deaths > 0), "done", "idle", "blocked", "unknown")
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

// ensureCoordinatorPane places the coordinator in the run workspace's first
// tab when that tab is free, and only opens a tab otherwise. The first tab is
// the coordinator's desk: always visible, never lost among tabs.
func (e Executor) ensureCoordinatorPane(ctx context.Context, run domain.TaskRun, runDir string) (Workspace, string, error) {
	env, err := e.coordinatorEnv(run, runDir)
	if err != nil {
		return Workspace{}, "", err
	}
	workspace, created, err := e.runWorkspace(ctx, run)
	if err != nil {
		return Workspace{}, "", fmt.Errorf("find the workspace of run %q: %w", run.ID, err)
	}
	if env["COLLIE_STEP_SCRIPT"] == "" {
		if created && workspace.RootTab != "" {
			if err := e.client.RenameTab(ctx, workspace.RootTab, "coordinator"); err != nil {
				return Workspace{}, "", fmt.Errorf("rename the coordinator tab: %w", err)
			}
			return workspace, workspace.RootPane, nil
		}
		if workspace.RootPane != "" && e.client.PaneAvailable(ctx, workspace.RootPane) {
			return workspace, workspace.RootPane, nil
		}
	}
	paneID, err := e.client.CreateTab(ctx, workspace.ID, runDir, "coordinator", env)
	if err != nil {
		return Workspace{}, "", fmt.Errorf("create coordinator tab for run %q: %w", run.ID, err)
	}
	if env["COLLIE_STEP_SCRIPT"] != "" && created && workspace.RootTab != "" {
		_ = e.client.CloseTab(ctx, workspace.RootTab)
	}
	return workspace, paneID, nil
}

// runWorkspace resolves the run's Herdr workspace: a worktree workspace
// nested under the project's workspace, or a plain workspace at the project
// path when the run has no worktree. created reports a fresh workspace, whose
// first tab still carries Herdr's default label.
func (e Executor) runWorkspace(ctx context.Context, run domain.TaskRun) (Workspace, bool, error) {
	label := runWorkspaceLabel(run)
	if run.BaseCommit == "" {
		return e.client.FindOrCreateWorkspace(ctx, label, e.stepRunDir(run))
	}
	source, err := e.projectWorkspace(ctx, run)
	if err != nil {
		return Workspace{}, false, err
	}
	workspace, alreadyOpen, err := e.client.OpenWorktree(ctx, source, e.stepRunDir(run), label)
	return workspace, !alreadyOpen, err
}

// projectWorkspace finds the workspace that owns the project checkout,
// creating one labelled with the project key when none has it open. Herdr
// renders every run worktree under it as a tree.
func (e Executor) projectWorkspace(ctx context.Context, run domain.TaskRun) (string, error) {
	project, ok := e.configForRun(run.ID).Projects[run.Project]
	if !ok {
		return "", fmt.Errorf("%w: %q", app.ErrProjectNotFound, run.Project)
	}
	id, err := e.client.WorktreeSource(ctx, project.Path)
	if err != nil {
		return "", fmt.Errorf("find the workspace of project %q: %w", run.Project, err)
	}
	if id != "" {
		return id, nil
	}
	workspace, err := e.client.CreateWorkspace(ctx, run.Project, project.Path)
	if err != nil {
		return "", fmt.Errorf("create the workspace of project %q: %w", run.Project, err)
	}
	return workspace.ID, nil
}

// runPane returns the pane for one of the run's sessions. The first tab of a
// fresh run workspace becomes the session's tab (renamed to the session
// label); every later session opens its own tab.
func (e Executor) runPane(ctx context.Context, run domain.TaskRun, cwd, label string, env map[string]string) (Workspace, string, error) {
	workspace, created, err := e.runWorkspace(ctx, run)
	if err != nil {
		return Workspace{}, "", fmt.Errorf("find the workspace of run %q: %w", run.ID, err)
	}
	if env["COLLIE_STEP_SCRIPT"] == "" && created && workspace.RootTab != "" {
		if err := e.client.RenameTab(ctx, workspace.RootTab, label); err != nil {
			return Workspace{}, "", fmt.Errorf("rename the first tab of run %q: %w", run.ID, err)
		}
		return workspace, workspace.RootPane, nil
	}
	paneID, err := e.client.CreateTab(ctx, workspace.ID, cwd, label, env)
	if err != nil {
		return Workspace{}, "", fmt.Errorf("create the tab of run %q: %w", run.ID, err)
	}
	if env["COLLIE_STEP_SCRIPT"] != "" && created && workspace.RootTab != "" {
		_ = e.client.CloseTab(ctx, workspace.RootTab)
	}
	return workspace, paneID, nil
}

// RenameRunWorkspace keeps a run's workspace label in step with the title the
// coordinator refined during triage. Naming is display-only: the caller may
// ignore the error, and the run's state never depends on it.
func (e Executor) RenameRunWorkspace(ctx context.Context, run domain.TaskRun) error {
	workspaceID := run.Metadata["workspace_id"]
	if workspaceID == "" {
		return nil
	}
	return e.client.RenameWorkspace(ctx, workspaceID, runWorkspaceLabel(run))
}

// CloseRunWorkspace closes the run's Herdr workspace when a settled run is
// deleted, tolerating runs without a recorded workspace or workspaces that
// have already been closed.
func (e Executor) CloseRunWorkspace(ctx context.Context, run domain.TaskRun) error {
	workspaceID := run.Metadata["workspace_id"]
	if workspaceID == "" {
		return nil
	}
	return e.client.CloseWorkspace(ctx, workspaceID)
}

// coordinatorEnv is the environment every coordinator session needs.
func (e Executor) coordinatorEnv(run domain.TaskRun, runDir string) (map[string]string, error) {
	env := map[string]string{
		"COLLIE_RUN_ID": run.ID,
		"COLLIE_SOCKET": e.socket,
		"COLLIE_BIN":    e.binaryPath,
	}
	return e.withStepScriptEnv(run, runDir, "coordinator", "", env)
}

func (e Executor) workerEnv(run domain.TaskRun, runDir, stepID string) (map[string]string, error) {
	env := map[string]string{
		"COLLIE_RUN_ID": run.ID,
	}
	if stepID != "" {
		env["COLLIE_STEP_ID"] = stepID
	}
	return e.withStepScriptEnv(run, runDir, "worker", stepID, env)
}

func (e Executor) withStepScriptEnv(run domain.TaskRun, runDir, role, stepID string, env map[string]string) (map[string]string, error) {
	project, ok := e.configForRun(run.ID).Projects[run.Project]
	if !ok || project.StepScript == "" {
		return env, nil
	}
	env["COLLIE_ROLE"] = role
	env["COLLIE_PROJECT"] = run.Project
	env["COLLIE_PROJECT_PATH"] = project.Path
	env["COLLIE_RUN_DIR"] = runDir
	env["COLLIE_STEP_SCRIPT"] = project.StepScript
	if stepID != "" {
		env["COLLIE_STEP_ID"] = stepID
	}
	return env, nil
}

// startAgent installs pi in the pane. With a step script, pi is launched
// through the script; otherwise Herdr starts it directly.
func (e Executor) startAgent(ctx context.Context, run domain.TaskRun, name, paneID string, launchArgs []string) error {
	if project, ok := e.configForRun(run.ID).Projects[run.Project]; ok && project.StepScript != "" {
		return e.client.StartAgentThrough(ctx, name, paneID, project.StepScript, launchArgs, agentStartTimeout)
	}
	return e.client.StartAgent(ctx, name, paneID, launchArgs)
}

// agentStartTimeout bounds how long a step script may take to bring pi up.
const agentStartTimeout = 60 * time.Second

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
	launchArgs, err := e.coordinatorLaunchArgs(run)
	if err != nil {
		return sessionInfo{}, err
	}
	if err := e.startAgent(ctx, run, agentName, paneID, launchArgs); err != nil {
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
	launchArgs, err := e.coordinatorLaunchArgs(run)
	if err != nil {
		return sessionInfo{}, err
	}
	if err := e.startAgent(ctx, run, agentName, paneID, launchArgs); err != nil {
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

// coordinatorLaunchArgs resolves the referenced coordinator's harness
// settings; the built-in persona runs on the configured defaults.
func (e Executor) coordinatorLaunchArgs(run domain.TaskRun) ([]string, error) {
	cfg := e.configForRun(run.ID)
	model, thinking := cfg.Defaults.Coordinator.Model, cfg.Defaults.Coordinator.Thinking
	if project, ok := cfg.Projects[run.Project]; ok && project.Coordinator != "" {
		if coordinator, ok := cfg.Coordinators[project.Coordinator]; ok {
			model = coordinator.Model
			if coordinator.Thinking != "" {
				thinking = coordinator.Thinking
			}
		}
	}
	if thinking == "" {
		thinking = cfg.Defaults.Thinking
	}
	return HarnessLaunchArgs("pi", model, thinking)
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
	definition := e.stepDefinition(run, stepID)
	model, thinking := e.stepSettings(run, definition)
	launchArgs, err := HarnessLaunchArgs("pi", model, thinking)
	if err != nil {
		return app.StepSession{}, fmt.Errorf("resolve launch settings for step %q: %w", stepID, err)
	}

	runDir := e.stepRunDir(run)
	env, err := e.workerEnv(run, runDir, stepID)
	if err != nil {
		return app.StepSession{}, err
	}
	workspace, paneID, err := e.runPane(ctx, run, runDir, stepID, env)
	if err != nil {
		return app.StepSession{}, err
	}
	agentName := stepAgentName(run.ID, stepID, stepAttemptsFor(run, stepID))
	if err := e.startAgent(ctx, run, agentName, paneID, launchArgs); err != nil {
		return app.StepSession{}, fmt.Errorf("start agent %q: %w", agentName, err)
	}
	return app.StepSession{AgentName: agentName, WorkspaceID: workspace.ID, PaneID: paneID}, nil
}

// CloseStepTab closes the execution tab of a step once it succeeds, when
// configured for the project's coordinator.
func (e Executor) CloseStepTab(ctx context.Context, run domain.TaskRun, stepID string) error {
	if !e.projects.CloseTabsFor(run.Project) {
		return nil
	}
	paneID := run.Metadata["pane_id."+stepID]
	if paneID == "" {
		return nil
	}
	return e.client.ClosePane(ctx, paneID)
}

// stepRunDir resolves the directory the step's agent works in: the run's
// worktree when one exists, the project path otherwise.
func (e Executor) stepRunDir(run domain.TaskRun) string {
	if run.BaseCommit != "" {
		return filepath.Join(e.worktreesDir(), run.ID)
	}
	if project, ok := e.configForRun(run.ID).Projects[run.Project]; ok {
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
