package orca

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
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

// Executor runs task runs through terminal sessions inside Orca. Every run
// spawns a coordinator terminal, types its briefing into it, and supervises
// it while the coordinator drives through Lassie's API.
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
// coordinator terminal and supervises it. Infrastructure failures return an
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

// stepSettings resolves a step's harness settings: the step's own values,
// with the configured default model and thinking level as fallbacks. The
// default harness params apply only to a step that names no harness and
// declares no params of its own.
func (e Executor) stepSettings(run domain.TaskRun, definition domain.WorkflowStep) (string, string, []string) {
	cfg := e.configForRun(run.ID)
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
	return model, thinking, harnessParams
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

// commandTimeout bounds one command step. A hung command must not hold a
// capacity slot forever; the constant is deliberate until a real need for
// configuration appears.
const commandTimeout = 15 * time.Minute

// agentStartTimeout bounds how long the typed launch command may take to
// bring pi up.
const agentStartTimeout = 60 * time.Second

// waitChunk bounds one Orca terminal wait; the executor loops until the
// terminal settles or the caller's deadline ends.
const waitChunk = 60 * time.Second

var exitSentinel = regexp.MustCompile(`LASSIE-EXIT:(\d+)`)

// RunStepCommand runs one command step in a fresh terminal: the Orca
// workspace is resolved and a terminal created, the (templated) command is typed with
// the exit sentinel, and the chunked wait reads the stream until the sentinel
// appears.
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
	if _, err := e.runWorkspace(ctx, run, runDir); err != nil {
		return 0, "", err
	}
	handle, err := e.client.CreateTerminal(ctx, runDir, definition.ID)
	if err != nil {
		return 0, "", fmt.Errorf("create command terminal for step %q: %w", definition.ID, err)
	}

	commandTimeoutCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	command := strings.TrimSpace(rendered)
	if script := env["LASSIE_STEP_SCRIPT"]; script != "" {
		// The step script launches command steps too, so they run wherever
		// the project's agent sessions run.
		command = shellQuote(script) + " /bin/bash -c " + shellQuote(command)
	} else {
		command = "/bin/bash -c " + shellQuote(command)
	}
	submission := envPrefixes(env) + command + "; printf '\nLASSIE-EXIT:%s\n' \"$?\""
	if err := e.client.SendTerminal(commandTimeoutCtx, handle, submission); err != nil {
		return 0, "", fmt.Errorf("submit command for step %q: %w", definition.ID, err)
	}
	exitCode, output, err := e.awaitCommand(commandTimeoutCtx, handle)
	if err != nil {
		return 0, "", fmt.Errorf("await command for step %q: %w", definition.ID, err)
	}

	summary := CommandSummary(output, exitCode)
	if summary == "" {
		summary = fmt.Sprintf("command exited %d with no output", exitCode)
	}
	if exitCode == 0 && e.projects.CloseTabsFor(run.Project) {
		_ = e.client.CloseTerminal(ctx, handle)
	}
	return exitCode, summary, nil
}

func (e Executor) awaitCommand(ctx context.Context, handle string) (int, string, error) {
	cursor := ""
	var output strings.Builder
	for {
		if err := ctx.Err(); err != nil {
			return 0, "", err
		}
		wait, err := e.client.WaitIdle(ctx, handle, waitChunk)
		if err != nil {
			if ctx.Err() != nil {
				return 0, "", ctx.Err()
			}
			return 0, "", err
		}
		text, nextCursor, err := e.readNewOutput(ctx, handle, cursor)
		if err != nil {
			if ctx.Err() != nil {
				return 0, "", ctx.Err()
			}
			return 0, "", err
		}
		cursor = nextCursor
		appendOutput(&output, text)
		if code, ok := parseExitSentinel(output.String()); ok {
			return code, stripSentinel(output.String()), nil
		}
		if wait.Status == "exited" {
			return 0, "", fmt.Errorf("terminal %q exited before the command sentinel", handle)
		}
	}
}

