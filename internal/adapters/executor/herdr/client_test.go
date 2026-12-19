package herdr_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/executor/herdr"
	"github.com/kasappeal/lassie/internal/app"
)

func TestFindOrCreateWorkspace(t *testing.T) {
	ctx := context.Background()

	t.Run("returns an existing workspace without creating one", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"cli:workspace:list","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w33","label":"Lassie"},{"workspace_id":"w4A","label":"lassie"}]}}`},
			{output: `{"id":"cli:tab:list","result":{"type":"tab_list","tabs":[{"tab_id":"w4A:t7","number":1},{"tab_id":"w4A:t3","number":2}]}}`},
			{output: `{"id":"cli:pane:list","result":{"type":"pane_list","panes":[{"pane_id":"w4A:p1","tab_id":"w4A:t7"},{"pane_id":"w4A:p2","tab_id":"w4A:t3"}]}}`},
		}}

		workspace, created, err := herdr.NewClient(runner).FindOrCreateWorkspace(ctx, "lassie", "/project")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if created {
			t.Error("created = true, want false for a workspace found by label")
		}
		if workspace.ID != "w4A" || workspace.RootPane != "w4A:p1" {
			t.Errorf("workspace = %+v, want w4A with the first tab's pane", workspace)
		}
	})

	t.Run("creates a workspace when the label is unused", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"cli:workspace:list","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w33","label":"Lassie"}]}}`},
			{output: `{"id":"cli:workspace:create","result":{"type":"workspace_created","workspace":{"workspace_id":"w5B","label":"lassie"},"root_pane":{"pane_id":"w5B:p1","tab_id":"w5B:t1"},"tab":{"tab_id":"w5B:t1"}}}`},
		}}

		workspace, created, err := herdr.NewClient(runner).FindOrCreateWorkspace(ctx, "lassie", "/project")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if !created {
			t.Error("created = false, want true for a fresh workspace")
		}
		if workspace.ID != "w5B" || workspace.RootPane != "w5B:p1" || workspace.RootTab != "w5B:t1" {
			t.Errorf("workspace = %+v, want w5B with its first tab and pane", workspace)
		}

		create := runner.calls[1]
		if strings.Join(create.args, " ") != "workspace create --label lassie --cwd /project" {
			t.Errorf("create args = %v", create.args)
		}
	})

	t.Run("returns an empty root pane when the first tab was closed", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"cli:workspace:list","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w4A","label":"lassie"}]}}`},
			{output: `{"id":"cli:tab:list","result":{"type":"tab_list","tabs":[{"tab_id":"w4A:t2","number":2}]}}`},
		}}

		workspace, _, err := herdr.NewClient(runner).FindOrCreateWorkspace(ctx, "lassie", "/project")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if workspace.ID != "w4A" || workspace.RootPane != "" {
			t.Errorf("workspace = %+v, want w4A with an empty root pane", workspace)
		}
	})
}

func TestWorktreeSource(t *testing.T) {
	ctx := context.Background()

	t.Run("returns the workspace that owns the checkout", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{
			output: `{"id":"cli:worktree:list","result":{"type":"worktree_list","source":{"source_workspace_id":"w33"},"worktrees":[]}}`,
		}}}

		id, err := herdr.NewClient(runner).WorktreeSource(ctx, "/project")
		if err != nil {
			t.Fatalf("WorktreeSource() unexpected error: %v", err)
		}
		if id != "w33" {
			t.Errorf("workspace id = %q, want w33", id)
		}
		if got := strings.Join(runner.calls[0].args, " "); got != "worktree list --cwd /project" {
			t.Errorf("args = %q", got)
		}
	})

	t.Run("returns an empty id when no workspace has the checkout open", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{
			output: `{"id":"cli:worktree:list","result":{"type":"worktree_list","source":{"repo_root":"/project"},"worktrees":[]}}`,
		}}}

		id, err := herdr.NewClient(runner).WorktreeSource(ctx, "/project")
		if err != nil {
			t.Fatalf("WorktreeSource() unexpected error: %v", err)
		}
		if id != "" {
			t.Errorf("workspace id = %q, want empty", id)
		}
	})
}

func TestOpenWorktree(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"id":"cli:worktree:open","result":{"type":"worktree_opened","already_open":false,"workspace":{"workspace_id":"w52","label":"🐶 Fix validation"},"root_pane":{"pane_id":"w52:p1","tab_id":"w52:t1"},"tab":{"tab_id":"w52:t1"}}}`,
	}}}

	workspace, alreadyOpen, err := herdr.NewClient(runner).OpenWorktree(ctx, "w33", "/worktrees/run-1", "🐶 Fix validation")
	if err != nil {
		t.Fatalf("OpenWorktree() unexpected error: %v", err)
	}
	if alreadyOpen {
		t.Error("alreadyOpen = true, want false for a fresh open")
	}
	if workspace.ID != "w52" || workspace.RootPane != "w52:p1" || workspace.RootTab != "w52:t1" {
		t.Errorf("workspace = %+v, want w52 with its first tab and pane", workspace)
	}
	wantArgs := []string{
		"worktree", "open", "--workspace", "w33", "--path", "/worktrees/run-1",
		"--label", "🐶 Fix validation", "--no-focus",
	}
	if got := runner.calls[0].args; strings.Join(got, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", got, wantArgs)
	}
}

