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

	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

var _ app.RunExecutor = Executor{}

type Executor struct {
	ArtifactsDir string
}

func New(artifactsDir string) Executor {
	return Executor{ArtifactsDir: artifactsDir}
}

// Result is the structured outcome the real executor contract will also
// deliver: machine-readable facts the control plane can validate.
type Result struct {
	RunID  string   `json:"run_id"`
	Status string   `json:"status"`
	Steps  []string `json:"steps"`
	RunDir string   `json:"run_dir"`
}

// Execute walks the workflow deterministically and announces every step as
// finished. A task input containing "fail" fails the last step, which keeps
// failure paths reachable without randomness.
func (e Executor) Execute(ctx context.Context, run domain.TaskRun, runDir string) (app.ExecutionOutcome, error) {
	if run.Workflow.Name == "" {
		return app.ExecutionOutcome{}, fmt.Errorf("prompt-only runs need a coordinator-capable executor; the fake executor only runs selected workflows")
	}

	outcome := app.ExecutionOutcome{}
	steps := make([]string, 0, len(run.Workflow.Steps))
	for _, step := range run.Workflow.Steps {
		outcome.Steps = append(outcome.Steps, app.StepOutcome{
			StepID:  step.ID,
			Summary: fmt.Sprintf("finished step %s", step.ID),
		})
		steps = append(steps, step.ID)
	}

	if strings.Contains(strings.ToLower(run.Task.Input), "fail") {
		last := outcome.Steps[len(outcome.Steps)-1]
		return outcome, fmt.Errorf("fake failure for step %s", last.StepID)
	}

	result := Result{
		RunID:  run.ID,
		Status: "succeeded",
		Steps:  steps,
		RunDir: runDir,
	}
	if err := e.writeResult(run, result); err != nil {
		return outcome, err
	}
	return outcome, nil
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
