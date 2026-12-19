package domain

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

type StepType string

const (
	StepTypeAgent    StepType = "agent"
	StepTypeApproval StepType = "approval"
	StepTypeCommand  StepType = "command"
	StepTypeParallel StepType = "parallel"

	DefaultMaxStepAttempts = 1
)

type Workflow struct {
	Version     int
	Name        string
	Description string
	Steps       []WorkflowStep
}

type WorkflowStep struct {
	ID      string
	Type    StepType
	Harness string
	// HarnessParams are extra launch arguments for the step's harness. A
	// step that names its own harness gets only these, never the defaults'.
	HarnessParams []string
	Model         string
	Thinking      string
	Prompt        string
	PromptFile    string
	Title         string
	Message       string
	Run           string
	MaxAttempts   int
	// Steps are the children of a parallel group: agent or command steps
	// that run at the same time. Empty for every other step type.
	Steps []WorkflowStep
}

// EffectiveMaxAttempts returns the step's retry budget: the configured limit
// when positive, or DefaultMaxStepAttempts when unset in Go struct literals.
func (s WorkflowStep) EffectiveMaxAttempts() int {
	if s.MaxAttempts < 1 {
		return DefaultMaxStepAttempts
	}
	return s.MaxAttempts
}

// piThinkingLevels are the thinking levels pi accepts on its CLI. They live
// here because pi is the only harness the schema admits today; the harness
// launch adapters translate them per kind.
var piThinkingLevels = map[string]bool{
	"off": true, "minimal": true, "low": true, "medium": true,
	"high": true, "xhigh": true, "max": true,
}

type WorkflowSnapshot struct {
	Version     int
	Name        string
	Description string
	Steps       []WorkflowStep
}

func (w Workflow) Snapshot() WorkflowSnapshot {
	steps := copySteps(w.Steps)
	return WorkflowSnapshot{
		Version:     w.Version,
		Name:        w.Name,
		Description: w.Description,
		Steps:       steps,
	}
}

// RunSteps returns the steps a run executes, in workflow order: every
// top-level step, with each parallel group replaced by its children.
func (w WorkflowSnapshot) RunSteps() []WorkflowStep {
	steps := make([]WorkflowStep, 0, len(w.Steps))
	for _, step := range w.Steps {
		if step.Type == StepTypeParallel {
			steps = append(steps, step.Steps...)
			continue
		}
		steps = append(steps, step)
	}
	return steps
}

// GroupOf returns the parallel group that holds stepID, if any.
func (w WorkflowSnapshot) GroupOf(stepID string) (WorkflowStep, bool) {
	for _, step := range w.Steps {
		for _, child := range step.Steps {
			if child.ID == stepID {
				return step, true
			}
		}
	}
	return WorkflowStep{}, false
}

// Group returns the parallel group with the given id, if any.
func (w WorkflowSnapshot) Group(id string) (WorkflowStep, bool) {
	for _, step := range w.Steps {
		if step.ID == id && step.Type == StepTypeParallel {
			return step, true
		}
	}
	return WorkflowStep{}, false
}

func copySteps(steps []WorkflowStep) []WorkflowStep {
	if steps == nil {
		return nil
	}
	copied := make([]WorkflowStep, len(steps))
	for position, step := range steps {
		step.Steps = copySteps(step.Steps)
		copied[position] = step
	}
	return copied
}

func (w Workflow) Validate() error {
	if w.Version != 1 {
		return fmt.Errorf("workflow version must be 1, got %d", w.Version)
	}
	if w.Name == "" {
		return fmt.Errorf("workflow name is required")
	}
	if len(w.Steps) == 0 {
		return fmt.Errorf("workflow must contain at least one step")
	}

	seenIDs := map[string]bool{}
	previousSteps := map[string]bool{}
	for position, step := range w.Steps {
		if step.ID == "" {
			return fmt.Errorf("step %d: id is required", position+1)
		}
		if step.Type != StepTypeParallel {
			if err := validateStep(step, seenIDs, previousSteps); err != nil {
				return err
			}
			previousSteps[step.ID] = true
			continue
		}

		if err := validateParallelGroup(step, seenIDs, previousSteps); err != nil {
			return err
		}
		// Children see only the steps before their group; the steps after
		// the group see every child.
		for _, child := range step.Steps {
			previousSteps[child.ID] = true
		}
	}
	return nil
}

