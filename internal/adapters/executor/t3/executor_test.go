package t3

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type clientCall struct {
	kind     string
	req      StartRequest
	threadID string
	message  string
}

type fakeClient struct {
	calls      []clientCall
	startFn    func(ctx context.Context, req StartRequest) (string, error)
	sendFn     func(ctx context.Context, threadID, message string) error
	sendWaitFn func(ctx context.Context, threadID, message string) (TurnResult, error)
	showFn     func(ctx context.Context, threadID string) (Thread, error)
}

func (f *fakeClient) StartThread(ctx context.Context, req StartRequest) (string, error) {
	f.calls = append(f.calls, clientCall{kind: "start", req: req})
	if f.startFn != nil {
		return f.startFn(ctx, req)
	}
	return "thread-1", nil
}

func (f *fakeClient) Send(ctx context.Context, threadID, message string) error {
	f.calls = append(f.calls, clientCall{kind: "send", threadID: threadID, message: message})
	if f.sendFn != nil {
		return f.sendFn(ctx, threadID, message)
	}
	return nil
}

func (f *fakeClient) SendWait(ctx context.Context, threadID, message string) (TurnResult, error) {
	f.calls = append(f.calls, clientCall{kind: "sendwait", threadID: threadID, message: message})
	if f.sendWaitFn != nil {
		return f.sendWaitFn(ctx, threadID, message)
	}
	return TurnResult{State: TurnDone}, nil
}

func (f *fakeClient) Show(ctx context.Context, threadID string) (Thread, error) {
	f.calls = append(f.calls, clientCall{kind: "show", threadID: threadID})
	if f.showFn != nil {
		return f.showFn(ctx, threadID)
	}
	return Thread{
		ID:       threadID,
		State:    ThreadIdle,
		Messages: []Message{{Role: "user", Text: "ready"}, {Role: "assistant", Text: "ready"}},
	}, nil
}

func (f *fakeClient) kinds() []string {
	kinds := make([]string, len(f.calls))
	for i, call := range f.calls {
		kinds[i] = call.kind
	}
	return kinds
}

func newTestStore(t *testing.T) *sqlite.Store {
	t.Helper()
	store, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func testExecutorConfig() domain.Config {
	return domain.Config{
		Version: 1,
		Harnesses: map[string]domain.HarnessProfile{
			"pi":     {Type: "pi"},
			"claude": {Type: "claude", Model: "sonnet", Thinking: "high"},
		},
		Defaults: domain.Defaults{
			Executor: domain.ExecutorT3,
			Harness:  "pi",
			Coordinator: domain.CoordinatorDefaults{
				Harness:   "pi",
				MaxDeaths: 1,
			},
		},
		Projects: map[string]domain.Project{
			"demo": {Name: "demo", Path: "/project"},
		},
	}
}

func newTestRun(t *testing.T, store *sqlite.Store, metadata map[string]string) domain.TaskRun {
	t.Helper()
	createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	if metadata == nil {
		metadata = map[string]string{}
	}
	run := domain.TaskRun{
		ID:       "run-1",
		Task:     domain.Task{ID: "task-1", Input: "fix the count", Title: "Fix the count", CreatedAt: createdAt},
		Project:  "demo",
		Metadata: metadata,
		Workflow: domain.WorkflowSnapshot{
			Version: 1,
			Name:    "quick-fix",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
			},
		},
		Status:    domain.RunRunning,
		CreatedAt: createdAt,
		Steps: []domain.StepRun{
			{ID: "step-1", RunID: "run-1", StepID: "implement", Status: domain.StepRunning},
		},
	}
	if err := store.CreateTaskRun(context.Background(), run, domain.Event{
		ID: "event-1", TaskRunID: run.ID, Type: "run_created", Data: []byte(`{}`), CreatedAt: createdAt,
	}); err != nil {
		t.Fatalf("create run: %v", err)
	}
	return run
}

func loadRun(t *testing.T, store *sqlite.Store, id string) domain.TaskRun {
	t.Helper()
	run, err := store.GetTaskRun(context.Background(), id)
	if err != nil {
		t.Fatalf("GetTaskRun(%q): %v", id, err)
	}
	return run
}

func settleRun(t *testing.T, store *sqlite.Store, run domain.TaskRun, status domain.RunStatus, summary string) {
	t.Helper()
	current, err := store.GetTaskRun(context.Background(), run.ID)
	if err != nil {
		t.Fatalf("GetTaskRun(): %v", err)
	}
	if err := current.TransitionTo(status); err != nil {
		t.Fatalf("settle run: %v", err)
	}
	if len(current.Steps) == 0 {
		current.Steps = []domain.StepRun{{
			ID: "step-settle", RunID: run.ID, StepID: "implement",
			Status: domain.StepSucceeded, ResultSummary: summary,
		}}
	} else {
		current.Steps[0].Status = domain.StepSucceeded
		current.Steps[0].ResultSummary = summary
	}
	current.CurrentStep = 1
	now := time.Now().UTC()
	current.CompletedAt = &now
	if err := store.SaveTaskRun(context.Background(), current, domain.Event{
		ID: "settled", TaskRunID: run.ID, Type: "run_succeeded",
	}); err != nil {
		t.Fatalf("save settled run: %v", err)
	}
}

func eventTypesAndIDs(events []domain.Event) []string {
	result := make([]string, 0, len(events))
	for _, event := range events {
		result = append(result, event.ID+":"+event.Type)
	}
	return result
}

