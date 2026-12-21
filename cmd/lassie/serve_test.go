package main

import (
	"testing"

	fakeexecutor "github.com/kasappeal/lassie/internal/adapters/executor/fake"
	herdrexecutor "github.com/kasappeal/lassie/internal/adapters/executor/herdr"
	orcaexecutor "github.com/kasappeal/lassie/internal/adapters/executor/orca"
	t3executor "github.com/kasappeal/lassie/internal/adapters/executor/t3"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestChooseExecutor(t *testing.T) {
	configSource := func(executor string) *app.ConfigSource {
		return app.NewConfigSource(domain.Config{
			Version: 1,
			Defaults: domain.Defaults{
				Executor: executor,
			},
			Projects: map[string]domain.Project{
				"lassie": {Name: "lassie", Path: "/project"},
			},
		})
	}
	artifacts := t.TempDir()

	t.Run("returns the orca executor for executor: orca", func(t *testing.T) {
		executor := chooseExecutor(configSource(domain.ExecutorOrca), nil, nil, artifacts, "", "sock", "lassie")
		if _, ok := executor.(orcaexecutor.Executor); !ok {
			t.Fatalf("executor = %T, want orca.Executor", executor)
		}
	})

	t.Run("returns the t3 executor for executor: t3", func(t *testing.T) {
		executor := chooseExecutor(configSource(domain.ExecutorT3), nil, nil, artifacts, "", "sock", "lassie")
		if _, ok := executor.(t3executor.Executor); !ok {
			t.Fatalf("executor = %T, want t3.Executor", executor)
		}
	})

	t.Run("returns the herdr executor for executor: herdr", func(t *testing.T) {
		executor := chooseExecutor(configSource(domain.ExecutorHerdr), nil, nil, artifacts, "", "sock", "lassie")
		if _, ok := executor.(herdrexecutor.Executor); !ok {
			t.Fatalf("executor = %T, want herdr.Executor", executor)
		}
	})

	t.Run("returns the fake executor otherwise", func(t *testing.T) {
		for _, executorName := range []string{domain.ExecutorFake, "", "unknown"} {
			executor := chooseExecutor(configSource(executorName), nil, nil, artifacts, "", "sock", "lassie")
			if _, ok := executor.(*fakeexecutor.Executor); !ok {
				t.Errorf("executor(%q) = %T, want *fake.Executor", executorName, executor)
			}
		}
	})

	t.Run("orca executor satisfies all nine ports startService asserts", func(t *testing.T) {
		executor := chooseExecutor(configSource(domain.ExecutorOrca), nil, nil, artifacts, "", "sock", "lassie")
		checks := []struct {
			name string
			ok   bool
		}{
			{"RunExecutor", implements[app.RunExecutor](executor)},
			{"StepAgentSpawner", implements[app.StepAgentSpawner](executor)},
			{"AgentMessenger", implements[app.AgentMessenger](executor)},
			{"StepWatcher", implements[app.StepWatcher](executor)},
			{"StepOutputReader", implements[app.StepOutputReader](executor)},
			{"StepCommandRunner", implements[app.StepCommandRunner](executor)},
			{"RunWorkspaceNamer", implements[app.RunWorkspaceNamer](executor)},
			{"RunWorkspaceCloser", implements[app.RunWorkspaceCloser](executor)},
			{"StepTabCloser", implements[app.StepTabCloser](executor)},
		}
		for _, check := range checks {
			if !check.ok {
				t.Errorf("orca executor does not implement %s", check.name)
			}
		}
	})
}

func TestChooseExecutorT3Ports(t *testing.T) {
	configSource := app.NewConfigSource(domain.Config{
		Version:  1,
		Defaults: domain.Defaults{Executor: domain.ExecutorT3},
		Projects: map[string]domain.Project{"lassie": {Name: "lassie", Path: "/project"}},
	})
	executor := chooseExecutor(configSource, nil, nil, t.TempDir(), "", "sock", "lassie")
	checks := []struct {
		name string
		ok   bool
	}{
		{"RunExecutor", implements[app.RunExecutor](executor)},
		{"StepAgentSpawner", implements[app.StepAgentSpawner](executor)},
		{"AgentMessenger", implements[app.AgentMessenger](executor)},
		{"StepWatcher", implements[app.StepWatcher](executor)},
		{"StepOutputReader", implements[app.StepOutputReader](executor)},
		{"StepCommandRunner", implements[app.StepCommandRunner](executor)},
		{"RunWorkspaceNamer", implements[app.RunWorkspaceNamer](executor)},
		{"SessionAttacher", implements[app.SessionAttacher](executor)},
	}
	for _, check := range checks {
		if !check.ok {
			t.Errorf("t3 executor does not implement %s", check.name)
		}
	}
	if implements[app.RunWorkspaceCloser](executor) {
		t.Error("t3 executor must not implement RunWorkspaceCloser")
	}
	if implements[app.StepTabCloser](executor) {
		t.Error("t3 executor must not implement StepTabCloser")
	}
}

func implements[T any](value any) bool {
	_, ok := value.(T)
	return ok
}
