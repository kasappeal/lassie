package domain

import "testing"

func validConfigWithExecutor(executor string) Config {
	return Config{
		Version: 1,
		Limits:  Limits{MaxParallelRuns: 1},
		Defaults: Defaults{
			Harness:  DefaultHarness,
			Executor: executor,
			Coordinator: CoordinatorDefaults{
				Harness:   DefaultHarness,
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

func TestConfigValidateClaudeUnderHerdrExecutors(t *testing.T) {
	for _, executor := range []string{ExecutorHerdrcore, ExecutorHerdrapp} {
		cfg := validConfigWithExecutor(executor)
		cfg.Defaults.Harness = "claude"
		cfg.Defaults.Coordinator.Harness = "claude"
		if err := cfg.Validate(); err != nil {
			t.Errorf("Validate() under %s error = %v, want claude accepted", executor, err)
		}
	}
}
