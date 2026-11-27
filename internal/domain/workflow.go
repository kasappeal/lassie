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

	DefaultMaxStepAttempts = 1
)

type Workflow struct {
	Version     int
	Name        string
	Description string
	Steps       []WorkflowStep
}

type WorkflowStep struct {
	ID          string
	Type        StepType
	Harness     string
	Model       string
	Thinking    string
	Prompt      string
	PromptFile  string
	Title       string
	Message     string
	Run         string
	MaxAttempts int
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
	steps := append([]WorkflowStep(nil), w.Steps...)
	return WorkflowSnapshot{
		Version:     w.Version,
		Name:        w.Name,
		Description: w.Description,
		Steps:       steps,
	}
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

	previousSteps := make(map[string]bool, len(w.Steps))
	for position, step := range w.Steps {
		if step.ID == "" {
			return fmt.Errorf("step %d: id is required", position+1)
		}
		if previousSteps[step.ID] {
			return fmt.Errorf("step %q: duplicate id", step.ID)
		}
		if step.MaxAttempts < 0 {
			return fmt.Errorf("step %q: max_attempts must be at least 1, got %d", step.ID, step.MaxAttempts)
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
			if step.Harness != "" || step.Model != "" || step.Thinking != "" || step.Prompt != "" || step.PromptFile != "" {
				return fmt.Errorf("step %q: harness, model, thinking, and prompts are only valid for agent steps", step.ID)
			}
			templateText = step.Message
		case StepTypeCommand:
			if step.Run == "" {
				return fmt.Errorf("step %q: command run value is required", step.ID)
			}
			templateText = step.Run
			if step.Harness != "" || step.Model != "" || step.Thinking != "" || step.Prompt != "" || step.PromptFile != "" {
				return fmt.Errorf("step %q: harness, model, thinking, and prompts are only valid for agent steps", step.ID)
			}
		default:
			return fmt.Errorf("step %q: unsupported type %q", step.ID, step.Type)
		}

		if err := validateTemplate(templateText, previousSteps); err != nil {
			return fmt.Errorf("step %q: %w", step.ID, err)
		}
		previousSteps[step.ID] = true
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
