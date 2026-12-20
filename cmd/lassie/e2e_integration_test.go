//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/domain"
)

// TestMilestoneThreeServiceEndToEnd drives the real service wiring over a
// real Unix socket: config and workflow fixtures, submission through the API,
// fake executor settlement, event history, conflict rejection, and restart
// reconciliation.
func TestMilestoneThreeServiceEndToEnd(t *testing.T) {
	root := t.TempDir()
	paths := fixtureServicePaths(t, root)

	handle, err := startService(paths)
	if err != nil {
		t.Fatalf("start service: %v", err)
	}
	t.Cleanup(func() { handle.Stop() })

	client := newAPIClient(paths.socket)

	runStatusIs := func(runID, want string) bool {
		run, err := fetchRun(paths, runID)
		if err != nil {
			return false
		}
		return run.Status == want
	}

	eventTypes := func(runID string) ([]string, error) {
		var events []map[string]any
		status, raw, err := client.do(http.MethodGet, "/v1/runs/"+runID+"/events", nil, &events)
		if err != nil || status != http.StatusOK {
			return nil, fmt.Errorf("events request = status %d, raw %s, err %v", status, raw, err)
		}
		var types []string
		for _, event := range events {
			types = append(types, fmt.Sprint(event["type"]))
		}
		return types, nil
	}

	submit := func(input string) (runEntry, error) {
		var run runEntry
		status, raw, err := client.do(http.MethodPost, "/v1/runs", map[string]string{
			"project":  "demo",
			"workflow": "quick-fix",
			"input":    input,
		}, &run)
		if err != nil {
			return run, err
		}
		if status != http.StatusCreated {
			return run, fmt.Errorf("submit response = status %d, raw %s", status, raw)
		}
		return run, nil
	}

	t.Run("runs a submitted task through the fake executor", func(t *testing.T) {
		run, err := submit("Fix the validation error")
		if err != nil {
			t.Fatalf("submit: %v", err)
		}

		waitUntil(func() bool { return runStatusIs(run.ID, "succeeded") }, 5*time.Second)
		run, err = fetchRun(paths, run.ID)
		if err != nil {
			t.Fatalf("fetch run: %v", err)
		}
		if len(run.Steps) != 1 || run.Steps[0].Status != "succeeded" {
			t.Errorf("steps = %+v, want one succeeded step", run.Steps)
		}

		types, err := eventTypes(run.ID)
		if err != nil {
			t.Fatalf("events: %v", err)
		}
		if fmt.Sprint(types) != "[run_created run_started step_started step_agent_started step_reported run_succeeded]" {
			t.Errorf("event order = %v, want the coordinated stream ending in run_succeeded", types)
		}

		content, err := os.ReadFile(filepath.Join(paths.artifacts, run.ID, "result.json"))
		if err != nil {
			t.Fatalf("read result file: %v", err)
		}
		var result struct {
			Status string `json:"status"`
			RunDir string `json:"run_dir"`
		}
		if err := json.Unmarshal(content, &result); err != nil {
			t.Fatalf("decode result file: %v", err)
		}
		if result.Status != "succeeded" || result.RunDir != filepath.Join(root, "project") {
			t.Errorf("result = %+v, want succeeded in the project path (auto worktree mode without git)", result)
		}
	})

	t.Run("fails deterministically on marked inputs", func(t *testing.T) {
		run, err := submit("please fail")
		if err != nil {
			t.Fatalf("submit: %v", err)
		}

		waitUntil(func() bool { return runStatusIs(run.ID, "failed") }, 5*time.Second)

		types, err := eventTypes(run.ID)
		if err != nil {
			t.Fatalf("events: %v", err)
		}
		if fmt.Sprint(types) != "[run_created run_started step_started step_agent_started step_reported run_failed]" {
			t.Errorf("event order = %v, want the coordinated stream ending in run_failed", types)
		}

		// Delete the settled run and verify it and its artifacts are removed.
		if err := runDeleteCommand(paths, []string{run.ID}); err != nil {
			t.Fatalf("runDeleteCommand(): %v", err)
		}
		if _, err := fetchRun(paths, run.ID); err == nil {
			t.Errorf("fetchRun() after delete succeeded, want not found")
		}
		if _, err := os.Stat(filepath.Join(paths.artifacts, run.ID)); !os.IsNotExist(err) {
			t.Errorf("artifacts directory still exists after delete: %v", err)
		}
	})

	t.Run("a coordinated run without -w is triaged by the fake coordinator", func(t *testing.T) {
		var run runEntry
		status, raw, err := client.do(http.MethodPost, "/v1/runs", map[string]string{
			"project": "demo",
			"input":   "Fix the triaged error",
		}, &run)
		if err != nil || status != http.StatusCreated {
			t.Fatalf("submit without workflow = status %d, raw %s, err %v", status, raw, err)
		}

		waitUntil(func() bool { return runStatusIs(run.ID, "succeeded") }, 5*time.Second)

		types, err := eventTypes(run.ID)
		if err != nil {
			t.Fatalf("events: %v", err)
		}
		if !strings.Contains(fmt.Sprint(types), "workflow_selected") {
			t.Errorf("event types = %v, want workflow_selected from fake triage", types)
		}
		if types[len(types)-1] != "run_succeeded" {
			t.Errorf("last event = %q, want run_succeeded", types[len(types)-1])
		}
	})

	t.Run("drafts interrupted runs into waiting on restart and rejects a second run", func(t *testing.T) {
		run, err := submit("interrupted work")
		if err != nil {
			t.Fatalf("submit: %v", err)
		}
		waitUntil(func() bool { return runStatusIs(run.ID, "succeeded") }, 5*time.Second)

		if err := handle.Stop(); err != nil {
			t.Fatalf("stop service: %v", err)
		}
		if err := forceRunningStatus(t, paths, run.ID); err != nil {
			t.Fatalf("force interrupted state: %v", err)
		}

		restarted, err := startService(paths)
		if err != nil {
			t.Fatalf("restart service: %v", err)
		}
		t.Cleanup(func() { restarted.Stop() })

		waitUntil(func() bool { return runStatusIs(run.ID, "waiting_for_user") }, 5*time.Second)

		// The waiting run occupies the project, so a second submission must
		// conflict instead of queueing behind it.
		var conflict runEntry
		status, raw, err := client.do(http.MethodPost, "/v1/runs", map[string]string{
			"project": "demo", "workflow": "quick-fix", "input": "conflicting work",
		}, &conflict)
		if err != nil {
			t.Fatalf("conflicting submit: %v", err)
		}
		if status != http.StatusConflict {
			t.Errorf("conflicting submit = status %d, raw %s, want 409 conflict", status, raw)
		}
	})
}

