package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestInferProject(t *testing.T) {
	projects := map[string]string{
		"lassie":  "/home/kas/Projects/Lassie",
		"website": "/home/kas/Projects",
	}

	t.Run("picks the longest containing project", func(t *testing.T) {
		name, err := inferProject("/home/kas/Projects/Lassie/internal", projects)
		if err != nil {
			t.Fatalf("inferProject() unexpected error: %v", err)
		}
		if name != "lassie" {
			t.Errorf("name = %q, want lassie", name)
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
	if paths.configPath != filepath.Join("/config", "lassie", "config.yaml") {
		t.Errorf("config path = %q", paths.configPath)
	}
	if paths.socket != filepath.Join("/run", "lassie", "lassie.sock") || paths.pidFile != filepath.Join("/run", "lassie", "lassie.pid") {
		t.Errorf("runtime files = %q, %q, want under /run/lassie", paths.socket, paths.pidFile)
	}
	if paths.database != filepath.Join("/data", "lassie", "lassie.db") || paths.worktrees != filepath.Join("/data", "lassie", "worktrees") {
		t.Errorf("data files = %q, %q, want under /data/lassie", paths.database, paths.worktrees)
	}
	if paths.uiAddr != "0.0.0.0:8765" {
		t.Errorf("uiAddr = %q, want 0.0.0.0:8765", paths.uiAddr)
	}
}

// TestClientOverUnixSocket runs the real API adapter over a Unix socket and
// checks the thin client can talk to it end to end.
func TestClientOverUnixSocket(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	submitted := domain.TaskRun{
		ID:      "run-1",
		Project: "lassie",
		Status:  domain.RunQueued,
		Workflow: domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
		},
	}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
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
	if status != http.StatusOK || len(got) != 1 || got[0].Name != "lassie" {
		t.Fatalf("projects response = status %d, %+v", status, got)
	}

	var run runEntry
	status, _, err = client.do(http.MethodPost, "/v1/runs", map[string]string{
		"project":  "lassie",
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
	run          domain.TaskRun
	err          error
	lastProject  string
	lastWorkflow string
	lastTitle    string
	lastInput    string
	lastSource   string
	// lastFiles maps each uploaded file name to its content.
	lastFiles map[string]string
}

func (f *fakeSubmitter) SubmitRun(ctx context.Context, req app.SubmitRequest) (app.Submission, error) {
	f.lastFiles = map[string]string{}
	for _, upload := range req.Artifacts {
		content, _ := io.ReadAll(upload.Content)
		f.lastFiles[upload.Name] = string(content)
	}
	f.lastProject = req.Project
	f.lastWorkflow = req.Workflow
	f.lastInput = req.Input
	f.lastTitle = req.Title
	f.lastSource = req.Source
	return app.Submission{Run: f.run}, f.err
}

type fakeRuns struct {
	runs     map[string]domain.TaskRun
	list     []domain.TaskRun
	err      error
	getCalls int
}

func (f *fakeRuns) ListTaskRuns(ctx context.Context) ([]domain.TaskRun, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.list, nil
}

func (f *fakeRuns) GetTaskRun(ctx context.Context, id string) (domain.TaskRun, error) {
	f.getCalls++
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

func TestRunRunCommand(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	submitted := domain.TaskRun{
		ID:      "run-coord-1",
		Project: "lassie",
		Status:  domain.RunQueued,
	}
	submitter := &fakeSubmitter{run: submitted}
	runs := &fakeRuns{runs: map[string]domain.TaskRun{submitted.ID: submitted}}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
		},
	}
	api := httpapi.New(submitter, runs, &fakeWorkflows{}, projects, nil, nil)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})

	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	paths := runtimePaths{socket: socket}
	// Tests may run inside a coordinator session; source inheritance must
	// not reach for that run.
	t.Setenv("LASSIE_RUN_ID", "")

	t.Run("coordinated run submits and returns immediately without polling or attaching", func(t *testing.T) {
		runs.getCalls = 0
		output := captureStdout(t, func() {
			err := runRunCommand(paths, []string{"--project", "lassie", "Fix", "the", "bug"})
			if err != nil {
				t.Fatalf("runRunCommand() unexpected error: %v", err)
			}
		})

		want := "submitted run run-coord-1 (status queued, project lassie)\n"
		if output != want {
			t.Errorf("stdout = %q, want %q", output, want)
		}
		if submitter.lastProject != "lassie" || submitter.lastWorkflow != "" || submitter.lastInput != "Fix the bug" {
			t.Errorf("submitted (%q, %q, %q), want (lassie, \"\", \"Fix the bug\")", submitter.lastProject, submitter.lastWorkflow, submitter.lastInput)
		}
		if runs.getCalls != 0 {
			t.Errorf("GetTaskRun calls = %d, want 0 (no polling for coordinator session)", runs.getCalls)
		}
	})

	t.Run("--file uploads the files with the task", func(t *testing.T) {
		dir := t.TempDir()
		first := filepath.Join(dir, "bug.png")
		second := filepath.Join(dir, "notes.txt")
		os.WriteFile(first, []byte("png"), 0o644)
		os.WriteFile(second, []byte("notes"), 0o644)
		output := captureStdout(t, func() {
			err := runRunCommand(paths, []string{"--project", "lassie", "--title", "Bug", "--file", first, "--file", second, "Fix", "the", "bug"})
			if err != nil {
				t.Fatalf("runRunCommand() unexpected error: %v", err)
			}
		})
		if output != "submitted run run-coord-1 (status queued, project lassie)\n" {
			t.Errorf("stdout = %q", output)
		}
		if submitter.lastInput != "Fix the bug" || submitter.lastTitle != "Bug" || submitter.lastProject != "lassie" {
			t.Errorf("submitted (%q, %q, %q)", submitter.lastProject, submitter.lastTitle, submitter.lastInput)
		}
		if submitter.lastFiles["bug.png"] != "png" || submitter.lastFiles["notes.txt"] != "notes" {
			t.Errorf("uploaded files = %v, want both files", submitter.lastFiles)
		}
	})

	t.Run("--file with a missing file fails before submitting", func(t *testing.T) {
		submitter.lastInput = ""
		err := runRunCommand(paths, []string{"--project", "lassie", "--file", "/does/not/exist", "Fix"})
		if err == nil || submitter.lastInput != "" {
			t.Errorf("error = %v, submitted input %q, want an error and no submission", err, submitter.lastInput)
		}
	})

	t.Run("-w passes the workflow to the submitter", func(t *testing.T) {
		output := captureStdout(t, func() {
			err := runRunCommand(paths, []string{"--project", "lassie", "-w", "quick-fix", "Fix", "the", "bug"})
			if err != nil {
				t.Fatalf("runRunCommand() unexpected error: %v", err)
			}
		})

		want := "submitted run run-coord-1 (status queued, project lassie)\n"
		if output != want {
			t.Errorf("stdout = %q, want %q", output, want)
		}
		if submitter.lastWorkflow != "quick-fix" {
			t.Errorf("submitted workflow = %q, want quick-fix", submitter.lastWorkflow)
		}
	})

	t.Run("--json outputs the JSON response and returns immediately", func(t *testing.T) {
		runs.getCalls = 0
		output := captureStdout(t, func() {
			err := runRunCommand(paths, []string{"--project", "lassie", "--json", "Fix", "the", "bug"})
			if err != nil {
				t.Fatalf("runRunCommand() unexpected error: %v", err)
			}
		})

		var got runEntry
		if err := json.Unmarshal([]byte(output), &got); err != nil {
			t.Fatalf("decode JSON output %q: %v", output, err)
		}
		if got.ID != "run-coord-1" || got.Status != "queued" || got.Project != "lassie" {
			t.Errorf("JSON run = %+v, want ID=run-coord-1 Status=queued Project=lassie", got)
		}
		if runs.getCalls != 0 {
			t.Errorf("GetTaskRun calls = %d, want 0", runs.getCalls)
		}
	})

	t.Run("--title passes custom title to the submitter", func(t *testing.T) {
		output := captureStdout(t, func() {
			err := runRunCommand(paths, []string{"--project", "lassie", "--title", "Fix login bug", "Detailed", "multi-line", "description"})
			if err != nil {
				t.Fatalf("runRunCommand() unexpected error: %v", err)
			}
		})

		want := "submitted run run-coord-1 (status queued, project lassie)\n"
		if output != want {
			t.Errorf("stdout = %q, want %q", output, want)
		}
		if submitter.lastTitle != "Fix login bug" || submitter.lastInput != "Detailed multi-line description" {
			t.Errorf("submitted title=%q input=%q, want title=%q input=%q", submitter.lastTitle, submitter.lastInput, "Fix login bug", "Detailed multi-line description")
		}
	})

	parent := domain.TaskRun{ID: "run-parent", Project: "lassie", Status: domain.RunRunning, Source: "github-personal:kasappeal/lassie#12"}
	runs.runs[parent.ID] = parent

	sourceCases := []struct {
		name   string
		envRun string
		args   []string
		want   string
	}{
		{name: "--source is passed to the submitter", args: []string{"--source", "slack:C1"}, want: "slack:C1"},
		{name: "no --source and no $LASSIE_RUN_ID means no source", want: ""},
		{name: "no --source inherits the source of $LASSIE_RUN_ID", envRun: parent.ID, want: parent.Source},
		{name: "--source wins over $LASSIE_RUN_ID", envRun: parent.ID, args: []string{"--source", "slack:C1"}, want: "slack:C1"},
		{name: "an explicit empty --source does not inherit", envRun: parent.ID, args: []string{"--source", ""}, want: ""},
	}
	for _, test := range sourceCases {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("LASSIE_RUN_ID", test.envRun)
			submitter.lastSource = "unset"
			args := append([]string{"--project", "lassie"}, test.args...)
			captureStdout(t, func() {
				if err := runRunCommand(paths, append(args, "Fix", "it")); err != nil {
					t.Fatalf("runRunCommand() unexpected error: %v", err)
				}
			})
			if submitter.lastSource != test.want {
				t.Errorf("submitted source = %q, want %q", submitter.lastSource, test.want)
			}
		})
	}

	t.Run("an unknown $LASSIE_RUN_ID fails instead of dropping the source", func(t *testing.T) {
		t.Setenv("LASSIE_RUN_ID", "run-missing")
		if err := runRunCommand(paths, []string{"--project", "lassie", "Fix", "it"}); err == nil {
			t.Fatal("runRunCommand() error = nil, want an error for the unknown parent run")
		}
	})

	t.Run("--detach flag is rejected as undefined", func(t *testing.T) {
		err := runRunCommand(paths, []string{"--project", "lassie", "--detach", "Fix", "the", "bug"})
		if err == nil {
			t.Fatal("runRunCommand(--detach) error = nil, want undefined flag error")
		}
		if !strings.Contains(err.Error(), "flag provided but not defined: -detach") {
			t.Errorf("error = %q, want mention of undefined -detach flag", err.Error())
		}
	})
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	orig := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = orig }()

	fn()
	w.Close()

	var buf bytes.Buffer
	if _, err := buf.ReadFrom(r); err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	return buf.String()
}