func TestRenameWorkspaceAndTab(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{output: `{}`}, {output: `{}`}, {output: `{}`}}}
	client := herdr.NewClient(runner)

	if err := client.RenameWorkspace(ctx, "w52", "🐶 Final title"); err != nil {
		t.Fatalf("RenameWorkspace() unexpected error: %v", err)
	}
	if err := client.RenameTab(ctx, "w52:t1", "coordinator"); err != nil {
		t.Fatalf("RenameTab() unexpected error: %v", err)
	}
	if err := client.ClosePane(ctx, "w52:p2"); err != nil {
		t.Fatalf("ClosePane() unexpected error: %v", err)
	}
	if got := strings.Join(runner.calls[0].args, " "); got != "workspace rename w52 🐶 Final title" {
		t.Errorf("workspace rename args = %q", got)
	}
	if got := strings.Join(runner.calls[1].args, " "); got != "tab rename w52:t1 coordinator" {
		t.Errorf("tab rename args = %q", got)
	}
	if got := strings.Join(runner.calls[2].args, " "); got != "pane close w52:p2" {
		t.Errorf("pane close args = %q", got)
	}
}

func TestCloseWorkspace(t *testing.T) {
	ctx := context.Background()

	t.Run("closes a workspace by ID", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: `{"id":"cli:workspace:close","result":{"type":"ok"}}`}}}
		if err := herdr.NewClient(runner).CloseWorkspace(ctx, "w52"); err != nil {
			t.Fatalf("CloseWorkspace() unexpected error: %v", err)
		}
		if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != "workspace close w52" {
			t.Errorf("calls = %+v, want workspace close w52", runner.calls)
		}
	})

	t.Run("tolerates already closed workspace", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: errors.New("herdr workspace close w52: workspace_not_found: workspace 'w52' not found")}}}
		if err := herdr.NewClient(runner).CloseWorkspace(ctx, "w52"); err != nil {
			t.Fatalf("CloseWorkspace() unexpected error for missing workspace: %v", err)
		}
	})

	t.Run("returns nil without calling herdr when workspace ID is empty", func(t *testing.T) {
		runner := &fakeRunner{}
		if err := herdr.NewClient(runner).CloseWorkspace(ctx, ""); err != nil {
			t.Fatalf("CloseWorkspace() unexpected error: %v", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("calls = %d, want 0", len(runner.calls))
		}
	})
}

