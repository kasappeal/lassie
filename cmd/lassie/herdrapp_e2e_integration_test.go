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

// TestHerdrappRealExecution drives the real service against herdr-app and
// herdr-core with real pi sessions. It is opt-in because it creates actual
// desktop spaces and agent turns:
//
//	LASSIE_E2E_HERDRAPP=1 go test -tags integration ./cmd/lassie/ -run TestHerdrappRealExecution -v
//
// It requires herdr-app on PATH and a running Herdr Desktop window, isolates
// its own herdr-core session with HC_SESSION and scratch XDG directories, and
// closes only the space(s) the test's runs created.
func TestHerdrappRealExecution(t *testing.T) {
	if os.Getenv("LASSIE_E2E_HERDRAPP") != "1" {
		t.Skip("set LASSIE_E2E_HERDRAPP=1 to run the real herdr-app end-to-end test")
	}
	herdrApp, err := exec.LookPath("herdr-app")
	if err != nil {
		t.Skip("herdr-app not found on PATH; skipping herdr-app end-to-end test")
	}
	if output, err := exec.Command(herdrApp, "status").CombinedOutput(); err != nil {
		t.Skipf("herdr-app reports no window (%v): %s", err, strings.TrimSpace(string(output)))
	}
	hc, err := exec.LookPath("hc")
	if err != nil {
		t.Skip("hc not found on PATH; skipping herdr-app end-to-end test")
	}

	started := time.Now()
	t.Logf("e2e start %s: building fixture", started.Format("15:04:05"))

	root := t.TempDir()
	scratch := t.TempDir()
	for _, dir := range []string{
		filepath.Join(scratch, "config"),
		filepath.Join(scratch, "data"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("create scratch directory %s: %v", dir, err)
		}
	}
	t.Setenv("HC_SESSION", fmt.Sprintf("lassie-e2e-herdrapp-%d", time.Now().UnixNano()))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(scratch, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(scratch, "data"))

	paths := herdrcoreServicePaths(t, root)
	configPath := filepath.Join(root, "config", "lassie", "config.yaml")
	rawConfig, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatalf("read config fixture: %v", err)
	}
	// Pin herdr-app and keep step tabs open so the desktop assertion sees one
	// tab per session after the run settles.
	updated := strings.Replace(string(rawConfig), "executor: herdr-core", "executor: herdr-app\n  coordinator:\n    close_tabs: false", 1)
	if updated == string(rawConfig) {
		t.Fatalf("config fixture did not contain the herdr-core executor pin")
	}
	if err := os.WriteFile(configPath, []byte(updated), 0o600); err != nil {
		t.Fatalf("write herdr-app config fixture: %v", err)
	}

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

	runID := ""
	t.Cleanup(func() {
		if runID == "" {
			return
		}
		run, err := fetchRun(paths, runID)
		if err != nil {
			t.Logf("fetch run for herdr-app cleanup: %v", err)
			return
		}
		spaceID := run.Metadata["workspace_id"]
		if spaceID == "" {
			return
		}
		if output, err := exec.Command(herdrApp, "do", "space.close", "--id", spaceID, "--confirmed", "true").CombinedOutput(); err != nil {
			t.Logf("close Herdr Desktop space %s: %v: %s", spaceID, err, output)
		}
	})

	client := newAPIClient(paths.socket)
	waitForStatus := func(t *testing.T, id string, statuses ...string) runEntry {
		t.Helper()
		deadline := 6 * time.Minute
		timeout := time.After(deadline)
		for {
			run, err := fetchRun(paths, id)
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
				t.Fatalf("run %s did not reach %v within %v (status %q)", id, statuses, deadline, run.Status)
			case <-time.After(2 * time.Second):
			}
		}
	}

	const input = "Say ok; the command step does the rest."
	var run runEntry
	request := map[string]string{"project": "demo", "input": input, "workflow": "with-check"}
	status, raw, err := client.do(http.MethodPost, "/v1/runs", request, &run)
	if err != nil || status != http.StatusCreated {
		t.Fatalf("submit response = status %d, raw %s, err %v", status, raw, err)
	}
	runID = run.ID
	t.Logf("submitted run %s", run.ID)

	final := waitForStatus(t, run.ID, "succeeded", "failed", "waiting_for_user")
	if final.Status != "succeeded" {
		t.Fatalf("run settled as %q, want succeeded", final.Status)
	}

	title := final.Task.Title
	if title == "" {
		title = strings.Join(strings.Fields(input), " ")
	}
	wantSpace := "🐶 " + title
	spaces := herdrappLSSpaces(t, herdrApp)
	var found *herdrappSpaceInfo
	for i := range spaces {
		if spaces[i].Name == wantSpace || spaces[i].ID == final.Metadata["workspace_id"] {
			found = &spaces[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("herdr-app ls did not show the run space %q (space id %q); spaces: %+v", wantSpace, final.Metadata["workspace_id"], spaces)
	}
	tabs := map[string]bool{}
	for _, tab := range found.Tabs {
		tabs[tab.Name] = true
	}
	for _, wantTab := range []string{"coordinator", "implement", "check"} {
		if !tabs[wantTab] {
			t.Errorf("space %q tabs = %v, want tab %q", wantSpace, tabs, wantTab)
		}
	}
	t.Logf("e2e %v: herdr-app space %q present with tabs %v", time.Since(started), wantSpace, tabs)
}

type herdrappSpaceInfo struct {
	ID   string
	Name string
	Tabs []herdrappTabInfo
}

type herdrappTabInfo struct {
	ID   string
	Name string
}

// herdrappLSSpaces parses `herdr-app ls` tolerantly: the JSON tree shape when
// available, falling back to the indented text listing.
func herdrappLSSpaces(t *testing.T, herdrApp string) []herdrappSpaceInfo {
	t.Helper()
	output, err := exec.Command(herdrApp, "ls").Output()
	if err != nil {
		t.Logf("herdr-app ls: %v", err)
		return nil
	}
	trimmed := strings.TrimSpace(string(output))
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		if spaces, ok := parseHerdrappLSJSON(trimmed); ok {
			return spaces
		}
	}
	return parseHerdrappLSText(string(output))
}