func (e Executor) readNewOutput(ctx context.Context, handle, cursor string) (string, string, error) {
	var text strings.Builder
	current := cursor
	for pages := 0; pages < 100; pages++ {
		page, err := e.client.ReadStream(ctx, handle, current)
		if err != nil {
			return "", current, err
		}
		appendOutput(&text, page.Text)
		next := page.NextCursor
		if next == "" {
			next = page.LatestCursor
		}
		previous := current
		if next != "" {
			current = next
		}
		if !page.Limited || next == "" || next == previous || (page.LatestCursor != "" && next == page.LatestCursor) {
			break
		}
	}
	return text.String(), current, nil
}

func appendOutput(builder *strings.Builder, text string) {
	if text == "" {
		return
	}
	if builder.Len() > 0 && !strings.HasSuffix(builder.String(), "\n") {
		builder.WriteString("\n")
	}
	builder.WriteString(text)
}

// parseExitSentinel trusts a sentinel only as the last non-empty line of the
// accumulated output, so echoed or mid-stream text cannot end a command early
// or spoof its exit code.
func parseExitSentinel(output string) (int, bool) {
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		return sentinelCode(lines[i])
	}
	return 0, false
}

func sentinelCode(line string) (int, bool) {
	trimmed := strings.TrimSpace(line)
	match := exitSentinel.FindStringSubmatch(trimmed)
	if match == nil || match[0] != trimmed {
		return 0, false
	}
	code, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	return code, true
}

func stripSentinel(output string) string {
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) == "" {
			continue
		}
		if _, ok := sentinelCode(lines[i]); ok {
			lines = append(lines[:i], lines[i+1:]...)
		}
		break
	}
	return strings.Join(lines, "\n")
}

// shellQuote wraps s in single quotes so a POSIX shell reads it as one word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func envPrefixes(env map[string]string) string {
	if len(env) == 0 {
		return ""
	}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, key+"="+shellQuote(env[key]))
	}
	return strings.Join(parts, " ") + " "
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

// coordinateRun spawns the run's coordinator terminal and supervises it: the
// coordinator drives through Lassie's API while this goroutine watches its
// terminal. Orca exposes no blocked state for a terminal agent, so a
// coordinator that asks for input settles without progress and flows through
// the handoff path. Past the budget the run waits for its user.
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
		briefing := e.coordinatorBriefing(ctx, run, persona, session.reused || deaths > 0)
		_, err := e.promptCoordinator(ctx, session.agentName, briefing)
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

func (e Executor) promptCoordinator(ctx context.Context, handle, text string) (string, error) {
	if err := e.client.SendTerminal(ctx, handle, text); err != nil {
		return "", err
	}
	return e.waitForSettle(ctx, handle)
}

// waitForSettle loops bounded Orca terminal waits until the terminal reaches
// tui-idle. An immediate idle is cross-checked once with a cursor read,
// because the terminal may have been idle before the prompt was typed. Orca
// has no blocked/asking state for a terminal agent, so it is never reported.
func (e Executor) waitForSettle(ctx context.Context, handle string) (string, error) {
	baseline, err := e.client.ReadStream(ctx, handle, "")
	if err != nil {
		if ctx.Err() != nil || isTerminalGone(err) {
			return "unknown", nil
		}
		return "", err
	}
	cursor := baseline.NextCursor
	if cursor == "" {
		cursor = baseline.LatestCursor
	}
	immediate := true
	for {
		if ctx.Err() != nil {
			return "unknown", nil
		}
		result, err := e.client.WaitIdle(ctx, handle, waitChunk)
		if err != nil {
			if ctx.Err() != nil || isTerminalGone(err) {
				return "unknown", nil
			}
			return "", err
		}
		if result.Status == "exited" || result.Status == "missing" {
			return "unknown", nil
		}
		if !result.Satisfied {
			immediate = false
			continue
		}
		if immediate {
			activity, err := e.client.ReadStream(ctx, handle, cursor)
			if err != nil {
				if ctx.Err() != nil || isTerminalGone(err) {
					return "unknown", nil
				}
				return "", err
			}
			immediate = false
			if activity.NextCursor != "" {
				cursor = activity.NextCursor
			}
			if activity.Text == "" {
				continue
			}
		}
		return "done", nil
	}
}

