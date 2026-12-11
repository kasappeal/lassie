// Package fakeexecutor provides a deterministic fake executor for development
// and for exercising the whole service machinery without a real agent
// harness.
package fake

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

var _ app.RunExecutor = (*Executor)(nil)
var _ app.StepAgentSpawner = (*Executor)(nil)
var _ app.AgentMessenger = (*Executor)(nil)
var _ app.StepWatcher = (*Executor)(nil)
var _ app.StepCommandRunner = (*Executor)(nil)

// CoordinatorDriver is the narrow coordinator contract the fake executor
// drives in-process. *app.CoordinatorService satisfies it.
type CoordinatorDriver interface {
	Briefing(ctx context.Context, runID string) (app.CoordinatorBriefing, error)
	SelectWorkflow(ctx context.Context, runID, name, reason string, title ...string) error
	StartStep(ctx context.Context, runID, stepID, prompt string) (app.StepStart, error)
	WaitStep(ctx context.Context, runID, stepID string) (app.WaitOutcome, error)
	ReportStep(ctx context.Context, runID, stepID, status, summary, rewindTo string) error
}

type Executor struct {
	ArtifactsDir string
	Coordinator  CoordinatorDriver
}

func New(artifactsDir string) *Executor {
	return &Executor{ArtifactsDir: artifactsDir}
}

// Result is the structured outcome the real executor contract will also
// deliver: machine-readable facts the control plane can validate.
type Result struct {
	RunID  string   `json:"run_id"`
	Status string   `json:"status"`
	Steps  []string `json:"steps"`
	RunDir string   `json:"run_dir"`
}

// Execute drives the run through the real coordinator service: it triages
// deterministically when no workflow is selected, then starts, waits for, and
// reports every step. A task input containing "fail" fails the last step,
// which keeps failure paths reachable without randomness.
func (e Executor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	if e.Coordinator == nil {
		return app.ExecutionOutcome{}, fmt.Errorf("coordinated runs need a coordinator driver; wire the fake executor to the coordinator service")
	}

	briefing, err := e.Coordinator.Briefing(ctx, run.ID)
	if err != nil {
		return app.ExecutionOutcome{}, err
	}
	if run.Workflow.Name == "" {
		if len(briefing.Workflows) == 0 {
			return app.ExecutionOutcome{}, fmt.Errorf("no workflow available to triage")
		}
		name := briefing.Workflows[0].ID
		if err := e.Coordinator.SelectWorkflow(ctx, run.ID, name, "fake executor triage: first workflow in the catalog"); err != nil {
			return app.ExecutionOutcome{}, err
		}
		briefing, err = e.Coordinator.Briefing(ctx, run.ID)
		if err != nil {
			return app.ExecutionOutcome{}, err
		}
	}

	outcome := app.ExecutionOutcome{}
	steps := make([]string, 0, len(briefing.Steps))
	failing := strings.Contains(strings.ToLower(run.Task.Input), "fail")
	status := "succeeded"
	for position, step := range briefing.Steps {
		stepStatus := "succeeded"
		if failing && position == len(briefing.Steps)-1 {
			stepStatus = "failed"
		}
		start, err := e.Coordinator.StartStep(ctx, run.ID, step.ID, "")
		if err != nil {
			return outcome, err
		}
		summary := start.Summary
		if start.Background {
			// A parallel command child settles on its own; wait so the
			// run is settled when Execute returns.
			if _, err := e.Coordinator.WaitStep(ctx, run.ID, step.ID); err != nil {
				return outcome, err
			}
		}
		if start.Kind != "command" {
			if _, err := e.Coordinator.WaitStep(ctx, run.ID, step.ID); err != nil {
				return outcome, err
			}
			if summary == "" {
				summary = fmt.Sprintf("finished step %s", step.ID)
			}
			if err := e.Coordinator.ReportStep(ctx, run.ID, step.ID, stepStatus, summary, ""); err != nil {
				return outcome, err
			}
		}
		if stepStatus == "failed" {
			status = "failed"
		}
		outcome.Steps = append(outcome.Steps, app.StepOutcome{StepID: step.ID, Summary: summary})
		steps = append(steps, step.ID)
	}

	result := Result{
		RunID:  run.ID,
		Status: status,
		Steps:  steps,
		RunDir: runDir,
	}
	if err := e.writeResult(run, result); err != nil {
		return outcome, err
	}
	return outcome, nil
}

// StartStepAgent satisfies the coordinator contract's spawner seam without a
// real harness: a stable fake session name, no workspace or pane.
func (e Executor) StartStepAgent(ctx context.Context, run domain.TaskRun, stepID string) (app.StepSession, error) {
	return app.StepSession{AgentName: "fake-" + run.ID + "-" + stepID}, nil
}

// Deliver is a no-op: fake sessions never process messages.
func (e Executor) Deliver(ctx context.Context, agentName, message string) error {
	return nil
}

// WaitStep reports a finished fake worker.
func (e Executor) WaitStep(ctx context.Context, run domain.TaskRun, stepID string) (string, error) {
	return "done", nil
}

// RunStepCommand reports a canned success: fake mode does not execute
// command steps, real execution stays covered by the herdr end-to-end test.
func (e Executor) RunStepCommand(ctx context.Context, run domain.TaskRun, definition domain.WorkflowStep) (int, string, error) {
	return 0, fmt.Sprintf("command %s ok (fake)", definition.ID), nil
}

func (e Executor) writeResult(run domain.TaskRun, result Result) error {
	if e.ArtifactsDir == "" {
		return nil
	}
	directory := filepath.Join(e.ArtifactsDir, run.ID)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return fmt.Errorf("create artifacts directory: %w", err)
	}
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return fmt.Errorf("encode run result: %w", err)
	}
	path := filepath.Join(directory, "result.json")
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		return fmt.Errorf("write run result: %w", err)
	}
	return nil
}