// fixtureServicePaths writes the config and workflow fixtures under root and
// returns the paths the service uses.
func fixtureServicePaths(t *testing.T, root string) runtimePaths {
	t.Helper()

	configDir := filepath.Join(root, "config", "lassie")
	if err := os.MkdirAll(filepath.Join(configDir, "workflows"), 0o755); err != nil {
		t.Fatalf("create config directories: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "project"), 0o755); err != nil {
		t.Fatalf("create project directory: %v", err)
	}

	configYAML := fmt.Sprintf(`version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 2
defaults:
  harness: pi
  coordinator:
    harness: pi
projects:
  demo:
    path: %q
`, filepath.Join(root, "project"))
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(configYAML), 0o600); err != nil {
		t.Fatalf("write config fixture: %v", err)
	}
	workflowYAML := `version: 1
name: quick-fix
steps:
  - id: implement
    type: agent
    prompt: Fix {{ task.input }}
`
	if err := os.WriteFile(filepath.Join(configDir, "workflows", "quick-fix.yaml"), []byte(workflowYAML), 0o600); err != nil {
		t.Fatalf("write workflow fixture: %v", err)
	}

	paths := deriveRuntimePaths(filepath.Join(root, "config"), filepath.Join(root, "data"), filepath.Join(root, "run"))
	paths.uiAddr = "127.0.0.1:0"
	return paths
}

// forceRunningStatus marks a run as running directly in storage, simulating a
// service that crashed mid-execution.
func forceRunningStatus(t *testing.T, paths runtimePaths, runID string) error {
	t.Helper()

	ctx := context.Background()
	store, err := sqlite.Open(ctx, paths.database)
	if err != nil {
		return err
	}
	defer store.Close()

	run, err := store.GetTaskRun(ctx, runID)
	if err != nil {
		return err
	}
	// A crash bypassed the domain, so the simulation writes the state
	// directly instead of transitioning through the lifecycle.
	run.Status = domain.RunRunning
	return store.SaveTaskRun(ctx, run, domain.Event{
		ID:        "forced-running-event",
		TaskRunID: run.ID,
		Type:      "forced_running",
		Data:      []byte(`{}`),
		CreatedAt: time.Now().UTC(),
	})
}

