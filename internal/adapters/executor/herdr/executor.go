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

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
	"github.com/kasappeal/lassie/internal/prompts"
)

var _ app.RunExecutor = Executor{}
var _ app.StepAgentSpawner = Executor{}
var _ app.AgentMessenger = Executor{}
var _ app.StepWatcher = Executor{}
var _ app.StepOutputReader = Executor{}
var _ app.StepCommandRunner = Executor{}
var _ app.RunWorkspaceNamer = Executor{}
var _ app.RunWorkspaceCloser = Executor{}
var _ app.StepTabCloser = Executor{}

// Executor runs task runs through pi sessions inside Herdr tabs. Every run
// spawns a coordinator session and supervises it while the coordinator drives
// through Lassie's API.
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

// Execute always coordinates the run: it spawns or reuses the run's
// coordinator session and supervises it. Infrastructure failures return an
// error (the run fails); agent-level ambiguity returns NeedsUser (the run
// waits for its user). Prompts are never sent twice: an existing session is
// only observed.
func (e Executor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	if run.Metadata == nil {
		run.Metadata = map[string]string{}
	}
	return e.coordinateRun(ctx, run, runDir)
}

func (e Executor) stepDefinition(run domain.TaskRun, stepID string) domain.WorkflowStep {
	for _, definition := range run.Workflow.RunSteps() {
		if definition.ID == stepID {
			return definition
		}
	}
	return domain.WorkflowStep{ID: stepID}
}

