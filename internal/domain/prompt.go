package domain

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInvalidPromptTemplate reports a prompt that cannot be rendered with the
// variables the run provides.
var ErrInvalidPromptTemplate = errors.New("invalid prompt template")

// PromptContext carries the values a prompt template may reference when a run
// executes a step.
type PromptContext struct {
	TaskInput     string
	ProjectName   string
	StepSummaries map[string]string
}

// RenderPrompt substitutes the template variables of a workflow prompt.
// Only the variables validated at load time are accepted: task.input,
// project.name, and steps.<id>.summary for steps that already have a summary.
func RenderPrompt(text string, context PromptContext) (string, error) {
	matches := templateVariablePattern.FindAllStringSubmatchIndex(text, -1)
	if malformedBraces(text, templateVariablePattern, matches) {
		return "", fmt.Errorf("%w: malformed template variable", ErrInvalidPromptTemplate)
	}

	var rendered strings.Builder
	last := 0
	for _, match := range matches {
		rendered.WriteString(text[last:match[0]])
		replacement, err := variableValue(match, text, context)
		if err != nil {
			return "", err
		}
		rendered.WriteString(replacement)
		last = match[1]
	}
	rendered.WriteString(text[last:])
	return rendered.String(), nil
}

// variableValue resolves one {{ variable }} match against the context.
func variableValue(match []int, text string, context PromptContext) (string, error) {
	variable := strings.TrimSpace(text[match[2]:match[3]])
	switch {
	case variable == "task.input":
		return context.TaskInput, nil
	case variable == "project.name":
		return context.ProjectName, nil
	case strings.HasPrefix(variable, "steps.") && strings.HasSuffix(variable, ".summary"):
		stepID := strings.TrimSuffix(strings.TrimPrefix(variable, "steps."), ".summary")
		summary, ok := context.StepSummaries[stepID]
		if !ok {
			return "", fmt.Errorf(
				"%w: step %q has no summary yet, so %q cannot be rendered",
				ErrInvalidPromptTemplate, stepID, variable,
			)
		}
		return summary, nil
	default:
		return "", fmt.Errorf("%w: unknown variable %q", ErrInvalidPromptTemplate, variable)
	}
}

// malformedBraces reports text that contains brace pairs the template grammar
// does not recognize, like "{{ typo! }}" or an unclosed "{{".
func malformedBraces(text string, pattern *regexp.Regexp, matches [][]int) bool {
	var withoutVariables strings.Builder
	last := 0
	for _, match := range matches {
		withoutVariables.WriteString(text[last:match[0]])
		last = match[1]
	}
	withoutVariables.WriteString(text[last:])
	return strings.Contains(withoutVariables.String(), "{{") ||
		strings.Contains(withoutVariables.String(), "}}")
}
