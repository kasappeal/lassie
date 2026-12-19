package herdrcore

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/domain"
)

type fakeWindowCall struct {
	method string
	args   []string
}

type fakeWindowClient struct {
	calls []fakeWindowCall

	createSpaceID  string
	createSpaceErr error

	renameSpaceErr error
	closeSpaceErr  error

	createTabID  string
	createTabErr error

	renameTabErr error
	closeTabErr  error

	resolveTabID  string
	resolveTabErr error

	onCall func(method string)
}

func (w *fakeWindowClient) record(method string, args ...string) {
	w.calls = append(w.calls, fakeWindowCall{method: method, args: args})
	if w.onCall != nil {
		w.onCall(method)
	}
}

func (w *fakeWindowClient) CreateSpace(_ context.Context, name, folder string) (string, error) {
	w.record("CreateSpace", name, folder)
	return w.createSpaceID, w.createSpaceErr
}

func (w *fakeWindowClient) RenameSpace(_ context.Context, spaceID, name string) error {
	w.record("RenameSpace", spaceID, name)
	return w.renameSpaceErr
}

func (w *fakeWindowClient) CloseSpace(_ context.Context, spaceID string) error {
	w.record("CloseSpace", spaceID)
	return w.closeSpaceErr
}

func (w *fakeWindowClient) CreateTab(_ context.Context, spaceID, name string) (string, error) {
	w.record("CreateTab", spaceID, name)
	return w.createTabID, w.createTabErr
}

func (w *fakeWindowClient) RenameTab(_ context.Context, tabID, name string) error {
	w.record("RenameTab", tabID, name)
	return w.renameTabErr
}

func (w *fakeWindowClient) CloseTab(_ context.Context, tabID string) error {
	w.record("CloseTab", tabID)
	return w.closeTabErr
}

func (w *fakeWindowClient) ResolveTab(_ context.Context, spaceID, terminalName string) (string, error) {
	w.record("ResolveTab", spaceID, terminalName)
	return w.resolveTabID, w.resolveTabErr
}

func (w *fakeWindowClient) methods() []string {
	methods := make([]string, len(w.calls))
	for i, call := range w.calls {
		methods[i] = call.method
	}
	return methods
}

func (w *fakeWindowClient) callsOf(method string) []fakeWindowCall {
	var matching []fakeWindowCall
	for _, call := range w.calls {
		if call.method == method {
			matching = append(matching, call)
		}
	}
	return matching
}

func labelValues(args []string) []string {
	var labels []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--label" {
			labels = append(labels, args[i+1])
		}
	}
	return labels
}

func closeTabsProjects() domain.Config {
	cfg := coordinatorProjects()
	cfg.Defaults.Coordinator.CloseTabs = true
	return cfg
}

func TestWindowCoordinatorPreferredPath(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	run := newCoordinatorRun(t, store)
	wc := &fakeWindowClient{createSpaceID: "space-1", createTabID: "tab-1"}
	runner := &fakeRunner{responses: []response{
		runResponse("lassie-run1"),
		terminalResponse("lassie-run1", true),
		sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
	}}
	runner.onCall = func(index int, args []string) {
		if index == 0 {
			stored := mustRun(t, store, "run-1")
			if stored.Metadata["workspace_id"] != "space-1" {
				t.Errorf("workspace_id at first hc run = %q, want space-1 persisted before launch", stored.Metadata["workspace_id"])
			}
			if got := wc.methods(); !reflect.DeepEqual(got, []string{"CreateSpace", "CreateTab"}) {
				t.Errorf("window calls before launch = %v, want CreateSpace then CreateTab", got)
			}
		}
		if index == 2 {
			settleRunForTest(t, store, run, domain.RunSucceeded, "did the thing")
		}
	}
	executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
	if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
		t.Fatalf("Execute() unexpected error: %v", err)
	}

	if got := wc.calls[0].args; !reflect.DeepEqual(got, []string{"🐶 fix the count of changes", "/project"}) {
		t.Errorf("CreateSpace args = %v, want dog title and run dir", got)
	}
	if got := wc.calls[1].args; !reflect.DeepEqual(got, []string{"space-1", "coordinator"}) {
		t.Errorf("CreateTab args = %v, want space id and coordinator", got)
	}
	if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1", "herdr.space=space-1", "herdr.tab=tab-1"}) {
		t.Errorf("spawn labels = %v, want run, space, tab", got)
	}
	if got := wc.methods(); containsString(got, "ResolveTab") || containsString(got, "RenameTab") {
		t.Errorf("window methods = %v, want no fallback resolve/rename when tab.new succeeds", got)
	}
	stored := mustRun(t, store, "run-1")
	if stored.Metadata["workspace_id"] != "space-1" || stored.Metadata["executor"] != "herdr-core" || stored.Metadata["agent_name"] != "lassie-run1" {
		t.Errorf("stored metadata = %v, want workspace, executor, agent_name", stored.Metadata)
	}
}

