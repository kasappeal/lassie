// Package workflow loads Collie's YAML workflow definitions.
package workflow

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/kasappeal/Collie/internal/domain"
	"gopkg.in/yaml.v3"
)

type fileStep struct {
	ID          string `yaml:"id"`
	Type        string `yaml:"type"`
	Harness     string `yaml:"harness"`
	Model       string `yaml:"model"`
	Thinking    string `yaml:"thinking"`
	Prompt      string `yaml:"prompt"`
	PromptFile  string `yaml:"prompt_file"`
	Title       string `yaml:"title"`
	Message     string `yaml:"message"`
	Run         string `yaml:"run"`
	MaxAttempts *int   `yaml:"max_attempts"`
}

type fileWorkflow struct {
	Version     int        `yaml:"version"`
	Name        string     `yaml:"name"`
	Description string     `yaml:"description"`
	Steps       []fileStep `yaml:"steps"`
}

func (raw fileWorkflow) domainWorkflow() (domain.Workflow, error) {
	workflow := domain.Workflow{
		Version:     raw.Version,
		Name:        raw.Name,
		Description: raw.Description,
		Steps:       make([]domain.WorkflowStep, 0, len(raw.Steps)),
	}
	for _, step := range raw.Steps {
		maxAttempts := domain.DefaultMaxStepAttempts
		if step.MaxAttempts != nil {
			if *step.MaxAttempts < 1 {
				return domain.Workflow{}, fmt.Errorf("step %q: max_attempts must be at least 1, got %d", step.ID, *step.MaxAttempts)
			}
			maxAttempts = *step.MaxAttempts
		}
		workflow.Steps = append(workflow.Steps, domain.WorkflowStep{
			ID:          step.ID,
			Type:        domain.StepType(step.Type),
			Harness:     step.Harness,
			Model:       step.Model,
			Thinking:    step.Thinking,
			Prompt:      step.Prompt,
			PromptFile:  step.PromptFile,
			Title:       step.Title,
			Message:     step.Message,
			Run:         step.Run,
			MaxAttempts: maxAttempts,
		})
	}
	return workflow, nil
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

	for position, step := range workflow.Steps {
		if step.PromptFile == "" {
			continue
		}
		promptPath := filepath.Join(filepath.Dir(path), step.PromptFile)
		content, err := os.ReadFile(promptPath)
		if err != nil {
			return domain.WorkflowSnapshot{}, fmt.Errorf("read prompt for step %q: %w", step.ID, err)
		}
		workflow.Steps[position].Prompt = string(content)
		workflow.Steps[position].PromptFile = ""
	}

	if err := workflow.Validate(); err != nil {
		return domain.WorkflowSnapshot{}, fmt.Errorf("validate resolved workflow %q: %w", path, err)
	}
	return workflow.Snapshot(), nil
}
