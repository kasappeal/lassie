package domain

import (
	"strings"
	"testing"
)

func validConfigWithExecutor(executor string) Config {
	return Config{
		Version: 1,
		Limits:  Limits{MaxParallelRuns: 1},
		Harnesses: map[string]HarnessProfile{
			"pi-fast": {Type: "pi", Thinking: "low"},
			"claude":  {Type: "claude", Model: "sonnet", Thinking: "low"},
		},
		Defaults: Defaults{
			Harness:  "pi-fast",
			Executor: executor,
			Coordinator: CoordinatorDefaults{
				Harness:   "pi-fast",
				MaxDeaths: 1,
			},
		},
		Projects: map[string]Project{
			"demo": {Name: "demo", Path: "/project"},
		},
	}
}

func validT3Config() Config {
	cfg := validConfigWithExecutor(ExecutorT3)
	cfg.Defaults.Harness = "claude"
	cfg.Defaults.Coordinator.Harness = "claude"
	return cfg
}

func TestConfigValidateExecutors(t *testing.T) {
	for _, executor := range []string{ExecutorFake, ExecutorHerdr, ExecutorHerdrcore, ExecutorHerdrapp, ExecutorOrca, ExecutorT3} {
		t.Run("accepts "+executor, func(t *testing.T) {
			cfg := validConfigWithExecutor(executor)
			if executor == ExecutorT3 {
				cfg = validT3Config()
			}
			if err := cfg.Validate(); err != nil {
				t.Fatalf("Validate() error = %v, want nil for %q", err, executor)
			}
		})
	}
	for _, executor := range []string{"", "cloud", "herdrcore", "herdrapp"} {
		t.Run("rejects "+executor, func(t *testing.T) {
			if err := validConfigWithExecutor(executor).Validate(); err == nil {
				t.Fatalf("Validate() error = nil, want rejection for %q", executor)
			}
		})
	}
}