func TestWindowCoordinatorFallback(t *testing.T) {
	ctx := context.Background()
	store := newStore(t)
	run := newCoordinatorRun(t, store)
	wc := &fakeWindowClient{
		createSpaceID: "space-1",
		createTabErr:  errors.New("tab.new rejected"),
		resolveTabID:  "tab-9",
	}
	runner := &fakeRunner{responses: []response{
		runResponse("lassie-run1"),
		terminalResponse("lassie-run1", true),
		sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
	}}
	runner.onCall = func(index int, _ []string) {
		if index == 2 {
			settleRunForTest(t, store, run, domain.RunSucceeded, "did it")
		}
	}
	executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
	if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
		t.Fatalf("Execute() unexpected error: %v", err)
	}

	if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1", "herdr.space=space-1"}) {
		t.Errorf("spawn labels = %v, want space only in fallback", got)
	}
	want := []string{"CreateSpace", "CreateTab", "ResolveTab", "RenameTab"}
	if got := wc.methods(); !reflect.DeepEqual(got, want) {
		t.Errorf("window methods = %v, want %v", got, want)
	}
	if got := wc.calls[2].args; !reflect.DeepEqual(got, []string{"space-1", "lassie-run1"}) {
		t.Errorf("ResolveTab args = %v, want space and terminal name", got)
	}
	if got := wc.calls[3].args; !reflect.DeepEqual(got, []string{"tab-9", "coordinator"}) {
		t.Errorf("RenameTab args = %v, want tab id and coordinator", got)
	}
}

func TestWindowHeadlessDegradation(t *testing.T) {
	ctx := context.Background()

	t.Run("create space error continues with no labels", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		wc := &fakeWindowClient{createSpaceErr: errors.New("no Herdr window at /tmp/sock")}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, _ []string) {
			if index == 2 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did it")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() error = %v, want headless continuation", err)
		}
		if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1"}) {
			t.Errorf("spawn labels = %v, want only lassie-run", got)
		}
		if got := wc.methods(); !reflect.DeepEqual(got, []string{"CreateSpace"}) {
			t.Errorf("window methods = %v, want only the failed CreateSpace", got)
		}
		stored := mustRun(t, store, "run-1")
		if _, ok := stored.Metadata["workspace_id"]; ok {
			t.Errorf("workspace_id = %q, want absent after create failure", stored.Metadata["workspace_id"])
		}
		if stored.Metadata["agent_name"] != "lassie-run1" {
			t.Errorf("agent_name = %q, want session persisted", stored.Metadata["agent_name"])
		}
	})

	t.Run("create space with empty id continues with no labels", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		wc := &fakeWindowClient{}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, _ []string) {
			if index == 2 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did it")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() error = %v, want headless continuation", err)
		}
		if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1"}) {
			t.Errorf("spawn labels = %v, want only lassie-run", got)
		}
	})

	t.Run("tab creation and resolution failures leave only the space label", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		wc := &fakeWindowClient{
			createSpaceID: "space-1",
			createTabErr:  errors.New("tab.new failed"),
			resolveTabErr: errors.New("ls failed"),
		}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, _ []string) {
			if index == 2 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did it")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() error = %v, want headless continuation", err)
		}
		if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1", "herdr.space=space-1"}) {
			t.Errorf("spawn labels = %v, want run and space only", got)
		}
		if got := len(wc.callsOf("ResolveTab")); got != tabResolveAttempts {
			t.Errorf("ResolveTab calls = %d, want bounded retry %d", got, tabResolveAttempts)
		}
		if got := len(wc.callsOf("RenameTab")); got != 0 {
			t.Errorf("RenameTab calls = %d, want none without a tab id", got)
		}
	})

	t.Run("rename failure still returns the resolved tab id", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		wc := &fakeWindowClient{
			createSpaceID: "space-1",
			createTabErr:  errors.New("tab.new failed"),
			resolveTabID:  "tab-9",
			renameTabErr:  errors.New("tab.rename failed"),
		}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, _ []string) {
			if index == 2 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "did it")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() error = %v, want headless continuation", err)
		}
		if got := len(wc.callsOf("RenameTab")); got != 1 {
			t.Errorf("RenameTab calls = %d, want 1", got)
		}
	})
}