// validateParallelGroup checks a group and its children. A group carries no
// work of its own: only an id and at least two agent or command children.
func validateParallelGroup(group WorkflowStep, seenIDs, previousSteps map[string]bool) error {
	if seenIDs[group.ID] {
		return fmt.Errorf("step %q: duplicate id", group.ID)
	}
	seenIDs[group.ID] = true
	if group.Harness != "" || group.HarnessParams != nil || group.Model != "" || group.Thinking != "" || group.Prompt != "" || group.PromptFile != "" ||
		group.Title != "" || group.Message != "" || group.Run != "" {
		return fmt.Errorf("step %q: a parallel group only declares id, type, and steps", group.ID)
	}
	if group.MaxAttempts != 0 {
		return fmt.Errorf("step %q: max_attempts belongs on the group's children, not on the group", group.ID)
	}
	if len(group.Steps) < 2 {
		return fmt.Errorf("step %q: a parallel group needs at least two steps", group.ID)
	}
	for position, child := range group.Steps {
		if child.ID == "" {
			return fmt.Errorf("step %q: child %d: id is required", group.ID, position+1)
		}
		if child.Type != StepTypeAgent && child.Type != StepTypeCommand {
			return fmt.Errorf("step %q: child %q: a parallel group only holds agent and command steps, got %q", group.ID, child.ID, child.Type)
		}
		if err := validateStep(child, seenIDs, previousSteps); err != nil {
			return fmt.Errorf("step %q: %w", group.ID, err)
		}
	}
	return nil
}

// validateStep checks one agent, approval, or command step and records its
// id. Its templates may only reference the steps in previousSteps.
func validateStep(step WorkflowStep, seenIDs, previousSteps map[string]bool) error {
	if seenIDs[step.ID] {
		return fmt.Errorf("step %q: duplicate id", step.ID)
	}
	seenIDs[step.ID] = true
	if step.MaxAttempts < 0 {
		return fmt.Errorf("step %q: max_attempts must be at least 1, got %d", step.ID, step.MaxAttempts)
	}
	if len(step.Steps) > 0 {
		return fmt.Errorf("step %q: only parallel groups declare steps", step.ID)
	}

	var templateText string
	switch step.Type {
	case StepTypeAgent:
		if (step.Prompt == "") == (step.PromptFile == "") {
			return fmt.Errorf("step %q: exactly one of prompt or prompt_file is required", step.ID)
		}
		if filepath.IsAbs(step.PromptFile) {
			return fmt.Errorf("step %q: prompt_file must be relative to the workflow file", step.ID)
		}
		if step.Harness != "" && step.Harness != DefaultHarness {
			return fmt.Errorf("step %q: unsupported harness %q", step.ID, step.Harness)
		}
		if step.Thinking != "" && !piThinkingLevels[step.Thinking] {
			return fmt.Errorf("step %q: unsupported thinking level %q (harness %s accepts off, minimal, low, medium, high, xhigh, max)", step.ID, step.Thinking, DefaultHarness)
		}
		templateText = step.Prompt
	case StepTypeApproval:
		if step.Title == "" {
			return fmt.Errorf("step %q: approval title is required", step.ID)
		}
		if step.Harness != "" || step.HarnessParams != nil || step.Model != "" || step.Thinking != "" || step.Prompt != "" || step.PromptFile != "" {
			return fmt.Errorf("step %q: harness, harness_params, model, thinking, and prompts are only valid for agent steps", step.ID)
		}
		templateText = step.Message
	case StepTypeCommand:
		if step.Run == "" {
			return fmt.Errorf("step %q: command run value is required", step.ID)
		}
		templateText = step.Run
		if step.Harness != "" || step.HarnessParams != nil || step.Model != "" || step.Thinking != "" || step.Prompt != "" || step.PromptFile != "" {
			return fmt.Errorf("step %q: harness, harness_params, model, thinking, and prompts are only valid for agent steps", step.ID)
		}
	default:
		return fmt.Errorf("step %q: unsupported type %q", step.ID, step.Type)
	}

	if err := validateTemplate(templateText, previousSteps); err != nil {
		return fmt.Errorf("step %q: %w", step.ID, err)
	}
	return nil
}

var templateVariablePattern = regexp.MustCompile(`\{\{\s*([^{}]+?)\s*\}\}`)

func validateTemplate(text string, previousSteps map[string]bool) error {
	if strings.Contains(templateVariablePattern.ReplaceAllString(text, ""), "{{") ||
		strings.Contains(templateVariablePattern.ReplaceAllString(text, ""), "}}") {
		return fmt.Errorf("malformed template variable")
	}

	matches := templateVariablePattern.FindAllStringSubmatch(text, -1)
	for _, match := range matches {
		variable := strings.TrimSpace(match[1])
		if variable == "task.input" || variable == "project.name" {
			continue
		}
		if strings.HasPrefix(variable, "steps.") && strings.HasSuffix(variable, ".summary") {
			stepID := strings.TrimSuffix(strings.TrimPrefix(variable, "steps."), ".summary")
			if previousSteps[stepID] {
				continue
			}
			return fmt.Errorf("variable %q must reference a previous step", variable)
		}
		return fmt.Errorf("unknown template variable %q", variable)
	}
	return nil
}
