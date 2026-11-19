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

// Executor runs task runs through pi sessions inside Herdr tabs. One session
// serves the whole run: later steps continue the conversation of earlier
// ones.
type Executor struct {
	client       Client
	repos        app.TaskRunRepository
	artifactsDir string
}

func NewExecutor(client Client, repos app.TaskRunRepository, artifactsDir string) Executor {
	return Executor{client: client, repos: repos, artifactsDir: artifactsDir}
}

// Execute starts or reuses the run's pi session, then works through the
// remaining agent steps. Infrastructure failures return an error (the run
// fails); agent-level ambiguity returns NeedsUser (the run waits for its
// user). Prompts are never sent twice: an existing session is only observed.
func (e Executor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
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

	workspaceID, err := e.client.FindOrCreateWorkspace(ctx, "collie/"+run.Project, runDir)
	if err != nil {
		return sessionInfo{}, fmt.Errorf("find workspace for project %q: %w", run.Project, err)
	}

	paneID, err := e.client.CreateTab(ctx, workspaceID, runDir, "collie: "+run.ID, map[string]string{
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
		"workspace_id": workspaceID,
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

// resultContractText is this executor's conversation protocol: the agent must
// declare its outcome in the structured file the control plane validates.
// It lives here, not in the workflow, because it is how the herdr executor
// works, not what the developer asked for.
func resultContractText(runID, stepID, resultPath string) string {
	return fmt.Sprintf(`

When you finish this step, write a JSON result file to %s with exactly these fields:
{"run_id": %q, "step_id": %q, "status": "succeeded" or "failed", "summary": "<one short paragraph describing what you did and the outcome>"}
Use "succeeded" when the step's goal is achieved and "failed" when it is not.
Always write the file, even when blocked or unsuccessful: describe the situation in the summary.
Do not finish the step without writing this file.`, resultPath, runID, stepID)
}

func (e Executor) executeStep(ctx context.Context, run domain.TaskRun, session sessionInfo, definition domain.WorkflowStep) (*app.StepOutcome, *app.NeedsUser, error) {
	rendered, err := domain.RenderPrompt(definition.Prompt, e.promptContext(run))
	if err != nil {
		return nil, nil, fmt.Errorf("render prompt for step %q: %w", definition.ID, err)
	}
	prompt := rendered + resultContractText(run.ID, definition.ID, e.resultPath(run.ID, definition.ID))

	resultPath := e.resultPath(run.ID, definition.ID)
	state, err := e.interact(ctx, session, prompt)
	if err != nil {
		return nil, nil, err
	}
	if state == "blocked" || state == "unknown" {
		return nil, &app.NeedsUser{
			Reason:    fmt.Sprintf("agent state %q while running step %q", state, definition.ID),
			AgentName: session.agentName,
		}, nil
	}

	result, err := readResult(resultPath)
	if err != nil {
		return nil, &app.NeedsUser{
			Reason:    fmt.Sprintf("step %q ended with state %q but no valid result file: %v", definition.ID, state, err),
			AgentName: session.agentName,
		}, nil
	}
	if result.RunID != run.ID || result.StepID != definition.ID {
		return nil, &app.NeedsUser{
			Reason: fmt.Sprintf(
				"result for step %q reports run %q step %q, want run %q",
				definition.ID, result.RunID, result.StepID, run.ID,
			),
			AgentName: session.agentName,
		}, nil
	}
	switch result.Status {
	case "succeeded":
	case "failed":
		return nil, nil, fmt.Errorf("step %q failed: %s", definition.ID, result.Summary)
	default:
		return nil, &app.NeedsUser{
			Reason: fmt.Sprintf(
				"result for step %q reports unknown status %q, want succeeded or failed",
				definition.ID, result.Status,
			),
			AgentName: session.agentName,
		}, nil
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

func (e Executor) resultPath(runID, stepID string) string {
	return filepath.Join(e.artifactsDir, runID, "result-"+stepID+".json")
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

// StepResult is the structured contract an agent writes to COLLIE_RESULT_PATH.
type StepResult struct {
	RunID   string `json:"run_id"`
	StepID  string `json:"step_id"`
	Status  string `json:"status"`
	Summary string `json:"summary"`
}

func readResult(path string) (StepResult, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return StepResult{}, err
	}
	var result StepResult
	if err := json.Unmarshal(content, &result); err != nil {
		return StepResult{}, fmt.Errorf("decode result file: %w", err)
	}
	if result.Status == "" {
		return StepResult{}, fmt.Errorf("result file has no status")
	}
	return result, nil
}

type sessionInfo struct {
	agentName string
	reused    bool
}