func TestRunPsCommand(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	run1 := domain.TaskRun{
		ID:       "run-2",
		Project:  "lassie",
		Status:   domain.RunRunning,
		Workflow: domain.WorkflowSnapshot{Name: "quick-fix"},
		Task: domain.Task{
			ID:    "task-2",
			Title: "Fix line one",
			Slug:  "fix-line-one",
			Input: "Fix line one\nand line two",
		},
	}
	run2 := domain.TaskRun{
		ID:      "run-1",
		Project: "other",
		Status:  domain.RunQueued,
		Task: domain.Task{
			ID:    "task-1",
			Title: "Triage task",
			Slug:  "triage-task",
			Input: "Triage task",
		},
	}
	runs := &fakeRuns{list: []domain.TaskRun{run1, run2}}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
		},
	}
	api := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})

	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	paths := runtimePaths{socket: socket}

	t.Run("tabular formatting with empty workflow placeholder, slug, and concise title", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runPsCommand(paths, nil); err != nil {
				t.Fatalf("runPsCommand() unexpected error: %v", err)
			}
		})

		want := "run-2\trunning\tlassie\tquick-fix\tfix-line-one\tFix line one\n" +
			"run-1\tqueued\tother\t-\ttriage-task\tTriage task\n"
		if output != want {
			t.Errorf("stdout = %q, want %q", output, want)
		}
	})

	t.Run("filters by project and status", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runPsCommand(paths, []string{"--project", "other", "--status", "queued"}); err != nil {
				t.Fatalf("runPsCommand() unexpected error: %v", err)
			}
		})

		want := "run-1\tqueued\tother\t-\ttriage-task\tTriage task\n"
		if output != want {
			t.Errorf("stdout = %q, want %q", output, want)
		}
	})

	t.Run("--json prints raw JSON array", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runPsCommand(paths, []string{"--project", "lassie", "--json"}); err != nil {
				t.Fatalf("runPsCommand() unexpected error: %v", err)
			}
		})

		var got []runEntry
		if err := json.Unmarshal([]byte(output), &got); err != nil {
			t.Fatalf("decode JSON output %q: %v", output, err)
		}
		if len(got) != 1 || got[0].ID != "run-2" || got[0].Workflow != "quick-fix" {
			t.Errorf("JSON runs = %+v, want [run-2]", got)
		}
	})

	t.Run("rejects extra positional arguments with usage error", func(t *testing.T) {
		err := runPsCommand(paths, []string{"unexpected"})
		if err == nil || err.Error() != "usage: lassie ps [--project <name>] [--status <status>] [--json]" {
			t.Fatalf("runPsCommand(unexpected) error = %v, want usage error", err)
		}
	})

	t.Run("status prints title and slug lines when non-empty", func(t *testing.T) {
		runs.runs = map[string]domain.TaskRun{"run-2": run1}
		output := captureStdout(t, func() {
			if err := runStatusCommand(paths, []string{"run-2"}); err != nil {
				t.Fatalf("runStatusCommand() unexpected error: %v", err)
			}
		})

		want := "run run-2\nstatus: running\nproject: lassie\nworkflow: quick-fix\ntitle: Fix line one\nslug: fix-line-one\n"
		if output != want {
			t.Errorf("stdout = %q, want %q", output, want)
		}
	})

	// The help shows `status <run-id> [--json]` and `events <run-id> [--json]`:
	// the flag must work after the run id, not only before it.
	for _, args := range [][]string{{"--json", "run-2"}, {"run-2", "--json"}} {
		t.Run(fmt.Sprintf("status %v prints JSON", args), func(t *testing.T) {
			runs.runs = map[string]domain.TaskRun{"run-2": run1}
			output := captureStdout(t, func() {
				if err := runStatusCommand(paths, args); err != nil {
					t.Fatalf("runStatusCommand() unexpected error: %v", err)
				}
			})
			var got runEntry
			if err := json.Unmarshal([]byte(output), &got); err != nil || got.ID != "run-2" {
				t.Errorf("stdout = %q, want the run as JSON (err %v)", output, err)
			}
		})

		t.Run(fmt.Sprintf("events %v prints JSON", args), func(t *testing.T) {
			runs.runs = map[string]domain.TaskRun{"run-2": run1}
			output := captureStdout(t, func() {
				if err := runEventsCommand(paths, args); err != nil {
					t.Fatalf("runEventsCommand() unexpected error: %v", err)
				}
			})
			var got []json.RawMessage
			if err := json.Unmarshal([]byte(output), &got); err != nil {
				t.Errorf("stdout = %q, want a JSON array (err %v)", output, err)
			}
		})
	}

	t.Run("events rejects a second run id", func(t *testing.T) {
		err := runEventsCommand(paths, []string{"run-2", "run-3"})
		if err == nil || err.Error() != "usage: lassie events <run-id> [--json]" {
			t.Fatalf("runEventsCommand(run-2 run-3) error = %v, want usage error", err)
		}
	})
}

