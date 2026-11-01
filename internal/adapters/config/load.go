// Package config loads Collie's global YAML configuration.
package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/kasappeal/Collie/internal/domain"
	"gopkg.in/yaml.v3"
)

type fileLimits struct {
	MaxParallelRuns *int `yaml:"max_parallel_runs"`
}

type fileDefaults struct {
	Harness  string `yaml:"harness"`
	Executor string `yaml:"executor"`
	Model    string `yaml:"model"`
}

type fileProject struct {
	Path     string `yaml:"path"`
	Worktree *bool  `yaml:"worktree"`
}

type fileConfig struct {
	Version  int                    `yaml:"version"`
	Limits   *fileLimits            `yaml:"limits"`
	Defaults fileDefaults           `yaml:"defaults"`
	Projects map[string]fileProject `yaml:"projects"`
}

func (raw fileConfig) domainConfig() domain.Config {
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

	projects := make(map[string]domain.Project, len(raw.Projects))
	for name, project := range raw.Projects {
		projects[name] = domain.Project{
			Name:     name,
			Path:     filepath.Clean(project.Path),
			Worktree: project.Worktree,
		}
	}

	return domain.Config{
		Version: raw.Version,
		Limits: domain.Limits{
			MaxParallelRuns: maxParallelRuns,
		},
		Defaults: domain.Defaults{
			Harness:  harness,
			Executor: executor,
			Model:    raw.Defaults.Model,
		},
		Projects: projects,
	}
}

// Load reads and validates configuration from path.
func Load(path string) (domain.Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return domain.Config{}, fmt.Errorf("open config %q: %w", path, err)
	}
	defer file.Close()

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)

	var raw fileConfig
	if err := decoder.Decode(&raw); err != nil {
		return domain.Config{}, fmt.Errorf("decode config %q: %w", path, err)
	}

	config := raw.domainConfig()
	if err := config.Validate(); err != nil {
		return domain.Config{}, fmt.Errorf("validate config %q: %w", path, err)
	}
	return config, nil
}
