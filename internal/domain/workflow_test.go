package domain

import "testing"

func TestWorkflowSnapshotCopiesSteps(t *testing.T) {
	workflow := Workflow{
		Version: 1,
		Name:    "quick-fix",
		Steps: []WorkflowStep{
			{ID: "implement", Type: StepTypeAgent, Prompt: "Original prompt"},
		},
	}

	snapshot := workflow.Snapshot()
	workflow.Steps[0].Prompt = "Changed prompt"

	if snapshot.Steps[0].Prompt != "Original prompt" {
		t.Fatalf("snapshot prompt = %q, want Original prompt", snapshot.Steps[0].Prompt)
	}
}

func TestWorkflowStepEffectiveMaxAttempts(t *testing.T) {
	if got := (WorkflowStep{ID: "implement", Type: StepTypeAgent, Prompt: "Fix"}).EffectiveMaxAttempts(); got != 1 {
		t.Errorf("unset MaxAttempts EffectiveMaxAttempts() = %d, want 1", got)
	}
	if got := (WorkflowStep{ID: "implement", Type: StepTypeAgent, Prompt: "Fix", MaxAttempts: 3}).EffectiveMaxAttempts(); got != 3 {
		t.Errorf("MaxAttempts 3 EffectiveMaxAttempts() = %d, want 3", got)
	}
}

func TestWorkflowValidateRejectsNegativeMaxAttempts(t *testing.T) {
	workflow := Workflow{
		Version: 1,
		Name:    "quick-fix",
		Steps: []WorkflowStep{
			{ID: "implement", Type: StepTypeAgent, Prompt: "Fix", MaxAttempts: -1},
		},
	}
	if err := workflow.Validate(); err == nil {
		t.Fatal("Validate() error = nil, want error for negative max_attempts")
	}
}
