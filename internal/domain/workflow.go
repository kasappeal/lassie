package domain

import (
	"fmt"
	"regexp"
	"strings"
)

type StepType string

const (
	StepTypeAgent    StepType = "agent"
	StepTypeApproval StepType = "approval"
	StepTypeCommand  StepType = "command"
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
	Model   string
	Prompt  string
	Title   string
	Message string
	Run     string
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

		var templateText string
		switch step.Type {
		case StepTypeAgent:
			if step.Prompt == "" {
				return fmt.Errorf("step %q: agent prompt is required", step.ID)
			}
			if step.Harness != "" && step.Harness != DefaultHarness {
				return fmt.Errorf("step %q: unsupported harness %q", step.ID, step.Harness)
			}
			templateText = step.Prompt
		case StepTypeApproval:
			if step.Title == "" {
				return fmt.Errorf("step %q: approval title is required", step.ID)
			}
			if step.Harness != "" || step.Model != "" {
				return fmt.Errorf("step %q: harness and model are only valid for agent steps", step.ID)
			}
			templateText = step.Message
		case StepTypeCommand:
			if step.Run == "" {
				return fmt.Errorf("step %q: command run value is required", step.ID)
			}
			if step.Harness != "" || step.Model != "" {
				return fmt.Errorf("step %q: harness and model are only valid for agent steps", step.ID)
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
