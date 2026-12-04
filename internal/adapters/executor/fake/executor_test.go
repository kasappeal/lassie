package fake_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/executor/fake"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type reportCall struct {
	stepID string
	status string
}

type stubDriver struct {
	briefings []app.CoordinatorBriefing
	selected  []string
	started   []string
	waited    []string
	reported  []reportCall
}

func (s *stubDriver) Briefing(ctx context.Context, runID string) (app.CoordinatorBriefing, error) {
	if len(s.briefings) == 0 {
		return app.CoordinatorBriefing{}, fmt.Errorf("no briefing left")
	}
	briefing := s.briefings[0]
	if len(s.briefings) > 1 {
		s.briefings = s.briefings[1:]
	}
	return briefing, nil
}

func (s *stubDriver) SelectWorkflow(ctx context.Context, runID, name, reason string, title ...string) error {
	s.selected = append(s.selected, name)
	return nil
}

func (s *stubDriver) StartStep(ctx context.Context, runID, stepID, prompt string) (app.StepStart, error) {
	s.started = append(s.started, stepID)
	return app.StepStart{Kind: "agent"}, nil
}

func (s *stubDriver) WaitStep(ctx context.Context, runID, stepID string) (app.WaitOutcome, error) {
	s.waited = append(s.waited, stepID)
	return app.WaitOutcome{Step: stepID, State: "done"}, nil
}

func (s *stubDriver) ReportStep(ctx context.Context, runID, stepID, status, summary, rewindTo string) error {
	s.reported = append(s.reported, reportCall{stepID: stepID, status: status})
	return nil
}

func preselectedRun(input string) domain.TaskRun {
	return domain.TaskRun{
		ID: "run-1",
		Task: domain.Task{
			ID:    "task-1",
			Input: input,
		},
		Workflow: domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
			},
		},
		Steps: []domain.StepRun{
			{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepPending},
		},
	}
}

func readResult(t *testing.T, artifacts, runID string) fake.Result {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(artifacts, runID, "result.json"))
	if err != nil {
		t.Fatalf("read result file: %v", err)
	}
	var result fake.Result
	if err := json.Unmarshal(content, &result); err != nil {
		t.Fatalf("decode result file: %v", err)
	}
	return result
}

func TestFakeExecutorExecute(t *testing.T) {
	ctx := context.Background()
	artifacts := filepath.Join(t.TempDir(), "artifacts")
	runDir := filepath.Join(t.TempDir(), "worktrees", "run-1")

	t.Run("drives a preselected workflow through the coordinator loop", func(t *testing.T) {
		driver := &stubDriver{briefings: []app.CoordinatorBriefing{{
			RunID:     "run-1",
			Workflow:  "quick-fix",
			Steps:     []app.CoordinatorStepBriefing{{ID: "implement"}},
			Workflows: []app.WorkflowBriefing{{ID: "quick-fix"}},
		}}}
		executor := fake.New(artifacts)
		executor.Coordinator = driver

		outcome, err := executor.Execute(ctx, preselectedRun("Fix the validation error"), runDir)
		if err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].StepID != "implement" {
			t.Fatalf("outcome steps = %+v, want the implement step", outcome.Steps)
		}
		if len(driver.selected) != 0 {
			t.Errorf("SelectWorkflow calls = %v, want none for a preselected run", driver.selected)
		}
		if fmt.Sprint(driver.started) != "[implement]" || fmt.Sprint(driver.waited) != "[implement]" {
			t.Errorf("started = %v waited = %v, want the implement step", driver.started, driver.waited)
		}
		if len(driver.reported) != 1 || driver.reported[0] != (reportCall{stepID: "implement", status: "succeeded"}) {
			t.Errorf("reported = %+v, want one succeeded report", driver.reported)
		}

		result := readResult(t, artifacts, "run-1")
		if result.Status != "succeeded" || result.RunID != "run-1" || result.RunDir != runDir {
			t.Errorf("result = %+v, want succeeded in the run directory", result)
		}
	})

	t.Run("triages when no workflow is selected", func(t *testing.T) {
		driver := &stubDriver{briefings: []app.CoordinatorBriefing{
			{
				RunID:     "run-1",
				Workflows: []app.WorkflowBriefing{{ID: "a"}, {ID: "b"}},
			},
			{
				RunID:    "run-1",
				Workflow: "a",
				Steps:    []app.CoordinatorStepBriefing{{ID: "first"}, {ID: "second"}},
			},
		}}
		executor := fake.New(artifacts)
		executor.Coordinator = driver

		run := preselectedRun("Fix the validation error")
		run.Workflow = domain.WorkflowSnapshot{}
		run.Steps = nil

		if _, err := executor.Execute(ctx, run, runDir); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if fmt.Sprint(driver.selected) != "[a]" {
			t.Errorf("SelectWorkflow calls = %v, want [a]", driver.selected)
		}
		if fmt.Sprint(driver.started) != "[first second]" {
			t.Errorf("started = %v, want the triaged workflow's steps", driver.started)
		}
		if len(driver.reported) != 2 || driver.reported[0].status != "succeeded" || driver.reported[1].status != "succeeded" {
			t.Errorf("reported = %+v, want two succeeded reports", driver.reported)
		}
	})

	t.Run("reports failure deterministically for marked inputs", func(t *testing.T) {
		driver := &stubDriver{briefings: []app.CoordinatorBriefing{{
			RunID:    "run-1",
			Workflow: "quick-fix",
			Steps:    []app.CoordinatorStepBriefing{{ID: "first"}, {ID: "implement"}},
		}}}
		executor := fake.New(artifacts)
		executor.Coordinator = driver

		run := preselectedRun("please fail")
		run.Workflow.Steps = []domain.WorkflowStep{
			{ID: "first", Type: domain.StepTypeAgent, Prompt: "First"},
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
		}
		run.Steps = []domain.StepRun{
			{ID: "step-1", RunID: "run-1", StepID: "first", Status: domain.StepPending},
			{ID: "step-2", RunID: "run-1", StepID: "implement", Status: domain.StepPending},
		}

		if _, err := executor.Execute(ctx, run, runDir); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(driver.reported) != 2 ||
			driver.reported[0] != (reportCall{stepID: "first", status: "succeeded"}) ||
			driver.reported[1] != (reportCall{stepID: "implement", status: "failed"}) {
			t.Errorf("reported = %+v, want first succeeded then implement failed", driver.reported)
		}
		if result := readResult(t, artifacts, "run-1"); result.Status != "failed" {
			t.Errorf("result status = %q, want failed", result.Status)
		}
	})

	t.Run("errors without a coordinator driver", func(t *testing.T) {
		_, err := fake.New(t.TempDir()).Execute(ctx, preselectedRun("Fix the validation error"), runDir)
		if err == nil || !strings.Contains(err.Error(), "coordinator driver") {
			t.Fatalf("Execute() error = %v, want the missing-driver error", err)
		}
	})
}