func testCatalog() fakeCatalog {
	return fakeCatalog{
		"quick-fix": {
			Name:        "quick-fix",
			Description: "Fix a small problem.",
			Steps: []domain.WorkflowStep{
				{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
			},
		},
	}
}

type fakeCatalog map[string]domain.WorkflowSnapshot

func (f fakeCatalog) Resolve(name string) (domain.WorkflowSnapshot, error) {
	snapshot, ok := f[name]
	if !ok {
		return domain.WorkflowSnapshot{}, fmt.Errorf("workflow not found: %q", name)
	}
	return snapshot, nil
}

func (f fakeCatalog) List() ([]string, error) {
	names := make([]string, 0, len(f))
	for name := range f {
		names = append(names, name)
	}
	return names, nil
}

func TestCoordinateRunLifecycle(t *testing.T) {
	ctx := context.Background()

	t.Run("starts a thread, persists before briefing, waits bootstrap, then briefs", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		client := &fakeClient{
			startFn: func(ctx context.Context, req StartRequest) (string, error) {
				return "thread-1", nil
			},
		}
		client.sendWaitFn = func(ctx context.Context, threadID, message string) (TurnResult, error) {
			// Persisted identifiers and the event must already exist by the
			// time the briefing is sent.
			stored := loadRun(t, store, run.ID)
			if stored.Metadata["executor"] != "t3" || stored.Metadata["agent_name"] != "thread-1" || stored.Metadata["pane_id"] != "thread-1" || stored.Metadata["coordinator_attempt"] != "0" {
				t.Errorf("metadata at briefing time = %v", stored.Metadata)
			}
			events, err := store.TaskRunEvents(ctx, run.ID)
			if err != nil {
				t.Fatalf("TaskRunEvents(): %v", err)
			}
			if !strings.Contains(fmt.Sprint(eventTypesAndIDs(events)), "execution-run-1:execution_started") {
				t.Errorf("events at briefing time = %v, want execution_started", eventTypesAndIDs(events))
			}
			settleRun(t, store, run, domain.RunSucceeded, "did it")
			return TurnResult{State: TurnDone}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		outcome, err := executor.Execute(ctx, loadRun(t, store, run.ID), "/project")
		if err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "did it" {
			t.Errorf("outcome = %+v", outcome)
		}
		if got := strings.Join(client.kinds(), ","); got != "start,show,sendwait" {
			t.Fatalf("calls = %s, want start,show (bootstrap barrier),sendwait (briefing)", got)
		}
		start := client.calls[0].req
		if start.Project != "/project" || start.Provider != "pi" || start.Model != "" || len(start.Options) != 0 {
			t.Errorf("start request = %+v", start)
		}
		if start.Title != "🐶 Fix the count · coordinator" {
			t.Errorf("start title = %q", start.Title)
		}
		if !strings.HasPrefix(start.Message, "## Environment") || !strings.Contains(start.Message, "Reply `ready`") {
			t.Errorf("bootstrap = %q", start.Message)
		}
		briefing := client.calls[2].message
		if !strings.HasPrefix(briefing, "## Environment") {
			t.Errorf("briefing does not start with environment block: %.120q", briefing)
		}
		for _, want := range []string{"## Protocol", "## Run facts", "fix the count", "coordinator"} {
			if !strings.Contains(briefing, want) {
				t.Errorf("briefing missing %q", want)
			}
		}
		if strings.Index(briefing, "## Environment") > strings.Index(briefing, "## Protocol") {
			t.Error("environment block is not first in the briefing")
		}
		stored := loadRun(t, store, run.ID)
		if stored.Metadata["executor"] != "t3" || stored.Metadata["agent_name"] != "thread-1" || stored.Metadata["pane_id"] != "thread-1" || stored.Metadata["coordinator_attempt"] != "0" {
			t.Errorf("metadata = %v", stored.Metadata)
		}
	})

	t.Run("observes a persisted coordinator without prompting it again", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, map[string]string{"executor": "t3", "agent_name": "thread-existing", "coordinator_attempt": "1"})
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			settleRun(t, store, run, domain.RunSucceeded, "resumed")
			return Thread{ID: threadID, State: ThreadIdle, Messages: []Message{{Role: "assistant", Text: "done"}}}, nil
		}
		client.startFn = func(context.Context, StartRequest) (string, error) {
			t.Error("StartThread called for a persisted coordinator")
			return "", errors.New("unexpected start")
		}
		client.sendWaitFn = func(context.Context, string, string) (TurnResult, error) {
			t.Error("SendWait called for a persisted coordinator")
			return TurnResult{}, errors.New("unexpected send")
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		outcome, err := executor.Execute(ctx, loadRun(t, store, run.ID), "/project")
		if err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "resumed" {
			t.Errorf("outcome = %+v", outcome)
		}
		if got := strings.Join(client.kinds(), ","); got != "show" {
			t.Errorf("calls = %s, want only show", got)
		}
	})

	t.Run("blocked coordinator reports the agent door", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		client := &fakeClient{}
		client.sendWaitFn = func(context.Context, string, string) (TurnResult, error) {
			return TurnResult{State: TurnBlocked, Detail: "approve?"}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		outcome, err := executor.Execute(ctx, loadRun(t, store, run.ID), "/project")
		if err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.Door != "agent" || outcome.NeedsUser.AgentName != "thread-1" {
			t.Fatalf("outcome = %+v, want NeedsUser through the agent door", outcome)
		}
	})

	t.Run("failed turn replaces the coordinator with a new thread and attempt event", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		cfg := testExecutorConfig()
		cfg.Defaults.Coordinator.MaxDeaths = 2
		started := 0
		client := &fakeClient{}
		client.startFn = func(ctx context.Context, req StartRequest) (string, error) {
			started++
			return fmt.Sprintf("thread-%d", started), nil
		}
		sent := 0
		client.sendWaitFn = func(ctx context.Context, threadID, message string) (TurnResult, error) {
			sent++
			if sent == 1 {
				if threadID != "thread-1" {
					t.Errorf("first briefing thread = %q, want thread-1", threadID)
				}
				return TurnResult{State: TurnFailed, Detail: "died"}, nil
			}
			if threadID != "thread-2" {
				t.Errorf("replacement briefing thread = %q, want thread-2", threadID)
			}
			if !strings.HasPrefix(message, "## Environment") || !strings.Contains(message, "## Handoff") {
				t.Errorf("replacement briefing = %.200q, want env first and handoff", message)
			}
			settleRun(t, store, run, domain.RunSucceeded, "replacement finished")
			return TurnResult{State: TurnDone}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), cfg, testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		outcome, err := executor.Execute(ctx, loadRun(t, store, run.ID), "/project")
		if err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		if len(outcome.Steps) != 1 || outcome.Steps[0].Summary != "replacement finished" {
			t.Errorf("outcome = %+v", outcome)
		}
		if got := strings.Join(client.kinds(), ","); got != "start,show,sendwait,start,show,sendwait" {
			t.Errorf("calls = %s", got)
		}
		if client.calls[3].req.Title != "🐶 Fix the count · coordinator" {
			t.Errorf("replacement title = %q", client.calls[3].req.Title)
		}
		stored := loadRun(t, store, run.ID)
		if stored.Metadata["agent_name"] != "thread-2" || stored.Metadata["pane_id"] != "thread-2" || stored.Metadata["coordinator_attempt"] != "1" {
			t.Errorf("metadata = %v", stored.Metadata)
		}
		events, err := store.TaskRunEvents(ctx, run.ID)
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		if !strings.Contains(fmt.Sprint(eventTypesAndIDs(events)), "coordinator-replaced-run-1-1:coordinator_replaced") {
			t.Errorf("events = %v, want coordinator-replaced-run-1-1", eventTypesAndIDs(events))
		}
	})

	t.Run("continues attempt numbering after a restart so event ids never collide", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, map[string]string{
			"executor":            "t3",
			"agent_name":          "thread-old",
			"pane_id":             "thread-old",
			"coordinator_attempt": "1",
		})
		if err := store.SaveTaskRun(ctx, run, domain.Event{
			ID: "coordinator-replaced-run-1-1", TaskRunID: run.ID, Type: "coordinator_replaced", Data: []byte(`{"attempt":1}`),
		}); err != nil {
			t.Fatalf("seed replacement event: %v", err)
		}
		cfg := testExecutorConfig()
		cfg.Defaults.Coordinator.MaxDeaths = 2
		showCalls := 0
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			showCalls++
			if showCalls == 1 {
				return Thread{ID: threadID, State: ThreadFailed, Detail: "old coordinator died"}, nil
			}
			return Thread{ID: threadID, State: ThreadIdle, Messages: []Message{{Role: "assistant", Text: "ready"}}}, nil
		}
		client.startFn = func(ctx context.Context, req StartRequest) (string, error) {
			return "thread-new", nil
		}
		client.sendWaitFn = func(ctx context.Context, threadID, message string) (TurnResult, error) {
			settleRun(t, store, run, domain.RunSucceeded, "new coordinator finished")
			return TurnResult{State: TurnDone}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), cfg, testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if _, err := executor.Execute(ctx, loadRun(t, store, run.ID), "/project"); err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		stored := loadRun(t, store, run.ID)
		if stored.Metadata["agent_name"] != "thread-new" || stored.Metadata["coordinator_attempt"] != "2" {
			t.Errorf("metadata = %v, want thread-new attempt 2", stored.Metadata)
		}
		events, err := store.TaskRunEvents(ctx, run.ID)
		if err != nil {
			t.Fatalf("TaskRunEvents(): %v", err)
		}
		seen := map[string]bool{}
		for _, event := range events {
			if seen[event.ID] {
				t.Errorf("duplicate event id %q", event.ID)
			}
			seen[event.ID] = true
		}
		if !seen["coordinator-replaced-run-1-2"] {
			t.Errorf("events = %v, want coordinator-replaced-run-1-2", eventTypesAndIDs(events))
		}
	})

	t.Run("max deaths exhaustion waits through the manager door", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		started := 0
		client := &fakeClient{}
		client.startFn = func(ctx context.Context, req StartRequest) (string, error) {
			started++
			return fmt.Sprintf("thread-%d", started), nil
		}
		client.sendWaitFn = func(context.Context, string, string) (TurnResult, error) {
			return TurnResult{State: TurnFailed, Detail: "died"}, nil
		}
		cfg := testExecutorConfig()
		cfg.Defaults.Coordinator.MaxDeaths = 1
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), cfg, testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		outcome, err := executor.Execute(ctx, loadRun(t, store, run.ID), "/project")
		if err != nil {
			t.Fatalf("Execute() error: %v", err)
		}
		if outcome.NeedsUser == nil || outcome.NeedsUser.Door != "manager" {
			t.Fatalf("outcome = %+v, want manager door", outcome)
		}
		if !strings.Contains(outcome.NeedsUser.Reason, "2 times") {
			t.Errorf("reason = %q, want death count", outcome.NeedsUser.Reason)
		}
		if started != 2 {
			t.Errorf("started threads = %d, want 2 (initial + one replacement)", started)
		}
	})

	t.Run("bootstrap needs input fails the start with thread id and detail", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			return Thread{ID: threadID, State: ThreadNeedsInput, Detail: "approve login"}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		_, err := executor.Execute(ctx, loadRun(t, store, run.ID), "/project")
		if err == nil || !strings.Contains(err.Error(), "thread-1") || !strings.Contains(err.Error(), "approve login") {
			t.Fatalf("Execute() error = %v, want thread id and detail", err)
		}
		if len(client.calls) != 2 || client.calls[1].kind != "show" {
			t.Errorf("calls = %v, want start then bootstrap show only", client.kinds())
		}
		stored := loadRun(t, store, run.ID)
		if stored.Metadata["agent_name"] != "thread-1" {
			t.Errorf("metadata = %v, want thread id persisted before the barrier", stored.Metadata)
		}
	})
}