func TestRunCoordinatorReportStepRewindValidation(t *testing.T) {
	paths := runtimePaths{socket: filepath.Join(t.TempDir(), "lassie.sock")}
	err := runCoordinatorCommand(paths, []string{
		"report-step", "--run", "run-1", "--step", "implement",
		"--status", "succeeded", "--summary", "done", "--rewind-to", "implement",
	})
	if err == nil || !strings.Contains(err.Error(), "--rewind-to is only valid when --status is failed") {
		t.Fatalf("runCoordinatorCommand(--rewind-to with succeeded) error = %v, want validation error", err)
	}
}

type fakeClientCoordinator struct {
	deleted     []string
	deleteErr   error
	messages    []string
	messageErr  error
	briefing    app.CoordinatorBriefing
	wait        app.WaitOutcome
	waitedSteps []string
	artifacts   []artifactCall
}

type artifactCall struct {
	runID, stepID, name, content string
}

func (f *fakeClientCoordinator) Cancel(ctx context.Context, runID string) error { return nil }
func (f *fakeClientCoordinator) Delete(ctx context.Context, runID string) error {
	f.deleted = append(f.deleted, runID)
	return f.deleteErr
}
func (f *fakeClientCoordinator) SelectWorkflow(ctx context.Context, runID, workflow, reason string, title ...string) error {
	return nil
}
func (f *fakeClientCoordinator) Briefing(ctx context.Context, runID string) (app.CoordinatorBriefing, error) {
	return f.briefing, nil
}
func (f *fakeClientCoordinator) StartStep(ctx context.Context, runID, stepID, prompt string) (app.StepStart, error) {
	return app.StepStart{}, nil
}
func (f *fakeClientCoordinator) WaitStep(ctx context.Context, runID, stepID string) (app.WaitOutcome, error) {
	return f.wait, nil
}
func (f *fakeClientCoordinator) WaitSteps(ctx context.Context, runID string, stepIDs []string) (app.WaitOutcome, error) {
	f.waitedSteps = stepIDs
	return f.wait, nil
}
func (f *fakeClientCoordinator) ReportStep(ctx context.Context, runID, stepID, status, summary, rewindTo string) error {
	return nil
}
func (f *fakeClientCoordinator) RequestUser(ctx context.Context, runID, question, stepID string) error {
	return nil
}
func (f *fakeClientCoordinator) Answer(ctx context.Context, runID, answer string) error {
	return nil
}
func (f *fakeClientCoordinator) Message(ctx context.Context, runID, message string) error {
	f.messages = append(f.messages, message)
	return f.messageErr
}

