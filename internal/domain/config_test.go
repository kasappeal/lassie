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

func TestConfigValidateExecutors(t *testing.T) {
	for _, executor := range []string{ExecutorFake, ExecutorHerdr, ExecutorHerdrcore, ExecutorHerdrapp} {
		t.Run("accepts "+executor, func(t *testing.T) {
			if err := validConfigWithExecutor(executor).Validate(); err != nil {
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
