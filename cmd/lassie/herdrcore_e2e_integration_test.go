//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestHerdrcoreRealExecution drives the real service against herdr-core's hc
// CLI and real pi sessions. It is opt-in because it creates actual terminals
// and agent turns:
//
//	LASSIE_E2E_HERDCORE=1 go test -tags integration ./cmd/lassie/ -run TestHerdrcoreRealExecution -v
//
// It also requires hc on PATH, isolates its own core with HC_SESSION and
// scratch XDG directories, and cleans up every terminal labeled with each
// run's ID.
func TestHerdrcoreRealExecution(t *testing.T) {
	if os.Getenv("LASSIE_E2E_HERDCORE") != "1" {
		t.Skip("set LASSIE_E2E_HERDCORE=1 to run the real herdr-core end-to-end test")
	}
	hc, err := exec.LookPath("hc")
	if err != nil {
		t.Skip("hc not found on PATH; skipping herdr-core end-to-end test")
	}

	started := time.Now()
	t.Logf("e2e start %s: building fixture", started.Format("15:04:05"))

	root := t.TempDir()
	// herdr-core's own rule: tests that need their own core use their own
	// HC_SESSION and scratch XDG folders.
	scratch := t.TempDir()
	for _, dir := range []string{
		filepath.Join(scratch, "config"),
		filepath.Join(scratch, "data"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("create scratch directory %s: %v", dir, err)
		}
	}
	t.Setenv("HC_SESSION", fmt.Sprintf("lassie-e2e-%d", time.Now().UnixNano()))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(scratch, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(scratch, "data"))

	paths := herdrcoreServicePaths(t, root)

	if output, err := exec.Command(hc, "server", "start").CombinedOutput(); err != nil {
		t.Fatalf("start herdr-core: %v: %s", err, output)
	}
	t.Cleanup(func() {
		if output, err := exec.Command(hc, "server", "stop").CombinedOutput(); err != nil {
			t.Logf("stop herdr-core: %v: %s", err, output)
		}
	})

	handle, err := startService(paths)
	if err != nil {
		t.Fatalf("start service: %v", err)
	}
	t.Logf("e2e: service up after %v, socket %s", time.Since(started), paths.socket)
	t.Cleanup(func() {
		if err := handle.Stop(); err != nil {
			t.Logf("service stop: %v", err)
		}
	})

	client := newAPIClient(paths.socket)

	waitForStatus := func(t *testing.T, runID string, statuses ...string) runEntry {
		t.Helper()
		deadline := 6 * time.Minute
		timeout := time.After(deadline)
		for {
			run, err := fetchRun(paths, runID)
			if err != nil {
				t.Fatalf("fetch run: %v", err)
			}
			for _, status := range statuses {
				if run.Status == status {
					return run
				}
			}
			select {
			case <-timeout:
				t.Fatalf("run %s did not reach %v within %v (status %q)", runID, statuses, deadline, run.Status)
			case <-time.After(2 * time.Second):
			}
		}
	}
	eventSummaries := func(runID string) ([]string, []string) {
		var events []map[string]any
		status, raw, err := client.do(http.MethodGet, "/v1/runs/"+runID+"/events", nil, &events)
		if err != nil || status != http.StatusOK {
			t.Fatalf("events request = status %d, raw %s, err %v", status, raw, err)
		}
		var types, details []string
		for _, event := range events {
			encoded, _ := json.Marshal(event["data"])
			types = append(types, fmt.Sprint(event["type"]))
			details = append(details, fmt.Sprintf("%s %s", event["type"], encoded))
		}
		return types, details
	}
	eventTypes := func(runID string) []string {
		types, _ := eventSummaries(runID)
		return types
	}
	submit := func(t *testing.T, workflow, input string) runEntry {
		t.Helper()
		t.Logf("e2e %s: submitting (workflow %q)", time.Since(started), workflow)
		var run runEntry
		request := map[string]string{"project": "demo", "input": input}
		if workflow != "" {
			request["workflow"] = workflow
		}
		status, raw, err := client.do(http.MethodPost, "/v1/runs", request, &run)
		if err != nil || status != http.StatusCreated {
			t.Fatalf("submit response = status %d, raw %s, err %v", status, raw, err)
		}
		return run
	}
	trackRunCleanup := func(t *testing.T, runID string) {
		t.Helper()
		label := "lassie-run=" + runID
		before := herdrcoreTerminalNames(t, hc, label)
		t.Cleanup(func() {
			after := herdrcoreTerminalNames(t, hc, label)
			for name := range after {
				if before[name] {
					continue
				}
				_ = exec.Command(hc, "kill", name).Run()
				_ = exec.Command(hc, "rm", name).Run()
			}
		})
	}

	t.Run("a preselected run (-w) is coordinated by a coordinator terminal", func(t *testing.T) {
		run := submit(t, "ok-fix", `Say the word ok.`)
		trackRunCleanup(t, run.ID)

		final := waitForStatus(t, run.ID, "succeeded", "failed", "waiting_for_user")
		if final.Status != "succeeded" {
			_, details := eventSummaries(run.ID)
			t.Fatalf("run settled as %q; events: %v", final.Status, details)
		}

		types := eventTypes(run.ID)
		for _, want := range []string{"step_started", "step_reported"} {
			if !strings.Contains(fmt.Sprint(types), want) {
				t.Errorf("event types = %v, want %s", types, want)
			}
		}
		if strings.Contains(fmt.Sprint(types), "workflow_selected") {
			t.Errorf("event types = %v, want no triage for a preselected workflow", types)
		}

		digits := strings.ReplaceAll(run.ID, "-", "")
		if len(digits) > 22 {
			digits = digits[:22]
		}
		wantCoordinator := "lassie-" + digits
		if got := final.Metadata["agent_name"]; got != wantCoordinator {
			t.Errorf("agent_name = %q, want the coordinator terminal %q", got, wantCoordinator)
		}

		content, err := os.ReadFile(filepath.Join(paths.artifacts, run.ID, "result-implement.json"))
		if err != nil {
			t.Fatalf("read step result: %v", err)
		}
		var result map[string]string
		if err := json.Unmarshal(content, &result); err != nil {
			t.Fatalf("decode step result %s: %v", content, err)
		}
		if result["status"] != "succeeded" || result["run_id"] != run.ID {
			t.Errorf("step result = %v, want the reported outcome for run %s", result, run.ID)
		}
		t.Logf("e2e %v: preselected-coordinated subtest complete", time.Since(started))
	})

	t.Run("a preselected run with a command step executes it in the environment", func(t *testing.T) {
		run := submit(t, "with-check", `Say ok; the command step does the rest.`)
		trackRunCleanup(t, run.ID)

		final := waitForStatus(t, run.ID, "succeeded", "failed", "waiting_for_user")
		if final.Status != "succeeded" {
			_, details := eventSummaries(run.ID)
			t.Fatalf("run settled as %q; events: %v", final.Status, details)
		}
		checkStep := ""
		for _, step := range final.Steps {
			if step.StepID == "check" {
				checkStep = step.Status
			}
		}
		if checkStep != "succeeded" {
			t.Fatalf("command step state = %q, want succeeded", checkStep)
		}
		t.Logf("e2e %v: preselected-command subtest complete", time.Since(started))
	})

	t.Run("a coordinated run gets its workflow selected by the coordinator", func(t *testing.T) {
		run := submit(t, "", "Say the word ok. Nothing else to build: pick the fitting workflow and finish the run.")
		trackRunCleanup(t, run.ID)

		final := waitForStatus(t, run.ID, "succeeded", "failed", "waiting_for_user")

		types := eventTypes(run.ID)
		selected := false
		for _, eventType := range types {
			if eventType == "workflow_selected" {
				selected = true
			}
		}
		if !selected {
			t.Fatalf("coordinated run %s settled as %q with events %v, want workflow_selected", run.ID, final.Status, types)
		}
		t.Logf("coordinated run %s settled as %q (events: %v)", run.ID, final.Status, types)
	})
}