// ensureCoordinatorTerminal creates the coordinator terminal in the run's
// Orca workspace.
func (e Executor) ensureCoordinatorTerminal(ctx context.Context, run domain.TaskRun, runDir string) (Workspace, string, error) {
	workspace, err := e.runWorkspace(ctx, run, runDir)
	if err != nil {
		return Workspace{}, "", fmt.Errorf("find the workspace of run %q: %w", run.ID, err)
	}
	handle, err := e.client.CreateTerminal(ctx, runDir, "coordinator")
	if err != nil {
		return Workspace{}, "", fmt.Errorf("create coordinator terminal for run %q: %w", run.ID, err)
	}
	return workspace, handle, nil
}

// runWorkspace resolves the run's Orca workspace. The project is one Orca
// repo, registered on first use; a run's worktree is an external worktree of
// that repo, and a run without a worktree uses the project checkout itself.
// A run worktree Orca still names automatically is fresh: the repo is made
// to list external worktrees and the worktree gets the run's display name.
func (e Executor) runWorkspace(ctx context.Context, run domain.TaskRun, runDir string) (Workspace, error) {
	if runDir == "" {
		runDir = e.stepRunDir(run)
	}
	workspace, err := e.client.ShowWorkspace(ctx, runDir)
	if err != nil {
		project, ok := e.configForRun(run.ID).Projects[run.Project]
		if !ok {
			return Workspace{}, fmt.Errorf("%w: %q", app.ErrProjectNotFound, run.Project)
		}
		if _, err := e.client.AddRepo(ctx, project.Path); err != nil {
			return Workspace{}, fmt.Errorf("register project %q in Orca: %w", run.Project, err)
		}
		workspace, err = e.client.ShowWorkspace(ctx, runDir)
		if err != nil {
			return Workspace{}, fmt.Errorf("show the Orca workspace at %q: %w", runDir, err)
		}
	}
	if run.BaseCommit != "" && workspace.AutoNamed {
		// Best-effort: a hidden or unnamed worktree still works, it is just
		// harder to find in Orca.
		_ = e.client.ShowExternalWorktrees(ctx, workspace.RepoID)
		_ = e.client.SetWorkspaceName(ctx, runDir, runWorkspaceLabel(run))
	}
	return workspace, nil
}

// runTitle resolves the human-readable title of a run: the explicit or
// coordinator-refined task title, then the title derived from the task input,
// and finally the run ID.
func runTitle(run domain.TaskRun) string {
	if title := strings.TrimSpace(run.Task.Title); title != "" {
		return title
	}
	if title := strings.TrimSpace(domain.DeriveTaskTitle(run.Task.Input)); title != "" {
		return title
	}
	return run.ID
}

// runWorkspaceLabel is the Orca display name of one run: the dog and the
// run's human-readable title.
func runWorkspaceLabel(run domain.TaskRun) string {
	return "🐶 " + runTitle(run)
}

// RenameRunWorkspace sets the Orca display name of the run's worktree to the
// refined title. A run without a worktree has no workspace of its own: the
// project checkout keeps its name.
func (e Executor) RenameRunWorkspace(ctx context.Context, run domain.TaskRun) error {
	if run.BaseCommit == "" {
		return nil
	}
	return e.client.SetWorkspaceName(ctx, e.stepRunDir(run), runWorkspaceLabel(run))
}

