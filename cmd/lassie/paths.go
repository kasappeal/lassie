// Command lassie is Lassie's control plane: a background service (up, down)
// and a thin client (projects, workflows, run, status, events) talking
// to it over a Unix socket.
package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

const defaultUIAddr = "0.0.0.0:8765"

// runtimePaths holds every filesystem location the service and the client
// agree on. Derivation is pure so tests can pin the layout.
type runtimePaths struct {
	configPath   string
	workflowsDir string
	dataDir      string
	database     string
	worktrees    string
	artifacts    string
	logFile      string
	socket       string
	pidFile      string
	uiAddr       string
}

func deriveRuntimePaths(configHome, dataHome, runtimeDir string) runtimePaths {
	configDir := filepath.Join(configHome, "lassie")
	dataDir := filepath.Join(dataHome, "lassie")
	runtimeDir = filepath.Join(runtimeDir, "lassie")

	return runtimePaths{
		configPath:   filepath.Join(configDir, "config.yaml"),
		workflowsDir: filepath.Join(configDir, "workflows"),
		dataDir:      dataDir,
		database:     filepath.Join(dataDir, "lassie.db"),
		worktrees:    filepath.Join(dataDir, "worktrees"),
		artifacts:    filepath.Join(dataDir, "artifacts"),
		logFile:      filepath.Join(dataDir, "lassie.log"),
		socket:       filepath.Join(runtimeDir, "lassie.sock"),
		pidFile:      filepath.Join(runtimeDir, "lassie.pid"),
		uiAddr:       defaultUIAddr,
	}
}

// inferProject picks the registered project that contains the working
// directory; the longest match wins so nested projects behave sensibly.
func inferProject(cwd string, projects map[string]string) (string, error) {
	bestName := ""
	bestPath := ""
	for name, path := range projects {
		if !withinDirectory(cwd, path) {
			continue
		}
		if len(path) > len(bestPath) {
			bestName = name
			bestPath = path
		}
	}
	if bestName == "" {
		return "", fmt.Errorf("no registered project contains %q; pass --project or run inside a registered project", cwd)
	}
	return bestName, nil
}

// withinDirectory reports whether cwd is root itself or a descendant of it.
func withinDirectory(cwd, root string) bool {
	if cwd == root {
		return true
	}
	rel, err := filepath.Rel(root, cwd)
	if err != nil {
		return false
	}
	if rel == ".." || rel == "." {
		return false
	}
	return !filepath.IsAbs(rel) && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