func TestConfigValidateHarnessProfiles(t *testing.T) {
	tests := map[string]struct {
		mutate  func(*Config)
		wantErr string
	}{
		"no profiles":  {func(c *Config) { c.Harnesses = nil }, "at least one harness profile"},
		"unknown type": {func(c *Config) { c.Harnesses["pi-fast"] = HarnessProfile{Type: "codex"} }, "unsupported harness type"},
		"bad thinking for type": {func(c *Config) {
			c.Harnesses["claude"] = HarnessProfile{Type: "claude", Thinking: "off"}
		}, "unsupported thinking level"},
		"unknown default":             {func(c *Config) { c.Defaults.Harness = "nope" }, `unknown harness profile "nope"`},
		"unknown coordinator default": {func(c *Config) { c.Defaults.Coordinator.Harness = "nope" }, `unknown harness profile "nope"`},
		"unknown coordinator": {func(c *Config) {
			c.Coordinators = map[string]Coordinator{"c": {ID: "c", Prompt: "p", Harness: "nope", MaxDeaths: 1}}
		}, `unknown harness profile "nope"`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			cfg := validConfigWithExecutor(ExecutorFake)
			tt.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestConfigCheckWorkflowHarnesses(t *testing.T) {
	cfg := validConfigWithExecutor(ExecutorFake)
	ok := []WorkflowStep{{ID: "a", Harness: "claude"}, {ID: "g", Steps: []WorkflowStep{{ID: "b"}}}}
	if err := cfg.CheckWorkflowHarnesses(ok); err != nil {
		t.Fatalf("CheckWorkflowHarnesses() = %v, want nil", err)
	}
	bad := []WorkflowStep{{ID: "g", Steps: []WorkflowStep{{ID: "b", Harness: "nope"}}}}
	if err := cfg.CheckWorkflowHarnesses(bad); err == nil || !strings.Contains(err.Error(), `step "b"`) {
		t.Fatalf("CheckWorkflowHarnesses() = %v, want unknown profile error for step b", err)
	}
}

func TestConfigValidateClaudeUnderHerdrExecutors(t *testing.T) {
	for _, executor := range []string{ExecutorHerdrcore, ExecutorHerdrapp} {
		cfg := validConfigWithExecutor(executor)
		cfg.Defaults.Harness = "claude"
		cfg.Defaults.Coordinator.Harness = "claude"
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() under %s error = %v, want a claude profile accepted", executor, err)
		}
	}
}

func TestConfigValidateExecutorMessageNamesT3(t *testing.T) {
	cfg := validConfigWithExecutor("cloud")
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() error = nil, want unknown executor rejection")
	}
	const want = `default executor must be "fake", "herdr", "herdr-core", "herdr-app", "orca", or "t3", got "cloud"`
	if err.Error() != want {
		t.Fatalf("Validate() error = %q, want %q", err.Error(), want)
	}
}

func TestConfigCheckExecutorProfilesUnderT3(t *testing.T) {
	t.Run("accepts valid profiles and chat args", func(t *testing.T) {
		cfg := validT3Config()
		cfg.Harnesses["claude"] = HarnessProfile{Type: "claude", Model: "sonnet", Thinking: "high"}
		cfg.Harnesses["chat-readonly"] = HarnessProfile{Type: "pi", Args: []string{"--tools", "read"}}
		cfg.Defaults.Harness = "claude"
		cfg.Defaults.Coordinator.Harness = "claude"
		cfg.Defaults.Chat.Harness = "chat-readonly"
		steps := []WorkflowStep{{ID: "a", Harness: "claude"}}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() error = %v, want nil", err)
		}
		if err := cfg.CheckExecutorProfiles(steps); err != nil {
			t.Fatalf("CheckExecutorProfiles() error = %v, want nil", err)
		}
	})

	argCases := map[string]struct {
		mutate func(*Config)
	}{
		"default": {func(c *Config) {
			c.Harnesses["args"] = HarnessProfile{Type: "claude", Args: []string{"--yolo"}}
			c.Defaults.Harness = "args"
		}},
		"coordinator default": {func(c *Config) {
			c.Harnesses["args"] = HarnessProfile{Type: "claude", Args: []string{"--yolo"}}
			c.Defaults.Coordinator.Harness = "args"
		}},
		"named coordinator": {func(c *Config) {
			c.Harnesses["args"] = HarnessProfile{Type: "claude", Args: []string{"--yolo"}}
			c.Coordinators = map[string]Coordinator{
				"boss": {ID: "boss", Prompt: "p", Harness: "args", MaxDeaths: 1},
			}
		}},
	}
	for name, tc := range argCases {
		t.Run("rejects args on "+name, func(t *testing.T) {
			cfg := validT3Config()
			tc.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), `harness profile "args": args are terminal flags and are not supported under the t3 executor`) {
				t.Fatalf("Validate() error = %v, want args rejection", err)
			}
		})
	}

	t.Run("rejects args on a workflow step profile", func(t *testing.T) {
		cfg := validT3Config()
		cfg.Harnesses["args"] = HarnessProfile{Type: "claude", Args: []string{"--yolo"}}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() error = %v, want nil for unreferenced profile", err)
		}
		steps := []WorkflowStep{{ID: "g", Steps: []WorkflowStep{{ID: "a", Harness: "args"}}}}
		err := cfg.CheckExecutorProfiles(steps)
		if err == nil || !strings.Contains(err.Error(), `harness profile "args": args are terminal flags`) {
			t.Fatalf("CheckExecutorProfiles() error = %v, want args rejection", err)
		}
	})

	t.Run("rejects pi thinking", func(t *testing.T) {
		cfg := validConfigWithExecutor(ExecutorT3)
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), `harness profile "pi-fast": pi thinking is not supported under the t3 executor`) {
			t.Fatalf("Validate() error = %v, want pi thinking rejection", err)
		}
	})

	t.Run("rejects step_script but allows setup_script", func(t *testing.T) {
		cfg := validT3Config()
		cfg.Projects["demo"] = Project{Name: "demo", Path: "/project", StepScript: "/bin/step"}
		err := cfg.Validate()
		if err == nil || !strings.Contains(err.Error(), `project "demo": step_script is not supported under the t3 executor`) {
			t.Fatalf("Validate() error = %v, want step_script rejection", err)
		}
		cfg.Projects["demo"] = Project{Name: "demo", Path: "/project", SetupScript: "/bin/setup"}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() with setup_script = %v, want nil", err)
		}
	})
}