// stepLaunch resolves a step's harness and launch arguments: the step's own
// values, with the configured default harness, model, and thinking level as
// fallbacks. The default harness params apply only to a step that names no
// harness and declares no params of its own.
func (e Executor) stepLaunch(run domain.TaskRun, definition domain.WorkflowStep) (string, []string, error) {
	cfg := e.configForRun(run.ID)
	harness := definition.Harness
	if harness == "" {
		harness = cfg.Defaults.Harness
	}
	model := definition.Model
	if model == "" {
		model = cfg.Defaults.Model
	}
	thinking := definition.Thinking
	if thinking == "" {
		thinking = cfg.Defaults.Thinking
	}
	harnessParams := definition.HarnessParams
	if definition.Harness == "" && harnessParams == nil {
		harnessParams = cfg.Defaults.HarnessParams
	}
	args, err := HarnessLaunchArgs(harness, model, thinking)
	if err != nil {
		return "", nil, err
	}
	return harness, append(args, harnessParams...), nil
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
	if script := env["LASSIE_STEP_SCRIPT"]; script != "" {
		// The step script launches command steps too, so they run wherever
		// the project's agent sessions run.
		command = shellQuote(script) + " /bin/bash -c " + shellQuote(command)
	}
	submission := command + "; printf '\nLASSIE-EXIT:%s\n' \"$?\""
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

// summaryLines drops blank lines and trailing whitespace from command output.
func summaryLines(output string) []string {
	var text []string
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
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
	reused    bool
}

// coordinatorBriefing assembles one coordinator message: the protocol with
// concrete commands, the run facts injected directly (nothing to fetch, no
// environment to trust), and the persona last. Replacements and reused
// sessions get the handoff note, because their memory is the event history,
// not their own.
func (e Executor) coordinatorBriefing(ctx context.Context, run domain.TaskRun, persona string, handoff bool) string {
	protocol := prompts.CoordinatorProtocol(run.ID)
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
		fmt.Fprintf(&text, "Workflow: %s — selected by the user at submission. It is fixed for this run:\n", briefing.Workflow)
		text.WriteString("do not call select-workflow (it is rejected). Drive the steps below in order.\n")
	} else {
		text.WriteString("Workflow: none selected yet — you choose it now from the catalog below.\n")
		if len(briefing.Workflows) > 0 {
			text.WriteString("Workflow catalog:\n")
			for _, workflow := range briefing.Workflows {
				fmt.Fprintf(&text, "- %s: %s\n", workflow.ID, workflow.Description)
			}
		}
	}
	text.WriteString("Steps:\n")
	group := ""
	for _, step := range briefing.Steps {
		// A parallel group's children are listed together under one header,
		// indented, so the coordinator sees which steps run side by side.
		indent := ""
		if step.Group != "" {
			if step.Group != group {
				fmt.Fprintf(&text, "- parallel group %s: start every step below before waiting on any; the group settles when all have settled\n", step.Group)
			}
			indent = "  "
		}
		group = step.Group
		fmt.Fprintf(&text, "%s- %s [%s, attempts %d/%d]", indent, step.ID, step.Status, step.Attempts, step.MaxAttempts)
		if step.Summary != "" {
			fmt.Fprintf(&text, " — %s", step.Summary)
		}
		if step.Error != "" {
			fmt.Fprintf(&text, " (error: %s)", step.Error)
		}
		text.WriteString("\n")
		if step.Prompt != "" {
			fmt.Fprintf(&text, "%s  intent: %s\n", indent, step.Prompt)
		}
	}
	if len(briefing.Artifacts) > 0 {
		text.WriteString("Artifacts (files kept by Lassie; read them at these paths, and pass the paths a worker needs in its briefing):\n")
		for _, artifact := range briefing.Artifacts {
			origin := "attached by the user to the task"
			switch artifact.Origin {
			case app.ArtifactOriginRun:
				origin = "added for the run"
			case app.ArtifactOriginStep:
				origin = fmt.Sprintf("added for step %s, attempt %d", artifact.Step, artifact.Attempt)
			}
			fmt.Fprintf(&text, "- %s (%s, %s, %d bytes): %s\n", artifact.Name, origin, artifact.ContentType, artifact.Size,
				filepath.Join(e.artifactsDir, run.ID, artifact.Path))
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
// coordinator: the referenced registry entry, or Lassie's built-in default.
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
		return "lassie-" + digits + fmt.Sprintf("-a%d", attempt)
	}
	return "lassie-" + digits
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
	for len(suffix) > 0 && len("lassie-"+digits+"-"+suffix+attemptSuffix) > 32 {
		suffix = suffix[:len(suffix)-1]
	}
	for len(digits) > 0 && len("lassie-"+digits+"-"+suffix+attemptSuffix) > 32 {
		digits = digits[:len(digits)-1]
	}
	return "lassie-" + digits + "-" + suffix + attemptSuffix
}

func stepAttemptsFor(run domain.TaskRun, stepID string) int {
	for _, step := range run.Steps {
		if step.StepID == stepID {
			return step.Attempts
		}
	}
	return 0
}

// coordinateRun spawns or reattaches to the run's coordinator and supervises
// it: the coordinator drives through Lassie's API while this goroutine watches
// its session. A persisted coordinator from before a restart is observed, not
// prompted again; a coordinator that dies or stops early is replaced, briefed
// from the event history, up to max_deaths, then the run waits for its user.
// There is no per-turn timer: a coordinator turn spans the whole run, and the
// state transitions themselves are the progress signal.
func (e Executor) coordinateRun(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	persona, maxDeaths, err := e.coordinatorFor(run)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}

	session, err := e.coordinatorSession(ctx, run, runDir)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}
	baseAttempt := coordinatorAttempt(run.ID, session.agentName)

	deaths := 0
	for {
		var state string
		if session.reused {
			state, err = e.observeCoordinator(ctx, session.agentName)
			session.reused = false
		} else {
			state, err = e.client.Prompt(ctx, session.agentName, e.coordinatorBriefing(ctx, run, persona, deaths > 0), "done", "idle", "blocked", "unknown")
		}
		if err != nil {
			deaths++
			if deaths > maxDeaths {
				return app.NeedsUserOutcome(
					fmt.Sprintf("coordinator ended %d times in a row; last error: %v", deaths, err),
					session.agentName, "manager"), nil
			}
			session, err = e.replaceCoordinator(ctx, run, baseAttempt+deaths)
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
		case domain.RunSucceeded, domain.RunFailed, domain.RunCancelled:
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
		session, err = e.replaceCoordinator(ctx, run, baseAttempt+deaths)
		if err != nil {
			return app.ExecutionOutcome{}, err
		}
	}
}

