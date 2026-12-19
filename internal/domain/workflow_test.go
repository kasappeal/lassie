package domain

import (
	"strings"
	"testing"
)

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

func TestWorkflowSnapshotCopiesParallelChildren(t *testing.T) {
	workflow := Workflow{
		Version: 1,
		Name:    "verify",
		Steps: []WorkflowStep{{ID: "checks", Type: StepTypeParallel, Steps: []WorkflowStep{
			{ID: "test", Type: StepTypeCommand, Run: "make test"},
			{ID: "lint", Type: StepTypeCommand, Run: "make lint"},
		}}},
	}

	snapshot := workflow.Snapshot()
	workflow.Steps[0].Steps[0].Run = "changed"

	if snapshot.Steps[0].Steps[0].Run != "make test" {
		t.Fatalf("snapshot child run = %q, want make test", snapshot.Steps[0].Steps[0].Run)
	}
}

func TestWorkflowValidateParallelGroups(t *testing.T) {
	agent := func(id, prompt string) WorkflowStep { return WorkflowStep{ID: id, Type: StepTypeAgent, Prompt: prompt} }
	group := func(id string, children ...WorkflowStep) WorkflowStep {
		return WorkflowStep{ID: id, Type: StepTypeParallel, Steps: children}
	}

	tests := []struct {
		name    string
		steps   []WorkflowStep
		wantErr bool
	}{
		{name: "valid group", steps: []WorkflowStep{
			agent("implement", "Fix"),
			group("verify", WorkflowStep{ID: "test", Type: StepTypeCommand, Run: "make test"}, agent("review", "{{ steps.implement.summary }}")),
			agent("summarize", "{{ steps.test.summary }} {{ steps.review.summary }}"),
		}},
		{name: "fewer than two children", wantErr: true, steps: []WorkflowStep{group("verify", agent("review", "Review"))}},
		{name: "nested group", wantErr: true, steps: []WorkflowStep{
			group("verify", agent("review", "Review"), group("inner", agent("a", "A"), agent("b", "B"))),
		}},
		{name: "approval child", wantErr: true, steps: []WorkflowStep{
			group("verify", agent("review", "Review"), WorkflowStep{ID: "approve", Type: StepTypeApproval, Title: "Approve"}),
		}},
		{name: "sibling reference", wantErr: true, steps: []WorkflowStep{
			group("verify", agent("review", "Review"), agent("second", "{{ steps.review.summary }}")),
		}},
		{name: "group summary reference", wantErr: true, steps: []WorkflowStep{
			group("verify", agent("review", "Review"), agent("other", "Other")),
			agent("summarize", "{{ steps.verify.summary }}"),
		}},
		{name: "child id duplicates a top-level id", wantErr: true, steps: []WorkflowStep{
			agent("review", "Review"),
			group("verify", agent("review", "Again"), agent("other", "Other")),
		}},
		{name: "child id duplicates the group id", wantErr: true, steps: []WorkflowStep{
			group("verify", agent("verify", "Review"), agent("other", "Other")),
		}},
		{name: "group with max_attempts", wantErr: true, steps: []WorkflowStep{
			{ID: "verify", Type: StepTypeParallel, MaxAttempts: 2, Steps: []WorkflowStep{agent("a", "A"), agent("b", "B")}},
		}},
		{name: "group with a prompt", wantErr: true, steps: []WorkflowStep{
			{ID: "verify", Type: StepTypeParallel, Prompt: "x", Steps: []WorkflowStep{agent("a", "A"), agent("b", "B")}},
		}},
		{name: "steps on a non-group", wantErr: true, steps: []WorkflowStep{
			{ID: "implement", Type: StepTypeAgent, Prompt: "Fix", Steps: []WorkflowStep{agent("a", "A")}},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Workflow{Version: 1, Name: "verify", Steps: tt.steps}.Validate()
			if (err != nil) != tt.wantErr {
				t.Fatalf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestWorkflowSnapshotParallelLookups(t *testing.T) {
	snapshot := WorkflowSnapshot{Steps: []WorkflowStep{
		{ID: "implement", Type: StepTypeAgent},
		{ID: "verify", Type: StepTypeParallel, Steps: []WorkflowStep{
			{ID: "test", Type: StepTypeCommand},
			{ID: "review", Type: StepTypeAgent},
		}},
		{ID: "summarize", Type: StepTypeAgent},
	}}

	var ids []string
	for _, step := range snapshot.RunSteps() {
		ids = append(ids, step.ID)
	}
	if got := strings.Join(ids, ","); got != "implement,test,review,summarize" {
		t.Errorf("RunSteps() = %s, want implement,test,review,summarize", got)
	}
	if group, ok := snapshot.GroupOf("review"); !ok || group.ID != "verify" {
		t.Errorf("GroupOf(review) = %q, %v, want verify", group.ID, ok)
	}
	if _, ok := snapshot.GroupOf("implement"); ok {
		t.Error("GroupOf(implement) found a group for a top-level step")
	}
	if _, ok := snapshot.Group("verify"); !ok {
		t.Error("Group(verify) not found")
	}
	if _, ok := snapshot.Group("implement"); ok {
		t.Error("Group(implement) found a group for an agent step")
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

func TestWorkflowFieldErrorsCollectsAllViolations(t *testing.T) {
	workflow := Workflow{
		Version: 1,
		Name:    "verify",
		Steps: []WorkflowStep{
			{ID: "lint", Type: StepTypeAgent},
			{ID: "lint", Type: StepTypeAgent, Prompt: "{{ steps.missing.summary }}"},
			{ID: "verify", Type: StepTypeParallel, Prompt: "not allowed", MaxAttempts: 2, Steps: []WorkflowStep{
				{ID: "test", Type: StepTypeCommand},
			}},
		},
	}

	errs := workflow.FieldErrors()
	want := []struct{ field, message string }{
		{"steps[0].prompt", `step "lint": exactly one of prompt or prompt_file is required`},
		{"steps[1].id", `step "lint": duplicate id`},
		{"steps[1].prompt", `step "lint": variable "steps.missing.summary" must reference a previous step`},
		{"steps[2]", `step "verify": a parallel group only declares id, type, and steps`},
		{"steps[2].max_attempts", `step "verify": max_attempts belongs on the group's children, not on the group`},
		{"steps[2].steps", `step "verify": a parallel group needs at least two steps`},
		{"steps[2].steps[0].run", `step "verify": step "test": command run value is required`},
	}
	if len(errs) != len(want) {
		t.Fatalf("FieldErrors() returned %d errors, want %d: %#v", len(errs), len(want), errs)
	}
	for i, w := range want {
		if errs[i].Field != w.field || errs[i].Message != w.message {
			t.Errorf("FieldErrors()[%d] = %#v, want field %q message %q", i, errs[i], w.field, w.message)
		}
	}
	if err := workflow.Validate(); err == nil || err.Error() != errs[0].Message {
		t.Errorf("Validate() = %v, want first FieldError message %q", err, errs[0].Message)
	}
}

func TestWorkflowFieldErrorsTopLevelPaths(t *testing.T) {
	workflow := Workflow{
		Version: 2,
		Steps: []WorkflowStep{
			{ID: "review", Type: StepTypeParallel, Steps: []WorkflowStep{
				{ID: "", Type: StepTypeApproval, Title: "Approve"},
				{ID: "nested", Type: StepTypeParallel},
			}},
		},
	}
	errs := workflow.FieldErrors()
	fields := make(map[string]string, len(errs))
	for _, err := range errs {
		fields[err.Field] = err.Message
	}
	for _, field := range []string{
		"version", "name",
		"steps[0].steps[0].id",
		"steps[0].steps[1].type",
	} {
		if _, ok := fields[field]; !ok {
			t.Errorf("FieldErrors() missing field %q; got %#v", field, errs)
		}
	}
}
