// Package workflowyaml loads Collie's YAML workflow definitions.
package workflowyaml

import (
	"fmt"
	"os"

	"github.com/kasappeal/Collie/internal/domain"
	"gopkg.in/yaml.v3"
)

type fileStep struct {
	ID      string `yaml:"id"`
	Type    string `yaml:"type"`
	Harness string `yaml:"harness"`
	Model   string `yaml:"model"`
	Prompt  string `yaml:"prompt"`
	Title   string `yaml:"title"`
	Message string `yaml:"message"`
	Run     string `yaml:"run"`
}

type fileWorkflow struct {
	Version     int        `yaml:"version"`
	Name        string     `yaml:"name"`
	Description string     `yaml:"description"`
	Steps       []fileStep `yaml:"steps"`
}

func (raw fileWorkflow) domainWorkflow() domain.Workflow {
	workflow := domain.Workflow{
		Version:     raw.Version,
		Name:        raw.Name,
		Description: raw.Description,
		Steps:       make([]domain.WorkflowStep, 0, len(raw.Steps)),
	}
	for _, step := range raw.Steps {
		workflow.Steps = append(workflow.Steps, domain.WorkflowStep{
			ID:      step.ID,
			Type:    domain.StepType(step.Type),
			Harness: step.Harness,
			Model:   step.Model,
			Prompt:  step.Prompt,
			Title:   step.Title,
			Message: step.Message,
			Run:     step.Run,
		})
	}
	return workflow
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

	workflow := raw.domainWorkflow()
	if err := workflow.Validate(); err != nil {
		return domain.Workflow{}, fmt.Errorf("validate workflow %q: %w", path, err)
	}
	return workflow, nil
}
