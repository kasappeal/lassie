package domain

import (
	"fmt"
	"path/filepath"
)

const (
	DefaultMaxParallelRuns = 2
	DefaultHarness         = "pi"
	DefaultExecutor        = "herdr"
)

type Config struct {
	Version  int
	Limits   Limits
	Defaults Defaults
	Projects map[string]Project
}

type Limits struct {
	MaxParallelRuns int
}

type Defaults struct {
	Harness  string
	Executor string
	Model    string
}

type Project struct {
	Name string
	Path string
}

func (c Config) Validate() error {
	if c.Version != 1 {
		return fmt.Errorf("config version must be 1, got %d", c.Version)
	}
	if c.Limits.MaxParallelRuns < 1 {
		return fmt.Errorf("max_parallel_runs must be at least 1, got %d", c.Limits.MaxParallelRuns)
	}
	if c.Defaults.Harness == "" {
		return fmt.Errorf("default harness is required")
	}
	if c.Defaults.Executor == "" {
		return fmt.Errorf("default executor is required")
	}
	if len(c.Projects) == 0 {
		return fmt.Errorf("at least one project is required")
	}
	for name, project := range c.Projects {
		if name == "" {
			return fmt.Errorf("project name is required")
		}
		if project.Path == "" {
			return fmt.Errorf("project %q: path is required", name)
		}
		if !filepath.IsAbs(project.Path) {
			return fmt.Errorf("project %q: path must be absolute, got %q", name, project.Path)
		}
	}
	return nil
}