func TestServiceReloadEndToEnd(t *testing.T) {
	root := t.TempDir()
	paths := fixtureServicePaths(t, root)

	handle, err := startService(paths)
	if err != nil {
		t.Fatalf("start service: %v", err)
	}
	t.Cleanup(func() { handle.Stop() })

	client := newAPIClient(paths.socket)

	// Add a second project directory and a new workflow file, and update config.yaml.
	secondProjectPath := filepath.Join(root, "project-two")
	if err := os.MkdirAll(secondProjectPath, 0o755); err != nil {
		t.Fatalf("create second project dir: %v", err)
	}
	newWorkflowYAML := `version: 1
name: polish
description: Polish a change and verify.
steps:
  - id: polish
    type: agent
    prompt: Polish {{ task.input }}
`
	if err := os.WriteFile(filepath.Join(paths.workflowsDir, "polish.yaml"), []byte(newWorkflowYAML), 0o600); err != nil {
		t.Fatalf("write new workflow: %v", err)
	}
	updatedConfigYAML := fmt.Sprintf(`version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 3
defaults:
  harness: pi
  coordinator:
    harness: pi
projects:
  demo:
    path: %q
  second:
    path: %q
    workflows: [polish]
`, filepath.Join(root, "project"), secondProjectPath)
	if err := os.WriteFile(paths.configPath, []byte(updatedConfigYAML), 0o600); err != nil {
		t.Fatalf("write updated config: %v", err)
	}

	if err := runReloadCommand(paths, nil); err != nil {
		t.Fatalf("runReloadCommand() after valid edits: %v", err)
	}

	projects, err := client.listProjects()
	if err != nil {
		t.Fatalf("listProjects(): %v", err)
	}
	if len(projects) != 2 || projects[0].Name != "demo" || projects[1].Name != "second" {
		t.Fatalf("projects after reload = %+v, want [demo second]", projects)
	}

	var workflows []struct {
		Name string `json:"name"`
	}
	status, raw, err := client.do(http.MethodGet, "/v1/workflows", nil, &workflows)
	if err != nil || status != http.StatusOK {
		t.Fatalf("GET /v1/workflows = status %d, raw %s, err %v", status, raw, err)
	}
	names := make([]string, 0, len(workflows))
	for _, workflow := range workflows {
		names = append(names, workflow.Name)
	}
	if fmt.Sprint(names) != "[polish quick-fix]" {
		t.Fatalf("workflows after reload = %v, want [polish quick-fix]", names)
	}

	// Submit a run to the newly registered project using the newly added workflow.
	var run runEntry
	status, raw, err = client.do(http.MethodPost, "/v1/runs", map[string]string{
		"project":  "second",
		"workflow": "polish",
		"input":    "Tidy up README",
	}, &run)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("POST /v1/runs to reloaded project = status %d, raw %s, err %v", status, raw, err)
	}
	waitUntil(func() bool {
		fetched, err := fetchRun(paths, run.ID)
		return err == nil && fetched.Status == "succeeded"
	}, 5*time.Second)

	// Write an invalid config, verify reload fails, and verify the previous config stays active.
	if err := os.WriteFile(paths.configPath, []byte("version: 1\nharnesses:\n  pi:\n    type: pi\nlimits:\n  max_parallel_runs: 0\ndefaults:\n  harness: pi\n  coordinator:\n    harness: pi\nprojects:\n  demo:\n    path: /tmp\n"), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	if err := runReloadCommand(paths, nil); err == nil {
		t.Fatal("runReloadCommand() with invalid config succeeded, want error")
	}

	// GET /v1/projects reflects config.yaml when the project editor is wired, so
	// verify the active configuration directly by submitting to the reloaded project.
	var runAfterFailure runEntry
	status, raw, err = client.do(http.MethodPost, "/v1/runs", map[string]string{
		"project":  "second",
		"workflow": "polish",
		"input":    "Verify previous config stays active",
	}, &runAfterFailure)
	if err != nil || status != http.StatusCreated {
		t.Errorf("POST /v1/runs after failed reload = status %d, raw %s, err %v; previous config was not preserved", status, raw, err)
	}
}
