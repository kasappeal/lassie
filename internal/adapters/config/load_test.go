package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/domain"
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
  lassie:
    path: /home/kas/Projects/Lassie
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
	project := config.Projects["lassie"]
	if project.Name != "lassie" || project.Path != "/home/kas/Projects/Lassie" {
		t.Errorf("lassie project = %+v, want configured name and path", project)
	}
}

func TestLoadCoordinators(t *testing.T) {
	path := writeConfig(t, `
version: 1
limits:
  max_parallel_runs: 2
defaults:
  executor: herdr
  coordinator:
    harness: pi
    model: opencode-go/kimi-k3.1-pro
    max_deaths: 3
coordinators:
  builder:
    prompt_file: coordinators/builder.md
  inline:
    prompt: You are a careful manager.
    harness: pi
    max_deaths: 5
    close_tabs: false
projects:
  lassie:
    path: /home/kas/Projects/Lassie
    coordinator: builder
    workflows: [quick-fix, refactor]
  website:
    path: /home/kas/Projects/website
`)

	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	defaults := config.Defaults.Coordinator
	if defaults.MaxDeaths != 3 || defaults.Harness != "pi" || !defaults.CloseTabs {
		t.Errorf("coordinator defaults = %+v, want pi harness with max_deaths 3 and close_tabs true", defaults)
	}

	builder := config.Coordinators["builder"]
	if builder.PromptFile != "coordinators/builder.md" || builder.Prompt != "" {
		t.Errorf("builder = %+v, want the prompt_file coordinator", builder)
	}
	if builder.Harness != "pi" || builder.Model != "opencode-go/kimi-k3.1-pro" || builder.MaxDeaths != 3 || !builder.CloseTabs {
		t.Errorf("builder = %+v, want inherited harness, model, max_deaths, and close_tabs", builder)
	}
	inline := config.Coordinators["inline"]
	if inline.Prompt == "" || inline.Harness != "pi" || inline.MaxDeaths != 5 || inline.CloseTabs {
		t.Errorf("inline = %+v, want the inline prompt and explicit overrides", inline)
	}

	lassie := config.Projects["lassie"]
	if lassie.Coordinator != "builder" {
		t.Errorf("lassie coordinator = %q, want %q", lassie.Coordinator, "builder")
	}
	workflows := map[string]bool{"quick-fix": false, "refactor": false}
	for _, name := range lassie.Workflows {
		workflows[name] = true
	}
	for name, found := range workflows {
		if !found {
			t.Errorf("lassie allowlist = %v, want %q in it", lassie.Workflows, name)
		}
	}
	if website := config.Projects["website"]; website.Coordinator != "" || len(website.Workflows) != 0 {
		t.Errorf("website = %+v, want no coordinator reference and no allowlist", website)
	}
}

func TestLoadCoordinatorThinkingDefaults(t *testing.T) {
	t.Run("defaults.thinking seeds coordinator defaults when defaults.coordinator.thinking is unset", func(t *testing.T) {
		path := writeConfig(t, `
version: 1
defaults:
  thinking: medium
coordinators:
  inherited:
    prompt: You are a careful manager.
  explicit:
    prompt: You are a fast manager.
    thinking: low
projects:
  lassie:
    path: /home/kas/Projects/Lassie
`)

		config, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		if got := config.Defaults.Thinking; got != "medium" {
			t.Errorf("defaults thinking = %q, want %q", got, "medium")
		}
		if got := config.Defaults.Coordinator.Thinking; got != "medium" {
			t.Errorf("coordinator defaults thinking = %q, want %q", got, "medium")
		}
		if got := config.Coordinators["inherited"].Thinking; got != "medium" {
			t.Errorf("inherited thinking = %q, want %q", got, "medium")
		}
		if got := config.Coordinators["explicit"].Thinking; got != "low" {
			t.Errorf("explicit thinking = %q, want %q", got, "low")
		}
	})

	t.Run("defaults.coordinator.thinking overrides defaults.thinking and coordinator thinking overrides both", func(t *testing.T) {
		path := writeConfig(t, `
version: 1
defaults:
  thinking: medium
  coordinator:
    model: opencode-go/kimi-k3.1-pro
    thinking: high
coordinators:
  inherited:
    prompt: You are a careful manager.
  explicit:
    prompt: You are a fast manager.
    thinking: low
projects:
  lassie:
    path: /home/kas/Projects/Lassie
`)

		config, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		if got := config.Defaults.Thinking; got != "medium" {
			t.Errorf("defaults thinking = %q, want %q", got, "medium")
		}
		if got := config.Defaults.Coordinator.Thinking; got != "high" {
			t.Errorf("coordinator defaults thinking = %q, want %q", got, "high")
		}
		if got := config.Coordinators["inherited"].Thinking; got != "high" {
			t.Errorf("inherited thinking = %q, want the defaults thinking %q", got, "high")
		}
		if got := config.Coordinators["explicit"].Thinking; got != "low" {
			t.Errorf("explicit thinking = %q, want its own %q", got, "low")
		}
	})
}

