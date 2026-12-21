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

// profiles declares the harness profiles every test config refers to.
const profiles = `harnesses:
  pi:
    type: pi
  claude:
    type: claude
  pi-fast:
    type: pi
    model: opencode-go/kimi-k3.1-pro
    thinking: low
    args: ["--flag"]
`

// defaultsYAML is a valid defaults block; tests that need extra defaults
// fields append to it.
const defaultsYAML = `defaults:
  harness: pi
  coordinator:
    harness: pi
`

func TestLoad(t *testing.T) {
	path := writeConfig(t, `
version: 1
`+profiles+`limits:
  max_parallel_runs: 4
defaults:
  harness: pi-fast
  executor: herdr
  coordinator:
    harness: pi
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
	if config.Defaults.Harness != "pi-fast" {
		t.Errorf("Harness = %q, want the profile name", config.Defaults.Harness)
	}
	fast := config.Harnesses["pi-fast"]
	if fast.Type != "pi" || fast.Model != "opencode-go/kimi-k3.1-pro" || fast.Thinking != "low" || !slices.Equal(fast.Args, []string{"--flag"}) {
		t.Errorf("pi-fast profile = %+v, want the configured type, model, thinking, and args", fast)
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
`+profiles+`limits:
  max_parallel_runs: 2
defaults:
  harness: pi
  executor: herdr
  coordinator:
    harness: pi-fast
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
	if defaults.MaxDeaths != 3 || defaults.Harness != "pi-fast" || !defaults.CloseTabs {
		t.Errorf("coordinator defaults = %+v, want pi-fast harness with max_deaths 3 and close_tabs true", defaults)
	}

	builder := config.Coordinators["builder"]
	if builder.PromptFile != "coordinators/builder.md" || builder.Prompt != "" {
		t.Errorf("builder = %+v, want the prompt_file coordinator", builder)
	}
	if builder.Harness != "pi-fast" || builder.MaxDeaths != 3 || !builder.CloseTabs {
		t.Errorf("builder = %+v, want inherited harness, max_deaths, and close_tabs", builder)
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

func TestLoadCoordinatorHarnessInheritance(t *testing.T) {
	path := writeConfig(t, `
version: 1
`+profiles+`defaults:
  harness: pi
  coordinator:
    harness: pi-fast
coordinators:
  inherited:
    prompt: Inherits defaults.coordinator.harness.
  explicit:
    prompt: Names its own profile.
    harness: claude
projects:
  lassie:
    path: /home/kas/Projects/Lassie
`)

	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if got := config.Coordinators["inherited"].Harness; got != "pi-fast" {
		t.Errorf("inherited harness = %q, want defaults.coordinator.harness %q", got, "pi-fast")
	}
	if got := config.Coordinators["explicit"].Harness; got != "claude" {
		t.Errorf("explicit harness = %q, want its own %q", got, "claude")
	}
}

func TestLoadChatHarness(t *testing.T) {
	path := writeConfig(t, `
version: 1
`+profiles+`defaults:
  harness: pi
  coordinator:
    harness: pi
  chat:
    harness: claude
projects:
  lassie:
    path: /lassie
`)
	config, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if got := config.Defaults.Chat.Harness; got != "claude" {
		t.Errorf("Defaults.Chat.Harness = %q, want claude", got)
	}

	unknown := writeConfig(t, "version: 1\n"+profiles+defaultsYAML+"  chat:\n    harness: nope\nprojects:\n  lassie:\n    path: /lassie\n")
	if _, err := Load(unknown); err == nil || !strings.Contains(err.Error(), `unknown harness profile "nope"`) {
		t.Errorf("Load(unknown chat profile) error = %v, want unknown profile", err)
	}

	unset := writeConfig(t, "version: 1\n"+profiles+defaultsYAML+"projects:\n  lassie:\n    path: /lassie\n")
	config, err = Load(unset)
	if err != nil || config.Defaults.Chat.Harness != "" {
		t.Errorf("Load(no chat) = %q, %v, want chat unconfigured and no error", config.Defaults.Chat.Harness, err)
	}
}

func TestLoadWorktreeModes(t *testing.T) {
	path := writeConfig(t, `
version: 1
`+profiles+defaultsYAML+`projects:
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
`+profiles+`defaults:
  harness: pi
  coordinator:
    harness: pi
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
`+profiles+`defaults:
  harness: pi
  coordinator:
    harness: pi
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
`+profiles+defaultsYAML+`projects:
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
	if config.Defaults.Executor != domain.DefaultExecutor {
		t.Errorf("Executor = %q, want %q", config.Defaults.Executor, domain.DefaultExecutor)
	}
	if config.Defaults.Coordinator.CloseTabs != domain.DefaultCoordinatorCloseTabs {
		t.Errorf("Coordinator.CloseTabs = %v, want %v", config.Defaults.Coordinator.CloseTabs, domain.DefaultCoordinatorCloseTabs)
	}
	if !config.CloseTabsFor("lassie") {
		t.Errorf("CloseTabsFor(lassie) = false, want true")
	}
}

func TestLoadRejectsInvalidConfig(t *testing.T) {
	// body is appended to a valid harnesses block and defaults, so each case
	// breaks one thing.
	const head = "version: 1\n" + profiles
	tests := []struct {
		name    string
		content string
	}{
		{name: "coordinator without prompt", content: head + defaultsYAML + "coordinators:\n  boss:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "coordinator with both prompts", content: head + defaultsYAML + "coordinators:\n  boss:\n    prompt: hi\n    prompt_file: boss.md\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "coordinator with absolute prompt_file", content: head + defaultsYAML + "coordinators:\n  boss:\n    prompt_file: /etc/boss.md\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "coordinator max_deaths below one", content: head + defaultsYAML + "coordinators:\n  boss:\n    prompt: hi\n    max_deaths: 0\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "missing harnesses", content: "version: 1\n" + defaultsYAML + "projects:\n  lassie:\n    path: /lassie\n"},
		{name: "missing defaults.harness", content: head + "defaults:\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "missing defaults.coordinator.harness", content: head + "defaults:\n  harness: pi\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unknown defaults.harness profile", content: head + "defaults:\n  harness: codex\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unknown defaults.coordinator.harness profile", content: head + "defaults:\n  harness: pi\n  coordinator:\n    harness: codex\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unknown coordinator harness profile", content: head + defaultsYAML + "coordinators:\n  boss:\n    prompt: hi\n    harness: codex\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "profile with unknown type", content: "version: 1\nharnesses:\n  x:\n    type: codex\ndefaults:\n  harness: x\n  coordinator:\n    harness: x\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "claude profile with a pi-only thinking level", content: "version: 1\nharnesses:\n  x:\n    type: claude\n    thinking: minimal\ndefaults:\n  harness: x\n  coordinator:\n    harness: x\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "removed defaults.model", content: head + "defaults:\n  harness: pi\n  model: x\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "removed coordinator thinking", content: head + defaultsYAML + "coordinators:\n  boss:\n    prompt: hi\n    thinking: low\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "removed harness_params", content: head + "defaults:\n  harness: pi\n  harness_params: [x]\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unknown executor", content: head + "defaults:\n  harness: pi\n  executor: cloud\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "project references unknown coordinator", content: head + defaultsYAML + "projects:\n  lassie:\n    path: /lassie\n    coordinator: boss\n"},
		{name: "project allowlist with empty name", content: head + defaultsYAML + "projects:\n  lassie:\n    path: /lassie\n    workflows: [\"\"]\n"},
		{name: "project allowlist with duplicate", content: head + defaultsYAML + "projects:\n  lassie:\n    path: /lassie\n    workflows: [quick-fix, quick-fix]\n"},
		{name: "malformed YAML", content: "version: ["},
		{name: "unknown field", content: head + defaultsYAML + "unknown: true\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "unsupported version", content: "version: 2\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "missing projects", content: head + ""},
		{name: "empty project name", content: head + defaultsYAML + "projects:\n  \"\":\n    path: /lassie\n"},
		{name: "missing project path", content: head + defaultsYAML + "projects:\n  lassie: {}\n"},
		{name: "relative project path", content: head + defaultsYAML + "projects:\n  lassie:\n    path: Projects/Lassie\n"},
		{name: "zero parallel runs", content: head + defaultsYAML + "limits:\n  max_parallel_runs: 0\nprojects:\n  lassie:\n    path: /lassie\n"},
		{name: "negative parallel runs", content: head + defaultsYAML + "limits:\n  max_parallel_runs: -1\nprojects:\n  lassie:\n    path: /lassie\n"},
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

func TestLoadClaudeUnderHerdrCore(t *testing.T) {
	path := writeConfig(t, "version: 1\n"+profiles+"defaults:\n  executor: herdr-core\n  harness: claude\n  coordinator:\n    harness: claude\nprojects:\n  lassie:\n    path: /lassie\n")
	if _, err := Load(path); err != nil {
		t.Fatalf("Load() error = %v, want claude accepted under herdr-core", err)
	}
}

func TestLoadClaudeHarness(t *testing.T) {
	path := writeConfig(t, `
version: 1
`+profiles+`defaults:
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
		t.Errorf("harnesses = %q / %q, want claude for workers and coordinator", config.Defaults.Harness, config.Defaults.Coordinator.Harness)
	}
}

func TestLoadClaudeHarnessUnderOrca(t *testing.T) {
	path := writeConfig(t, `
version: 1
`+profiles+`defaults:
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
	for _, executor := range []string{domain.ExecutorFake, domain.ExecutorHerdr, domain.ExecutorHerdrcore, domain.ExecutorHerdrapp, domain.ExecutorOrca, domain.ExecutorT3} {
		path := writeConfig(t, fmt.Sprintf("version: 1\n%sdefaults:\n  harness: pi\n  executor: %s\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n", profiles, executor))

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
	path := writeConfig(t, "version: 1\n"+profiles+"defaults:\n  harness: pi\n  executor: cloud\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: /lassie\n")
	_, err := Load(path)
	if err == nil {
		t.Fatal("Load() error = nil, want the unknown-executor rejection")
	}
	for _, name := range []string{"fake", "herdr", "orca", "t3"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error = %q, want it to name %q", err, name)
		}
	}
}

func TestLoadT3ExecutorRules(t *testing.T) {
	t.Run("loads t3 with claude and an unreferenced args profile", func(t *testing.T) {
		path := writeConfig(t, `
version: 1
harnesses:
  claude:
    type: claude
    model: sonnet
    thinking: high
  chat:
    type: pi
    args: ["--tools", "read,grep,find,ls"]
defaults:
  harness: claude
  executor: t3
  setup_script: /bin/setup
  coordinator:
    harness: claude
  chat:
    harness: chat
projects:
  lassie:
    path: /lassie
`)
		config, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if config.Defaults.Executor != domain.ExecutorT3 {
			t.Errorf("Executor = %q, want t3", config.Defaults.Executor)
		}
		if profile := config.Harnesses["claude"]; profile.Thinking != "high" || profile.Model != "sonnet" {
			t.Errorf("claude profile = %+v, want model and thinking preserved", profile)
		}
		if config.Defaults.Chat.Harness != "chat" {
			t.Errorf("Chat.Harness = %q, want chat", config.Defaults.Chat.Harness)
		}
	})

	t.Run("rejects args for a launched profile", func(t *testing.T) {
		path := writeConfig(t, `
version: 1
harnesses:
  pi:
    type: pi
    args: ["--flag"]
defaults:
  harness: pi
  executor: t3
  coordinator:
    harness: pi
projects:
  lassie:
    path: /lassie
`)
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "args are terminal flags and are not supported under the t3 executor") {
			t.Fatalf("Load() error = %v, want args rejection", err)
		}
	})

	t.Run("rejects pi thinking", func(t *testing.T) {
		path := writeConfig(t, `
version: 1
harnesses:
  pi:
    type: pi
    thinking: high
defaults:
  harness: pi
  executor: t3
  coordinator:
    harness: pi
projects:
  lassie:
    path: /lassie
`)
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "pi thinking is not supported under the t3 executor") {
			t.Fatalf("Load() error = %v, want pi thinking rejection", err)
		}
	})

	t.Run("rejects step_script naming the project", func(t *testing.T) {
		path := writeConfig(t, `
version: 1
harnesses:
  claude:
    type: claude
defaults:
  harness: claude
  executor: t3
  coordinator:
    harness: claude
projects:
  website:
    path: /website
    step_script: .lassie/step.sh
`)
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), `project "website": step_script is not supported under the t3 executor`) {
			t.Fatalf("Load() error = %v, want step_script rejection naming website", err)
		}
	})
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
