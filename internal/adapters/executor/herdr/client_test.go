package herdr_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kasappeal/Collie/internal/adapters/executor/herdr"
)

func TestFindOrCreateWorkspace(t *testing.T) {
	ctx := context.Background()

	t.Run("returns an existing workspace without creating one", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"cli:workspace:list","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w33","label":"Collie"},{"workspace_id":"w4A","label":"collie/demo"}]}}`},
			{output: `{"id":"cli:pane:list","result":{"type":"pane_list","panes":[{"pane_id":"w4A:p1","tab_id":"w4A:t1"}]}}`},
		}}

		id, err := herdr.NewClient(runner).FindOrCreateWorkspace(ctx, "collie/demo", "/project")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if id.ID != "w4A" || id.RootPane != "w4A:p1" {
			t.Errorf("workspace = %+v, want w4A with its root pane", id)
		}
		if len(runner.calls) != 2 || runner.calls[1].args[0] != "pane" || runner.calls[1].args[1] != "list" {
			t.Errorf("calls = %+v, want list then pane list", runner.calls)
		}
	})

	t.Run("creates a workspace when the label is unused", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"cli:workspace:list","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w33","label":"Collie"}]}}`},
			{output: `{"id":"cli:workspace:create","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"collie/demo"},"root_pane":{"pane_id":"w5B:p1"}}}`},
		}}

		id, err := herdr.NewClient(runner).FindOrCreateWorkspace(ctx, "collie/demo", "/project")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if id.ID != "w5B" || id.RootPane != "w5B:p1" {
			t.Errorf("workspace = %+v, want w5B with its root pane", id)
		}

		if len(runner.calls) != 2 {
			t.Fatalf("calls = %d, want list then create", len(runner.calls))
		}
		create := runner.calls[1]
		if strings.Join(create.args, " ") != "workspace create --label collie/demo --cwd /project" {
			t.Errorf("create args = %v", create.args)
		}
	})

	t.Run("returns an empty root pane when the first tab was closed", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"cli:workspace:list","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w4A","label":"collie/demo"}]}}`},
			{output: `{"id":"cli:pane:list","result":{"type":"pane_list","panes":[{"pane_id":"w4A:p2","tab_id":"w4A:t2"}]}}`},
		}}

		workspace, err := herdr.NewClient(runner).FindOrCreateWorkspace(ctx, "collie/demo", "/project")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if workspace.ID != "w4A" || workspace.RootPane != "" {
			t.Errorf("workspace = %+v, want w4A with an empty root pane", workspace)
		}
	})
}

func TestCreateTab(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"id":"cli:tab:create","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t1"}}}`,
	}}}

	paneID, err := herdr.NewClient(runner).CreateTab(ctx, "w5B", "/worktree", "🐶 Fix validation", map[string]string{
		"COLLIE_RESULT_PATH": "/artifacts/run-1/result.json",
	})
	if err != nil {
		t.Fatalf("CreateTab() unexpected error: %v", err)
	}
	if paneID != "w5B:t1" {
		t.Errorf("pane id = %q, want w5B:t1", paneID)
	}

	if len(runner.calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(runner.calls))
	}
	wantArgs := []string{
		"tab", "create", "--workspace", "w5B", "--cwd", "/worktree", "--label", "🐶 Fix validation",
		"--no-focus", "--env", "COLLIE_RESULT_PATH=/artifacts/run-1/result.json",
	}
	if strings.Join(runner.calls[0].args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, wantArgs)
	}
}

func TestStartAgent(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{
		{output: `{"id":"cli:agent:start","result":{"type":"agent_result","status":"ready"}}`},
		{output: `{"id":"cli:agent:start","result":{"type":"agent_result","status":"ready"}}`},
	}}

	if err := herdr.NewClient(runner).StartAgent(ctx, "collie-run-1", "w5B:t1", nil); err != nil {
		t.Fatalf("StartAgent() unexpected error: %v", err)
	}
	wantArgs := []string{"agent", "start", "collie-run-1", "--kind", "pi", "--pane", "w5B:t1"}
	if strings.Join(runner.calls[0].args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, wantArgs)
	}

	// Launch args travel after `--`, unchanged, in the harness's own flag
	// language.
	if err := herdr.NewClient(runner).StartAgent(ctx, "collie-run-2", "w5B:t2",
		[]string{"--model", "opencode-go/kimi-k3.1-pro", "--thinking", "high"}); err != nil {
		t.Fatalf("StartAgent() with launch args: %v", err)
	}
	wantArgs = []string{"agent", "start", "collie-run-2", "--kind", "pi", "--pane", "w5B:t2",
		"--", "--model", "opencode-go/kimi-k3.1-pro", "--thinking", "high"}
	if strings.Join(runner.calls[1].args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", runner.calls[1].args, wantArgs)
	}
}

func TestPrompt(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"id":"cli:agent:prompt","result":{"type":"agent_status","status":"done"}}`,
	}}}

	state, err := herdr.NewClient(runner).Prompt(
		ctx, "collie-run-1", "Fix {{ task.input }}", "done", "blocked",
	)
	if err != nil {
		t.Fatalf("Prompt() unexpected error: %v", err)
	}
	if state != "done" {
		t.Errorf("state = %q, want done", state)
	}

	wantArgs := []string{
		"agent", "prompt", "collie-run-1", "Fix {{ task.input }}",
		"--wait", "--until", "done", "--until", "blocked",
	}
	if strings.Join(runner.calls[0].args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, wantArgs)
	}
}

func TestAttach(t *testing.T) {
	want := []string{"herdr", "agent", "attach", "collie-run-1"}
	if got := herdr.Attach("collie-run-1"); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("Attach() = %v, want %v", got, want)
	}
}

var boomError = errors.New("boom")

type response struct {
	output string
	err    error
}

type call struct {
	args []string
}

type fakeRunner struct {
	calls     []call
	responses []response
	// onCall runs before a canned response is consumed, so tests can move
	// the world underneath the executor (e.g. settle the run when the
	// coordinator's prompt is submitted).
	onCall func(callIndex int, args []string)
}

func (r *fakeRunner) Output(ctx context.Context, args ...string) (string, error) {
	index := len(r.calls)
	r.calls = append(r.calls, call{args: args})
	if r.onCall != nil {
		r.onCall(index, args)
	}
	if len(r.responses) == 0 {
		return "", fmt.Errorf("unexpected herdr call: herdr %s", strings.Join(args, " "))
	}
	next := r.responses[0]
	r.responses = r.responses[1:]
	return next.output, next.err
}