func TestStartStepAgent(t *testing.T) {
	ctx := context.Background()

	t.Run("starts a worker thread with its profile and environment bootstrap", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		run.Workflow.Steps[0].Harness = "claude"
		client := &fakeClient{
			startFn: func(ctx context.Context, req StartRequest) (string, error) { return "thread-step", nil },
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		session, err := executor.StartStepAgent(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StartStepAgent() error: %v", err)
		}
		if session.AgentName != "thread-step" || session.PaneID != "thread-step" || session.WorkspaceID != "" {
			t.Errorf("session = %+v, want thread id as agent and pane, empty workspace", session)
		}
		if got := strings.Join(client.kinds(), ","); got != "start,show" {
			t.Errorf("calls = %s, want start,show", got)
		}
		req := client.calls[0].req
		if req.Project != "/project" || req.Provider != "claude" || req.Model != "sonnet" || req.Options["effort"] != "high" {
			t.Errorf("start request = %+v", req)
		}
		if req.Title != "🐶 Fix the count · implement" {
			t.Errorf("title = %q", req.Title)
		}
		for _, want := range []string{
			"## Environment", "export LASSIE_RUN_ID=run-1", "export LASSIE_STEP_ID=implement",
			"export LASSIE_SOCKET=/run/user/42/lassie.sock", "export LASSIE_BIN=/usr/local/bin/lassie",
			"export XDG_RUNTIME_DIR=/run/user/42", "Role: worker", "Step: implement", "Reply `ready`",
		} {
			if !strings.Contains(req.Message, want) {
				t.Errorf("bootstrap missing %q:\n%s", want, req.Message)
			}
		}
		if !strings.HasPrefix(req.Message, "## Environment") {
			t.Error("worker bootstrap does not start with environment block")
		}
	})

	t.Run("unknown profile fails before starting anything", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		run.Workflow.Steps[0].Harness = "nope"
		client := &fakeClient{}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err == nil || !strings.Contains(err.Error(), `unknown harness profile "nope"`) {
			t.Fatalf("StartStepAgent() error = %v, want unknown profile", err)
		}
		if len(client.calls) != 0 {
			t.Errorf("calls = %v, want none", client.kinds())
		}
	})

	t.Run("unresolvable run directory fails before starting anything", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		run.Project = "gone"
		client := &fakeClient{}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if _, err := executor.StartStepAgent(ctx, run, "implement"); err == nil || !strings.Contains(err.Error(), "cannot resolve the run directory") {
			t.Fatalf("StartStepAgent() error = %v, want run directory error", err)
		}
		if len(client.calls) != 0 {
			t.Errorf("calls = %v, want none", client.kinds())
		}
	})

	t.Run("bootstrap failure and needs input name the thread and detail", func(t *testing.T) {
		tests := []struct {
			name  string
			state ThreadState
			want  string
		}{
			{"needs input", ThreadNeedsInput, "trust this folder"},
			{"failed", ThreadFailed, "auth failed"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				store := newTestStore(t)
				run := newTestRun(t, store, nil)
				client := &fakeClient{
					startFn: func(context.Context, StartRequest) (string, error) { return "thread-bad", nil },
					showFn: func(ctx context.Context, threadID string) (Thread, error) {
						return Thread{ID: threadID, State: tt.state, Detail: tt.want}, nil
					},
				}
				executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
				_, err := executor.StartStepAgent(ctx, run, "implement")
				if err == nil || !strings.Contains(err.Error(), "thread-bad") || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("StartStepAgent() error = %v, want thread-bad and %q", err, tt.want)
				}
			})
		}
	})
}