func parseHerdrappLSJSON(output string) ([]herdrappSpaceInfo, bool) {
	var root any
	if err := json.Unmarshal([]byte(output), &root); err != nil {
		return nil, false
	}
	if object, ok := root.(map[string]any); ok {
		if result, ok := object["result"]; ok {
			root = result
		} else if data, ok := object["data"]; ok {
			root = data
		}
	}
	var spaceObjects []any
	switch typed := root.(type) {
	case []any:
		spaceObjects = typed
	case map[string]any:
		spaceObjects, _ = typed["spaces"].([]any)
	}
	var spaces []herdrappSpaceInfo
	for _, item := range spaceObjects {
		spaceObject, ok := item.(map[string]any)
		if !ok {
			continue
		}
		space := herdrappSpaceInfo{
			ID:   testFirstString(spaceObject, "id", "space_id", "spaceId"),
			Name: testFirstString(spaceObject, "name", "label", "title"),
		}
		tabItems, _ := spaceObject["tabs"].([]any)
		for _, tabItem := range tabItems {
			tabObject, ok := tabItem.(map[string]any)
			if !ok {
				continue
			}
			space.Tabs = append(space.Tabs, herdrappTabInfo{
				ID:   testFirstString(tabObject, "id", "tab_id", "tabId"),
				Name: testFirstString(tabObject, "name", "label", "title"),
			})
		}
		spaces = append(spaces, space)
	}
	return spaces, true
}

func testFirstString(object map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := object[key].(string); ok && value != "" {
			return value
		}
		if nested, ok := object[key].(map[string]any); ok {
			if value, ok := nested["id"].(string); ok && value != "" {
				return value
			}
		}
	}
	return ""
}

func parseHerdrappLSText(output string) []herdrappSpaceInfo {
	var spaces []herdrappSpaceInfo
	var currentSpace *herdrappSpaceInfo
	var currentTab *herdrappTabInfo
	for _, line := range strings.Split(output, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		switch {
		case strings.Contains(lower, "space"):
			spaces = append(spaces, herdrappSpaceInfo{ID: herdrappTextValue(trimmed, "space"), Name: herdrappTextName(trimmed)})
			currentSpace = &spaces[len(spaces)-1]
			currentTab = nil
		case strings.Contains(lower, "tab"):
			if currentSpace == nil {
				continue
			}
			currentSpace.Tabs = append(currentSpace.Tabs, herdrappTabInfo{
				ID:   herdrappTextValue(trimmed, "tab"),
				Name: herdrappTextName(trimmed),
			})
			currentTab = &currentSpace.Tabs[len(currentSpace.Tabs)-1]
			_ = currentTab
		}
	}
	return spaces
}

func herdrappTextValue(line, keyword string) string {
	lower := strings.ToLower(line)
	index := strings.Index(lower, keyword)
	if index < 0 {
		return ""
	}
	rest := strings.TrimLeft(strings.TrimSpace(line[index+len(keyword):]), ":=-[]() \t")
	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return ""
	}
	return strings.Trim(fields[0], ",:[]()")
}

func herdrappTextName(line string) string {
	if index := strings.Index(line, "name:"); index >= 0 {
		return strings.Trim(strings.TrimSpace(line[index+len("name:"):]), `"`)
	}
	if index := strings.Index(line, "name="); index >= 0 {
		return strings.Trim(strings.TrimSpace(line[index+len("name="):]), `"`)
	}
	return ""
}