func (f *fakeClientCoordinator) AddArtifacts(ctx context.Context, runID, stepID string, uploads []app.ArtifactUpload) ([]app.Artifact, error) {
	artifacts := []app.Artifact{}
	for _, upload := range uploads {
		content, _ := io.ReadAll(upload.Content)
		f.artifacts = append(f.artifacts, artifactCall{runID, stepID, upload.Name, string(content)})
		artifacts = append(artifacts, app.Artifact{ID: "a-" + upload.Name, Origin: app.ArtifactOriginStep, Step: stepID, Name: upload.Name})
	}
	return artifacts, nil
}

func TestRunDeleteCommand(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	coordinator := &fakeClientCoordinator{}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
		},
	}
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, projects, nil, coordinator)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})

	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	paths := runtimePaths{socket: socket}

	t.Run("deletes a settled run and prints confirmation", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runDeleteCommand(paths, []string{"run-1"}); err != nil {
				t.Fatalf("runDeleteCommand() unexpected error: %v", err)
			}
		})

		if output != "run run-1 deleted\n" {
			t.Errorf("stdout = %q, want %q", output, "run run-1 deleted\n")
		}
		if len(coordinator.deleted) != 1 || coordinator.deleted[0] != "run-1" {
			t.Errorf("deleted = %v, want [run-1]", coordinator.deleted)
		}
	})

	t.Run("reports error when run is not settled", func(t *testing.T) {
		coordinator.deleteErr = fmt.Errorf("%w: run run-2 is \"running\"", app.ErrRunNotSettled)
		defer func() { coordinator.deleteErr = nil }()

		err := runDeleteCommand(paths, []string{"run-2"})
		if err == nil || !strings.Contains(err.Error(), "delete failed (status 409)") {
			t.Fatalf("runDeleteCommand() error = %v, want 409 conflict error", err)
		}
	})

	t.Run("rejects missing or extra arguments with usage error", func(t *testing.T) {
		if err := runDeleteCommand(paths, nil); err == nil || err.Error() != "usage: lassie delete <run-id>" {
			t.Fatalf("runDeleteCommand(nil) error = %v, want usage error", err)
		}
		if err := runDeleteCommand(paths, []string{"a", "b"}); err == nil || err.Error() != "usage: lassie delete <run-id>" {
			t.Fatalf("runDeleteCommand(a, b) error = %v, want usage error", err)
		}
	})
}

