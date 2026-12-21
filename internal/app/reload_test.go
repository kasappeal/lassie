package app_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	config "github.com/kasappeal/lassie/internal/adapters/config"
	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	workflow "github.com/kasappeal/lassie/internal/adapters/workflow"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestConfigSource(t *testing.T) {
	initial := domain.Config{
		Version: 1,
		Limits:  domain.Limits{MaxParallelRuns: 1},
		Defaults: domain.Defaults{
			Harness: "profile-v1",
		},
		Projects: map[string]domain.Project{
			"alpha": {Name: "alpha", Path: "/alpha"},
		},
	}
	updated := domain.Config{
		Version: 1,
		Limits:  domain.Limits{MaxParallelRuns: 4},
		Defaults: domain.Defaults{
			Harness: "profile-v2",
		},
		Projects: map[string]domain.Project{
			"alpha": {Name: "alpha", Path: "/alpha-v2"},
			"beta":  {Name: "beta", Path: "/beta"},
		},
	}

	source := app.NewConfigSource(initial)
	if got := source.Current().Defaults.Harness; got != "profile-v1" {
		t.Fatalf("Current().Defaults.Harness = %q, want profile-v1", got)
	}

	// Snapshot pins the config at first use for run-1.
	snap1 := source.Snapshot("run-1")
	if snap1.Defaults.Harness != "profile-v1" || snap1.Projects["alpha"].Path != "/alpha" {
		t.Fatalf("Snapshot(run-1) = %+v, want initial config", snap1)
	}

	// Replace updates Current() without altering run-1's pinned snapshot.
	source.Replace(updated)
	if got := source.Current().Defaults.Harness; got != "profile-v2" {
		t.Fatalf("Current() after Replace = %q, want profile-v2", got)
	}
	if got := source.Snapshot("run-1").Defaults.Harness; got != "profile-v1" {
		t.Fatalf("Snapshot(run-1) after Replace = %q, want pinned profile-v1", got)
	}
	if got := source.Snapshot("run-1").Projects["alpha"].Path; got != "/alpha" {
		t.Fatalf("Snapshot(run-1) project path = %q, want /alpha", got)
	}

	// A new run snapshots the updated config.
	if got := source.Snapshot("run-2").Defaults.Harness; got != "profile-v2" {
		t.Fatalf("Snapshot(run-2) = %q, want profile-v2", got)
	}

	// Release drops the pinned snapshot; subsequent Snapshot captures Current().
	source.Release("run-1")
	if got := source.Snapshot("run-1").Defaults.Harness; got != "profile-v2" {
		t.Fatalf("Snapshot(run-1) after Release = %q, want current profile-v2", got)
	}

	// Set is an alias for Replace.
	source.Set(initial)
	if got := source.Current().Defaults.Harness; got != "profile-v1" {
		t.Fatalf("Current() after Set = %q, want profile-v1", got)
	}
}

