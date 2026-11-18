package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/kasappeal/Collie/internal/domain"
)

func TestLoad(t *testing.T) {
	path := writeConfig(t, `
version: 1
limits:
  max_parallel_runs: 4
defaults:
  harness: pi
  executor: herdr
  model: opencode-go/kimi-k3.1-pro
projects:
  collie:
    path: /home/kas/Projects/Collie
  website:
    path: /home/kas/Projects/website
`)

	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if config.Version != 1 {
		t.Errorf("Version = %d, want 1", config.Version)
	}
	if config.Limits.MaxParallelRuns != 4 {
		t.Errorf("MaxParallelRuns = %d, want 4", config.Limits.MaxParallelRuns)
	}
	if config.Defaults.Model != "opencode-go/kimi-k3.1-pro" {
		t.Errorf("Model = %q, want configured model", config.Defaults.Model)
	}
	if len(config.Projects) != 2 {
		t.Fatalf("len(Projects) = %d, want 2", len(config.Projects))
	}
	project := config.Projects["collie"]
	if project.Name != "collie" || project.Path != "/home/kas/Projects/Collie" {
		t.Errorf("collie project = %+v, want configured name and path", project)
	}
}

func TestLoadWorktreeModes(t *testing.T) {
	path := writeConfig(t, `
version: 1
projects:
  default:
    path: /home/kas/Projects/default
  disabled:
    path: /home/kas/Projects/disabled
    worktree: false
  forced:
    path: /home/kas/Projects/forced
    worktree: true
`)

	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	modes := map[string]domain.WorktreeMode{
		"default":  domain.WorktreeAuto,
		"disabled": domain.WorktreeNever,
		"forced":   domain.WorktreeAlways,
	}
	for name, want := range modes {
		if got := config.Projects[name].WorktreeMode(); got != want {
			t.Errorf("project %q worktree mode = %v, want %v", name, got, want)
		}
	}
}

func TestLoadAppliesDefaults(t *testing.T) {
	path := writeConfig(t, `
version: 1
projects:
  collie:
    path: /home/kas/Projects/Collie
`)

	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if config.Limits.MaxParallelRuns != domain.DefaultMaxParallelRuns {
		t.Errorf("MaxParallelRuns = %d, want %d", config.Limits.MaxParallelRuns, domain.DefaultMaxParallelRuns)
	}
	if config.Defaults.Harness != domain.DefaultHarness {
		t.Errorf("Harness = %q, want %q", config.Defaults.Harness, domain.DefaultHarness)
	}
	if config.Defaults.Executor != domain.DefaultExecutor {
		t.Errorf("Executor = %q, want %q", config.Defaults.Executor, domain.DefaultExecutor)
	}
	if config.Defaults.Model != "" {
		t.Errorf("Model = %q, want empty model", config.Defaults.Model)
	}
}

func TestLoadRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "malformed YAML", content: "version: ["},
		{name: "unknown field", content: "version: 1\nunknown: true\nprojects:\n  collie:\n    path: /collie\n"},
		{name: "unsupported version", content: "version: 2\nprojects:\n  collie:\n    path: /collie\n"},
		{name: "missing projects", content: "version: 1\n"},
		{name: "empty project name", content: "version: 1\nprojects:\n  \"\":\n    path: /collie\n"},
		{name: "missing project path", content: "version: 1\nprojects:\n  collie: {}\n"},
		{name: "relative project path", content: "version: 1\nprojects:\n  collie:\n    path: Projects/Collie\n"},
		{name: "zero parallel runs", content: "version: 1\nlimits:\n  max_parallel_runs: 0\nprojects:\n  collie:\n    path: /collie\n"},
		{name: "negative parallel runs", content: "version: 1\nlimits:\n  max_parallel_runs: -1\nprojects:\n  collie:\n    path: /collie\n"},
		{name: "unknown executor", content: "version: 1\ndefaults:\n  executor: cloud\nprojects:\n  collie:\n    path: /collie\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeConfig(t, tt.content)
			if _, err := Load(path); err == nil {
				t.Fatal("Load() error = nil, want validation or decoding error")
			}
		})
	}
}

func TestLoadAcceptsConfiguredExecutors(t *testing.T) {
	for _, executor := range []string{domain.ExecutorFake, domain.ExecutorHerdr} {
		path := writeConfig(t, fmt.Sprintf("version: 1\ndefaults:\n  executor: %s\nprojects:\n  collie:\n    path: /collie\n", executor))

		config, err := Load(path)
		if err != nil {
			t.Fatalf("Load(%q) unexpected error: %v", executor, err)
		}
		if config.Defaults.Executor != executor {
			t.Errorf("executor = %q, want %q", config.Defaults.Executor, executor)
		}
	}
}

func TestLoadMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	_, err := Load(path)
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load() error = %v, want os.ErrNotExist", err)
	}
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write test config: %v", err)
	}
	return path
}