func TestCoordinatorWaitStepPrintsWorkerOutput(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}
	coordinator := &fakeClientCoordinator{}
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{Version: 1}, nil, coordinator)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})
	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	args := []string{"wait-step", "--run", "run-1", "--step", "plan"}

	cases := []struct {
		name string
		wait app.WaitOutcome
		want string
	}{
		{"with output", app.WaitOutcome{Step: "plan", State: "done", Output: "Plan:\n1. regenerate"},
			"step plan settled: done\n\nworker output (end of its screen):\nPlan:\n1. regenerate\n"},
		{"without output", app.WaitOutcome{Step: "plan", State: "done"}, "step plan settled: done\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			coordinator.wait = tc.wait
			output := captureStdout(t, func() {
				if err := runCoordinatorCommand(runtimePaths{socket: socket}, args); err != nil {
					t.Fatalf("wait-step unexpected error: %v", err)
				}
			})
			if output != tc.want {
				t.Errorf("stdout = %q, want %q", output, tc.want)
			}
		})
	}
}

func TestCoordinatorWaitStepOnSeveralSteps(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}
	coordinator := &fakeClientCoordinator{wait: app.WaitOutcome{Step: "security_review", State: "done"}}
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{Version: 1}, nil, coordinator)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})
	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	paths := runtimePaths{socket: socket}

	output := captureStdout(t, func() {
		err := runCoordinatorCommand(paths, []string{"wait-step", "--run", "run-1", "--step", "code_review", "--step", "security_review"})
		if err != nil {
			t.Fatalf("wait-step unexpected error: %v", err)
		}
	})
	if strings.Join(coordinator.waitedSteps, ",") != "code_review,security_review" {
		t.Errorf("waited steps = %v, want both steps", coordinator.waitedSteps)
	}
	if output != "step security_review settled: done\n" {
		t.Errorf("stdout = %q, want the step that settled first", output)
	}

	err = runCoordinatorCommand(paths, []string{"report-step", "--run", "run-1", "--step", "a", "--step", "b", "--status", "succeeded"})
	if err == nil || !strings.Contains(err.Error(), "only wait-step accepts more than one --step") {
		t.Errorf("report-step with two steps error = %v, want a refusal", err)
	}
}

func TestCoordinatorAddArtifact(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}
	coordinator := &fakeClientCoordinator{}
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{Version: 1}, nil, coordinator)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})
	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	paths := runtimePaths{socket: socket}

	plan := filepath.Join(t.TempDir(), "plan.md")
	os.WriteFile(plan, []byte("# Plan"), 0o644)
	output := captureStdout(t, func() {
		if err := runCoordinatorCommand(paths, []string{"add-artifact", "--run", "run-1", "--step", "plan", "--file", plan}); err != nil {
			t.Fatalf("add-artifact unexpected error: %v", err)
		}
	})
	if len(coordinator.artifacts) != 1 || coordinator.artifacts[0] != (artifactCall{"run-1", "plan", "plan.md", "# Plan"}) {
		t.Errorf("artifacts = %+v, want plan.md for step plan", coordinator.artifacts)
	}
	if !strings.Contains(output, `"name": "plan.md"`) {
		t.Errorf("stdout = %q, want the added artifact", output)
	}

	err = runCoordinatorCommand(paths, []string{"add-artifact", "--run", "run-1"})
	if err == nil || !strings.Contains(err.Error(), "usage: lassie coordinator add-artifact") {
		t.Errorf("add-artifact without --file error = %v, want usage", err)
	}
}

func TestCoordinatorSelectWorkflowPrintsStepIntents(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}
	coordinator := &fakeClientCoordinator{briefing: app.CoordinatorBriefing{Steps: []app.CoordinatorStepBriefing{
		{ID: "implement", Prompt: "Build it."},
		{ID: "proof", Prompt: "Put the bundle in .lassie/proof/.\n"},
		{ID: "test", Prompt: "shell: make test", Group: "verify"},
	}}}
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{Version: 1}, nil, coordinator)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})
	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)

	output := captureStdout(t, func() {
		err := runCoordinatorCommand(runtimePaths{socket: socket},
			[]string{"select-workflow", "--run", "run-1", "--workflow", "small-change"})
		if err != nil {
			t.Fatalf("select-workflow unexpected error: %v", err)
		}
	})

	want := "workflow small-change selected. Steps and their intents (base each briefing on its intent):\n" +
		"\n## step implement\nBuild it.\n" +
		"\n## step proof\nPut the bundle in .lassie/proof/.\n" +
		"\n## step test (parallel group verify)\nshell: make test\n"
	if output != want {
		t.Errorf("stdout = %q, want %q", output, want)
	}
}

