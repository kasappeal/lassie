package domain

import (
	"fmt"
	"path/filepath"
)

const (
	DefaultMaxParallelRuns = 2
	DefaultHarness         = "pi"
	DefaultExecutor        = "fake"
)

// Supported executors. "fake" runs the deterministic fake executor; "herdr"
// drives real pi sessions through the Herdr CLI.
const (
	ExecutorFake  = "fake"
	ExecutorHerdr = "herdr"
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
	Name     string
	Path     string
	Worktree *bool
}

// WorktreeMode is the resolved worktree setting of a project. WorktreeAuto
// (the zero value) means the setting was not declared: worktrees apply to git
// repositories and git-less projects run directly in their path.
type WorktreeMode int

const (
	WorktreeAuto WorktreeMode = iota
	WorktreeAlways
	WorktreeNever
)

func (p Project) WorktreeMode() WorktreeMode {
	switch {
	case p.Worktree == nil:
		return WorktreeAuto
	case *p.Worktree:
		return WorktreeAlways
	default:
		return WorktreeNever
	}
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
	switch c.Defaults.Executor {
	case ExecutorFake, ExecutorHerdr:
	default:
		return fmt.Errorf("default executor must be %q or %q, got %q", ExecutorFake, ExecutorHerdr, c.Defaults.Executor)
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