func TestLoadCoordinatorModelDefaults(t *testing.T) {
	t.Run("defaults.model seeds coordinator defaults when defaults.coordinator.model is unset", func(t *testing.T) {
		path := writeConfig(t, `
version: 1
defaults:
  model: opencode-go/glm-5.3-flash
coordinators:
  inherited:
    prompt: You are a careful manager.
projects:
  lassie:
    path: /home/kas/Projects/Lassie
`)

		config, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		if got := config.Defaults.Model; got != "opencode-go/glm-5.3-flash" {
			t.Errorf("defaults model = %q, want %q", got, "opencode-go/glm-5.3-flash")
		}
		if got := config.Defaults.Coordinator.Model; got != "opencode-go/glm-5.3-flash" {
			t.Errorf("coordinator defaults model = %q, want %q", got, "opencode-go/glm-5.3-flash")
		}
		if got := config.Coordinators["inherited"].Model; got != "opencode-go/glm-5.3-flash" {
			t.Errorf("inherited model = %q, want %q", got, "opencode-go/glm-5.3-flash")
		}
	})

	t.Run("defaults.coordinator.model overrides defaults.model", func(t *testing.T) {
		path := writeConfig(t, `
version: 1
defaults:
  model: opencode-go/glm-5.3-flash
  coordinator:
    model: opencode-go/kimi-k3.1-pro
coordinators:
  inherited:
    prompt: You are a careful manager.
  explicit:
    prompt: You are a fast manager.
    model: opencode-go/kimi-k2
projects:
  lassie:
    path: /home/kas/Projects/Lassie
`)

		config, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		if got := config.Defaults.Coordinator.Model; got != "opencode-go/kimi-k3.1-pro" {
			t.Errorf("coordinator defaults model = %q, want %q", got, "opencode-go/kimi-k3.1-pro")
		}
		if got := config.Coordinators["inherited"].Model; got != "opencode-go/kimi-k3.1-pro" {
			t.Errorf("inherited model = %q, want the defaults coordinator model %q", got, "opencode-go/kimi-k3.1-pro")
		}
		if got := config.Coordinators["explicit"].Model; got != "opencode-go/kimi-k2" {
			t.Errorf("explicit model = %q, want its own %q", got, "opencode-go/kimi-k2")
		}
	})
}