func TestRunMessageCommand(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	coordinator := &fakeClientCoordinator{}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
		},
	}
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, projects, nil, coordinator)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})

	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	paths := runtimePaths{socket: socket}

	t.Run("delivers a message to a running run", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runMessageCommand(paths, []string{"run-1", "Skip", "the", "retry"}); err != nil {
				t.Fatalf("runMessageCommand() unexpected error: %v", err)
			}
		})

		if output != "delivered to run run-1 (status delivered)\n" {
			t.Errorf("stdout = %q, want the delivered status line", output)
		}
		if len(coordinator.messages) != 1 || coordinator.messages[0] != "Skip the retry" {
			t.Errorf("messages = %v, want [Skip the retry]", coordinator.messages)
		}
	})

	t.Run("reports error when the run is not running", func(t *testing.T) {
		coordinator.messageErr = fmt.Errorf("%w: status %q", app.ErrRunNotRunning, "waiting_for_user")
		defer func() { coordinator.messageErr = nil }()

		err := runMessageCommand(paths, []string{"run-2", "hi"})
		if err == nil || !strings.Contains(err.Error(), "message failed (status 409)") {
			t.Fatalf("runMessageCommand() error = %v, want 409 conflict error", err)
		}
	})

	t.Run("rejects missing or extra arguments with usage error", func(t *testing.T) {
		if err := runMessageCommand(paths, []string{"run-1"}); err == nil || err.Error() != "usage: lassie message <run-id> <message...>" {
			t.Fatalf("runMessageCommand(run-1) error = %v, want usage error", err)
		}
	})
}

func TestEmbeddedUIServer(t *testing.T) {
	t.Run("dispatch rejects removed ui command", func(t *testing.T) {
		err := dispatch([]string{"ui"})
		if err == nil || !strings.Contains(err.Error(), `unknown command "ui"`) {
			t.Fatalf("dispatch(ui) error = %v, want unknown command error", err)
		}
	})

	t.Run("dispatch rejects removed serve command", func(t *testing.T) {
		err := dispatch([]string{"serve"})
		if err == nil || !strings.Contains(err.Error(), `unknown command "serve"`) {
			t.Fatalf("dispatch(serve) error = %v, want unknown command error", err)
		}
	})

	t.Run("startService serves GET / and GET /v1/runs over TCP and shuts down cleanly on Stop", func(t *testing.T) {
		root := t.TempDir()
		paths := deriveRuntimePaths(filepath.Join(root, "config"), filepath.Join(root, "data"), filepath.Join(root, "run"))
		paths.uiAddr = "127.0.0.1:0"

		if err := os.MkdirAll(paths.workflowsDir, 0o755); err != nil {
			t.Fatalf("create workflows dir: %v", err)
		}
		projectDir := filepath.Join(root, "project")
		if err := os.MkdirAll(projectDir, 0o755); err != nil {
			t.Fatalf("create project dir: %v", err)
		}
		configYAML := fmt.Sprintf("version: 1\nharnesses:\n  pi:\n    type: pi\ndefaults:\n  harness: pi\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: %q\n", projectDir)
		if err := os.WriteFile(paths.configPath, []byte(configYAML), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}

		handle, err := startService(paths)
		if err != nil {
			t.Fatalf("startService: %v", err)
		}
		stopped := false
		t.Cleanup(func() {
			if !stopped {
				handle.Stop()
			}
		})

		client := &http.Client{Timeout: 2 * time.Second}
		baseURL := "http://" + handle.uiAddr

		if err := waitUntil(func() bool {
			resp, err := client.Get(baseURL + "/v1/health")
			if err != nil {
				return false
			}
			_, _ = io_ReadAll(resp.Body)
			resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		}, 2*time.Second); err != nil {
			t.Fatalf("UI server did not become ready on %s: %v", baseURL, err)
		}

		// Verify GET / serves the embedded HTML UI.
		uiResp, err := client.Get(baseURL + "/")
		if err != nil {
			t.Fatalf("GET /: %v", err)
		}
		uiBody, err := io_ReadAll(uiResp.Body)
		uiResp.Body.Close()
		if err != nil {
			t.Fatalf("read GET / body: %v", err)
		}
		if uiResp.StatusCode != http.StatusOK {
			t.Fatalf("GET / status = %d, want 200", uiResp.StatusCode)
		}
		if got := uiResp.Header.Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Errorf("GET / Content-Type = %q, want text/html; charset=utf-8", got)
		}
		if !strings.Contains(string(uiBody), "<title>Lassie</title>") {
			t.Errorf("GET / body missing <title>Lassie</title>")
		}

		// Verify GET /v1/runs serves JSON over TCP.
		runsResp, err := client.Get(baseURL + "/v1/runs")
		if err != nil {
			t.Fatalf("GET /v1/runs: %v", err)
		}
		runsBody, err := io_ReadAll(runsResp.Body)
		runsResp.Body.Close()
		if err != nil {
			t.Fatalf("read GET /v1/runs body: %v", err)
		}
		if runsResp.StatusCode != http.StatusOK {
			t.Fatalf("GET /v1/runs status = %d, want 200", runsResp.StatusCode)
		}
		if strings.TrimSpace(string(runsBody)) != "[]" {
			t.Errorf("GET /v1/runs body = %s, want []", string(runsBody))
		}

		// Stop the service and verify the TCP listener closes cleanly.
		client.CloseIdleConnections()
		if err := handle.Stop(); err != nil {
			t.Fatalf("handle.Stop(): %v", err)
		}
		stopped = true
		if tcpResponsive(handle.uiAddr) {
			t.Errorf("UI TCP listener %s is still responsive after Stop()", handle.uiAddr)
		}
	})

	t.Run("startService fails and cleans up Unix socket when UI TCP port is already in use", func(t *testing.T) {
		occupied, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("occupy TCP port: %v", err)
		}
		defer occupied.Close()

		root := t.TempDir()
		paths := deriveRuntimePaths(filepath.Join(root, "config"), filepath.Join(root, "data"), filepath.Join(root, "run"))
		paths.uiAddr = occupied.Addr().String()

		if err := os.MkdirAll(paths.workflowsDir, 0o755); err != nil {
			t.Fatalf("create workflows dir: %v", err)
		}
		projectDir := filepath.Join(root, "project")
		if err := os.MkdirAll(projectDir, 0o755); err != nil {
			t.Fatalf("create project dir: %v", err)
		}
		configYAML := fmt.Sprintf("version: 1\nharnesses:\n  pi:\n    type: pi\ndefaults:\n  harness: pi\n  coordinator:\n    harness: pi\nprojects:\n  lassie:\n    path: %q\n", projectDir)
		if err := os.WriteFile(paths.configPath, []byte(configYAML), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}

		handle, err := startService(paths)
		if err == nil {
			handle.Stop()
			t.Fatal("startService() error = nil, want bind conflict error")
		}
		if !strings.Contains(err.Error(), "listen on UI address") {
			t.Errorf("startService() error = %q, want mention of 'listen on UI address'", err.Error())
		}
		if _, statErr := os.Stat(paths.socket); !os.IsNotExist(statErr) {
			t.Errorf("socket file %s still exists after failed startService (stat err = %v)", paths.socket, statErr)
		}
	})

	t.Run("tcpResponsive handles wildcard 0.0.0.0 host and closed port", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen tcp: %v", err)
		}
		_, port, err := net.SplitHostPort(ln.Addr().String())
		if err != nil {
			ln.Close()
			t.Fatalf("split host port: %v", err)
		}
		wildcardAddr := net.JoinHostPort("0.0.0.0", port)
		if !tcpResponsive(wildcardAddr) {
			ln.Close()
			t.Fatalf("tcpResponsive(%q) = false while listener is active, want true", wildcardAddr)
		}
		ln.Close()
		if tcpResponsive(wildcardAddr) {
			t.Errorf("tcpResponsive(%q) = true after listener closed, want false", wildcardAddr)
		}
	})
}