// herdrcoreServicePaths builds a real service fixture with the herdrcore
// executor, a git project directory, and a prompt library with two workflows:
// one single-step worker workflow and a tiny two-workflow catalog for triage.
func herdrcoreServicePaths(t *testing.T, root string) runtimePaths {
	t.Helper()

	configDir := filepath.Join(root, "config", "lassie")
	if err := os.MkdirAll(filepath.Join(configDir, "workflows"), 0o755); err != nil {
		t.Fatalf("create config directories: %v", err)
	}
	projectDir := filepath.Join(root, "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("create project directory: %v", err)
	}
	for _, args := range [][]string{
		{"init", "-q"}, {"config", "user.email", "lassie@example.com"},
		{"config", "user.name", "Lassie"}, {"add", "-A"},
		{"commit", "-q", "-m", "fixture", "--allow-empty"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = projectDir
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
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
  executor: herdr-core
projects:
  demo:
    path: %q
    workflows: [ok-fix, noop, with-check]
`, filepath.Join(root, "project"))
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(configYAML), 0o600); err != nil {
		t.Fatalf("write config fixture: %v", err)
	}

	okFix := `version: 1
name: ok-fix
description: 'A trivial task for exercising the machinery: one agent says ok and reports.'
steps:
  - id: implement
    type: agent
    prompt: |
      {{ task.input }}
`
	withCheck := `version: 1
name: with-check
description: 'Say ok, then prove the environment with a real command step.'
steps:
  - id: implement
    type: agent
    prompt: |
      Say the word ok.
  - id: check
    type: command
    run: |
      echo "environment is alive"; test -e .git && echo "worktree present"
`
	if err := os.WriteFile(filepath.Join(configDir, "workflows", "with-check.yaml"), []byte(withCheck), 0o600); err != nil {
		t.Fatalf("write workflow fixture: %v", err)
	}

	noOp := `version: 1
name: noop
description: 'Do nothing at all: one agent acknowledges the task and reports succeeded.'
steps:
  - id: implement
    type: agent
    prompt: |
      Acknowledge this task briefly, then say ok.
`
	if err := os.WriteFile(filepath.Join(configDir, "workflows", "ok-fix.yaml"), []byte(okFix), 0o600); err != nil {
		t.Fatalf("write workflow fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "workflows", "noop.yaml"), []byte(noOp), 0o600); err != nil {
		t.Fatalf("write workflow fixture: %v", err)
	}

	paths := deriveRuntimePaths(filepath.Join(root, "config"), filepath.Join(root, "data"), filepath.Join(root, "run"))
	paths.uiAddr = "127.0.0.1:0"
	return paths
}

// herdrcoreTerminalNames lists the terminal names carrying a label. It is used
// only for test cleanup, so failures are logged rather than fatal.
func herdrcoreTerminalNames(t *testing.T, hc, label string) map[string]bool {
	t.Helper()
	list, err := exec.Command(hc, "ls", "--label", label).Output()
	if err != nil {
		t.Logf("list hc terminals for label %q: %v", label, err)
		return nil
	}
	var response struct {
		Result struct {
			Terminals []struct {
				Name string `json:"name"`
			} `json:"terminals"`
		} `json:"result"`
	}
	if err := json.Unmarshal(list, &response); err != nil {
		t.Logf("parse hc terminal list: %v", err)
		return nil
	}
	names := make(map[string]bool, len(response.Result.Terminals))
	for _, terminal := range response.Result.Terminals {
		names[terminal.Name] = true
	}
	return names
}