func TestWaitStepSettleCases(t *testing.T) {
	oldInterval := settlePollInterval
	settlePollInterval = time.Millisecond
	t.Cleanup(func() { settlePollInterval = oldInterval })

	ctx := context.Background()
	newRunWithThread := func(t *testing.T, store *sqlite.Store) domain.TaskRun {
		t.Helper()
		run := newTestRun(t, store, map[string]string{"agent_name.implement": "thread-step"})
		return run
	}

	t.Run("running then idle with assistant last is done", func(t *testing.T) {
		store := newTestStore(t)
		run := newRunWithThread(t, store)
		shows := 0
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			shows++
			if shows == 1 {
				return Thread{ID: threadID, State: ThreadRunning}, nil
			}
			return Thread{ID: threadID, State: ThreadIdle, Messages: []Message{{Role: "assistant", Text: "done"}}}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil || state != "done" {
			t.Fatalf("WaitStep() = %q, %v, want done", state, err)
		}
		if shows != 2 {
			t.Errorf("show calls = %d, want 2", shows)
		}
	})

	t.Run("idle with user message last keeps polling", func(t *testing.T) {
		store := newTestStore(t)
		run := newRunWithThread(t, store)
		shows := 0
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			shows++
			if shows == 1 {
				return Thread{ID: threadID, State: ThreadIdle, Messages: []Message{{Role: "assistant", Text: "old"}, {Role: "user", Text: "new prompt"}}}, nil
			}
			return Thread{ID: threadID, State: ThreadIdle, Messages: []Message{{Role: "user", Text: "new prompt"}, {Role: "assistant", Text: "answer"}}}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil || state != "done" {
			t.Fatalf("WaitStep() = %q, %v, want done", state, err)
		}
		if shows != 2 {
			t.Errorf("show calls = %d, want 2 (user-last idle must not settle)", shows)
		}
	})

	cases := []struct {
		name  string
		state ThreadState
		want  string
	}{
		{"needs input is blocked", ThreadNeedsInput, "blocked"},
		{"failed is unknown", ThreadFailed, "unknown"},
		{"stopped is unknown", ThreadStopped, "unknown"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			store := newTestStore(t)
			run := newRunWithThread(t, store)
			client := &fakeClient{}
			client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
				return Thread{ID: threadID, State: tt.state}, nil
			}
			executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
			state, err := executor.WaitStep(ctx, run, "implement")
			if err != nil || state != tt.want {
				t.Fatalf("WaitStep() = %q, %v, want %q", state, err, tt.want)
			}
		})
	}

	t.Run("thread not found is unknown with no error", func(t *testing.T) {
		store := newTestStore(t)
		run := newRunWithThread(t, store)
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			return Thread{}, fmt.Errorf("%w: gone", ErrThreadNotFound)
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		state, err := executor.WaitStep(ctx, run, "implement")
		if err != nil || state != "unknown" {
			t.Fatalf("WaitStep() = %q, %v, want unknown nil", state, err)
		}
	})

	t.Run("show infrastructure error is returned", func(t *testing.T) {
		store := newTestStore(t)
		run := newRunWithThread(t, store)
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			return Thread{}, errors.New("server exploded")
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if _, err := executor.WaitStep(ctx, run, "implement"); err == nil || !strings.Contains(err.Error(), "server exploded") {
			t.Fatalf("WaitStep() error = %v, want show error", err)
		}
	})

	t.Run("cancellation returns unknown", func(t *testing.T) {
		store := newTestStore(t)
		run := newRunWithThread(t, store)
		cancelCtx, cancel := context.WithCancel(ctx)
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			cancel()
			return Thread{ID: threadID, State: ThreadRunning}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		state, err := executor.WaitStep(cancelCtx, run, "implement")
		if err != nil || state != "unknown" {
			t.Fatalf("WaitStep() = %q, %v, want unknown nil on cancellation", state, err)
		}
	})

	t.Run("missing step metadata is an error", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		client := &fakeClient{}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if _, err := executor.WaitStep(ctx, run, "implement"); err == nil {
			t.Fatal("WaitStep() error = nil, want missing session error")
		}
	})
}

