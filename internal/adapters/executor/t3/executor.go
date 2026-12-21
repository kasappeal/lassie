package t3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
var _ app.RunWorkspaceNamer = Executor{}
var _ app.SessionAttacher = Executor{}
var _ app.StepCommandRunner = Executor{}

// settlePollInterval is how often the T3 thread state is polled. T3 has no
// blocking wait to rely on, so waiting is stateless polling of `thread show`.
var settlePollInterval = 2 * time.Second

// bootstrapTimeout bounds how long a new thread may take to reply ready.
const bootstrapTimeout = 2 * time.Minute

// commandOutputMaxBytes bounds how much of a command step's output is kept in
// memory: the tail, because the summary is built from the end of the output.
const commandOutputMaxBytes = 1024 * 1024

// commandKillWait bounds how long the executor waits for a killed command's
// output pipes to close, so a child that escaped the process group cannot hold
// the capacity slot.
const commandKillWait = 5 * time.Second

// commandTimeout bounds one command step. A hung command must not hold a
// capacity slot forever; the variable is shortened in tests.
var commandTimeout = 15 * time.Minute

// stepOutputMaxBytes bounds StepOutput: enough for a final answer, keeping the
// tail when a message is longer.
const stepOutputMaxBytes = 16 * 1024

// Executor runs task runs through T3 Code threads. Every run spawns a
// coordinator thread, persists its id, waits for the bootstrap turn, and then
// briefs it. Step workers are separate threads.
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
// coordinator thread and supervises it. Infrastructure failures return an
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

// AttachCommand reports that T3 threads cannot be attached from Lassie: open
// the thread in T3 instead.
func (e Executor) AttachCommand(string) ([]string, error) {
	return nil, app.ErrAttachUnsupported
}

