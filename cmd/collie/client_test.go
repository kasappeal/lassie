package main

import (
	"context"
	"fmt"
	"net"

	"github.com/kasappeal/Collie/internal/app"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kasappeal/Collie/internal/adapters/httpapi"
	"github.com/kasappeal/Collie/internal/domain"
)

func TestInferProject(t *testing.T) {
	projects := map[string]string{
		"collie":  "/home/kas/Projects/Collie",
		"website": "/home/kas/Projects",
	}

	t.Run("picks the longest containing project", func(t *testing.T) {
		name, err := inferProject("/home/kas/Projects/Collie/internal", projects)
		if err != nil {
			t.Fatalf("inferProject() unexpected error: %v", err)
		}
		if name != "collie" {
			t.Errorf("name = %q, want collie", name)
		}
	})

	t.Run("picks the parent project when cwd is outside nested ones", func(t *testing.T) {
		name, err := inferProject("/home/kas/Projects/website", projects)
		if err != nil {
			t.Fatalf("inferProject() unexpected error: %v", err)
		}
		if name != "website" {
			t.Errorf("name = %q, want website", name)
		}
	})

	t.Run("rejects working directories outside every project", func(t *testing.T) {
		if _, err := inferProject("/home/kas/Documents", projects); err == nil {
			t.Fatal("inferProject() error = nil, want error for unregistered directory")
		}
	})
}

func TestDeriveRuntimePaths(t *testing.T) {
	paths := deriveRuntimePaths("/config", "/data", "/run")
	if paths.configPath != filepath.Join("/config", "collie", "config.yaml") {
		t.Errorf("config path = %q", paths.configPath)
	}
	if paths.socket != filepath.Join("/run", "collie", "collie.sock") || paths.pidFile != filepath.Join("/run", "collie", "collie.pid") {
		t.Errorf("runtime files = %q, %q, want under /run/collie", paths.socket, paths.pidFile)
	}
	if paths.database != filepath.Join("/data", "collie", "collie.db") || paths.worktrees != filepath.Join("/data", "collie", "worktrees") {
		t.Errorf("data files = %q, %q, want under /data/collie", paths.database, paths.worktrees)
	}
}

// TestClientOverUnixSocket runs the real API adapter over a Unix socket and
// checks the thin client can talk to it end to end.
func TestClientOverUnixSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "collie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	submitted := domain.TaskRun{
		ID:      "run-1",
		Project: "collie",
		Status:  domain.RunQueued,
		Workflow: domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
		},
	}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"collie": {Name: "collie", Path: "/project"},
		},
	}
	api := httpapi.New(&fakeSubmitter{run: submitted}, &fakeRuns{runs: map[string]domain.TaskRun{"run-1": submitted}}, &fakeWorkflows{}, projects, nil, nil)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})

	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)

	client := newAPIClient(socket)
	var got []projectEntry
	status, _, err := client.do(http.MethodGet, "/v1/projects", nil, &got)
	if err != nil {
		t.Fatalf("client request: %v", err)
	}
	if status != http.StatusOK || len(got) != 1 || got[0].Name != "collie" {
		t.Fatalf("projects response = status %d, %+v", status, got)
	}

	var run runEntry
	status, _, err = client.do(http.MethodPost, "/v1/runs", map[string]string{
		"project":  "collie",
		"workflow": "quick-fix",
		"input":    "Fix it",
	}, &run)
	if err != nil {
		t.Fatalf("submit request: %v", err)
	}
	if status != http.StatusCreated || run.ID != "run-1" || run.Status != "queued" {
		t.Fatalf("run response = status %d, %+v", status, run)
	}
	if _, err := os.Stat(socket); err != nil {
		t.Errorf("socket disappeared: %v", err)
	}

	// The answer flow: a waiting run receives the user's reply.
	var answered struct {
		Status string `json:"status"`
	}
	status, _, err = client.do(http.MethodPost, "/v1/runs/run-1/answer", map[string]string{
		"answer": "Approach B",
	}, &answered)
	if err != nil {
		t.Fatalf("answer request: %v", err)
	}
	// The fake coordinator is absent in this server, so the endpoint must
	// say so instead of pretending.
	if status != http.StatusServiceUnavailable {
		t.Fatalf("answer response = status %d, want 503 without a coordinator", status)
	}
}

type fakeSubmitter struct {
	run domain.TaskRun
	err error
}

func (f *fakeSubmitter) Submit(ctx context.Context, project, workflowName, taskInput string) (app.Submission, error) {
	return app.Submission{Run: f.run}, f.err
}

type fakeRuns struct {
	runs map[string]domain.TaskRun
	err  error
}

func (f *fakeRuns) GetTaskRun(ctx context.Context, id string) (domain.TaskRun, error) {
	if f.err != nil {
		return domain.TaskRun{}, f.err
	}
	run, ok := f.runs[id]
	if !ok {
		return domain.TaskRun{}, fmt.Errorf("run not found")
	}
	return run, nil
}

func (f *fakeRuns) TaskRunEvents(ctx context.Context, taskRunID string) ([]domain.Event, error) {
	return nil, nil
}

type fakeWorkflows struct{}

func (f fakeWorkflows) Resolve(name string) (domain.WorkflowSnapshot, error) {
	return domain.WorkflowSnapshot{}, nil
}

func (f fakeWorkflows) List() ([]string, error) {
	return nil, nil
}