func TestStepOutput(t *testing.T) {
	ctx := context.Background()

	t.Run("returns the last assistant message", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, map[string]string{"agent_name.implement": "thread-step"})
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			return Thread{
				ID:    threadID,
				State: ThreadIdle,
				Messages: []Message{
					{Role: "user", Text: "do it"},
					{Role: "assistant", Text: "first"},
					{Role: "user", Text: "more"},
					{Role: "assistant", Text: "final answer"},
				},
			}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		output, err := executor.StepOutput(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StepOutput() error: %v", err)
		}
		if output != "final answer" {
			t.Errorf("output = %q, want final answer", output)
		}
		if len(client.calls) != 1 || client.calls[0].kind != "show" || client.calls[0].threadID != "thread-step" {
			t.Errorf("calls = %+v, want show thread-step", client.calls)
		}
	})

	t.Run("caps long output keeping the tail", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, map[string]string{"agent_name.implement": "thread-step"})
		long := "START" + strings.Repeat("x", stepOutputMaxBytes+100) + "END"
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			return Thread{ID: threadID, State: ThreadIdle, Messages: []Message{{Role: "assistant", Text: long}}}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		output, err := executor.StepOutput(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StepOutput() error: %v", err)
		}
		if len(output) != stepOutputMaxBytes {
			t.Errorf("len(output) = %d, want %d", len(output), stepOutputMaxBytes)
		}
		if !strings.HasSuffix(output, "END") || strings.Contains(output, "START") {
			t.Errorf("output did not keep the tail: prefix %q suffix %q", output[:10], output[len(output)-10:])
		}
	})

	t.Run("failed thread prefixes the failure detail", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, map[string]string{"agent_name.implement": "thread-step"})
		client := &fakeClient{}
		client.showFn = func(ctx context.Context, threadID string) (Thread, error) {
			return Thread{
				ID:       threadID,
				State:    ThreadFailed,
				Detail:   "tests crashed",
				Messages: []Message{{Role: "assistant", Text: "partial"}},
			}, nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		output, err := executor.StepOutput(ctx, run, "implement")
		if err != nil {
			t.Fatalf("StepOutput() error: %v", err)
		}
		if !strings.Contains(output, "tests crashed") || !strings.Contains(output, "partial") || !strings.HasPrefix(output, "T3 thread failed") {
			t.Errorf("output = %q, want failure prefix and partial answer", output)
		}
	})

	t.Run("missing session and show errors", func(t *testing.T) {
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		client := &fakeClient{}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if _, err := executor.StepOutput(ctx, run, "implement"); err == nil {
			t.Fatal("StepOutput() error = nil, want missing session error")
		}
		run.Metadata["agent_name.implement"] = "thread-step"
		client.showFn = func(context.Context, string) (Thread, error) { return Thread{}, errors.New("gone") }
		if _, err := executor.StepOutput(ctx, run, "implement"); err == nil || !strings.Contains(err.Error(), "gone") {
			t.Fatalf("StepOutput() error = %v, want show error", err)
		}
	})
}

