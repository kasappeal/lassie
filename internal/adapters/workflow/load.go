// Package workflow loads Lassie's YAML workflow definitions.
package workflow

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/kasappeal/lassie/internal/domain"
	"gopkg.in/yaml.v3"
)

type fileStep struct {
	ID            string     `yaml:"id"`
	Type          string     `yaml:"type"`
	Harness       string     `yaml:"harness"`
	HarnessParams []string   `yaml:"harness_params"`
	Model         string     `yaml:"model"`
	Thinking      string     `yaml:"thinking"`
	Prompt        string     `yaml:"prompt"`
	PromptFile    string     `yaml:"prompt_file"`
	Title         string     `yaml:"title"`
	Message       string     `yaml:"message"`
	Run           string     `yaml:"run"`
	MaxAttempts   *int       `yaml:"max_attempts"`
	Steps         []fileStep `yaml:"steps"`
}

type fileWorkflow struct {
	Version     int        `yaml:"version"`
	Name        string     `yaml:"name"`
	Description string     `yaml:"description"`
	Steps       []fileStep `yaml:"steps"`
}

func (raw fileWorkflow) domainWorkflow() (domain.Workflow, error) {
	steps, err := domainSteps(raw.Steps)
	if err != nil {
		return domain.Workflow{}, err
	}
	return domain.Workflow{
		Version:     raw.Version,
		Name:        raw.Name,
		Description: raw.Description,
		Steps:       steps,
	}, nil
}

func domainSteps(raw []fileStep) ([]domain.WorkflowStep, error) {
	steps := make([]domain.WorkflowStep, 0, len(raw))
	for _, step := range raw {
		maxAttempts := domain.DefaultMaxStepAttempts
		if domain.StepType(step.Type) == domain.StepTypeParallel {
			// A group has no retry budget of its own; its children do.
			maxAttempts = 0
			if step.MaxAttempts != nil {
				return nil, fmt.Errorf("step %q: max_attempts belongs on the group's children, not on the group", step.ID)
			}
		}
		if step.MaxAttempts != nil {
			if *step.MaxAttempts < 1 {
				return nil, fmt.Errorf("step %q: max_attempts must be at least 1, got %d", step.ID, *step.MaxAttempts)
			}
			maxAttempts = *step.MaxAttempts
		}
		var children []domain.WorkflowStep
		if step.Steps != nil {
			var err error
			if children, err = domainSteps(step.Steps); err != nil {
				return nil, fmt.Errorf("step %q: %w", step.ID, err)
			}
		}
		steps = append(steps, domain.WorkflowStep{
			ID:            step.ID,
			Type:          domain.StepType(step.Type),
			Harness:       step.Harness,
			HarnessParams: step.HarnessParams,
			Model:         step.Model,
			Thinking:      step.Thinking,
			Prompt:        step.Prompt,
			PromptFile:    step.PromptFile,
			Title:         step.Title,
			Message:       step.Message,
			Run:           step.Run,
			MaxAttempts:   maxAttempts,
			Steps:         children,
		})
	}
	return steps, nil
}

// Load reads and validates a workflow from path.
func Load(path string) (domain.Workflow, error) {
	file, err := os.Open(path)
	if err != nil {
		return domain.Workflow{}, fmt.Errorf("open workflow %q: %w", path, err)
	}
	defer file.Close()

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)

	var raw fileWorkflow
	if err := decoder.Decode(&raw); err != nil {
		return domain.Workflow{}, fmt.Errorf("decode workflow %q: %w", path, err)
	}

	workflow, err := raw.domainWorkflow()
	if err != nil {
		return domain.Workflow{}, fmt.Errorf("validate workflow %q: %w", path, err)
	}
	if err := workflow.Validate(); err != nil {
		return domain.Workflow{}, fmt.Errorf("validate workflow %q: %w", path, err)
	}
	return workflow, nil
}

// Snapshot loads a workflow and resolves its prompt files.
func Snapshot(path string) (domain.WorkflowSnapshot, error) {
	workflow, err := Load(path)
	if err != nil {
		return domain.WorkflowSnapshot{}, err
	}

	if err := resolvePromptFiles(filepath.Dir(path), workflow.Steps); err != nil {
		return domain.WorkflowSnapshot{}, err
	}

	if err := workflow.Validate(); err != nil {
		return domain.WorkflowSnapshot{}, fmt.Errorf("validate resolved workflow %q: %w", path, err)
	}
	return workflow.Snapshot(), nil
}

// resolvePromptFiles replaces each prompt_file, including those of parallel
// group children, with the file's content.
func resolvePromptFiles(dir string, steps []domain.WorkflowStep) error {
	for position, step := range steps {
		if err := resolvePromptFiles(dir, step.Steps); err != nil {
			return err
		}
		if step.PromptFile == "" {
			continue
		}
		path, err := domain.PromptFilePath(dir, step.PromptFile)
		if err != nil {
			return fmt.Errorf("read prompt for step %q: %w", step.ID, err)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read prompt for step %q: %w", step.ID, err)
		}
		steps[position].Prompt = string(content)
		steps[position].PromptFile = ""
	}
	return nil
}
