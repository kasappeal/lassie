package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestRenderPrompt(t *testing.T) {
	context := PromptContext{
		TaskInput:   "Fix the validation error",
		ProjectName: "lassie",
		StepSummaries: map[string]string{
			"plan": "the plan is to validate first",
		},
	}

	t.Run("renders every supported variable", func(t *testing.T) {
		rendered, err := RenderPrompt(
			"Task: {{ task.input }}\nProject: {{ project.name }}\nPlan: {{ steps.plan.summary }}",
			context,
		)
		if err != nil {
			t.Fatalf("RenderPrompt() unexpected error: %v", err)
		}
		want := "Task: Fix the validation error\nProject: lassie\nPlan: the plan is to validate first"
		if rendered != want {
			t.Errorf("rendered = %q, want %q", rendered, want)
		}
	})

	t.Run("renders repeated variables and tolerant whitespace", func(t *testing.T) {
		rendered, err := RenderPrompt("{{task.input}} {{ task.input  }}", context)
		if err != nil {
			t.Fatalf("RenderPrompt() unexpected error: %v", err)
		}
		if rendered != "Fix the validation error Fix the validation error" {
			t.Errorf("rendered = %q", rendered)
		}
	})

	t.Run("keeps text without variables untouched", func(t *testing.T) {
		rendered, err := RenderPrompt("Just do the work.", context)
		if err != nil {
			t.Fatalf("RenderPrompt() unexpected error: %v", err)
		}
		if rendered != "Just do the work." {
			t.Errorf("rendered = %q", rendered)
		}
	})

	t.Run("rejects unknown variables", func(t *testing.T) {
		_, err := RenderPrompt("Run {{ task.summary }} now", context)
		if !errors.Is(err, ErrInvalidPromptTemplate) {
			t.Fatalf("RenderPrompt() error = %v, want ErrInvalidPromptTemplate", err)
		}
		if !errors.Is(err, ErrInvalidPromptTemplate) || !strings.Contains(err.Error(), "task.summary") {
			t.Errorf("error = %v, want it to name the variable", err)
		}
	})

	t.Run("rejects summaries of steps without results", func(t *testing.T) {
		_, err := RenderPrompt("Plan: {{ steps.other.summary }}", context)
		if !errors.Is(err, ErrInvalidPromptTemplate) || !strings.Contains(err.Error(), `"other"`) {
			t.Fatalf("RenderPrompt() error = %v, want it to name the missing step", err)
		}
	})

	t.Run("rejects malformed braces", func(t *testing.T) {
		for _, text := range []string{"{{ oops }}", "broken {{ template", "stray }} here"} {
			if _, err := RenderPrompt(text, context); !errors.Is(err, ErrInvalidPromptTemplate) {
				t.Errorf("RenderPrompt(%q) error = %v, want ErrInvalidPromptTemplate", text, err)
			}
		}
	})
}
