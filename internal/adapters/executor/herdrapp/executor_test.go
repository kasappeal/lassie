package herdrapp_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/executor/herdrapp"
	"github.com/kasappeal/lassie/internal/adapters/executor/herdrcore"
	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/domain"
)

type hcResponse struct {
	output string
	err    error
}

type hcCall struct {
	args []string
}

type fakeHCRunner struct {
	calls     []hcCall
	responses []hcResponse
	onCall    func(index int)
}

func (r *fakeHCRunner) Output(_ context.Context, args ...string) (string, error) {
	index := len(r.calls)
	r.calls = append(r.calls, hcCall{args: args})
	if r.onCall != nil {
		r.onCall(index)
	}
	if len(r.responses) == 0 {
		return "", errors.New("unexpected hc call: " + strings.Join(args, " "))
	}
	next := r.responses[0]
	r.responses = r.responses[1:]
	return next.output, next.err
}

func newStore(t *testing.T) *sqlite.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func newRun(t *testing.T, store *sqlite.Store) domain.TaskRun {
	t.Helper()
	createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	run := domain.TaskRun{
		ID:        "run-1",
		Task:      domain.Task{ID: "task-1", Input: "fix the count of changes", CreatedAt: createdAt},
		Project:   "demo",
		Metadata:  map[string]string{},
		Status:    domain.RunRunning,
		CreatedAt: createdAt,
	}
	if err := store.CreateTaskRun(context.Background(), run, domain.Event{
		ID: "event-1", TaskRunID: run.ID, Type: "run_created", CreatedAt: createdAt,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	return run
}

func settleRun(t *testing.T, store *sqlite.Store, run domain.TaskRun) {
	t.Helper()
	current, err := store.GetTaskRun(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun(): %v", err)
	}
	current.Status = domain.RunSucceeded
	now := time.Now().UTC()
	current.CompletedAt = &now
	if err := store.SaveTaskRun(context.Background(), current, domain.Event{
		ID: "settled", TaskRunID: run.ID, Type: "run_succeeded", CreatedAt: now,
	}); err != nil {
		t.Fatalf("save settled run: %v", err)
	}
}

type fakeWorkflows struct{}

func (fakeWorkflows) Resolve(name string) (domain.WorkflowSnapshot, error) {
	return domain.WorkflowSnapshot{Version: 1, Name: name, Description: "test workflow"}, nil
}

func (fakeWorkflows) List() ([]string, error) {
	return []string{"ok-fix"}, nil
}

func testProjects() domain.Config {
	return domain.Config{
		Version:   1,
		Harnesses: map[string]domain.HarnessProfile{"pi": {Type: "pi"}},
		Defaults: domain.Defaults{
			Harness:     "pi",
			Coordinator: domain.CoordinatorDefaults{MaxDeaths: 1, Harness: "pi"},
		},
		Projects: map[string]domain.Project{
			"demo": {Name: "demo", Path: "/project"},
		},
	}
}

func TestExecutorWindowSuccess(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	run := newRun(t, store)
	appRunner := &fakeRunner{responses: []response{
		{output: `{"space_id":"space-1"}`},
		{output: `{"spaces":[{"id":"space-1","tabs":[{"id":"adopt:tb:t1","terminals":[{"terminal":"t1","name":"lassie-run1"}]}]}]}`},
		{output: `{}`},
	}}
	hcRunner := &fakeHCRunner{responses: []hcResponse{
		{output: `{"address":"t1","name":"lassie-run1","state":"live","status":null}`},
		{output: `{"address":"t1","name":"lassie-run1","state":"live","status":{"state":"idle"},"reported":true}`},
		{output: `{"turn":1,"started":true,"status":"working","wait":{"ended":true,"reason":"status","status":"done"}}`},
	}}
	hcRunner.onCall = func(index int) {
		if index == 2 {
			settleRun(t, store, run)
		}
	}
	executor := herdrcore.NewExecutor(herdrcore.NewClient(hcRunner), store, filepath.Join(t.TempDir(), "artifacts"), testProjects(), fakeWorkflows{}, "", "sock", "lassie").
		WithWindowClient(herdrapp.NewClient(appRunner))
	if _, err := executor.Execute(ctx, run, "/project"); err != nil {
		t.Fatalf("Execute() unexpected error: %v", err)
	}
	wantCalls := []string{
		"do space.new --name 🐶 fix the count of changes --folder /project --focus false",
		"ls",
		"do tab.rename --id adopt:tb:t1 --name coordinator",
	}
	if got := appRunner.argStrings(); strings.Join(got, "\n") != strings.Join(wantCalls, "\n") {
		t.Errorf("herdr-app calls = %v, want %v", got, wantCalls)
	}
	spawn := strings.Join(hcRunner.calls[0].args, " ")
	for _, want := range []string{"--label lassie-run=run-1", "--label herdr.space=space-1"} {
		if !strings.Contains(spawn, want) {
			t.Errorf("spawn args missing %q: %s", want, spawn)
		}
	}
	// A herdr.tab label would put the agent beside a tab.new shell pane.
	if strings.Contains(spawn, "herdr.tab") {
		t.Errorf("spawn args carry a herdr.tab label: %s", spawn)
	}
	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun(): %v", err)
	}
	if stored.Metadata["workspace_id"] != "space-1" {
		t.Errorf("workspace_id = %q, want space-1", stored.Metadata["workspace_id"])
	}
}

func TestExecutorWindowErrorDegradesHeadless(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	run := newRun(t, store)
	appRunner := &fakeRunner{responses: []response{{err: errors.New("no Herdr window at /tmp/herdr-app.sock")}}}
	hcRunner := &fakeHCRunner{responses: []hcResponse{
		{output: `{"address":"t1","name":"lassie-run1","state":"live","status":null}`},
		{output: `{"address":"t1","name":"lassie-run1","state":"live","status":{"state":"idle"},"reported":true}`},
		{output: `{"turn":1,"started":true,"status":"working","wait":{"ended":true,"reason":"status","status":"done"}}`},
	}}
	hcRunner.onCall = func(index int) {
		if index == 2 {
			settleRun(t, store, run)
		}
	}
	executor := herdrcore.NewExecutor(herdrcore.NewClient(hcRunner), store, filepath.Join(t.TempDir(), "artifacts"), testProjects(), fakeWorkflows{}, "", "sock", "lassie").
		WithWindowClient(herdrapp.NewClient(appRunner))
	if _, err := executor.Execute(ctx, run, "/project"); err != nil {
		t.Fatalf("Execute() error = %v, want headless continuation", err)
	}
	spawn := strings.Join(hcRunner.calls[0].args, " ")
	if !strings.Contains(spawn, "--label lassie-run=run-1") {
		t.Errorf("spawn args missing run label: %s", spawn)
	}
	if strings.Contains(spawn, "herdr.space") || strings.Contains(spawn, "herdr.tab") {
		t.Errorf("spawn args = %s, want no window labels after failure", spawn)
	}
	if len(appRunner.calls) != 1 {
		t.Errorf("herdr-app calls = %d, want only the failed space.new attempt", len(appRunner.calls))
	}
}

func TestNewExecutorReturnsComposedExecutor(t *testing.T) {
	var executor interface{} = herdrapp.NewExecutor(nil, t.TempDir(), testProjects(), nil, "", "", "")
	if _, ok := executor.(herdrcore.Executor); !ok {
		t.Fatalf("NewExecutor() type = %T, want herdrcore.Executor", executor)
	}
}