func TestCreateTab(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"id":"cli:tab:create","result":{"type":"tab_result","root_pane":{"pane_id":"w5B:t1"}}}`,
	}}}

	paneID, err := herdr.NewClient(runner).CreateTab(ctx, "w5B", "/worktree", "🐶 Fix validation", map[string]string{
		"LASSIE_RESULT_PATH": "/artifacts/run-1/result.json",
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
		"--no-focus", "--env", "LASSIE_RESULT_PATH=/artifacts/run-1/result.json",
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

	if err := herdr.NewClient(runner).StartAgent(ctx, "lassie-run-1", "w5B:t1", "pi", nil); err != nil {
		t.Fatalf("StartAgent() unexpected error: %v", err)
	}
	wantArgs := []string{"agent", "start", "lassie-run-1", "--kind", "pi", "--pane", "w5B:t1"}
	if strings.Join(runner.calls[0].args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, wantArgs)
	}

	// The harness is the agent kind, and launch args travel after `--`,
	// unchanged, in the harness's own flag language.
	if err := herdr.NewClient(runner).StartAgent(ctx, "lassie-run-2", "w5B:t2", "claude",
		[]string{"--model", "sonnet", "--effort", "high"}); err != nil {
		t.Fatalf("StartAgent() with launch args: %v", err)
	}
	wantArgs = []string{"agent", "start", "lassie-run-2", "--kind", "claude", "--pane", "w5B:t2",
		"--", "--model", "sonnet", "--effort", "high"}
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
		ctx, "lassie-run-1", "Fix {{ task.input }}", "done", "blocked",
	)
	if err != nil {
		t.Fatalf("Prompt() unexpected error: %v", err)
	}
	if state != "done" {
		t.Errorf("state = %q, want done", state)
	}

	wantArgs := []string{
		"agent", "prompt", "lassie-run-1", "Fix {{ task.input }}",
		"--wait", "--until", "done", "--until", "blocked",
	}
	if strings.Join(runner.calls[0].args, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, wantArgs)
	}
}

func TestSubmit(t *testing.T) {
	ctx := context.Background()

	t.Run("delivers the message without waiting", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{
			output: `{"id":"cli:agent:prompt","result":{"type":"agent_status","status":"working"}}`,
		}}}

		if err := herdr.NewClient(runner).Submit(ctx, "lassie-run-1", "The user answered your question: try again"); err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}
		wantArgs := []string{"agent", "prompt", "lassie-run-1", "The user answered your question: try again"}
		if strings.Join(runner.calls[0].args, " ") != strings.Join(wantArgs, " ") {
			t.Errorf("args = %v, want %v", runner.calls[0].args, wantArgs)
		}
	})

	t.Run("classifies a cleared agent name as a gone session", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{
			err: &herdr.CLIError{
				CommandLine: "agent prompt lassie-01a265dd849e786c8d1634 The user answered your question: try again",
				Stderr:      `{"error":{"code":"agent_not_found","message":"agent target lassie-01a265dd849e786c8d1634 not found"},"id":"cli:agent:prompt"}`,
			},
		}}}

		err := herdr.NewClient(runner).Submit(ctx, "lassie-01a265dd849e786c8d1634", "The user answered your question: try again")
		if !errors.Is(err, app.ErrAgentSessionGone) {
			t.Fatalf("Submit() error = %v, want app.ErrAgentSessionGone", err)
		}
		if strings.Contains(err.Error(), "agent_not_found") || strings.Contains(err.Error(), "try again") {
			t.Errorf("Submit() error = %v, want no raw Herdr output in the message", err)
		}
	})

	t.Run("keeps other CLI failures unclassified", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{
			err: &herdr.CLIError{CommandLine: "agent prompt lassie-run-1 hi", Stderr: `{"error":{"code":"agent_blocked","message":"blocked"}}`},
		}}}

		err := herdr.NewClient(runner).Submit(ctx, "lassie-run-1", "hi")
		if err == nil || errors.Is(err, app.ErrAgentSessionGone) {
			t.Fatalf("Submit() error = %v, want an unclassified failure", err)
		}
	})
}

func TestAttach(t *testing.T) {
	want := []string{"herdr", "agent", "attach", "lassie-run-1"}
	if got := herdr.Attach("lassie-run-1"); strings.Join(got, " ") != strings.Join(want, " ") {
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

func TestStartAgentThrough(t *testing.T) {
	ctx := context.Background()

	t.Run("types the quoted step script command and names the ready agent", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"pane_result"}}`},
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"idle"}}}`},
			{output: `{"id":"x","result":{"type":"agent_info","agent":{"agent_status":"idle"}}}`},
		}}
		err := herdr.NewClient(runner).StartAgentThrough(ctx, "lassie-a", "w1:p1", "/my scripts/step.sh", "pi", []string{"--model", "it's/m"}, time.Second)
		if err != nil {
			t.Fatalf("StartAgentThrough() unexpected error: %v", err)
		}
		cmd := runner.calls[0].args[len(runner.calls[0].args)-1]
		if !strings.HasPrefix(cmd, `'/my scripts/step.sh' '`) || !strings.HasSuffix(cmd, `pi' '--model' 'it'\''s/m'`) {
			t.Errorf("launch command = %q, want every word single-quoted", cmd)
		}
		if got := strings.Join(runner.calls[2].args, " "); got != "agent rename w1:p1 lassie-a" {
			t.Errorf("rename call = %q", got)
		}
	})

	t.Run("fails when the agent never becomes ready", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"id":"x","result":{"type":"pane_result"}}`},
			{err: errors.New("agent_not_found")},
		}}
		err := herdr.NewClient(runner).StartAgentThrough(ctx, "lassie-a", "w1:p1", "/step.sh", "pi", nil, time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not become ready") {
			t.Fatalf("StartAgentThrough() error = %v, want a readiness timeout", err)
		}
	})
}
