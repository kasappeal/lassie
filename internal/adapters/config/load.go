// Package config loads Lassie's global YAML configuration.
package config

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/kasappeal/lassie/internal/domain"
	"gopkg.in/yaml.v3"
)

type fileLimits struct {
	MaxParallelRuns *int `yaml:"max_parallel_runs"`
}

type fileCoordinatorDefaults struct {
	Harness       string   `yaml:"harness"`
	HarnessParams []string `yaml:"harness_params"`
	Model         string   `yaml:"model"`
	Thinking      string   `yaml:"thinking"`
	MaxDeaths     *int     `yaml:"max_deaths"`
	CloseTabs     *bool    `yaml:"close_tabs"`
}

type fileDefaults struct {
	Harness        string                   `yaml:"harness"`
	HarnessParams  []string                 `yaml:"harness_params"`
	Executor       string                   `yaml:"executor"`
	Model          string                   `yaml:"model"`
	Thinking       string                   `yaml:"thinking"`
	SetupScript    string                   `yaml:"setup_script"`
	StepScript     string                   `yaml:"step_script"`
	TeardownScript string                   `yaml:"teardown_script"`
	Coordinator    *fileCoordinatorDefaults `yaml:"coordinator"`
}

// fileCoordinator is one entry of the coordinators registry.
type fileCoordinator struct {
	Prompt        string   `yaml:"prompt"`
	PromptFile    string   `yaml:"prompt_file"`
	Harness       string   `yaml:"harness"`
	HarnessParams []string `yaml:"harness_params"`
	Model         string   `yaml:"model"`
	Thinking      string   `yaml:"thinking"`
	MaxDeaths     *int     `yaml:"max_deaths"`
	CloseTabs     *bool    `yaml:"close_tabs"`
}

type fileProject struct {
	Path           string   `yaml:"path"`
	Worktree       *bool    `yaml:"worktree"`
	Coordinator    string   `yaml:"coordinator"`
	Workflows      []string `yaml:"workflows"`
	SetupScript    string   `yaml:"setup_script"`
	StepScript     string   `yaml:"step_script"`
	TeardownScript string   `yaml:"teardown_script"`
}

type fileConfig struct {
	Version      int                        `yaml:"version"`
	Limits       *fileLimits                `yaml:"limits"`
	Defaults     fileDefaults               `yaml:"defaults"`
	Coordinators map[string]fileCoordinator `yaml:"coordinators"`
	Projects     map[string]fileProject     `yaml:"projects"`
}

