package herdrcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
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

// Executor runs task runs through pi sessions in herdr-core named terminals.
// Every run spawns a coordinator session and supervises it while the
// coordinator drives through Lassie's API. herdr-core has a flat terminal
// namespace, so WorkspaceID is always empty and terminal names are session
// identifiers.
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
	window       WindowClient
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

// WithWindowClient returns a copy of the executor with the optional Herdr
// Desktop window client wired. A nil client keeps the exact herdr-core
// behavior.
func (e Executor) WithWindowClient(window WindowClient) Executor {
	e.window = window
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
// waits for its user).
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

// runTitle resolves the human-readable title for a run's space: the explicit
// or coordinator-refined task title first, then the deterministic derivation
// from the task input, and finally the run ID.
func runTitle(run domain.TaskRun) string {
	if title := strings.TrimSpace(run.Task.Title); title != "" {
		return title
	}
	if title := strings.TrimSpace(domain.DeriveTaskTitle(run.Task.Input)); title != "" {
		return title
	}
	return run.ID
}

// runWorkspaceLabel is the Herdr Desktop space label of one run: the dog and
// the run's human-readable title. Triage may refine the title; the coordinator
// service renames the space when it does.
func runWorkspaceLabel(run domain.TaskRun) string {
	return "🐶 " + runTitle(run)
}

// commandTimeout bounds one command step. A hung command must not hold a
// capacity slot forever; the constant is deliberate until a real need for
// configuration appears.
const commandTimeout = 15 * time.Minute

// commandWaitChunk is how long one hc wait call holds before its timeout
// check-in; the command step's budget is enforced across chunks.
const commandWaitChunk = 60 * time.Second

// waitCheckIn is the per-call wait window for coordinator and step waits.
// There is no per-turn timer: check-ins loop until the turn actually ends.
const waitCheckIn = 60 * time.Second

// commandOutputLines bounds how much command output the summary is built
// from.
const commandOutputLines = 100

// RunStepCommand runs one command step as a terminal program: the rendered
// command runs under bash, its exit code comes from the wait result, and its
// visible output becomes the step summary. No exit-code sentinel is needed.
func (e Executor) RunStepCommand(ctx context.Context, run domain.TaskRun, definition domain.WorkflowStep) (int, string, error) {
	rendered, err := domain.RenderPrompt(definition.Run, e.promptContext(run))
	if err != nil {
		return 0, "", fmt.Errorf("render command for step %q: %w", definition.ID, err)
	}

	runDir := e.stepRunDir(run)
	agentName := stepAgentName(run.ID, definition.ID, stepAttemptsFor(run, definition.ID))
	argv := []string{"/bin/bash", "-c", rendered}
	if project, ok := e.configForRun(run.ID).Projects[run.Project]; ok && project.StepScript != "" {
		argv = []string{project.StepScript, "/bin/bash", "-c", rendered}
	}
	if _, err := e.client.RunTerminal(ctx, agentName, runDir, run.ID, argv, e.windowLabels(run)...); err != nil {
		return 0, "", fmt.Errorf("run command for step %q: %w", definition.ID, err)
	}
	tabID := e.nameWindowTab(ctx, run, agentName, definition.ID)

	timeoutErr := fmt.Errorf("command step %q timed out after %s", definition.ID, commandTimeout)
	budgetCtx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	var result WaitResult
	for {
		result, err = e.client.Wait(budgetCtx, agentName, commandWaitChunk)
		if err != nil {
			if ctx.Err() == nil && errors.Is(budgetCtx.Err(), context.DeadlineExceeded) {
				return 0, "", timeoutErr
			}
			return 0, "", fmt.Errorf("await command for step %q: %w", definition.ID, err)
		}
		if result.Ended {
			break
		}
		if budgetCtx.Err() != nil {
			if ctx.Err() == nil && errors.Is(budgetCtx.Err(), context.DeadlineExceeded) {
				return 0, "", timeoutErr
			}
			if err := ctx.Err(); err != nil {
				return 0, "", err
			}
			return 0, "", budgetCtx.Err()
		}
	}

	exitCode := result.ExitCode
	if result.Signal != nil {
		exitCode = 128 + *result.Signal
	}
	output, err := e.client.Read(ctx, agentName, commandOutputLines)
	if err != nil {
		return 0, "", fmt.Errorf("read command output for step %q: %w", definition.ID, err)
	}
	summary := CommandSummary(output, exitCode)
	if summary == "" {
		summary = fmt.Sprintf("command exited %d with no output", exitCode)
	}
	if exitCode == 0 && tabID != "" && e.configForRun(run.ID).CloseTabsFor(run.Project) {
		if err := e.window.CloseTab(ctx, tabID); err != nil {
			log.Printf("herdr-app: close command step tab %s: %v", tabID, err)
		}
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

// coordinatorAgentName derives the terminal name for the coordinator of a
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

// stepAgentName derives the terminal name for one step's worker; rewound
// attempts get an attempt suffix so live previous terminals never collide.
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

// settleState maps a completed hc wait result onto Lassie's state vocabulary.
// ended:false is a timeout check-in and never surfaces as a state.
func settleState(result WaitResult) string {
	if !result.Ended {
		return ""
	}
	if result.Reason == "status" {
		switch result.Status {
		case "done", "idle", "blocked":
			return result.Status
		default:
			return "unknown"
		}
	}
	return "unknown"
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
			// R2: hc send refuses a blocked terminal unless forced; Lassie never
			// forces delivery (that would answer dialogs for the user). The send
			// error counts as a death and the replacement/handoff path absorbs it.
			var result WaitResult
			result, err = e.client.SendWait(ctx, session.agentName, e.coordinatorBriefing(ctx, run, persona, deaths > 0), waitCheckIn)
			if err == nil {
				state = settleState(result)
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

// observeCoordinator waits for the persisted coordinator's current turn to
// end without submitting another prompt; a restart must never brief a live
// coordinator twice.
func (e Executor) observeCoordinator(ctx context.Context, agentName string) (string, error) {
	for {
		result, err := e.client.Wait(ctx, agentName, waitCheckIn)
		if err != nil {
			return "", err
		}
		if !result.Ended {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			continue
		}
		return settleState(result), nil
	}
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

// agentStartTimeout bounds how long an agent terminal may take to report its
// startup status (readiness), both direct and through a step script.
const agentStartTimeout = 60 * time.Second

// agentReadyPollInterval is how often readiness checks hc get.
const agentReadyPollInterval = 500 * time.Millisecond

// coordinatorSession reuses the persisted coordinator session after a
// restart, or spawns the coordinator terminal and persists its identifier
// before the briefing is ever sent.
func (e Executor) coordinatorSession(ctx context.Context, run domain.TaskRun, runDir string) (sessionInfo, error) {
	if agentName, ok := run.Metadata["agent_name"]; ok && agentName != "" {
		return sessionInfo{agentName: agentName, reused: true}, nil
	}

	agentName := coordinatorAgentName(run.ID, 0)
	harness, launchArgs, err := e.coordinatorLaunchArgs(run)
	if err != nil {
		return sessionInfo{}, err
	}
	// Persist the space id before any terminal launches so a crash between
	// space creation and launch still leaves the run owning its space.
	spaceID := e.ensureSpace(ctx, &run, runDir)
	preSaved := spaceID != ""
	if preSaved {
		run.Metadata["executor"] = "herdr-core"
		run.Metadata["agent_name"] = agentName
		if err := e.saveExecutionStarted(ctx, run); err != nil {
			return sessionInfo{}, err
		}
	}
	if err := e.startAgentTerminal(ctx, run, runDir, "coordinator", "", agentName, harness, launchArgs); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", agentName, err)
	}
	e.nameWindowTab(ctx, run, agentName, "coordinator")

	if !preSaved {
		run.Metadata["executor"] = "herdr-core"
		run.Metadata["agent_name"] = agentName
		if err := e.saveExecutionStarted(ctx, run); err != nil {
			return sessionInfo{}, err
		}
	}
	return sessionInfo{agentName: agentName}, nil
}

func (e Executor) saveExecutionStarted(ctx context.Context, run domain.TaskRun) error {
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
	if run.Metadata == nil {
		run.Metadata = map[string]string{}
	}
	runDir := e.stepRunDir(run)

	agentName := coordinatorAgentName(run.ID, attempt)
	harness, launchArgs, err := e.coordinatorLaunchArgs(run)
	if err != nil {
		return sessionInfo{}, err
	}
	if err := e.startAgentTerminal(ctx, run, runDir, "coordinator", "", agentName, harness, launchArgs); err != nil {
		return sessionInfo{}, fmt.Errorf("start coordinator agent %q: %w", agentName, err)
	}
	e.nameWindowTab(ctx, run, agentName, "coordinator")

	run.Metadata["executor"] = "herdr-core"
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

// coordinatorLaunchArgs resolves the referenced coordinator's harness and its
// launch arguments; the built-in persona runs on the configured defaults.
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

// StartStepAgent spawns the worker session for one step: a named terminal
// running pi in the run's directory. Session identifiers go back to the
// coordinator service, which persists them before the briefing is sent.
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
	agentName := stepAgentName(run.ID, stepID, stepAttemptsFor(run, stepID))
	if err := e.startAgentTerminal(ctx, run, runDir, "worker", stepID, agentName, harness, launchArgs); err != nil {
		return app.StepSession{}, fmt.Errorf("start agent %q: %w", agentName, err)
	}
	tabID := e.nameWindowTab(ctx, run, agentName, stepID)
	paneID := agentName
	if e.window != nil {
		paneID = tabID
	}
	return app.StepSession{AgentName: agentName, WorkspaceID: "", PaneID: paneID}, nil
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

type envVar struct {
	key   string
	value string
}

// agentEnv is the environment every agent terminal needs. Both launch paths
// set PI_PROGRAM_STATUS=1 so pi reports OSC 7501 status unconditionally.
func (e Executor) agentEnv(run domain.TaskRun, runDir, role, stepID, script string) []envVar {
	vars := []envVar{
		{key: "PI_PROGRAM_STATUS", value: "1"},
		{key: "LASSIE_RUN_ID", value: run.ID},
	}
	if role == "coordinator" {
		vars = append(vars,
			envVar{key: "LASSIE_SOCKET", value: e.socket},
			envVar{key: "LASSIE_BIN", value: e.binaryPath},
		)
	}
	vars = append(vars, envVar{key: "LASSIE_ROLE", value: role})
	if stepID != "" {
		vars = append(vars, envVar{key: "LASSIE_STEP_ID", value: stepID})
	}
	if script != "" {
		project, _ := e.configForRun(run.ID).Projects[run.Project]
		vars = append(vars,
			envVar{key: "LASSIE_PROJECT", value: run.Project},
			envVar{key: "LASSIE_PROJECT_PATH", value: project.Path},
			envVar{key: "LASSIE_RUN_DIR", value: runDir},
			envVar{key: "LASSIE_STEP_SCRIPT", value: script},
		)
	}
	return vars
}

func directEnvArgs(vars []envVar) []string {
	args := make([]string, len(vars))
	for i, v := range vars {
		args[i] = v.key + "=" + v.value
	}
	return args
}

func scriptCommandLine(vars []envVar, script, program string, launchArgs []string) string {
	parts := make([]string, 0, len(vars)+2+len(launchArgs))
	for _, v := range vars {
		if v.key == "PI_PROGRAM_STATUS" {
			parts = append(parts, v.key+"="+v.value)
			continue
		}
		parts = append(parts, v.key+"="+shellQuote(v.value))
	}
	parts = append(parts, shellQuote(script), shellQuote(program))
	for _, arg := range launchArgs {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

// harnessProgram resolves the executable of a harness kind (pi when empty).
func harnessProgram(kind string) string {
	if kind == "" {
		kind = domain.DefaultHarness
	}
	if path, err := exec.LookPath(kind); err == nil {
		return path
	}
	return kind
}

// startAgentTerminal spawns an agent terminal either directly (env prefix +
// harness program) or through the project's step script (plain shell then one
// env-prefixed line), then waits for the agent to report readiness.
func (e Executor) startAgentTerminal(ctx context.Context, run domain.TaskRun, runDir, role, stepID, name, harness string, launchArgs []string) error {
	script := ""
	if project, ok := e.configForRun(run.ID).Projects[run.Project]; ok {
		script = project.StepScript
	}
	labels := e.windowLabels(run)

	if script == "" {
		argv := append([]string{"/usr/bin/env"}, directEnvArgs(e.agentEnv(run, runDir, role, stepID, ""))...)
		argv = append(argv, harnessProgram(harness))
		argv = append(argv, launchArgs...)
		if _, err := e.client.RunTerminal(ctx, name, runDir, run.ID, argv, labels...); err != nil {
			return fmt.Errorf("spawn agent terminal %q: %w", name, err)
		}
	} else {
		if _, err := e.client.RunTerminal(ctx, name, runDir, run.ID, nil, labels...); err != nil {
			return fmt.Errorf("spawn shell terminal %q: %w", name, err)
		}
		line := scriptCommandLine(e.agentEnv(run, runDir, role, stepID, script), script, harnessProgram(harness), launchArgs)
		if _, err := e.client.Send(ctx, name, line); err != nil {
			return fmt.Errorf("launch agent %q through %q: %w", name, script, err)
		}
	}
	return e.waitForAgentReady(ctx, name)
}

func (e Executor) waitForAgentReady(ctx context.Context, name string) error {
	deadline := time.Now().Add(agentStartTimeout)
	for {
		terminal, err := e.client.Get(ctx, name)
		if err == nil && terminal.Reported {
			// Blocked before the first turn is Claude's folder trust prompt.
			// Lassie never answers dialogs for the user.
			if terminal.Status != nil && terminal.Status.State == "blocked" && terminal.Turn == 0 {
				return fmt.Errorf("agent %q is blocked before its first turn (%s); if it asks to trust the folder, run the harness once in the project's main checkout and accept", name, terminal.Status.Message)
			}
			return nil
		}
		if err != nil && !isNotFound(err) {
			return fmt.Errorf("check readiness of agent %q: %w", name, err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("agent %q did not become ready within %s", name, agentStartTimeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(agentReadyPollInterval):
		}
	}
}

// Deliver submits a message to a named terminal session without waiting.
func (e Executor) Deliver(ctx context.Context, agentName, message string) error {
	_, err := e.client.Send(ctx, agentName, message)
	return err
}

// stepOutputLines bounds how much of a worker's terminal StepOutput returns:
// enough for a final answer, not the whole session.
const stepOutputLines = 200

// StepOutput reads the end of the step agent's screen: its final answer as
// the terminal shows it (plain text, so a long answer may be hard-wrapped).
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
	for {
		result, err := e.client.Wait(ctx, agentName, waitCheckIn)
		if err != nil {
			return "", err
		}
		if !result.Ended {
			continue
		}
		return settleState(result), nil
	}
}

// RenameRunWorkspace keeps a run's Herdr Desktop space label in step with the
// title the coordinator refined during triage. Naming is display-only: the
// caller may ignore the error, and the run's state never depends on it.
func (e Executor) RenameRunWorkspace(ctx context.Context, run domain.TaskRun) error {
	workspaceID := run.Metadata["workspace_id"]
	if e.window == nil || workspaceID == "" {
		return nil
	}
	return e.window.RenameSpace(ctx, workspaceID, runWorkspaceLabel(run))
}

// CloseRunWorkspace closes the run's Herdr Desktop space when a settled run
// is deleted, tolerating runs without a recorded space.
func (e Executor) CloseRunWorkspace(ctx context.Context, run domain.TaskRun) error {
	workspaceID := run.Metadata["workspace_id"]
	if e.window == nil || workspaceID == "" {
		return nil
	}
	return e.window.CloseSpace(ctx, workspaceID)
}

// CloseStepTab closes the execution tab of a step once it succeeds, when
// configured for the project's coordinator and a tab id was persisted.
func (e Executor) CloseStepTab(ctx context.Context, run domain.TaskRun, stepID string) error {
	if e.window == nil || !e.configForRun(run.ID).CloseTabsFor(run.Project) {
		return nil
	}
	tabID := run.Metadata["pane_id."+stepID]
	if tabID == "" {
		return nil
	}
	return e.window.CloseTab(ctx, tabID)
}