func TestConfigReloader(t *testing.T) {
	ctx := context.Background()

	writeFile := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	setupValidFixture := func(t *testing.T) (string, string, *app.ConfigSource, *app.ConfigReloader) {
		t.Helper()
		dir := t.TempDir()
		configPath := filepath.Join(dir, "config.yaml")
		workflowsDir := filepath.Join(dir, "workflows")
		if err := os.MkdirAll(workflowsDir, 0o755); err != nil {
			t.Fatalf("mkdir workflows: %v", err)
		}

		writeFile(t, filepath.Join(workflowsDir, "quick-fix.yaml"), `version: 1
name: quick-fix
description: Quick fix workflow.
steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
`)
		writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 2
defaults:
  harness: pi
  coordinator:
    harness: pi
  executor: fake
projects:
  alpha:
    path: /alpha
    workflows: [quick-fix]
`)
		initial, err := config.Load(configPath)
		if err != nil {
			t.Fatalf("initial config.Load: %v", err)
		}
		source := app.NewConfigSource(initial)
		wfSource := workflow.NewDirectory(workflowsDir)
		reloader := app.NewConfigReloader(configPath, config.Load, source, wfSource, nil)
		return configPath, workflowsDir, source, reloader
	}

	t.Run("reloads updated config and workflows and sorts names", func(t *testing.T) {
		configPath, workflowsDir, source, reloader := setupValidFixture(t)

		writeFile(t, filepath.Join(filepath.Dir(configPath), "persona.md"), "You are the custom manager.")
		writeFile(t, filepath.Join(workflowsDir, "a-triage.yaml"), `version: 1
name: a-triage
description: Triage workflow.
steps:
  - id: check
    type: command
    run: echo {{ project.name }}
`)
		writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 4
defaults:
  harness: pi
  coordinator:
    harness: pi
  executor: fake
coordinators:
  lead:
    prompt_file: persona.md
projects:
  zeta:
    path: /zeta
    coordinator: lead
    workflows: [quick-fix, a-triage]
  alpha:
    path: /alpha-new
`)

		outcome, err := reloader.Reload(ctx)
		if err != nil {
			t.Fatalf("Reload() unexpected error: %v", err)
		}
		if outcome.MaxParallelRuns != 4 {
			t.Errorf("MaxParallelRuns = %d, want 4", outcome.MaxParallelRuns)
		}
		if strings.Join(outcome.Projects, ",") != "alpha,zeta" {
			t.Errorf("Projects = %v, want [alpha zeta]", outcome.Projects)
		}
		if strings.Join(outcome.Workflows, ",") != "a-triage,quick-fix" {
			t.Errorf("Workflows = %v, want [a-triage quick-fix]", outcome.Workflows)
		}
		current := source.Current()
		if current.Limits.MaxParallelRuns != 4 || current.Projects["alpha"].Path != "/alpha-new" || current.Projects["zeta"].Path != "/zeta" {
			t.Errorf("active config after reload = %+v", current)
		}
	})

	t.Run("validation failures leave the previous configuration active", func(t *testing.T) {
		cases := []struct {
			name    string
			mutate  func(t *testing.T, configPath, workflowsDir string)
			wantErr string
		}{
			{
				name: "syntax error in config.yaml",
				mutate: func(t *testing.T, configPath, _ string) {
					writeFile(t, configPath, "version: 1\nharnesses:\n  pi:\n    type: pi\ndefaults:\n  harness: pi\n  coordinator:\n    harness: pi\nprojects: [broken\n")
				},
				wantErr: "decode config",
			},
			{
				name: "unknown coordinator referenced by project",
				mutate: func(t *testing.T, configPath, _ string) {
					writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
defaults:
  harness: pi
  coordinator:
    harness: pi
projects:
  alpha:
    path: /alpha
    coordinator: missing-persona
`)
				},
				wantErr: `references unknown coordinator "missing-persona"`,
			},
			{
				name: "missing coordinator prompt_file",
				mutate: func(t *testing.T, configPath, _ string) {
					writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
defaults:
  harness: pi
  coordinator:
    harness: pi
coordinators:
  lead:
    prompt_file: missing-persona.md
projects:
  alpha:
    path: /alpha
    coordinator: lead
`)
				},
				wantErr: `coordinator "lead": read prompt_file "missing-persona.md"`,
			},
			{
				name: "executor change rejected",
				mutate: func(t *testing.T, configPath, _ string) {
					writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
defaults:
  harness: pi
  coordinator:
    harness: pi
  executor: herdr
projects:
  alpha:
    path: /alpha
`)
				},
				wantErr: "defaults.executor cannot be changed by reload",
			},
			{
				name: "bad workflow template variable",
				mutate: func(t *testing.T, _, workflowsDir string) {
					writeFile(t, filepath.Join(workflowsDir, "broken.yaml"), `version: 1
name: broken
description: Broken template.
steps:
  - id: implement
    type: agent
    prompt: "Fix {{ unknown.var }}"
`)
				},
				wantErr: `workflow "broken"`,
			},
			{
				name: "workflow step names an unknown harness profile",
				mutate: func(t *testing.T, _, workflowsDir string) {
					writeFile(t, filepath.Join(workflowsDir, "unknown-profile.yaml"), `version: 1
name: unknown-profile
description: Names a profile that does not exist.
steps:
  - id: implement
    type: agent
    harness: no-such-profile
    prompt: Fix it
`)
				},
				wantErr: `unknown harness profile "no-such-profile"`,
			},
			{
				name: "missing workflow step prompt_file",
				mutate: func(t *testing.T, _, workflowsDir string) {
					writeFile(t, filepath.Join(workflowsDir, "missing-prompt.yaml"), `version: 1
name: missing-prompt
description: Missing prompt file.
steps:
  - id: implement
    type: agent
    prompt_file: prompts/does-not-exist.md
`)
				},
				wantErr: `workflow "missing-prompt"`,
			},
			{
				name: "project allowlist names missing workflow",
				mutate: func(t *testing.T, configPath, _ string) {
					writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
defaults:
  harness: pi
  coordinator:
    harness: pi
projects:
  alpha:
    path: /alpha
    workflows: [nonexistent]
`)
				},
				wantErr: `project "alpha": allowlisted workflow "nonexistent" does not exist`,
			},
			{
				name: "project allowlist names workflow with empty description",
				mutate: func(t *testing.T, configPath, workflowsDir string) {
					writeFile(t, filepath.Join(workflowsDir, "undescribed.yaml"), `version: 1
name: undescribed
steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
`)
					writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
defaults:
  harness: pi
  coordinator:
    harness: pi
projects:
  alpha:
    path: /alpha
    workflows: [undescribed]
`)
				},
				wantErr: `project "alpha": allowlisted workflow "undescribed" has no description`,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				configPath, workflowsDir, source, reloader := setupValidFixture(t)
				before := source.Current()

				tc.mutate(t, configPath, workflowsDir)

				_, err := reloader.Reload(ctx)
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Reload() error = %v, want substring %q", err, tc.wantErr)
				}

				after := source.Current()
				if after.Limits.MaxParallelRuns != before.Limits.MaxParallelRuns ||
					after.Defaults.Executor != before.Defaults.Executor ||
					len(after.Projects) != len(before.Projects) ||
					after.Projects["alpha"].Path != before.Projects["alpha"].Path {
					t.Errorf("active config mutated after failed reload: got %+v, want %+v", after, before)
				}
			})
		}
	})

	t.Run("raising max_parallel_runs claims queued runs and lowering does not kill running runs", func(t *testing.T) {
		dir := t.TempDir()
		store, err := sqlite.Open(ctx, filepath.Join(dir, "lassie.db"))
		if err != nil {
			t.Fatalf("Open() error: %v", err)
		}
		defer store.Close()

		configPath := filepath.Join(dir, "config.yaml")
		workflowsDir := filepath.Join(dir, "workflows")
		writeFile(t, filepath.Join(workflowsDir, "quick-fix.yaml"), `version: 1
name: quick-fix
description: Quick fix.
steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
`)
		writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 1
defaults:
  harness: pi
  coordinator:
    harness: pi
  executor: fake
projects:
  demo:
    path: /demo-v1
    setup_script: /demo-v1/setup.sh
`)
		initial, err := config.Load(configPath)
		if err != nil {
			t.Fatalf("Load: %v", err)
		}

		source := app.NewConfigSource(initial)
		wfSource := workflow.NewDirectory(workflowsDir)
		executor := &gateExecutor{}
		executor.gate("run-1")
		executor.gate("run-2")

		scheduler := app.NewRunScheduler(store, executor, initial, filepath.Join(dir, "worktrees"), endlessIDs("evt"))
		scheduler.SetConfigSource(source)
		hooks := &fakeHookRunner{}
		scheduler.Hooks = hooks

		reloader := app.NewConfigReloader(configPath, config.Load, source, wfSource, scheduler)

		createdAt := time.Date(2026, time.April, 3, 12, 0, 0, 0, time.UTC)
		for i, id := range []string{"run-1", "run-2"} {
			run := domain.TaskRun{
				ID:         id,
				BaseCommit: "abc1234",
				Task: domain.Task{
					ID:        id + "-task",
					Input:     "task " + id,
					CreatedAt: createdAt.Add(time.Duration(i) * time.Second),
				},
				Project: "demo",
				Workflow: domain.WorkflowSnapshot{
					Version: 1,
					Name:    "quick-fix",
					Steps:   []domain.WorkflowStep{{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix"}},
				},
				Status:    domain.RunQueued,
				CreatedAt: createdAt.Add(time.Duration(i) * time.Second),
				Steps: []domain.StepRun{
					{ID: id + "-step", RunID: id, StepID: "implement", Status: domain.StepPending},
				},
			}
			if err := store.CreateTaskRun(ctx, run, domain.Event{
				ID: "created-" + id, TaskRunID: id, Type: "run_created", Data: []byte(`{}`), CreatedAt: run.CreatedAt,
			}); err != nil {
				t.Fatalf("CreateTaskRun(%s): %v", id, err)
			}
		}

		if err := scheduler.ProcessQueued(ctx); err != nil {
			t.Fatalf("ProcessQueued: %v", err)
		}
		waitUntil(t, "run-1 running", func() bool {
			statuses := activeStatuses(t, store)
			return statuses["run-1"] == domain.RunRunning && statuses["run-2"] == domain.RunQueued
		})

		// Reload with max_parallel_runs: 2 and a changed setup_script.
		writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 2
defaults:
  harness: pi
  coordinator:
    harness: pi
  executor: fake
projects:
  demo:
    path: /demo-v2
    setup_script: /demo-v2/setup.sh
`)
		if _, err := reloader.Reload(ctx); err != nil {
			t.Fatalf("Reload(raise limit): %v", err)
		}

		// Raising the limit starts run-2 immediately.
		waitUntil(t, "run-2 claimed after reload", func() bool {
			statuses := activeStatuses(t, store)
			return statuses["run-1"] == domain.RunRunning && statuses["run-2"] == domain.RunRunning
		})

		// Lower max_parallel_runs back to 1 while both runs are running: neither run is killed.
		writeFile(t, configPath, `version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 1
defaults:
  harness: pi
  coordinator:
    harness: pi
  executor: fake
projects:
  demo:
    path: /demo-v3
    setup_script: /demo-v3/setup.sh
`)
		if _, err := reloader.Reload(ctx); err != nil {
			t.Fatalf("Reload(lower limit): %v", err)
		}
		statuses := activeStatuses(t, store)
		if statuses["run-1"] != domain.RunRunning || statuses["run-2"] != domain.RunRunning {
			t.Fatalf("statuses after lowering limit = %+v, want both still running", statuses)
		}

		// Release both runs and verify each run used the setup_script from its own claim-time snapshot
		// (run-1 started with v1, run-2 started with v2) and released its snapshot on settlement.
		executor.releaseAll()
		scheduler.Wait()

		hookCalls := hooks.recorded()
		setupByRun := map[string]string{}
		for _, call := range hookCalls {
			setupByRun[call.env.RunID] = call.scriptPath
		}
		if setupByRun["run-1"] != "/demo-v1/setup.sh" {
			t.Errorf("run-1 setup = %q, want /demo-v1/setup.sh (pinned snapshot)", setupByRun["run-1"])
		}
		if setupByRun["run-2"] != "/demo-v2/setup.sh" {
			t.Errorf("run-2 setup = %q, want /demo-v2/setup.sh (claim-time snapshot)", setupByRun["run-2"])
		}

		// After settlement, run-1's snapshot was released so a fresh Snapshot("run-1") reads v3.
		if got := source.Snapshot("run-1").Projects["demo"].Path; got != "/demo-v3" {
			t.Errorf("Snapshot(run-1) after settlement = %q, want /demo-v3 (released)", got)
		}
	})
}

func TestReloadRejectsT3ProfileArgsInWorkflow(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	workflowsDir := filepath.Join(dir, "workflows")
	if err := os.MkdirAll(workflowsDir, 0o755); err != nil {
		t.Fatalf("mkdir workflows: %v", err)
	}
	write := func(t *testing.T, path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	write(t, filepath.Join(workflowsDir, "quick-fix.yaml"), `version: 1
name: quick-fix
description: Quick fix workflow.
steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
`)
	write(t, configPath, `version: 1
harnesses:
  claude:
    type: claude
  with-args:
    type: claude
    args: ["--yolo"]
defaults:
  harness: claude
  executor: t3
  coordinator:
    harness: claude
projects:
  alpha:
    path: /alpha
    workflows: [quick-fix]
`)
	initial, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("initial config.Load: %v", err)
	}
	source := app.NewConfigSource(initial)
	reloader := app.NewConfigReloader(configPath, config.Load, source, workflow.NewDirectory(workflowsDir), nil)

	write(t, filepath.Join(workflowsDir, "quick-fix.yaml"), `version: 1
name: quick-fix
description: Quick fix workflow.
steps:
  - id: implement
    type: agent
    harness: with-args
    prompt: Fix {{ task.input }}
`)
	_, err = reloader.Reload(ctx)
	if err == nil || !strings.Contains(err.Error(), "args are terminal flags and are not supported under the t3 executor") {
		t.Fatalf("Reload() error = %v, want t3 args rejection", err)
	}
	if got := source.Current().Projects["alpha"].Path; got != "/alpha" {
		t.Errorf("active config changed after failed reload: %q", got)
	}
}