func (raw fileConfig) domainConfig(configDir string) domain.Config {
	maxParallelRuns := domain.DefaultMaxParallelRuns
	if raw.Limits != nil && raw.Limits.MaxParallelRuns != nil {
		maxParallelRuns = *raw.Limits.MaxParallelRuns
	}

	harness := raw.Defaults.Harness
	if harness == "" {
		harness = domain.DefaultHarness
	}
	executor := raw.Defaults.Executor
	if executor == "" {
		executor = domain.DefaultExecutor
	}

	coordinatorDefaults := domain.CoordinatorDefaults{
		Harness:   domain.DefaultHarness,
		Model:     raw.Defaults.Model,
		Thinking:  raw.Defaults.Thinking,
		MaxDeaths: domain.DefaultMaxCoordinatorDeaths,
		CloseTabs: domain.DefaultCoordinatorCloseTabs,
	}
	if raw.Defaults.Coordinator != nil {
		if raw.Defaults.Coordinator.Harness != "" {
			coordinatorDefaults.Harness = raw.Defaults.Coordinator.Harness
		}
		coordinatorDefaults.HarnessParams = raw.Defaults.Coordinator.HarnessParams
		if raw.Defaults.Coordinator.Model != "" {
			coordinatorDefaults.Model = raw.Defaults.Coordinator.Model
		}
		if raw.Defaults.Coordinator.Thinking != "" {
			coordinatorDefaults.Thinking = raw.Defaults.Coordinator.Thinking
		}
		if raw.Defaults.Coordinator.MaxDeaths != nil {
			coordinatorDefaults.MaxDeaths = *raw.Defaults.Coordinator.MaxDeaths
		}
		if raw.Defaults.Coordinator.CloseTabs != nil {
			coordinatorDefaults.CloseTabs = *raw.Defaults.Coordinator.CloseTabs
		}
	}

	coordinators := make(map[string]domain.Coordinator, len(raw.Coordinators))
	for id, coordinator := range raw.Coordinators {
		harness := coordinator.Harness
		if harness == "" {
			harness = coordinatorDefaults.Harness
		}
		// Params belong to the harness declared beside them: naming a
		// harness drops the inherited params.
		harnessParams := coordinator.HarnessParams
		if coordinator.Harness == "" && harnessParams == nil {
			harnessParams = coordinatorDefaults.HarnessParams
		}
		maxDeaths := coordinatorDefaults.MaxDeaths
		if coordinator.MaxDeaths != nil {
			maxDeaths = *coordinator.MaxDeaths
		}
		closeTabs := coordinatorDefaults.CloseTabs
		if coordinator.CloseTabs != nil {
			closeTabs = *coordinator.CloseTabs
		}
		model := coordinator.Model
		if model == "" {
			model = coordinatorDefaults.Model
		}
		thinking := coordinator.Thinking
		if thinking == "" {
			thinking = coordinatorDefaults.Thinking
		}
		coordinators[id] = domain.Coordinator{
			ID:            id,
			Prompt:        coordinator.Prompt,
			PromptFile:    coordinator.PromptFile,
			Harness:       harness,
			HarnessParams: harnessParams,
			Model:         model,
			Thinking:      thinking,
			MaxDeaths:     maxDeaths,
			CloseTabs:     closeTabs,
		}
	}

	defaultSetupScript := resolveScriptPath(configDir, raw.Defaults.SetupScript)
	defaultStepScript := resolveScriptPath(configDir, raw.Defaults.StepScript)
	defaultTeardownScript := resolveScriptPath(configDir, raw.Defaults.TeardownScript)

	projects := make(map[string]domain.Project, len(raw.Projects))
	for name, project := range raw.Projects {
		projectPath := filepath.Clean(project.Path)
		setupScript := defaultSetupScript
		if project.SetupScript != "" {
			setupScript = resolveScriptPath(projectPath, project.SetupScript)
		}
		stepScript := defaultStepScript
		if project.StepScript != "" {
			stepScript = resolveScriptPath(projectPath, project.StepScript)
		}
		teardownScript := defaultTeardownScript
		if project.TeardownScript != "" {
			teardownScript = resolveScriptPath(projectPath, project.TeardownScript)
		}
		projects[name] = domain.Project{
			Name:           name,
			Path:           projectPath,
			Worktree:       project.Worktree,
			Coordinator:    project.Coordinator,
			Workflows:      project.Workflows,
			SetupScript:    setupScript,
			StepScript:     stepScript,
			TeardownScript: teardownScript,
		}
	}

	return domain.Config{
		Version: raw.Version,
		Limits: domain.Limits{
			MaxParallelRuns: maxParallelRuns,
		},
		Defaults: domain.Defaults{
			Harness:        harness,
			HarnessParams:  raw.Defaults.HarnessParams,
			Executor:       executor,
			Model:          raw.Defaults.Model,
			Thinking:       raw.Defaults.Thinking,
			SetupScript:    defaultSetupScript,
			StepScript:     defaultStepScript,
			TeardownScript: defaultTeardownScript,
			Coordinator:    coordinatorDefaults,
		},
		Coordinators: coordinators,
		Projects:     projects,
	}
}

func resolveScriptPath(baseDir, script string) string {
	if script == "" {
		return ""
	}
	if filepath.IsAbs(script) {
		return filepath.Clean(script)
	}
	if !filepath.IsAbs(baseDir) {
		return script
	}
	return filepath.Join(baseDir, script)
}

// Load reads and validates configuration from path.
func Load(path string) (domain.Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return domain.Config{}, fmt.Errorf("open config %q: %w", path, err)
	}
	defer file.Close()

	data, err := io.ReadAll(file)
	if err != nil {
		return domain.Config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	return parseConfigBytes(path, data)
}

// parseConfigBytes decodes and validates configuration bytes as if they were
// stored at path (so relative prompt_file and script paths resolve from the
// config file's directory).
func parseConfigBytes(path string, data []byte) (domain.Config, error) {
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)

	var raw fileConfig
	if err := decoder.Decode(&raw); err != nil {
		return domain.Config{}, fmt.Errorf("decode config %q: %w", path, err)
	}

	config := raw.domainConfig(filepath.Dir(path))
	if err := config.Validate(); err != nil {
		return domain.Config{}, fmt.Errorf("validate config %q: %w", path, err)
	}
	return config, nil
}