type fakeClientReloader struct {
	outcome app.ReloadOutcome
	err     error
}

func (f *fakeClientReloader) Reload(ctx context.Context) (app.ReloadOutcome, error) {
	return f.outcome, f.err
}

func TestRunWorkflowsCommand(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}
	const catalog = `[{"name":"quick-fix","description":"Fix a bug","valid":true},{"name":"review","description":"Review a change","valid":true}]`
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/workflows" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(catalog))
	})}
	go server.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		server.Shutdown(shutdownCtx)
	})
	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	paths := runtimePaths{socket: socket}

	t.Run("prints workflow names from catalog objects", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runWorkflowsCommand(paths, nil); err != nil {
				t.Fatalf("runWorkflowsCommand() unexpected error: %v", err)
			}
		})
		want := "quick-fix\nreview\n"
		if output != want {
			t.Errorf("stdout = %q, want %q", output, want)
		}
	})

	t.Run("prints raw catalog JSON with --json", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runWorkflowsCommand(paths, []string{"--json"}); err != nil {
				t.Fatalf("runWorkflowsCommand(--json) unexpected error: %v", err)
			}
		})
		if output != catalog+"\n" {
			t.Errorf("stdout = %q, want raw catalog JSON", output)
		}
		var decoded []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(output), &decoded); err != nil {
			t.Fatalf("decode --json output: %v", err)
		}
		if len(decoded) != 2 || decoded[0].Name != "quick-fix" || decoded[1].Name != "review" {
			t.Errorf("decoded --json = %+v", decoded)
		}
	})
}

func TestRunReloadCommand(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	reloader := &fakeClientReloader{
		outcome: app.ReloadOutcome{
			MaxParallelRuns: 3,
			Projects:        []string{"lassie", "website"},
			Workflows:       []string{"quick-fix"},
		},
	}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
		},
	}
	api := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, projects, nil, nil)
	api.SetReloader(reloader)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})

	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)
	paths := runtimePaths{socket: socket}

	t.Run("prints human summary on success", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runReloadCommand(paths, nil); err != nil {
				t.Fatalf("runReloadCommand() unexpected error: %v", err)
			}
		})

		want := "reloaded config (2 projects, 1 workflows, max_parallel_runs: 3)\n"
		if output != want {
			t.Errorf("stdout = %q, want %q", output, want)
		}
	})

	t.Run("prints raw JSON with --json", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := runReloadCommand(paths, []string{"--json"}); err != nil {
				t.Fatalf("runReloadCommand(--json) unexpected error: %v", err)
			}
		})

		var decoded reloadEntry
		if err := json.Unmarshal([]byte(output), &decoded); err != nil {
			t.Fatalf("decode --json output %q: %v", output, err)
		}
		if decoded.Status != "reloaded" || decoded.MaxParallelRuns != 3 ||
			len(decoded.Projects) != 2 || len(decoded.Workflows) != 1 {
			t.Errorf("decoded --json = %+v", decoded)
		}
	})

	t.Run("decodes error response and returns reload failed", func(t *testing.T) {
		reloader.err = fmt.Errorf("max_parallel_runs must be at least 1, got 0")
		defer func() { reloader.err = nil }()

		err := runReloadCommand(paths, nil)
		if err == nil || err.Error() != "reload failed: max_parallel_runs must be at least 1, got 0" {
			t.Fatalf("runReloadCommand() error = %v, want 'reload failed: max_parallel_runs must be at least 1, got 0'", err)
		}
	})

	t.Run("rejects positional arguments with usage hint", func(t *testing.T) {
		err := runReloadCommand(paths, []string{"extra"})
		if err == nil || err.Error() != "usage: lassie reload [--json]" {
			t.Fatalf("runReloadCommand(extra) error = %v, want usage error", err)
		}
	})

	t.Run("fails cleanly when socket is down", func(t *testing.T) {
		downPaths := runtimePaths{socket: filepath.Join(t.TempDir(), "missing.sock")}
		err := runReloadCommand(downPaths, nil)
		if err == nil || !strings.Contains(err.Error(), "service did not answer on the socket") {
			t.Fatalf("runReloadCommand(down) error = %v, want socket error", err)
		}
	})

	t.Run("help includes reload", func(t *testing.T) {
		output := captureStdout(t, func() {
			if err := dispatch([]string{"help"}); err != nil {
				t.Fatalf("dispatch(help): %v", err)
			}
		})
		if !strings.Contains(output, "reload [--json]") {
			t.Errorf("help output missing 'reload [--json]': %s", output)
		}
	})
}