// observeCoordinator waits for the persisted coordinator's current turn to
// end without submitting another prompt; a restart must never brief a live
// coordinator twice.
func (e Executor) observeCoordinator(ctx context.Context, agentName string) (string, error) {
	return e.client.Wait(ctx, agentName, "done", "idle", "blocked", "unknown")
}

// coordinatorAttempt reads the replacement attempt suffix of a generated
// coordinator name, so replacements after a restart never reuse a live name
// or ledger event id.
func coordinatorAttempt(runID, agentName string) int {
	digits := strings.ReplaceAll(runID, "-", "")
	if len(digits) > 20 {
		digits = digits[:20]
	}
	prefix := "lassie-" + digits + "-a"
	if !strings.HasPrefix(agentName, prefix) {
		return 0
	}
	attempt, err := strconv.Atoi(strings.TrimPrefix(agentName, prefix))
	if err != nil || attempt < 1 {
		return 0
	}
	return attempt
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
	if env["LASSIE_STEP_SCRIPT"] == "" {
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
	if env["LASSIE_STEP_SCRIPT"] != "" && created && workspace.RootTab != "" {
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
	if env["LASSIE_STEP_SCRIPT"] == "" && created && workspace.RootTab != "" {
		if err := e.client.RenameTab(ctx, workspace.RootTab, label); err != nil {
			return Workspace{}, "", fmt.Errorf("rename the first tab of run %q: %w", run.ID, err)
		}
		return workspace, workspace.RootPane, nil
	}
	paneID, err := e.client.CreateTab(ctx, workspace.ID, cwd, label, env)
	if err != nil {
		return Workspace{}, "", fmt.Errorf("create the tab of run %q: %w", run.ID, err)
	}
	if env["LASSIE_STEP_SCRIPT"] != "" && created && workspace.RootTab != "" {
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
		"LASSIE_RUN_ID": run.ID,
		"LASSIE_SOCKET": e.socket,
		"LASSIE_BIN":    e.binaryPath,
	}
	return e.withStepScriptEnv(run, runDir, "coordinator", "", env)
}

func (e Executor) workerEnv(run domain.TaskRun, runDir, stepID string) (map[string]string, error) {
	env := map[string]string{
		"LASSIE_RUN_ID": run.ID,
	}
	if stepID != "" {
		env["LASSIE_STEP_ID"] = stepID
	}
	return e.withStepScriptEnv(run, runDir, "worker", stepID, env)
}

func (e Executor) withStepScriptEnv(run domain.TaskRun, runDir, role, stepID string, env map[string]string) (map[string]string, error) {
	project, ok := e.configForRun(run.ID).Projects[run.Project]
	if !ok || project.StepScript == "" {
		return env, nil
	}
	env["LASSIE_ROLE"] = role
	env["LASSIE_PROJECT"] = run.Project
	env["LASSIE_PROJECT_PATH"] = project.Path
	env["LASSIE_RUN_DIR"] = runDir
	env["LASSIE_STEP_SCRIPT"] = project.StepScript
	if stepID != "" {
		env["LASSIE_STEP_ID"] = stepID
	}
	return env, nil
}

// startAgent installs the harness in the pane. With a step script, the
// harness is launched through the script; otherwise Herdr starts it directly.
func (e Executor) startAgent(ctx context.Context, run domain.TaskRun, name, paneID, harness string, launchArgs []string) error {
	if project, ok := e.configForRun(run.ID).Projects[run.Project]; ok && project.StepScript != "" {
		return e.client.StartAgentThrough(ctx, name, paneID, project.StepScript, harness, launchArgs, agentStartTimeout)
	}
	return e.client.StartAgent(ctx, name, paneID, harness, launchArgs)
}

// agentStartTimeout bounds how long a step script may take to bring the
// harness up.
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
	harness, launchArgs, err := e.coordinatorLaunch(run)
	if err != nil {
		return sessionInfo{}, err
	}
	if err := e.startAgent(ctx, run, agentName, paneID, harness, launchArgs); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", agentName, err)
	}

	run.Metadata["executor"] = "herdr"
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
// recording the replacement in the ledger before anything is sent. attempt
// identifies the new coordinator session.
func (e Executor) replaceCoordinator(ctx context.Context, run domain.TaskRun, attempt int) (sessionInfo, error) {
	// The run value dates from execution start; the dead coordinator may have
	// selected a workflow and settled steps since. Work from the ledger's
	// current run so the replacement does not roll that progress back.
	current, err := e.repos.GetTaskRun(ctx, run.ID)
	if err != nil {
		return sessionInfo{}, fmt.Errorf("reload run %s: %w", run.ID, err)
	}
	run = current
	runDir := e.stepRunDir(run)

	workspace, paneID, err := e.ensureCoordinatorPane(ctx, run, runDir)
	if err != nil {
		return sessionInfo{}, err
	}
	agentName := coordinatorAgentName(run.ID, attempt)
	harness, launchArgs, err := e.coordinatorLaunch(run)
	if err != nil {
		return sessionInfo{}, err
	}
	if err := e.startAgent(ctx, run, agentName, paneID, harness, launchArgs); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", agentName, err)
	}

	run.Metadata["workspace_id"] = workspace.ID
	run.Metadata["agent_name"] = agentName
	payload, err := json.Marshal(CoordinatorReplacedEvent{Attempt: attempt, AgentName: agentName})
	if err != nil {
		return sessionInfo{}, fmt.Errorf("encode coordinator replaced event: %w", err)
	}
	if err := e.repos.SaveTaskRun(ctx, run, domain.Event{
		ID:        fmt.Sprintf("coordinator-replaced-%s-%d", run.ID, attempt),
		TaskRunID: run.ID,
		Type:      "coordinator_replaced",
		Data:      payload,
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return sessionInfo{}, fmt.Errorf("persist coordinator replacement: %w", err)
	}
	return sessionInfo{agentName: agentName}, nil
}

// coordinatorLaunch resolves the referenced coordinator's harness and launch
// arguments; the built-in persona runs on the configured defaults.
func (e Executor) coordinatorLaunch(run domain.TaskRun) (string, []string, error) {
	cfg := e.configForRun(run.ID)
	harness := cfg.Defaults.Coordinator.Harness
	model, thinking := cfg.Defaults.Coordinator.Model, cfg.Defaults.Coordinator.Thinking
	harnessParams := cfg.Defaults.Coordinator.HarnessParams
	if project, ok := cfg.Projects[run.Project]; ok && project.Coordinator != "" {
		if coordinator, ok := cfg.Coordinators[project.Coordinator]; ok {
			harness = coordinator.Harness
			model = coordinator.Model
			harnessParams = coordinator.HarnessParams
			if coordinator.Thinking != "" {
				thinking = coordinator.Thinking
			}
		}
	}
	if thinking == "" {
		thinking = cfg.Defaults.Thinking
	}
	args, err := HarnessLaunchArgs(harness, model, thinking)
	if err != nil {
		return "", nil, err
	}
	return harness, append(args, harnessParams...), nil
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
	harness, launchArgs, err := e.stepLaunch(run, definition)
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
	if err := e.startAgent(ctx, run, agentName, paneID, harness, launchArgs); err != nil {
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

// stepOutputLines bounds how much of a worker's screen StepOutput returns:
// enough for a final answer, not the whole session.
const stepOutputLines = 200

// StepOutput reads the end of the step agent's screen: its final answer as
// the terminal shows it (screen text, so a long answer may be cut).
func (e Executor) StepOutput(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	agentName := run.Metadata["agent_name."+stepID]
	if agentName == "" {
		return "", fmt.Errorf("step %q has no agent session", stepID)
	}
	output, err := e.client.Read(ctx, agentName, stepOutputLines)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(output, " \n"), nil
}

// WaitStep waits until the step's agent settles and reports its state.
func (e Executor) WaitStep(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	agentName := run.Metadata["agent_name."+stepID]
	if agentName == "" {
		return "", fmt.Errorf("step %q has no agent session", stepID)
	}
	return e.client.Wait(ctx, agentName, "done", "idle", "blocked", "unknown")
}