// RenameRunWorkspace is a no-op: T3 has no rename command. Threads started
// after triage still carry the refined title via runWorkspaceLabel.
func (e Executor) RenameRunWorkspace(context.Context, domain.TaskRun) error {
	return nil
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

// runWorkspaceLabel is the dog and the run's human-readable title; T3 threads
// carry it as their title prefix.
func runWorkspaceLabel(run domain.TaskRun) string {
	return "🐶 " + runTitle(run)
}

// threadTitle names one T3 thread: 🐶 <run title> · coordinator|<step>.
func threadTitle(run domain.TaskRun, role string) string {
	return runWorkspaceLabel(run) + " · " + role
}

// environmentBlock tells the agent which variables to export before calling
// lassie. Under T3 the agent process inherits the T3 server's environment, so
// the briefing is the only channel for these values; the block is an
// instruction to the agent, not an enforced environment.
func (e Executor) environmentBlock(run domain.TaskRun, role, stepID string) string {
	var text strings.Builder
	text.WriteString("## Environment\n")
	text.WriteString("Your shell may not have these set. Before the first lassie command, run:\n")
	fmt.Fprintf(&text, "  export LASSIE_RUN_ID=%s\n", shellWord(run.ID))
	if stepID != "" {
		fmt.Fprintf(&text, "  export LASSIE_STEP_ID=%s\n", shellWord(stepID))
	}
	fmt.Fprintf(&text, "  export LASSIE_SOCKET=%s\n", shellWord(e.socket))
	fmt.Fprintf(&text, "  export LASSIE_BIN=%s\n", shellWord(e.binaryPath))
	fmt.Fprintf(&text, "  export XDG_RUNTIME_DIR=%s   # lassie finds the service through this\n", shellWord(filepath.Dir(e.socket)))
	text.WriteString("  export PATH=\"$(dirname \"$LASSIE_BIN\"):$PATH\"\n")
	if role == "coordinator" {
		text.WriteString("Then use plain `lassie coordinator ...` as written below. If a shell restarts, export them again.\n")
	} else {
		text.WriteString("Then use plain `lassie` as needed. If a shell restarts, export them again.\n")
	}
	return text.String()
}

// shellWord renders s as one POSIX shell word for a command the agent will
// run. Step ids are free-form workflow text and paths may hold spaces, so
// anything outside a conservative safe set is single-quoted; plain values stay
// readable and unquoted.
func shellWord(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// bootstrapMessage is the short first message that creates a thread. T3
// threads need a message to start, so this is a bootstrap rather than the
// briefing; the real instructions follow once the thread id is persisted.
func (e Executor) bootstrapMessage(run domain.TaskRun, role, stepID string) string {
	var text strings.Builder
	text.WriteString(e.environmentBlock(run, role, stepID))
	text.WriteString("\n# Lassie bootstrap\n")
	fmt.Fprintf(&text, "Run: %s\n", run.ID)
	fmt.Fprintf(&text, "Role: %s\n", role)
	if stepID != "" {
		fmt.Fprintf(&text, "Step: %s\n", stepID)
	}
	text.WriteString("Do not start work yet. Reply `ready` and wait for your instructions.\n")
	return text.String()
}

// coordinatorBriefing assembles one coordinator message: the environment
// block first, the protocol with concrete commands, run facts injected
// directly, and the persona last. Replacements get the handoff note.
func (e Executor) coordinatorBriefing(ctx context.Context, run domain.TaskRun, persona string, handoff bool) string {
	env := e.environmentBlock(run, "coordinator", "") + "\n"
	protocol := prompts.CoordinatorProtocol(run.ID)
	facts, err := e.briefingFacts(ctx, run)
	if err != nil {
		return env + protocol + "\n## Handoff\n\nYour predecessor ended before the run settled." +
			" Read the event history and continue exactly where the history says.\n\n" + persona
	}
	text := env + protocol + "\n## Run facts\n\n" + facts + "\n" + persona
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

// coordinatorLaunchSpec resolves the referenced coordinator's harness and its
// T3 launch settings; the built-in persona runs on the configured defaults.
func (e Executor) coordinatorLaunchSpec(run domain.TaskRun) (LaunchSpec, error) {
	cfg := e.configForRun(run.ID)
	name := cfg.Defaults.Coordinator.Harness
	if project, ok := cfg.Projects[run.Project]; ok && project.Coordinator != "" {
		if coordinator, ok := cfg.Coordinators[project.Coordinator]; ok {
			name = coordinator.Harness
		}
	}
	return profileLaunch(cfg, name)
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

// RunStepCommand runs one command step as a local subprocess: no T3 call is
// made, the command runs under bash in the run directory with the service's
// environment plus LASSIE_RUN_ID and LASSIE_STEP_ID, and its combined output
// becomes the summary. Exit code decides; a start failure or timeout is an
// error.
func (e Executor) RunStepCommand(ctx context.Context, run domain.TaskRun, definition domain.WorkflowStep) (int, string, error) {
	rendered, err := domain.RenderPrompt(definition.Run, e.promptContext(run))
	if err != nil {
		return 0, "", fmt.Errorf("render command for step %q: %w", definition.ID, err)
	}

	runDir := e.stepRunDir(run)
	if runDir == "" {
		return 0, "", fmt.Errorf("command step %q: cannot resolve the run directory of project %q", definition.ID, run.Project)
	}

	commandCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()

	cmd := exec.Command("/bin/bash", "-c", rendered)
	cmd.Dir = runDir
	cmd.Env = commandEnv(run, definition.ID)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = commandKillWait
	output := &tailBuffer{limit: commandOutputMaxBytes}
	cmd.Stdout = output
	cmd.Stderr = output
	if err := cmd.Start(); err != nil {
		return 0, "", fmt.Errorf("start command for step %q: %w", definition.ID, err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-commandCtx.Done():
		if cmd.Process != nil {
			// The command leads its own process group, so a negative pid kills
			// any children it spawned too.
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		if ctx.Err() != nil {
			return 0, "", ctx.Err()
		}
		return 0, "", fmt.Errorf("command step %q timed out after %s", definition.ID, commandTimeout)
	}

	exitCode := 0
	// ErrWaitDelay means the command exited but a background child kept the
	// output pipe open past commandKillWait; the exit status is still the
	// command's.
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		waitErr = nil
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return 0, "", fmt.Errorf("run command for step %q: %w", definition.ID, waitErr)
		}
		exitCode = exitErr.ExitCode()
		if exitCode < 0 {
			if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				exitCode = 128 + int(status.Signal())
			}
		}
	}
	summary := CommandSummary(output.String(), exitCode)
	if summary == "" {
		summary = fmt.Sprintf("command exited %d with no output", exitCode)
	}
	return exitCode, summary, nil
}

// tailBuffer keeps the last limit bytes written to it. Write always succeeds
// so a chatty command never blocks or grows the service's memory.
type tailBuffer struct {
	limit int
	data  []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if len(b.data) > 2*b.limit {
		b.data = append([]byte(nil), b.data[len(b.data)-b.limit:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	if len(b.data) > b.limit {
		return string(b.data[len(b.data)-b.limit:])
	}
	return string(b.data)
}

// commandEnv is the service environment with the command step's run and step
// ids replacing any inherited values of the same names.
func commandEnv(run domain.TaskRun, stepID string) []string {
	base := os.Environ()
	env := make([]string, 0, len(base)+2)
	for _, entry := range base {
		if strings.HasPrefix(entry, "LASSIE_RUN_ID=") || strings.HasPrefix(entry, "LASSIE_STEP_ID=") {
			continue
		}
		env = append(env, entry)
	}
	env = append(env, "LASSIE_RUN_ID="+run.ID, "LASSIE_STEP_ID="+stepID)
	return env
}

const (
	// summaryMaxBytes bounds a step summary: the verdict fits, the event stays readable.
	summaryMaxBytes = 800
	// commandTailLines is how many trailing output lines a command summary keeps.
	commandTailLines = 12
)

// CommandSummary builds a command step's summary from its output. A failed
// command also keeps the earlier lines that name what broke (a test log's
// FAIL lines): a plain tail would cut the failing package off the log.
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

func coordinatorAttempt(run domain.TaskRun) int {
	attempt, err := strconv.Atoi(run.Metadata["coordinator_attempt"])
	if err != nil || attempt < 0 {
		return 0
	}
	return attempt
}

// coordinateRun spawns or reattaches to the run's coordinator thread and
// supervises it. A persisted coordinator from before a restart is observed,
// not prompted again; a coordinator that dies or stops early is replaced,
// briefed from the event history, up to max_deaths, then the run waits for
// its user.
func (e Executor) coordinateRun(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	persona, maxDeaths, err := e.coordinatorFor(run)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}

	session, err := e.coordinatorSession(ctx, run, runDir)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}
	baseAttempt := coordinatorAttempt(run)

	deaths := 0
	for {
		var state string
		if session.reused {
			state, err = e.observeCoordinator(ctx, session.agentName)
			session.reused = false
		} else {
			var result TurnResult
			result, err = e.client.SendWait(ctx, session.agentName, e.coordinatorBriefing(ctx, run, persona, deaths > 0))
			if err == nil {
				state = turnStateToSettle(result.State)
			}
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

func turnStateToSettle(state TurnState) string {
	switch state {
	case TurnDone:
		return "done"
	case TurnBlocked:
		return "blocked"
	case TurnFailed:
		return "unknown"
	default:
		return "unknown"
	}
}

// observeCoordinator waits for the persisted coordinator's current turn to
// end without submitting another prompt; a restart must never brief a live
// coordinator twice.
func (e Executor) observeCoordinator(ctx context.Context, threadID string) (string, error) {
	state, _, err := e.waitForSettled(ctx, threadID)
	return state, err
}

// waitForSettled polls `thread show` until the thread settles:
//
//   - NeedsInput -> blocked;
//   - Failed or Stopped -> unknown;
//   - Idle and the last message is the assistant's -> done.
//
// Everything else (running, queued, or idle with the user's message last)
// keeps polling. ctx cancellation or a missing thread is ("unknown", nil),
// like the other executors' wait-for-settle.
func (e Executor) waitForSettled(ctx context.Context, threadID string) (string, Thread, error) {
	for {
		if ctx.Err() != nil {
			return "unknown", Thread{}, nil
		}
		thread, err := e.client.Show(ctx, threadID)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, ErrThreadNotFound) {
				return "unknown", Thread{}, nil
			}
			return "", Thread{}, err
		}
		switch thread.State {
		case ThreadNeedsInput:
			return "blocked", thread, nil
		case ThreadFailed, ThreadStopped:
			return "unknown", thread, nil
		case ThreadIdle:
			if lastMessageRole(thread.Messages) == "assistant" {
				return "done", thread, nil
			}
		}
		timer := time.NewTimer(settlePollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return "unknown", thread, nil
		case <-timer.C:
		}
	}
}

func lastMessageRole(messages []Message) string {
	if len(messages) == 0 {
		return ""
	}
	return messages[len(messages)-1].Role
}

func threadDetail(thread Thread) string {
	if thread.Detail != "" {
		return thread.Detail
	}
	for i := len(thread.Messages) - 1; i >= 0; i-- {
		if thread.Messages[i].Text != "" {
			return thread.Messages[i].Text
		}
	}
	if thread.State != ThreadUnknown {
		return string(thread.State)
	}
	return "unknown state"
}

// awaitBootstrap waits for a new thread's bootstrap turn to settle, as the
// readiness barrier before the real briefing or step prompt is sent.
func (e Executor) awaitBootstrap(ctx context.Context, threadID, role string) error {
	barrierCtx, cancel := context.WithTimeout(ctx, bootstrapTimeout)
	defer cancel()
	state, thread, err := e.waitForSettled(barrierCtx, threadID)
	if err != nil {
		return fmt.Errorf("check %s bootstrap thread %s: %w", role, threadID, err)
	}
	if barrierCtx.Err() != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("%s bootstrap thread %s did not become ready within %s", role, threadID, bootstrapTimeout)
	}
	switch state {
	case "done":
		return nil
	case "blocked":
		return fmt.Errorf("%s bootstrap thread %s needs input before ready: %s", role, threadID, threadDetail(thread))
	default:
		return fmt.Errorf("%s bootstrap thread %s failed before ready: %s", role, threadID, threadDetail(thread))
	}
}

// coordinatorSession reuses the persisted coordinator thread after a restart,
// or creates one, persists its id and attempt before the briefing is ever
// sent, and waits for the bootstrap turn to settle.
func (e Executor) coordinatorSession(ctx context.Context, run domain.TaskRun, runDir string) (sessionInfo, error) {
	if agentName, ok := run.Metadata["agent_name"]; ok && agentName != "" {
		return sessionInfo{agentName: agentName, reused: true}, nil
	}
	spec, err := e.coordinatorLaunchSpec(run)
	if err != nil {
		return sessionInfo{}, err
	}
	threadID, err := e.client.StartThread(ctx, StartRequest{
		Project:  runDir,
		Message:  e.bootstrapMessage(run, "coordinator", ""),
		Provider: spec.Provider,
		Model:    spec.Model,
		Options:  spec.Options,
		Title:    threadTitle(run, "coordinator"),
	})
	if err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator thread: %w", err)
	}
	run.Metadata["executor"] = domain.ExecutorT3
	run.Metadata["agent_name"] = threadID
	run.Metadata["pane_id"] = threadID
	run.Metadata["coordinator_attempt"] = "0"
	if err := e.saveCoordinatorStarted(ctx, run); err != nil {
		return sessionInfo{}, err
	}
	if err := e.awaitBootstrap(ctx, threadID, "coordinator"); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", threadID, err)
	}
	return sessionInfo{agentName: threadID}, nil
}

func (e Executor) saveCoordinatorStarted(ctx context.Context, run domain.TaskRun) error {
	if err := e.repos.SaveTaskRun(ctx, run, domain.Event{
		ID:        "execution-" + run.ID,
		TaskRunID: run.ID,
		Type:      "execution_started",
		Data:      []byte(`{}`),
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		return fmt.Errorf("persist coordinator session identifiers: %w", err)
	}
	return nil
}

// replaceCoordinator spawns a fresh coordinator thread after the previous one
// died, persisting its id and attempt-based replacement event before the
// briefing is sent.
func (e Executor) replaceCoordinator(ctx context.Context, run domain.TaskRun, attempt int) (sessionInfo, error) {
	current, err := e.repos.GetTaskRun(ctx, run.ID)
	if err != nil {
		return sessionInfo{}, fmt.Errorf("reload run %s: %w", run.ID, err)
	}
	run = current
	if run.Metadata == nil {
		run.Metadata = map[string]string{}
	}
	runDir := e.stepRunDir(run)
	spec, err := e.coordinatorLaunchSpec(run)
	if err != nil {
		return sessionInfo{}, err
	}
	threadID, err := e.client.StartThread(ctx, StartRequest{
		Project:  runDir,
		Message:  e.bootstrapMessage(run, "coordinator", ""),
		Provider: spec.Provider,
		Model:    spec.Model,
		Options:  spec.Options,
		Title:    threadTitle(run, "coordinator"),
	})
	if err != nil {
		return sessionInfo{}, fmt.Errorf("start replacement coordinator thread: %w", err)
	}
	run.Metadata["executor"] = domain.ExecutorT3
	run.Metadata["agent_name"] = threadID
	run.Metadata["pane_id"] = threadID
	run.Metadata["coordinator_attempt"] = strconv.Itoa(attempt)
	payload, err := json.Marshal(CoordinatorReplacedEvent{Attempt: attempt, AgentName: threadID})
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
	if err := e.awaitBootstrap(ctx, threadID, "coordinator"); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", threadID, err)
	}
	return sessionInfo{agentName: threadID}, nil
}

// StartStepAgent creates the worker thread for one step: bootstrap first, then
// the readiness barrier. The service persists the returned session before it
// delivers the step's briefing.
func (e Executor) StartStepAgent(ctx context.Context, run domain.TaskRun, stepID string) (app.StepSession, error) {
	definition := e.stepDefinition(run, stepID)
	cfg := e.configForRun(run.ID)
	profileName := definition.Harness
	if profileName == "" {
		profileName = cfg.Defaults.Harness
	}
	spec, err := profileLaunch(cfg, profileName)
	if err != nil {
		return app.StepSession{}, fmt.Errorf("resolve launch settings for step %q: %w", stepID, err)
	}

	runDir := e.stepRunDir(run)
	if runDir == "" {
		return app.StepSession{}, fmt.Errorf("start agent for step %q: cannot resolve the run directory of project %q", stepID, run.Project)
	}
	threadID, err := e.client.StartThread(ctx, StartRequest{
		Project:  runDir,
		Message:  e.bootstrapMessage(run, "worker", stepID),
		Provider: spec.Provider,
		Model:    spec.Model,
		Options:  spec.Options,
		Title:    threadTitle(run, stepID),
	})
	if err != nil {
		return app.StepSession{}, fmt.Errorf("start agent for step %q: %w", stepID, err)
	}
	if err := e.awaitBootstrap(ctx, threadID, "worker"); err != nil {
		return app.StepSession{}, fmt.Errorf("start agent %q: %w", threadID, err)
	}
	return app.StepSession{AgentName: threadID, WorkspaceID: "", PaneID: threadID}, nil
}

// Deliver submits a message to a T3 thread without waiting. A busy thread
// queues it as its next turn; a thread waiting on a question takes it as the
// answer.
func (e Executor) Deliver(ctx context.Context, agentName, message string) error {
	err := e.client.Send(ctx, agentName, message)
	if errors.Is(err, ErrThreadNotFound) {
		return fmt.Errorf("%w: %v", app.ErrAgentSessionGone, err)
	}
	return err
}

// WaitStep waits until the step's thread settles and reports its state.
func (e Executor) WaitStep(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	agentName := run.Metadata["agent_name."+stepID]
	if agentName == "" {
		return "", fmt.Errorf("step %q has no agent session", stepID)
	}
	state, _, err := e.waitForSettled(ctx, agentName)
	if err != nil {
		return "", err
	}
	return state, nil
}

// StepOutput returns the last assistant message of the step's thread, keeping
// the tail up to 16 KB. A failed or stopped thread carries T3's failure detail
// as a prefix.
func (e Executor) StepOutput(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	agentName := run.Metadata["agent_name."+stepID]
	if agentName == "" {
		return "", fmt.Errorf("step %q has no agent session", stepID)
	}
	thread, err := e.client.Show(ctx, agentName)
	if err != nil {
		return "", err
	}
	var output string
	for i := len(thread.Messages) - 1; i >= 0; i-- {
		if thread.Messages[i].Role == "assistant" {
			output = thread.Messages[i].Text
			break
		}
	}
	if len(output) > stepOutputMaxBytes {
		output = output[len(output)-stepOutputMaxBytes:]
	}
	if thread.State == ThreadFailed || thread.State == ThreadStopped {
		prefix := fmt.Sprintf("T3 thread %s", thread.State)
		if thread.Detail != "" {
			prefix += ": " + thread.Detail
		}
		output = prefix + "\n" + output
	}
	return output, nil
}