func TestClientDecodesExtendedProjectsList(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{
			"name": "alpha",
			"path": "/projects/alpha",
			"worktree": "always",
			"coordinator": "lead",
			"allowlist": ["quick-fix"],
			"valid": true,
			"diagnostics": [],
			"active_runs": 2,
			"revision": "rev-1",
			"config_path": "/home/kas/.config/lassie/config.yaml"
		}]`))
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })

	projects, err := newAPIClient(socket).listProjects()
	if err != nil {
		t.Fatalf("listProjects() error: %v", err)
	}
	if len(projects) != 1 {
		t.Fatalf("projects = %+v, want one entry", projects)
	}
	if projects[0].Name != "alpha" || projects[0].Path != "/projects/alpha" || projects[0].Worktree != "always" {
		t.Errorf("decoded project = %+v", projects[0])
	}
}

func TestAttachRejectsOrcaRun(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	runs := &fakeRuns{runs: map[string]domain.TaskRun{
		"run-orca": {
			ID:      "run-orca",
			Project: "lassie",
			Status:  domain.RunWaitingForUser,
			Metadata: map[string]string{
				"executor":   "orca",
				"agent_name": "term_coord",
			},
		},
	}}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
		},
	}
	api := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})
	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)

	binDir := t.TempDir()
	marker := filepath.Join(binDir, "herdr-called")
	script := fmt.Sprintf("#!/bin/sh\necho called > %q\n", marker)
	if err := os.WriteFile(filepath.Join(binDir, "herdr"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake herdr: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	err = runAttachCommand(runtimePaths{socket: socket}, []string{"run-orca"})
	if err == nil {
		t.Fatal("runAttachCommand() error = nil, want the unsupported-executor error")
	}
	const want = "attach is not supported for orca runs — open the run's workspace in Orca"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Errorf("herdr was spawned for an orca run (marker stat err = %v)", statErr)
	}
}

func TestAttachRejectsT3Run(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "lassie.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on socket: %v", err)
	}

	runs := &fakeRuns{runs: map[string]domain.TaskRun{
		"run-t3": {
			ID:      "run-t3",
			Project: "lassie",
			Status:  domain.RunWaitingForUser,
			Metadata: map[string]string{
				"executor":   "t3",
				"agent_name": "thread_coord",
			},
		},
	}}
	projects := domain.Config{
		Version: 1,
		Projects: map[string]domain.Project{
			"lassie": {Name: "lassie", Path: "/project"},
		},
	}
	api := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, projects, nil, nil)
	go api.Serve(listener)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		api.Shutdown(shutdownCtx)
	})
	waitUntil(func() bool { return socketResponsive(socket) }, 2*time.Second)

	binDir := t.TempDir()
	marker := filepath.Join(binDir, "herdr-called")
	script := fmt.Sprintf("#!/bin/sh\necho called > %q\n", marker)
	if err := os.WriteFile(filepath.Join(binDir, "herdr"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake herdr: %v", err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	err = runAttachCommand(runtimePaths{socket: socket}, []string{"run-t3"})
	if err == nil {
		t.Fatal("runAttachCommand() error = nil, want the unsupported-executor error")
	}
	const want = "attach is not supported for t3 runs — open the run's thread in T3"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Errorf("herdr was spawned for a t3 run (marker stat err = %v)", statErr)
	}
}

func TestAttachCommandFor(t *testing.T) {
	tests := []struct {
		name, executor string
		takeover       bool
		want           string
		wantErr        bool
	}{
		{"herdr", "herdr", false, "herdr agent attach s1", false},
		{"herdr takeover", "herdr", true, "herdr agent attach s1 --takeover", false},
		{"herdr-core", "herdr-core", false, "hc attach s1", false},
		{"herdr-app", "herdr-app", false, "hc attach s1", false},
		{"herdr-core takeover is rejected", "herdr-core", true, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := attachCommandFor(tt.executor, "s1", tt.takeover)
			if (err != nil) != tt.wantErr || strings.Join(got, " ") != tt.want {
				t.Errorf("attachCommandFor() = %q, %v, want %q (error %v)", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
