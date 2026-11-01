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
