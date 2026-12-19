package domain

import (
	"errors"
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

// PromptFilePath resolves a workflow step's prompt_file within dir, rejecting
// absolute paths and paths that escape dir.
func PromptFilePath(dir, rel string) (string, error) {
	if filepath.IsAbs(rel) {
		return "", errors.New("prompt_file must be relative to the workflow file")
	}
	clean := filepath.Clean(rel)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("prompt_file must stay within the workflow file's directory")
	}
	return filepath.Join(dir, clean), nil
}

// FieldError reports one workflow validation violation. Field uses the
// workflow field path grammar: name, description, steps[i].<yaml-field>, or
// steps[i].steps[j].<yaml-field> for parallel group children.
type FieldError struct {
	Field   string
	Message string
}

// FieldErrors collects every validation violation in rule-walk order.
func (w Workflow) FieldErrors() []FieldError {
	var errs []FieldError
	add := func(field, format string, args ...any) {
		errs = append(errs, FieldError{Field: field, Message: fmt.Sprintf(format, args...)})
	}

	if w.Version != 1 {
		add("version", "workflow version must be 1, got %d", w.Version)
	}
	if w.Name == "" {
		add("name", "workflow name is required")
	}
	if len(w.Steps) == 0 {
		add("steps", "workflow must contain at least one step")
	}

	seenIDs := map[string]bool{}
	previousSteps := map[string]bool{}
	for position, step := range w.Steps {
		base := fmt.Sprintf("steps[%d]", position)
		if step.ID == "" {
			add(base+".id", "step %d: id is required", position+1)
		}
		if step.Type != StepTypeParallel {
			validateStep(step, base, "", seenIDs, previousSteps, add)
			if step.ID != "" {
				previousSteps[step.ID] = true
			}
			continue
		}

		validateParallelGroup(step, base, seenIDs, previousSteps, add)
		// Children see only the steps before their group; the steps after
		// the group see every child.
		for _, child := range step.Steps {
			if child.ID != "" {
				previousSteps[child.ID] = true
			}
		}
	}
	return errs
}

func (w Workflow) Validate() error {
	if errs := w.FieldErrors(); len(errs) > 0 {
		return errors.New(errs[0].Message)
	}
	return nil
}

type fieldAdder func(field, format string, args ...any)

// validateParallelGroup checks a group and its children. A group carries no
// work of its own: only an id and at least two agent or command children.
func validateParallelGroup(group WorkflowStep, base string, seenIDs, previousSteps map[string]bool, add fieldAdder) {
	if group.ID != "" {
		if seenIDs[group.ID] {
			add(base+".id", "step %q: duplicate id", group.ID)
		}
		seenIDs[group.ID] = true
	}
	if group.Harness != "" || group.HarnessParams != nil || group.Model != "" || group.Thinking != "" || group.Prompt != "" || group.PromptFile != "" ||
		group.Title != "" || group.Message != "" || group.Run != "" {
		add(base, "step %q: a parallel group only declares id, type, and steps", group.ID)
	}
	if group.MaxAttempts != 0 {
		add(base+".max_attempts", "step %q: max_attempts belongs on the group's children, not on the group", group.ID)
	}
	if len(group.Steps) < 2 {
		add(base+".steps", "step %q: a parallel group needs at least two steps", group.ID)
	}
	for position, child := range group.Steps {
		childBase := fmt.Sprintf("%s.steps[%d]", base, position)
		if child.ID == "" {
			add(childBase+".id", "step %q: child %d: id is required", group.ID, position+1)
		}
		if child.Type != StepTypeAgent && child.Type != StepTypeCommand {
			add(childBase+".type", "step %q: child %q: a parallel group only holds agent and command steps, got %q", group.ID, child.ID, child.Type)
			continue
		}
		validateStep(child, childBase, fmt.Sprintf("step %q: ", group.ID), seenIDs, previousSteps, add)
	}
}

// validateStep checks one agent, approval, or command step and records its
// id. Its templates may only reference the steps in previousSteps.
func validateStep(step WorkflowStep, base, prefix string, seenIDs, previousSteps map[string]bool, add fieldAdder) {
	emit := func(field, format string, args ...any) {
		add(field, prefix+format, args...)
	}
	if step.ID != "" {
		if seenIDs[step.ID] {
			emit(base+".id", "step %q: duplicate id", step.ID)
		}
		seenIDs[step.ID] = true
	}
	if step.MaxAttempts < 0 {
		emit(base+".max_attempts", "step %q: max_attempts must be at least 1, got %d", step.ID, step.MaxAttempts)
	}
	if len(step.Steps) > 0 {
		emit(base+".steps", "step %q: only parallel groups declare steps", step.ID)
	}

	var templateText string
	templateField := ""
	switch step.Type {
	case StepTypeAgent:
		if (step.Prompt == "") == (step.PromptFile == "") {
			emit(base+".prompt", "step %q: exactly one of prompt or prompt_file is required", step.ID)
		}
		if step.PromptFile != "" {
			if _, err := PromptFilePath("", step.PromptFile); err != nil {
				emit(base+".prompt_file", "step %q: %v", step.ID, err)
			}
		}
		if step.Harness != "" && step.Harness != DefaultHarness {
			emit(base+".harness", "step %q: unsupported harness %q", step.ID, step.Harness)
		}
		if step.Thinking != "" && !piThinkingLevels[step.Thinking] {
			emit(base+".thinking", "step %q: unsupported thinking level %q (harness %s accepts off, minimal, low, medium, high, xhigh, max)", step.ID, step.Thinking, DefaultHarness)
		}
		templateText = step.Prompt
		templateField = base + ".prompt"
	case StepTypeApproval:
		if step.Title == "" {
			emit(base+".title", "step %q: approval title is required", step.ID)
		}
		if step.Harness != "" || step.HarnessParams != nil || step.Model != "" || step.Thinking != "" || step.Prompt != "" || step.PromptFile != "" {
			emit(base, "step %q: harness, harness_params, model, thinking, and prompts are only valid for agent steps", step.ID)
		}
		templateText = step.Message
		templateField = base + ".message"
	case StepTypeCommand:
		if step.Run == "" {
			emit(base+".run", "step %q: command run value is required", step.ID)
		}
		templateText = step.Run
		templateField = base + ".run"
		if step.Harness != "" || step.HarnessParams != nil || step.Model != "" || step.Thinking != "" || step.Prompt != "" || step.PromptFile != "" {
			emit(base, "step %q: harness, harness_params, model, thinking, and prompts are only valid for agent steps", step.ID)
		}
	default:
		emit(base+".type", "step %q: unsupported type %q", step.ID, step.Type)
	}

	if templateField != "" {
		if err := validateTemplate(templateText, previousSteps); err != nil {
			emit(templateField, "step %q: %s", step.ID, err)
		}
	}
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