func TestEnvironmentAndBriefing(t *testing.T) {
	store := newTestStore(t)
	run := newTestRun(t, store, nil)
	executor := NewExecutor(&fakeClient{}, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), testCatalog(), "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")

	coordinatorEnv := executor.environmentBlock(run, "coordinator", "")
	for _, want := range []string{
		"## Environment", "export LASSIE_RUN_ID=run-1",
		"export LASSIE_SOCKET=/run/user/42/lassie.sock",
		"export LASSIE_BIN=/usr/local/bin/lassie",
		"export XDG_RUNTIME_DIR=/run/user/42",
		`export PATH="$(dirname "$LASSIE_BIN"):$PATH"`,
		"lassie coordinator ...",
	} {
		if !strings.Contains(coordinatorEnv, want) {
			t.Errorf("coordinator env missing %q:\n%s", want, coordinatorEnv)
		}
	}
	if strings.Contains(coordinatorEnv, "LASSIE_STEP_ID") {
		t.Error("coordinator env includes LASSIE_STEP_ID")
	}
	workerEnv := executor.environmentBlock(run, "worker", "implement")
	if !strings.Contains(workerEnv, "export LASSIE_STEP_ID=implement") {
		t.Errorf("worker env missing LASSIE_STEP_ID:\n%s", workerEnv)
	}

	bootstrap := executor.bootstrapMessage(run, "worker", "implement")
	if !strings.HasPrefix(bootstrap, "## Environment") || !strings.Contains(bootstrap, "Role: worker") || !strings.Contains(bootstrap, "Step: implement") {
		t.Errorf("worker bootstrap = %q", bootstrap)
	}

	briefing := executor.coordinatorBriefing(context.Background(), run, "You are the manager.", false)
	if !strings.HasPrefix(briefing, "## Environment") {
		t.Errorf("briefing does not start with env: %.100q", briefing)
	}
	if strings.Index(briefing, "## Environment") > strings.Index(briefing, "## Protocol") {
		t.Error("env block is not first in briefing")
	}
	for _, want := range []string{"export XDG_RUNTIME_DIR=/run/user/42", "## Protocol", "## Run facts", "You are the manager."} {
		if !strings.Contains(briefing, want) {
			t.Errorf("briefing missing %q", want)
		}
	}
	handoff := executor.coordinatorBriefing(context.Background(), run, "You are the manager.", true)
	if !strings.HasPrefix(handoff, "## Environment") || !strings.Contains(handoff, "## Handoff") || !strings.Contains(handoff, "XDG_RUNTIME_DIR=/run/user/42") {
		t.Errorf("replacement briefing = %.300q, want env first and handoff", handoff)
	}
}