func TestLoadHarnessParams(t *testing.T) {
	path := writeConfig(t, `
version: 1
defaults:
  harness_params: ["--worker-flag"]
  coordinator:
    harness_params: ["--allowedTools", "Bash(lassie coordinator:*)"]
coordinators:
  inherited:
    prompt: Inherits the defaults.coordinator params.
  replaced:
    prompt: Replaces them.
    harness_params: ["--own"]
  named-harness:
    prompt: Names its harness, so it drops the inherited params.
    harness: pi
projects:
  lassie:
    path: /home/kas/Projects/Lassie
`)

	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	tests := []struct {
		name string
		got  []string
		want []string
	}{
		{"defaults", config.Defaults.HarnessParams, []string{"--worker-flag"}},
		{"defaults.coordinator does not inherit defaults", config.Defaults.Coordinator.HarnessParams, []string{"--allowedTools", "Bash(lassie coordinator:*)"}},
		{"coordinator inherits defaults.coordinator", config.Coordinators["inherited"].HarnessParams, []string{"--allowedTools", "Bash(lassie coordinator:*)"}},
		{"coordinator replaces defaults.coordinator", config.Coordinators["replaced"].HarnessParams, []string{"--own"}},
		{"coordinator with its own harness drops inherited params", config.Coordinators["named-harness"].HarnessParams, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !slices.Equal(tt.got, tt.want) {
				t.Errorf("HarnessParams = %q, want %q", tt.got, tt.want)
			}
		})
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

func TestLoadCoordinatorCloseTabs(t *testing.T) {
	path := writeConfig(t, `
version: 1
defaults:
  coordinator:
    close_tabs: false
coordinators:
  inherited:
    prompt: Keep tabs open by default.
  explicit_true:
    prompt: Close tabs explicitly.
    close_tabs: true
projects:
  default_proj:
    path: /home/kas/Projects/default_proj
  inherited_proj:
    path: /home/kas/Projects/inherited_proj
    coordinator: inherited
  explicit_proj:
    path: /home/kas/Projects/explicit_proj
    coordinator: explicit_true
`)

	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if config.Defaults.Coordinator.CloseTabs {
		t.Errorf("Defaults.Coordinator.CloseTabs = true, want false")
	}
	if config.Coordinators["inherited"].CloseTabs {
		t.Errorf("inherited.CloseTabs = true, want false")
	}
	if !config.Coordinators["explicit_true"].CloseTabs {
		t.Errorf("explicit_true.CloseTabs = false, want true")
	}
	if config.CloseTabsFor("default_proj") {
		t.Errorf("CloseTabsFor(default_proj) = true, want false")
	}
	if config.CloseTabsFor("inherited_proj") {
		t.Errorf("CloseTabsFor(inherited_proj) = true, want false")
	}
	if !config.CloseTabsFor("explicit_proj") {
		t.Errorf("CloseTabsFor(explicit_proj) = false, want true")
	}
	if config.CloseTabsFor("unknown_proj") {
		t.Errorf("CloseTabsFor(unknown_proj) = true, want false")
	}
}

func TestLoadScriptsAndInheritance(t *testing.T) {
	path := writeConfig(t, `
version: 1
defaults:
  setup_script: scripts/default-setup.sh
  step_script: /opt/lassie/step.sh
  teardown_script: scripts/default-teardown.sh
projects:
  inherited:
    path: /home/kas/Projects/inherited
  overridden:
    path: /home/kas/Projects/overridden
    setup_script: .lassie/setup.sh
    step_script: .lassie/step.sh
    teardown_script: /usr/local/bin/cleanup.sh
`)

	configDir := filepath.Dir(path)
	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	wantDefaultSetup := filepath.Join(configDir, "scripts/default-setup.sh")
	wantDefaultHarness := "/opt/lassie/step.sh"
	wantDefaultTeardown := filepath.Join(configDir, "scripts/default-teardown.sh")

	if config.Defaults.SetupScript != wantDefaultSetup {
		t.Errorf("Defaults.SetupScript = %q, want %q", config.Defaults.SetupScript, wantDefaultSetup)
	}
	if config.Defaults.StepScript != wantDefaultHarness {
		t.Errorf("Defaults.StepScript = %q, want %q", config.Defaults.StepScript, wantDefaultHarness)
	}
	if config.Defaults.TeardownScript != wantDefaultTeardown {
		t.Errorf("Defaults.TeardownScript = %q, want %q", config.Defaults.TeardownScript, wantDefaultTeardown)
	}

	inherited := config.Projects["inherited"]
	if inherited.SetupScript != wantDefaultSetup {
		t.Errorf("inherited.SetupScript = %q, want %q", inherited.SetupScript, wantDefaultSetup)
	}
	if inherited.StepScript != wantDefaultHarness {
		t.Errorf("inherited.StepScript = %q, want %q", inherited.StepScript, wantDefaultHarness)
	}
	if inherited.TeardownScript != wantDefaultTeardown {
		t.Errorf("inherited.TeardownScript = %q, want %q", inherited.TeardownScript, wantDefaultTeardown)
	}

	overridden := config.Projects["overridden"]
	if want := "/home/kas/Projects/overridden/.lassie/setup.sh"; overridden.SetupScript != want {
		t.Errorf("overridden.SetupScript = %q, want %q", overridden.SetupScript, want)
	}
	if want := "/home/kas/Projects/overridden/.lassie/step.sh"; overridden.StepScript != want {
		t.Errorf("overridden.StepScript = %q, want %q", overridden.StepScript, want)
	}
	if want := "/usr/local/bin/cleanup.sh"; overridden.TeardownScript != want {
		t.Errorf("overridden.TeardownScript = %q, want %q", overridden.TeardownScript, want)
	}
}

func TestLoadAppliesDefaults(t *testing.T) {
	path := writeConfig(t, `
version: 1
projects:
  lassie:
    path: /home/kas/Projects/Lassie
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
	if config.Defaults.Coordinator.CloseTabs != domain.DefaultCoordinatorCloseTabs {
		t.Errorf("Coordinator.CloseTabs = %v, want %v", config.Defaults.Coordinator.CloseTabs, domain.DefaultCoordinatorCloseTabs)
	}
	if !config.CloseTabsFor("lassie") {
		t.Errorf("CloseTabsFor(lassie) = false, want true")
	}
	if config.Defaults.Thinking != "" {
		t.Errorf("Thinking = %q, want empty thinking", config.Defaults.Thinking)
	}
}

func TestLoadRejectsInvalidConfig(t *testing.T) {
	tests := []struct {
		name    string
		content string
	}{
		{name: "coordinator without prompt", content: "version: 1\ncoordinators:\n  boss:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "coordinator with both prompts", content: "version: 1\ncoordinators:\n  boss:\n    prompt: hi\n    prompt_file: boss.md\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "coordinator with absolute prompt_file", content: "version: 1\ncoordinators:\n  boss:\n    prompt_file: /etc/boss.md\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "coordinator max_deaths below one", content: "version: 1\ncoordinators:\n  boss:\n    prompt: hi\n    max_deaths: 0\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "invalid defaults.thinking", content: "version: 1\ndefaults:\n  thinking: aggressive\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "invalid defaults.coordinator.thinking", content: "version: 1\ndefaults:\n  coordinator:\n    thinking: aggressive\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "invalid coordinator thinking", content: "version: 1\ncoordinators:\n  boss:\n    prompt: hi\n    thinking: aggressive\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unknown defaults.harness", content: "version: 1\ndefaults:\n  harness: codex\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unknown coordinator harness", content: "version: 1\ncoordinators:\n  boss:\n    prompt: hi\n    harness: codex\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "claude defaults with a pi-only thinking level", content: "version: 1\ndefaults:\n  harness: claude\n  thinking: minimal\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "claude coordinator inherits a pi-only defaults.thinking", content: "version: 1\ndefaults:\n  thinking: off\n  coordinator:\n    harness: claude\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "project references unknown coordinator", content: "version: 1\nprojects:\n  lassie:\n    path: /lassie\n    coordinator: boss\n"},
		{name: "project allowlist with empty name", content: "version: 1\nprojects:\n  lassie:\n    path: /lassie\n    workflows: [\"\"]\n"},
		{name: "project allowlist with duplicate", content: "version: 1\nprojects:\n  lassie:\n    path: /lassie\n    workflows: [quick-fix, quick-fix]\n"},
		{name: "malformed YAML", content: "version: ["},
		{name: "unknown field", content: "version: 1\nunknown: true\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unsupported version", content: "version: 2\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "missing projects", content: "version: 1\n"},
		{name: "empty project name", content: "version: 1\nprojects:\n  \"\":\n    path: /lassie\n"},
		{name: "missing project path", content: "version: 1\nprojects:\n  lassie: {}\n"},
		{name: "relative project path", content: "version: 1\nprojects:\n  lassie:\n    path: Projects/Lassie\n"},
		{name: "zero parallel runs", content: "version: 1\nlimits:\n  max_parallel_runs: 0\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "negative parallel runs", content: "version: 1\nlimits:\n  max_parallel_runs: -1\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "claude workers under herdr-core", content: "version: 1\ndefaults:\n  executor: herdr-core\n  harness: claude\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "claude coordinator under herdr-app", content: "version: 1\ndefaults:\n  executor: herdr-app\n  coordinator:\n    harness: claude\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unknown executor", content: "version: 1\ndefaults:\n  executor: cloud\nprojects:\n  lassie:\n    path: /lassie\n"},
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

func TestLoadClaudeHarness(t *testing.T) {
	path := writeConfig(t, `
version: 1
defaults:
  harness: claude
  thinking: high
  coordinator:
    harness: claude
projects:
  lassie:
    path: /lassie
`)
	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if config.Defaults.Harness != "claude" || config.Defaults.Coordinator.Harness != "claude" {
		t.Errorf("harnesses = %q / %q, want claude for workers and coordinator", config.Defaults.Harness, config.Defaults.Coordinator.Harness)
	}
}

func TestLoadClaudeHarnessUnderOrca(t *testing.T) {
	path := writeConfig(t, `
version: 1
defaults:
  executor: orca
  harness: claude
  coordinator:
    harness: claude
projects:
  lassie:
    path: /lassie
`)
	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if config.Defaults.Harness != "claude" || config.Defaults.Coordinator.Harness != "claude" {
		t.Errorf("harnesses = %q / %q, want claude under orca", config.Defaults.Harness, config.Defaults.Coordinator.Harness)
	}
}

func TestLoadAcceptsConfiguredExecutors(t *testing.T) {
	for _, executor := range []string{domain.ExecutorFake, domain.ExecutorHerdr, domain.ExecutorHerdrcore, domain.ExecutorOrca} {
		path := writeConfig(t, fmt.Sprintf("version: 1\ndefaults:\n  executor: %s\nprojects:\n  lassie:\n    path: /lassie\n", executor))

		config, err := Load(path)
		if err != nil {
			t.Fatalf("Load(%q) unexpected error: %v", executor, err)
		}
		if config.Defaults.Executor != executor {
			t.Errorf("executor = %q, want %q", config.Defaults.Executor, executor)
		}
	}
}

func TestLoadRejectsUnknownExecutorNamingAllExecutors(t *testing.T) {
	path := writeConfig(t, "version: 1\ndefaults:\n  executor: cloud\nprojects:\n  lassie:\n    path: /lassie\n")
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() error = nil, want the unknown-executor rejection")
	}
	for _, name := range []string{"fake", "herdr", "orca"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error = %q, want it to name %q", err, name)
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