func TestWindowReusedAndReplacementSessions(t *testing.T) {
	ctx := context.Background()

	t.Run("reused coordinator never touches the window", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["agent_name"] = "lassie-existing"
		run.Metadata["workspace_id"] = "space-1"
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "save", TaskRunID: run.ID, Type: "noop"}); err != nil {
			t.Fatalf("save run: %v", err)
		}
		wc := &fakeWindowClient{createSpaceID: "space-new", createTabID: "tab-new"}
		runner := &fakeRunner{responses: []response{
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, _ []string) {
			if index == 0 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "resumed")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if len(wc.calls) != 0 {
			t.Errorf("window calls = %v, want none for a reused session", wc.methods())
		}
	})

	t.Run("replacement reuses the space and creates only a new tab", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		wc := &fakeWindowClient{createSpaceID: "space-1", createTabID: "tab-1"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"exit","exit_code":1,"turn":1}`),
			runResponse("lassie-run1-a1"),
			terminalResponse("lassie-run1-a1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
		}}
		runner.onCall = func(index int, _ []string) {
			if index == 5 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "replacement finished it")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if got := len(wc.callsOf("CreateSpace")); got != 1 {
			t.Errorf("CreateSpace calls = %d, want 1 per run", got)
		}
		if got := len(wc.callsOf("CreateTab")); got != 2 {
			t.Errorf("CreateTab calls = %d, want coordinator + replacement", got)
		}
		for _, index := range []int{0, 3} {
			if got := labelValues(runner.calls[index].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1", "herdr.space=space-1", "herdr.tab=tab-1"}) {
				t.Errorf("spawn %d labels = %v, want run, space, tab", index, got)
			}
		}
	})
}

func TestWindowStartStepAgent(t *testing.T) {
	ctx := context.Background()
	stepRun := func(t *testing.T, workspaceID string) domain.TaskRun {
		t.Helper()
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Workflow = domain.WorkflowSnapshot{Version: 1, Name: "quick-fix", Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent},
		}}
		if workspaceID != "" {
			run.Metadata["workspace_id"] = workspaceID
		}
		return run
	}

	t.Run("preferred path labels the launch and returns the tab id", func(t *testing.T) {
		store := newStore(t)
		run := stepRun(t, "space-1")
		wc := &fakeWindowClient{createTabID: "tab-3"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", true),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.AgentName != "lassie-run1-implement" || session.PaneID != "tab-3" || session.WorkspaceID != "" {
			t.Errorf("session = %+v, want tab id as PaneID and empty workspace", session)
		}
		if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1", "herdr.space=space-1", "herdr.tab=tab-3"}) {
			t.Errorf("spawn labels = %v, want run, space, tab", got)
		}
		if got := wc.calls[0].args; !reflect.DeepEqual(got, []string{"space-1", "implement"}) {
			t.Errorf("CreateTab args = %v, want space and step id", got)
		}
	})

	t.Run("fallback resolves and renames the step tab", func(t *testing.T) {
		store := newStore(t)
		run := stepRun(t, "space-1")
		wc := &fakeWindowClient{createTabErr: errors.New("tab.new failed"), resolveTabID: "tab-4"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", true),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.PaneID != "tab-4" {
			t.Errorf("PaneID = %q, want resolved tab id", session.PaneID)
		}
		if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1", "herdr.space=space-1"}) {
			t.Errorf("spawn labels = %v, want run and space only", got)
		}
		if got := wc.calls[2].args; !reflect.DeepEqual(got, []string{"tab-4", "implement"}) {
			t.Errorf("RenameTab args = %v, want tab id and implement", got)
		}
	})

	t.Run("unresolved tab yields an empty PaneID", func(t *testing.T) {
		store := newStore(t)
		run := stepRun(t, "space-1")
		wc := &fakeWindowClient{createTabErr: errors.New("tab.new failed"), resolveTabErr: errors.New("ls failed")}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", true),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.PaneID != "" {
			t.Errorf("PaneID = %q, want empty when no tab id resolved", session.PaneID)
		}
	})

	t.Run("no space runs headless without window calls or labels", func(t *testing.T) {
		store := newStore(t)
		run := stepRun(t, "")
		wc := &fakeWindowClient{createSpaceID: "space-1", createTabID: "tab-3"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", true),
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie").WithWindowClient(wc)
		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if session.PaneID != "" {
			t.Errorf("PaneID = %q, want empty under headless startup", session.PaneID)
		}
		if len(wc.calls) != 0 {
			t.Errorf("window calls = %v, want none without a space", wc.methods())
		}
		if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1"}) {
			t.Errorf("spawn labels = %v, want only lassie-run", got)
		}
	})
}

func TestWindowRunStepCommand(t *testing.T) {
	ctx := context.Background()
	definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "true"}

	t.Run("exit 0 with close_tabs closes the labeled tab", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["workspace_id"] = "space-1"
		wc := &fakeWindowClient{createTabID: "tab-cmd"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-check"),
			waitExit(0),
			{output: "ok"},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), closeTabsProjects(), nil, "", "sock", "lassie").WithWindowClient(wc)
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 0 || summary != "ok" {
			t.Errorf("RunStepCommand() = (%d, %q), want (0, ok)", exitCode, summary)
		}
		if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1", "herdr.space=space-1", "herdr.tab=tab-cmd"}) {
			t.Errorf("run labels = %v, want run, space, tab", got)
		}
		if got := wc.calls[0].args; !reflect.DeepEqual(got, []string{"space-1", "check"}) {
			t.Errorf("CreateTab args = %v, want space and step id", got)
		}
		closeCalls := wc.callsOf("CloseTab")
		if len(closeCalls) != 1 || !reflect.DeepEqual(closeCalls[0].args, []string{"tab-cmd"}) {
			t.Errorf("CloseTab calls = %+v, want tab-cmd closed", closeCalls)
		}
	})

	t.Run("non-zero exit keeps the tab open", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["workspace_id"] = "space-1"
		wc := &fakeWindowClient{createTabID: "tab-cmd"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-check"),
			waitExit(2),
			{output: "bad"},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), closeTabsProjects(), nil, "", "sock", "lassie").WithWindowClient(wc)
		exitCode, _, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if exitCode != 2 {
			t.Errorf("exitCode = %d, want 2", exitCode)
		}
		if got := len(wc.callsOf("CloseTab")); got != 0 {
			t.Errorf("CloseTab calls = %d, want none for non-zero exit", got)
		}
	})

	t.Run("close_tabs disabled keeps the tab open", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["workspace_id"] = "space-1"
		wc := &fakeWindowClient{createTabID: "tab-cmd"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-check"),
			waitExit(0),
			{output: "ok"},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie").WithWindowClient(wc)
		if _, _, err := executor.RunStepCommand(ctx, run, definition); err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if got := len(wc.callsOf("CloseTab")); got != 0 {
			t.Errorf("CloseTab calls = %d, want none when close_tabs is disabled", got)
		}
	})

	t.Run("fallback resolves the tab before closing it", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		run.Metadata["workspace_id"] = "space-1"
		wc := &fakeWindowClient{createTabErr: errors.New("tab.new failed"), resolveTabID: "tab-cmd"}
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1-check"),
			waitExit(0),
			{output: "ok"},
		}}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), closeTabsProjects(), nil, "", "sock", "lassie").WithWindowClient(wc)
		if _, _, err := executor.RunStepCommand(ctx, run, definition); err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		if got := labelValues(runner.calls[0].args); !reflect.DeepEqual(got, []string{"lassie-run=run-1", "herdr.space=space-1"}) {
			t.Errorf("run labels = %v, want run and space only", got)
		}
		want := []string{"CreateTab", "ResolveTab", "RenameTab", "CloseTab"}
		if got := wc.methods(); !reflect.DeepEqual(got, want) {
			t.Errorf("window methods = %v, want %v", got, want)
		}
		if got := wc.calls[3].args; !reflect.DeepEqual(got, []string{"tab-cmd"}) {
			t.Errorf("CloseTab args = %v, want resolved tab id", got)
		}
	})
}

func TestWindowPorts(t *testing.T) {
	ctx := context.Background()

	t.Run("RenameRunWorkspace renames by persisted space id", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		wc := &fakeWindowClient{}
		executor := NewExecutor(NewClient(&fakeRunner{}), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie")
		if err := executor.RenameRunWorkspace(ctx, run); err != nil {
			t.Fatalf("windowless RenameRunWorkspace() error = %v", err)
		}
		executor = executor.WithWindowClient(wc)
		if err := executor.RenameRunWorkspace(ctx, run); err != nil {
			t.Fatalf("RenameRunWorkspace() without workspace_id error = %v", err)
		}
		if len(wc.calls) != 0 {
			t.Errorf("window calls = %v, want none without workspace_id", wc.methods())
		}
		run.Metadata = map[string]string{"workspace_id": "space-1"}
		if err := executor.RenameRunWorkspace(ctx, run); err != nil {
			t.Fatalf("RenameRunWorkspace() error = %v", err)
		}
		if got := wc.callsOf("RenameSpace"); len(got) != 1 || !reflect.DeepEqual(got[0].args, []string{"space-1", "🐶 fix the count of changes"}) {
			t.Errorf("RenameSpace calls = %+v, want space id and dog title", got)
		}
		wc.renameSpaceErr = errors.New("rename failed")
		if err := executor.RenameRunWorkspace(ctx, run); !errors.Is(err, wc.renameSpaceErr) {
			t.Errorf("RenameRunWorkspace() error = %v, want rename error", err)
		}
	})

	t.Run("CloseRunWorkspace closes by persisted space id", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		wc := &fakeWindowClient{}
		executor := NewExecutor(NewClient(&fakeRunner{}), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie").WithWindowClient(wc)
		if err := executor.CloseRunWorkspace(ctx, run); err != nil {
			t.Fatalf("CloseRunWorkspace() without workspace_id error = %v", err)
		}
		if len(wc.calls) != 0 {
			t.Errorf("window calls = %v, want none without workspace_id", wc.methods())
		}
		run.Metadata = map[string]string{"workspace_id": "space-1"}
		if err := executor.CloseRunWorkspace(ctx, run); err != nil {
			t.Fatalf("CloseRunWorkspace() error = %v", err)
		}
		if got := wc.callsOf("CloseSpace"); len(got) != 1 || !reflect.DeepEqual(got[0].args, []string{"space-1"}) {
			t.Errorf("CloseSpace calls = %+v, want space id", got)
		}
		wc.closeSpaceErr = errors.New("close failed")
		if err := executor.CloseRunWorkspace(ctx, run); !errors.Is(err, wc.closeSpaceErr) {
			t.Errorf("CloseRunWorkspace() error = %v, want close error", err)
		}
	})

	t.Run("CloseStepTab honors close_tabs and pane_id", func(t *testing.T) {
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		wc := &fakeWindowClient{}
		executor := NewExecutor(NewClient(&fakeRunner{}), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), nil, "", "sock", "lassie").WithWindowClient(wc)
		run.Metadata["pane_id.implement"] = "tab-3"
		if err := executor.CloseStepTab(ctx, run, "implement"); err != nil {
			t.Fatalf("CloseStepTab() disabled error = %v", err)
		}
		if len(wc.calls) != 0 {
			t.Errorf("window calls = %v, want none with close_tabs disabled", wc.methods())
		}
		executor = NewExecutor(NewClient(&fakeRunner{}), store, filepath.Join(t.TempDir(), "artifacts"), closeTabsProjects(), nil, "", "sock", "lassie").WithWindowClient(wc)
		if err := executor.CloseStepTab(ctx, run, "missing"); err != nil {
			t.Fatalf("CloseStepTab() missing pane error = %v", err)
		}
		if len(wc.calls) != 0 {
			t.Errorf("window calls = %v, want none without pane_id", wc.methods())
		}
		if err := executor.CloseStepTab(ctx, run, "implement"); err != nil {
			t.Fatalf("CloseStepTab() error = %v", err)
		}
		if got := wc.callsOf("CloseTab"); len(got) != 1 || !reflect.DeepEqual(got[0].args, []string{"tab-3"}) {
			t.Errorf("CloseTab calls = %+v, want pane tab id", got)
		}
		wc.closeTabErr = errors.New("close failed")
		if err := executor.CloseStepTab(ctx, run, "implement"); !errors.Is(err, wc.closeTabErr) {
			t.Errorf("CloseStepTab() error = %v, want close error", err)
		}
	})
}

func TestWindowNilArgvParity(t *testing.T) {
	ctx := context.Background()

	exercise := func(t *testing.T, mutate func(Executor) Executor) [][]string {
		t.Helper()
		store := newStore(t)
		run := newCoordinatorRun(t, store)
		runner := &fakeRunner{responses: []response{
			runResponse("lassie-run1"),
			terminalResponse("lassie-run1", true),
			sendWaitResponse(`{"ended":true,"reason":"status","status":"done"}`),
			runResponse("lassie-run1-implement"),
			terminalResponse("lassie-run1-implement", true),
			runResponse("lassie-run1-check"),
			waitExit(0),
			{output: "ok"},
		}}
		runner.onCall = func(index int, _ []string) {
			if index == 2 {
				settleRunForTest(t, store, run, domain.RunSucceeded, "done")
			}
		}
		executor := NewExecutor(NewClient(runner), store, filepath.Join(t.TempDir(), "artifacts"), coordinatorProjects(), testCatalog(), "", "sock", "lassie")
		executor = mutate(executor)
		if _, err := executor.Execute(ctx, mustRun(t, store, "run-1"), "/project"); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}
		if _, err := executor.StartStepAgent(ctx, mustRun(t, store, "run-1"), "implement"); err != nil {
			t.Fatalf("StartStepAgent() unexpected error: %v", err)
		}
		if _, _, err := executor.RunStepCommand(ctx, mustRun(t, store, "run-1"), domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "true"}); err != nil {
			t.Fatalf("RunStepCommand() unexpected error: %v", err)
		}
		calls := make([][]string, len(runner.calls))
		for i, call := range runner.calls {
			calls[i] = append([]string(nil), call.args...)
		}
		return calls
	}

	baseline := exercise(t, func(e Executor) Executor { return e })
	nilWindow := exercise(t, func(e Executor) Executor { return e.WithWindowClient(nil) })
	if !reflect.DeepEqual(baseline, nilWindow) {
		t.Fatalf("hc invocations differ with nil window client:\nbaseline = %v\nnilWindow = %v", baseline, nilWindow)
	}
	if strings.Contains(strings.Join(flattenArgs(nilWindow), "\n"), "herdr.") {
		t.Errorf("nil window calls contain window labels: %v", nilWindow)
	}
}

func flattenArgs(calls [][]string) []string {
	var flat []string
	for _, args := range calls {
		flat = append(flat, strings.Join(args, " "))
	}
	return flat
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