func TestDeliverAndOmittedPorts(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	t.Run("Deliver sends without waiting", func(t *testing.T) {
		client := &fakeClient{}
		var gotID, gotMessage string
		client.sendFn = func(ctx context.Context, threadID, message string) error {
			gotID, gotMessage = threadID, message
			return nil
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if err := executor.Deliver(ctx, "thread-1", "answer"); err != nil {
			t.Fatalf("Deliver() error: %v", err)
		}
		if gotID != "thread-1" || gotMessage != "answer" {
			t.Errorf("Deliver sent %q %q", gotID, gotMessage)
		}
		if got := strings.Join(client.kinds(), ","); got != "send" {
			t.Errorf("calls = %s, want only send", got)
		}
	})

	t.Run("missing thread becomes ErrAgentSessionGone", func(t *testing.T) {
		client := &fakeClient{}
		client.sendFn = func(context.Context, string, string) error {
			return fmt.Errorf("%w: gone", ErrThreadNotFound)
		}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		err := executor.Deliver(ctx, "thread-1", "answer")
		if !errors.Is(err, app.ErrAgentSessionGone) {
			t.Fatalf("Deliver() error = %v, want ErrAgentSessionGone", err)
		}
	})

	t.Run("other send errors pass through", func(t *testing.T) {
		client := &fakeClient{}
		client.sendFn = func(context.Context, string, string) error { return errors.New("transport down") }
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if err := executor.Deliver(ctx, "thread-1", "answer"); err == nil || !strings.Contains(err.Error(), "transport down") {
			t.Fatalf("Deliver() error = %v, want transport error", err)
		}
	})

	t.Run("attach unsupported and rename no-op, optional ports omitted", func(t *testing.T) {
		executor := NewExecutor(&fakeClient{}, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		if _, err := executor.AttachCommand("thread-1"); !errors.Is(err, app.ErrAttachUnsupported) {
			t.Fatalf("AttachCommand() error = %v, want ErrAttachUnsupported", err)
		}
		run := newTestRun(t, store, nil)
		if err := executor.RenameRunWorkspace(ctx, run); err != nil {
			t.Fatalf("RenameRunWorkspace() error = %v, want nil", err)
		}
		if _, ok := any(executor).(app.RunWorkspaceCloser); ok {
			t.Error("t3 executor must not implement RunWorkspaceCloser")
		}
		if _, ok := any(executor).(app.StepTabCloser); ok {
			t.Error("t3 executor must not implement StepTabCloser")
		}
	})
}

func TestTitles(t *testing.T) {
	run := domain.TaskRun{ID: "run-1", Task: domain.Task{Input: "fix the count", Title: "Fix the count"}}
	if got := threadTitle(run, "coordinator"); got != "🐶 Fix the count · coordinator" {
		t.Errorf("coordinator title = %q", got)
	}
	if got := threadTitle(run, "implement"); got != "🐶 Fix the count · implement" {
		t.Errorf("step title = %q", got)
	}
	run.Task.Title = ""
	if got := threadTitle(run, "coordinator"); !strings.HasPrefix(got, "🐶 ") || !strings.HasSuffix(got, " · coordinator") {
		t.Errorf("derived title = %q", got)
	}
	run.Task.Input = ""
	if got := threadTitle(run, "coordinator"); got != "🐶 run-1 · coordinator" {
		t.Errorf("fallback title = %q", got)
	}
}

func TestStepSessionThreadJSONPayload(t *testing.T) {
	// Guard the replacement event payload JSON shape used by the ledger.
	payload, err := json.Marshal(CoordinatorReplacedEvent{Attempt: 2, AgentName: "thread-2"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(payload), `"attempt":2`) || !strings.Contains(string(payload), `"agent_name":"thread-2"`) {
		t.Errorf("payload = %s", payload)
	}
}

func TestRunStepCommandLocalSubprocess(t *testing.T) {
	ctx := context.Background()

	newCommandFixture := func(t *testing.T) (Executor, *fakeClient, domain.Config, domain.TaskRun, string) {
		t.Helper()
		store := newTestStore(t)
		runDir := t.TempDir()
		run := newTestRun(t, store, nil)
		cfg := testExecutorConfig()
		project := cfg.Projects["demo"]
		project.Path = runDir
		cfg.Projects["demo"] = project
		client := &fakeClient{}
		executor := NewExecutor(client, store, filepath.Join(t.TempDir(), "artifacts"), cfg, nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		return executor, client, cfg, run, runDir
	}

	t.Run("runs bash in the run dir, renders the prompt, and captures combined output", func(t *testing.T) {
		executor, client, _, run, runDir := newCommandFixture(t)
		run.Task.Input = "fix it"
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: `printf '%s\n' "{{ task.input }}"; pwd`}
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() error: %v", err)
		}
		if exitCode != 0 {
			t.Errorf("exitCode = %d, want 0", exitCode)
		}
		if !strings.Contains(summary, "fix it") || !strings.Contains(summary, runDir) {
			t.Errorf("summary = %q, want rendered input and run dir %q", summary, runDir)
		}
		if len(client.calls) != 0 {
			t.Errorf("t3 client calls = %v, want none for a command step", client.kinds())
		}
	})

	t.Run("non-zero exit is data and stderr is captured", func(t *testing.T) {
		executor, client, _, run, _ := newCommandFixture(t)
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "echo oops >&2; exit 7"}
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() error: %v, want exit code as data", err)
		}
		if exitCode != 7 {
			t.Errorf("exitCode = %d, want 7", exitCode)
		}
		if summary != "oops" {
			t.Errorf("summary = %q, want captured stderr", summary)
		}
		if len(client.calls) != 0 {
			t.Errorf("t3 client calls = %v, want none", client.kinds())
		}
	})

	t.Run("unresolvable run directory is an error, never the service working directory", func(t *testing.T) {
		executor, _, _, run, _ := newCommandFixture(t)
		run.Project = "gone"
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "touch should-not-exist"}
		if _, _, err := executor.RunStepCommand(ctx, run, definition); err == nil || !strings.Contains(err.Error(), "cannot resolve the run directory") {
			t.Fatalf("RunStepCommand() error = %v, want run directory error", err)
		}
		if _, err := os.Stat("should-not-exist"); err == nil {
			os.Remove("should-not-exist")
			t.Fatal("command ran in the service working directory")
		}
	})

	t.Run("no output still produces a summary", func(t *testing.T) {
		executor, _, _, run, _ := newCommandFixture(t)
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "true"}
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() error: %v", err)
		}
		if exitCode != 0 || summary != "command exited 0 with no output" {
			t.Errorf("RunStepCommand() = (%d, %q), want (0, no-output summary)", exitCode, summary)
		}
	})

	t.Run("service env plus LASSIE_RUN_ID and LASSIE_STEP_ID are visible", func(t *testing.T) {
		executor, _, _, run, _ := newCommandFixture(t)
		t.Setenv("LASSIE_SERVICE_MARKER", "service-ok")
		t.Setenv("LASSIE_RUN_ID", "stale-run")
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: `printf '%s|%s|%s\n' "$LASSIE_RUN_ID" "$LASSIE_STEP_ID" "$LASSIE_SERVICE_MARKER"`}
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() error: %v", err)
		}
		if exitCode != 0 || summary != "run-1|check|service-ok" {
			t.Errorf("RunStepCommand() = (%d, %q), want run-1|check|service-ok", exitCode, summary)
		}
	})

	t.Run("step_script is not applied to command steps", func(t *testing.T) {
		executor, client, cfg, run, runDir := newCommandFixture(t)
		marker := filepath.Join(runDir, "step-script-ran")
		script := filepath.Join(runDir, "step.sh")
		if err := os.WriteFile(script, []byte("#!/bin/sh\necho ran > "+marker+"\nexit 99\n"), 0o755); err != nil {
			t.Fatalf("write step script: %v", err)
		}
		project := cfg.Projects["demo"]
		project.StepScript = script
		cfg.Projects["demo"] = project
		executor = NewExecutor(client, executor.repos, executor.artifactsDir, cfg, nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie")
		definition := domain.WorkflowStep{ID: "check", Type: domain.StepTypeCommand, Run: "echo direct"}
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil || exitCode != 0 || summary != "direct" {
			t.Fatalf("RunStepCommand() = (%d, %q), %v, want direct success", exitCode, summary, err)
		}
		if _, err := os.Stat(marker); !os.IsNotExist(err) {
			t.Errorf("step_script marker unexpectedly exists: %v", err)
		}
		if len(client.calls) != 0 {
			t.Errorf("t3 client calls = %v, want none", client.kinds())
		}
	})

	t.Run("timeout kills the process group and returns an error", func(t *testing.T) {
		executor, _, _, run, runDir := newCommandFixture(t)
		oldTimeout := commandTimeout
		commandTimeout = 100 * time.Millisecond
		t.Cleanup(func() { commandTimeout = oldTimeout })
		marker := filepath.Join(runDir, "child-survived")
		definition := domain.WorkflowStep{
			ID:  "check",
			Run: fmt.Sprintf("(sleep 0.4; echo survived > %q) & sleep 10", marker),
		}
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("RunStepCommand() error = %v, want timeout error", err)
		}
		if exitCode != 0 || summary != "" {
			t.Errorf("RunStepCommand() = (%d, %q), want zero values on timeout", exitCode, summary)
		}
		time.Sleep(500 * time.Millisecond)
		if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
			t.Errorf("child process survived the timeout: marker stat err = %v", statErr)
		}
	})
}