// CloseRunWorkspace closes the terminals of a deleted run's worktree. The
// worktree itself is removed by Lassie's git adapter, and Orca drops it from
// the project when it is gone. A run without a worktree shares the project
// checkout, whose terminals are not the run's to close.
func (e Executor) CloseRunWorkspace(ctx context.Context, run domain.TaskRun) error {
	if run.Metadata["workspace_id"] == "" || run.BaseCommit == "" {
		return nil
	}
	if err := e.client.CloseWorktreeTerminals(ctx, e.stepRunDir(run)); err != nil && !isTerminalGone(err) {
		return err
	}
	return nil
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

// startAgent types the harness's launch command into a terminal, waits for
// Orca's readiness idle, and best-effort restores the pane title. With a step
// script, the harness launches through the script with its absolute host path
// so the terminal's shell PATH cannot bypass it.
func (e Executor) startAgent(ctx context.Context, run domain.TaskRun, handle, label, harness string, launchArgs []string, env map[string]string) error {
	if harness == "" {
		harness = domain.DefaultHarness
	}
	script := env["LASSIE_STEP_SCRIPT"]
	var words []string
	if script != "" {
		harnessPath := harness
		if path, err := exec.LookPath(harness); err == nil && path != "" {
			harnessPath = path
		}
		words = append([]string{script, harnessPath}, launchArgs...)
	} else {
		words = append([]string{harness}, launchArgs...)
	}
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = shellQuote(word)
	}
	command := envPrefixes(env) + strings.Join(quoted, " ")
	if err := e.client.SendTerminal(ctx, handle, command); err != nil {
		return fmt.Errorf("launch %s: %w", label, err)
	}
	result, err := e.client.WaitIdle(ctx, handle, agentStartTimeout)
	if err != nil {
		return fmt.Errorf("agent %q did not become ready: %w", label, err)
	}
	if !result.Satisfied {
		return fmt.Errorf("agent %q did not become ready within %s", label, agentStartTimeout)
	}
	if result.Status == "exited" || result.Status == "missing" {
		return fmt.Errorf("agent %q exited before it became ready", label)
	}
	_ = e.client.SetPaneTitle(ctx, handle, label)
	return nil
}

// coordinatorSession reuses the persisted coordinator terminal after a
// restart, or creates the workspace, terminal, and agent and persists their
// identifiers before the briefing is ever sent.
func (e Executor) coordinatorSession(ctx context.Context, run domain.TaskRun, runDir string) (sessionInfo, error) {
	if agentName, ok := run.Metadata["agent_name"]; ok && agentName != "" {
		return sessionInfo{agentName: agentName, reused: true}, nil
	}

	workspace, handle, err := e.ensureCoordinatorTerminal(ctx, run, runDir)
	if err != nil {
		return sessionInfo{}, err
	}
	harness, launchArgs, err := e.coordinatorLaunchArgs(run)
	if err != nil {
		return sessionInfo{}, err
	}
	env, err := e.coordinatorEnv(run, runDir)
	if err != nil {
		return sessionInfo{}, err
	}
	if err := e.startAgent(ctx, run, handle, "coordinator", harness, launchArgs, env); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", handle, err)
	}

	run.Metadata["executor"] = "orca"
	run.Metadata["workspace_id"] = workspace.ID
	if workspace.RepoID != "" {
		run.Metadata["orca_repo_id"] = workspace.RepoID
	}
	run.Metadata["agent_name"] = handle
	run.Metadata["pane_id"] = handle
	if err := e.repos.SaveTaskRun(ctx, run, domain.Event{
		ID:        "execution-" + run.ID,
		TaskRunID: run.ID,
		Type:      "execution_started",
		Data:      []byte(`{}`),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return sessionInfo{}, fmt.Errorf("persist coordinator session identifiers: %w", err)
	}
	return sessionInfo{agentName: handle}, nil
}

// replaceCoordinator spawns a fresh coordinator terminal after the previous
// one died, recording the replacement in the ledger before anything is sent.
func (e Executor) replaceCoordinator(ctx context.Context, run domain.TaskRun, deaths int) (sessionInfo, error) {
	// The run value dates from execution start; the dead coordinator may have
	// selected a workflow and settled steps since. Work from the ledger's
	// current run so the replacement does not roll that progress back.
	current, err := e.repos.GetTaskRun(ctx, run.ID)
	if err != nil {
		return sessionInfo{}, fmt.Errorf("reload run %s: %w", run.ID, err)
	}
	run = current
	runDir := e.stepRunDir(run)

	workspace, handle, err := e.ensureCoordinatorTerminal(ctx, run, runDir)
	if err != nil {
		return sessionInfo{}, err
	}
	harness, launchArgs, err := e.coordinatorLaunchArgs(run)
	if err != nil {
		return sessionInfo{}, err
	}
	env, err := e.coordinatorEnv(run, runDir)
	if err != nil {
		return sessionInfo{}, err
	}
	if err := e.startAgent(ctx, run, handle, "coordinator", harness, launchArgs, env); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", handle, err)
	}

	run.Metadata["workspace_id"] = workspace.ID
	if workspace.RepoID != "" {
		run.Metadata["orca_repo_id"] = workspace.RepoID
	}
	run.Metadata["agent_name"] = handle
	run.Metadata["pane_id"] = handle
	payload, err := json.Marshal(CoordinatorReplacedEvent{Attempt: deaths, AgentName: handle})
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
	return sessionInfo{agentName: handle}, nil
}