func TestCommandSummaryKeepsFailureSignals(t *testing.T) {
	lines := []string{"FAIL\tpkg/a\t0.1s"}
	for i := 0; i < 16; i++ {
		lines = append(lines, fmt.Sprintf("ok  \tpkg/%02d", i))
	}
	lines = append(lines, "make failed")
	summary := CommandSummary(strings.Join(lines, "\n"), 1)
	if !strings.Contains(summary, "FAIL\tpkg/a") || !strings.HasSuffix(summary, "make failed") {
		t.Errorf("summary = %q, want FAIL line preserved above tail", summary)
	}
	if success := CommandSummary(strings.Join(lines, "\n"), 0); strings.Contains(success, "FAIL") {
		t.Errorf("success summary kept FAIL: %q", success)
	}
}

func TestShellWord(t *testing.T) {
	tests := []struct{ in, want string }{
		{"/run/user/42/lassie.sock", "/run/user/42/lassie.sock"},
		{"run-1", "run-1"},
		{"", "''"},
		{"/home/Jo Doe/bin/lassie", "'/home/Jo Doe/bin/lassie'"},
		{"a; rm -rf ~", "'a; rm -rf ~'"},
		{"$(touch pwned)", "'$(touch pwned)'"},
		{"it's", `'it'\''s'`},
		{"line\nbreak", "'line\nbreak'"},
	}
	for _, tt := range tests {
		if got := shellWord(tt.in); got != tt.want {
			t.Errorf("shellWord(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestEnvironmentBlockQuotesValuesTheAgentWillRun(t *testing.T) {
	store := newTestStore(t)
	run := newTestRun(t, store, nil)
	executor := NewExecutor(&fakeClient{}, store, filepath.Join(t.TempDir(), "artifacts"), testExecutorConfig(), nil, "",
		"/run/user/42/My Dir/lassie.sock", "/opt/la'ssie/lassie")
	block := executor.environmentBlock(run, "worker", "step; touch /tmp/pwned")
	for _, want := range []string{
		"export LASSIE_STEP_ID='step; touch /tmp/pwned'\n",
		"export LASSIE_SOCKET='/run/user/42/My Dir/lassie.sock'\n",
		`export LASSIE_BIN='/opt/la'\''ssie/lassie'` + "\n",
		"export XDG_RUNTIME_DIR='/run/user/42/My Dir'",
	} {
		if !strings.Contains(block, want) {
			t.Errorf("environment block missing %q:\n%s", want, block)
		}
	}
}

func TestTailBufferKeepsOnlyTheEnd(t *testing.T) {
	buf := &tailBuffer{limit: 10}
	for i := 0; i < 100; i++ {
		if n, err := buf.Write([]byte("0123456789")); n != 10 || err != nil {
			t.Fatalf("Write() = %d, %v", n, err)
		}
	}
	buf.Write([]byte("END"))
	if got := buf.String(); len(got) != 10 || !strings.HasSuffix(got, "END") {
		t.Errorf("String() = %q, want the last 10 bytes ending in END", got)
	}
	if len(buf.data) > 3*buf.limit {
		t.Errorf("buffer holds %d bytes, want it bounded near the limit", len(buf.data))
	}
}

func TestRunStepCommandResourceLimits(t *testing.T) {
	ctx := context.Background()
	newFixture := func(t *testing.T) (Executor, domain.TaskRun) {
		t.Helper()
		store := newTestStore(t)
		run := newTestRun(t, store, nil)
		cfg := testExecutorConfig()
		project := cfg.Projects["demo"]
		project.Path = t.TempDir()
		cfg.Projects["demo"] = project
		return NewExecutor(&fakeClient{}, store, filepath.Join(t.TempDir(), "artifacts"), cfg, nil, "", "/run/user/42/lassie.sock", "/usr/local/bin/lassie"), run
	}

	t.Run("huge output is bounded and the verdict at the end survives", func(t *testing.T) {
		executor, run := newFixture(t)
		definition := domain.WorkflowStep{ID: "noisy", Type: domain.StepTypeCommand,
			Run: `head -c 8388608 /dev/zero | tr '\0' x; echo; echo FINAL-VERDICT`}
		exitCode, summary, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil || exitCode != 0 {
			t.Fatalf("RunStepCommand() = %d, %v", exitCode, err)
		}
		if !strings.Contains(summary, "FINAL-VERDICT") || len(summary) > 2*summaryMaxBytes {
			t.Errorf("summary = %.120q (len %d), want a bounded tail with the verdict", summary, len(summary))
		}
	})

	t.Run("a background child holding the output pipe does not hang the step", func(t *testing.T) {
		executor, run := newFixture(t)
		definition := domain.WorkflowStep{ID: "bg", Type: domain.StepTypeCommand,
			Run: `setsid sleep 30 >/dev/null 2>&1 & echo started; (exec 1>&2; setsid sleep 30 &) ; exit 3`}
		start := time.Now()
		exitCode, _, err := executor.RunStepCommand(ctx, run, definition)
		if err != nil {
			t.Fatalf("RunStepCommand() error: %v", err)
		}
		if exitCode != 3 {
			t.Errorf("exitCode = %d, want 3", exitCode)
		}
		if elapsed := time.Since(start); elapsed > commandKillWait+5*time.Second {
			t.Errorf("RunStepCommand() took %s, want it bounded by the kill wait", elapsed)
		}
	})
}