// coordinatorLaunchArgs resolves the referenced coordinator's harness and
// launch settings; the built-in persona runs on the configured defaults.
func (e Executor) coordinatorLaunchArgs(run domain.TaskRun) (string, []string, error) {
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
	// The harness goes to the adapter so that one this executor cannot run
	// fails here instead of silently starting pi.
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

// StartStepAgent spawns the worker terminal for one step: Orca workspace,
// terminal, typed pi launch command, readiness wait, pane title. The terminal
// handle is the session identity for every port.
func (e Executor) StartStepAgent(ctx context.Context, run domain.TaskRun, stepID string) (app.StepSession, error) {
	definition := e.stepDefinition(run, stepID)
	model, thinking, harnessParams := e.stepSettings(run, definition)
	harness := definition.Harness
	if harness == "" {
		harness = e.configForRun(run.ID).Defaults.Harness
	}
	launchArgs, err := HarnessLaunchArgs(harness, model, thinking)
	if err != nil {
		return app.StepSession{}, fmt.Errorf("resolve launch settings for step %q: %w", stepID, err)
	}
	launchArgs = append(launchArgs, harnessParams...)

	runDir := e.stepRunDir(run)
	env, err := e.workerEnv(run, runDir, stepID)
	if err != nil {
		return app.StepSession{}, err
	}
	workspace, err := e.runWorkspace(ctx, run, runDir)
	if err != nil {
		return app.StepSession{}, err
	}
	handle, err := e.client.CreateTerminal(ctx, runDir, stepID)
	if err != nil {
		return app.StepSession{}, fmt.Errorf("create terminal of step %q: %w", stepID, err)
	}
	if err := e.startAgent(ctx, run, handle, stepID, harness, launchArgs, env); err != nil {
		return app.StepSession{}, fmt.Errorf("start agent %q: %w", handle, err)
	}
	return app.StepSession{AgentName: handle, WorkspaceID: workspace.ID, PaneID: handle}, nil
}

// CloseStepTab closes the execution terminal of a step once it succeeds,
// when configured for the project's coordinator.
func (e Executor) CloseStepTab(ctx context.Context, run domain.TaskRun, stepID string) error {
	if !e.projects.CloseTabsFor(run.Project) {
		return nil
	}
	handle := run.Metadata["pane_id."+stepID]
	if handle == "" {
		return nil
	}
	return e.client.CloseTerminal(ctx, handle)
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

// Deliver types a message into a named terminal session without waiting.
func (e Executor) Deliver(ctx context.Context, agentName, message string) error {
	return e.client.SendTerminal(ctx, agentName, message)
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
	output, err := e.client.ReadScreen(ctx, agentName)
	if err != nil {
		return "", err
	}
	lines := strings.Split(output, "\n")
	if len(lines) > stepOutputLines {
		lines = lines[len(lines)-stepOutputLines:]
	}
	return strings.TrimRight(strings.Join(lines, "\n"), " \n"), nil
}

// WaitStep waits until the step's agent terminal settles and reports its
// state. Never blocked: Orca exposes no blocked state for a terminal agent.
func (e Executor) WaitStep(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	agentName := run.Metadata["agent_name."+stepID]
	if agentName == "" {
		return "", fmt.Errorf("step %q has no agent session", stepID)
	}
	return e.waitForSettle(ctx, agentName)
}
