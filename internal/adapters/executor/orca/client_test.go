package orca

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestFindOrCreateWorkspace(t *testing.T) {
	ctx := context.Background()

	t.Run("returns an existing workspace without creating one", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"ok":true,"result":{"worktree":{"id":"repo-1::/worktrees/run-1","repoId":"repo-1","path":"/worktrees/run-1"}}}`},
		}}

		workspace, created, err := NewClient(runner).FindOrCreateWorkspace(ctx, "/worktrees/run-1")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if created {
			t.Error("created = true, want false for a workspace found by path")
		}
		if workspace.ID != "repo-1::/worktrees/run-1" || workspace.RepoID != "repo-1" {
			t.Errorf("workspace = %+v, want repo-1::/worktrees/run-1 with repo-1", workspace)
		}
		if len(runner.calls) != 1 || strings.Join(runner.calls[0].args, " ") != "worktree show --worktree path:/worktrees/run-1 --json" {
			t.Errorf("calls = %+v, want only worktree show", runner.calls)
		}
	})

	t.Run("creates a folder workspace when the path is unknown", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{err: errors.New("selector_not_found: no workspace at path")},
			{output: `{"ok":true,"result":{"repo":{"id":"repo-2"},"worktree":{"id":"repo-2::/project","repoId":"repo-2"}}}`},
		}}

		workspace, created, err := NewClient(runner).FindOrCreateWorkspace(ctx, "/project")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if !created {
			t.Error("created = false, want true for a fresh folder workspace")
		}
		if workspace.ID != "repo-2::/project" || workspace.RepoID != "repo-2" {
			t.Errorf("workspace = %+v, want repo-2::/project with repo-2", workspace)
		}
		if len(runner.calls) != 2 {
			t.Fatalf("calls = %d, want show then repo add", len(runner.calls))
		}
		wantArgs := []string{"repo", "add", "--path", "/project", "--kind", "folder", "--json"}
		if got := runner.calls[1].args; strings.Join(got, " ") != strings.Join(wantArgs, " ") {
			t.Errorf("repo add args = %v, want %v", got, wantArgs)
		}
	})

	t.Run("re-shows after a repo add error for an already-registered path", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{err: errors.New("selector_not_found")},
			{err: errors.New("already_registered: path is already a repo")},
			{output: `{"ok":true,"result":{"worktree":{"id":"repo-3::/project","repoId":"repo-3"}}}`},
		}}

		workspace, created, err := NewClient(runner).FindOrCreateWorkspace(ctx, "/project")
		if err != nil {
			t.Fatalf("FindOrCreateWorkspace() unexpected error: %v", err)
		}
		if created {
			t.Error("created = true, want false when the re-show finds an already-registered workspace")
		}
		if workspace.ID != "repo-3::/project" {
			t.Errorf("workspace = %+v, want repo-3::/project", workspace)
		}
		if len(runner.calls) != 3 {
			t.Fatalf("calls = %d, want show, repo add, re-show", len(runner.calls))
		}
		if got := strings.Join(runner.calls[2].args, " "); got != "worktree show --worktree path:/project --json" {
			t.Errorf("re-show args = %q", got)
		}
	})
}

func TestBinaryResolution(t *testing.T) {
	primary, secondary := "orca", "orca-ide"
	if runtime.GOOS == "linux" {
		primary, secondary = "orca-ide", "orca"
	}

	t.Run("prefers "+primary, func(t *testing.T) {
		var asked []string
		path, err := resolveBinary(func(name string) (string, error) {
			asked = append(asked, name)
			if name == primary {
				return "/usr/local/bin/" + primary, nil
			}
			return "", errors.New("not found")
		})
		if err != nil {
			t.Fatalf("resolveBinary() unexpected error: %v", err)
		}
		if path != "/usr/local/bin/"+primary {
			t.Errorf("path = %q, want /usr/local/bin/%s", path, primary)
		}
		if strings.Join(asked, " ") != primary {
			t.Errorf("asked = %v, want %s only", asked, primary)
		}
	})

	t.Run("falls back to "+secondary, func(t *testing.T) {
		var asked []string
		path, err := resolveBinary(func(name string) (string, error) {
			asked = append(asked, name)
			if name == secondary {
				return "/usr/bin/" + secondary, nil
			}
			return "", errors.New("not found")
		})
		if err != nil {
			t.Fatalf("resolveBinary() unexpected error: %v", err)
		}
		if path != "/usr/bin/"+secondary {
			t.Errorf("path = %q, want /usr/bin/%s", path, secondary)
		}
		if strings.Join(asked, " ") != primary+" "+secondary {
			t.Errorf("asked = %v, want %s then %s", asked, primary, secondary)
		}
	})

	t.Run("fails clearly when neither binary is on PATH", func(t *testing.T) {
		_, err := resolveBinary(func(name string) (string, error) {
			return "", errors.New("not found")
		})
		if err == nil {
			t.Fatal("resolveBinary() error = nil, want a not-found error")
		}
		if !strings.Contains(err.Error(), "orca") || !strings.Contains(err.Error(), "orca-ide") {
			t.Errorf("error = %q, want both binary names", err)
		}
	})
}

func TestCreateTerminal(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{
		{output: `{"ok":true,"result":{"terminal":{"handle":"term_abc123","status":"running"}}}`},
	}}

	handle, err := NewClient(runner).CreateTerminal(ctx, "/worktrees/run-1", "coordinator")
	if err != nil {
		t.Fatalf("CreateTerminal() unexpected error: %v", err)
	}
	if handle != "term_abc123" {
		t.Errorf("handle = %q, want term_abc123", handle)
	}
	wantArgs := []string{
		"terminal", "create", "--worktree", "path:/worktrees/run-1",
		"--title", "coordinator", "--json",
	}
	if got := runner.calls[0].args; strings.Join(got, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", got, wantArgs)
	}
}

func TestSendTerminal(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{output: `{"ok":true,"result":{}}`}}}

	if err := NewClient(runner).SendTerminal(ctx, "term_abc", "Fix it"); err != nil {
		t.Fatalf("SendTerminal() unexpected error: %v", err)
	}
	wantArgs := []string{"terminal", "send", "--terminal", "term_abc", "--text", "Fix it", "--enter", "--json"}
	if got := runner.calls[0].args; strings.Join(got, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", got, wantArgs)
	}
}

func TestWaitTerminalIdle(t *testing.T) {
	ctx := context.Background()

	t.Run("decodes an idle wait", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"ok":true,"result":{"condition":"tui-idle","satisfied":true,"status":"running","exitCode":null}}`},
		}}

		result, err := NewClient(runner).WaitIdle(ctx, "term_abc", 60*time.Second)
		if err != nil {
			t.Fatalf("WaitIdle() unexpected error: %v", err)
		}
		if !result.Satisfied || result.Status != "running" {
			t.Errorf("result = %+v, want satisfied running", result)
		}
		wantArgs := []string{
			"terminal", "wait", "--terminal", "term_abc", "--for", "tui-idle",
			"--timeout-ms", "60000", "--json",
		}
		if got := runner.calls[0].args; strings.Join(got, " ") != strings.Join(wantArgs, " ") {
			t.Errorf("args = %v, want %v", got, wantArgs)
		}
	})

	t.Run("maps a chunk timeout to an unsatisfied wait", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{
			err: errors.New("orca terminal wait --terminal term_abc --for tui-idle --timeout-ms 1000 --json: wait timed out"),
		}}}
		result, err := NewClient(runner).WaitIdle(ctx, "term_abc", time.Second)
		if err != nil {
			t.Fatalf("WaitIdle() unexpected error on timeout: %v", err)
		}
		if result.Satisfied || !result.TimedOut {
			t.Errorf("result = %+v, want unsatisfied timed out", result)
		}
	})

	t.Run("does not treat a dead terminal CLI failure as a chunk timeout", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{
			err: errors.New("orca terminal wait --terminal term_abc --for tui-idle --timeout-ms 1000 --json: terminal_not_found: stale handle"),
		}}}
		result, err := NewClient(runner).WaitIdle(ctx, "term_abc", time.Second)
		if err == nil {
			t.Fatalf("WaitIdle() error = nil (result %+v), want the CLI failure", result)
		}
		if result.TimedOut || result.Satisfied {
			t.Errorf("result = %+v, want neither timed out nor satisfied", result)
		}
		if !strings.Contains(err.Error(), "terminal_not_found") {
			t.Errorf("error = %q, want the CLI stderr", err)
		}
	})

	t.Run("wires timedOut from the wait payload", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"ok":true,"result":{"condition":"tui-idle","satisfied":false,"status":"running","timedOut":true}}`},
		}}
		result, err := NewClient(runner).WaitIdle(ctx, "term_abc", time.Second)
		if err != nil {
			t.Fatalf("WaitIdle() unexpected error: %v", err)
		}
		if result.Satisfied || !result.TimedOut {
			t.Errorf("result = %+v, want unsatisfied timed out from payload", result)
		}
	})

	t.Run("decodes the wait wrapper", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"ok":true,"result":{"wait":{"condition":"tui-idle","satisfied":true,"status":"running"}}}`},
		}}
		result, err := NewClient(runner).WaitIdle(ctx, "term_abc", time.Second)
		if err != nil {
			t.Fatalf("WaitIdle() unexpected error: %v", err)
		}
		if !result.Satisfied {
			t.Errorf("result = %+v, want satisfied", result)
		}
	})
}

func TestReadTerminalScreen(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{
		{output: `{"ok":true,"result":{"terminal":{"handle":"term_abc","status":"running","tail":["Bundle: .lassie/proof","VERDICT: PROVEN"],"source":"screen"}}}`},
	}}

	output, err := NewClient(runner).ReadScreen(ctx, "term_abc")
	if err != nil {
		t.Fatalf("ReadScreen() unexpected error: %v", err)
	}
	if output != "Bundle: .lassie/proof\nVERDICT: PROVEN" {
		t.Errorf("output = %q, want the joined screen frame", output)
	}
	wantArgs := []string{"terminal", "read", "--terminal", "term_abc", "--screen", "--json"}
	if got := runner.calls[0].args; strings.Join(got, " ") != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", got, wantArgs)
	}
}

func TestReadTerminalStream(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{
		{output: `{"ok":true,"result":{"terminal":{"handle":"term_abc","status":"running","tail":["one","two"],"nextCursor":"2","latestCursor":"2","limited":false}}}`},
		{output: `{"ok":true,"result":{"terminal":{"handle":"term_abc","status":"running","tail":["three"],"nextCursor":"3","latestCursor":"3","limited":false}}}`},
	}}

	client := NewClient(runner)
	first, err := client.ReadStream(ctx, "term_abc", "")
	if err != nil {
		t.Fatalf("ReadStream() unexpected error: %v", err)
	}
	if first.Text != "one\ntwo" || first.NextCursor != "2" {
		t.Errorf("first = %+v, want two lines with cursor 2", first)
	}
	second, err := client.ReadStream(ctx, "term_abc", "2")
	if err != nil {
		t.Fatalf("ReadStream(cursor) unexpected error: %v", err)
	}
	if second.Text != "three" {
		t.Errorf("second = %+v, want the new line", second)
	}
	if got := strings.Join(runner.calls[1].args, " "); got != "terminal read --terminal term_abc --cursor 2 --json" {
		t.Errorf("cursor read args = %q", got)
	}
}

func TestCloseTerminal(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{
		{output: `{"ok":true,"result":{}}`},
		{output: `{"ok":true,"result":{}}`},
	}}

	client := NewClient(runner)
	if err := client.CloseTerminal(ctx, "term_abc"); err != nil {
		t.Fatalf("CloseTerminal() unexpected error: %v", err)
	}
	if got := strings.Join(runner.calls[0].args, " "); got != "terminal close --terminal term_abc --json" {
		t.Errorf("close args = %q", got)
	}
	if err := client.CloseWorktreeTerminals(ctx, "/worktrees/run-1"); err != nil {
		t.Fatalf("CloseWorktreeTerminals() unexpected error: %v", err)
	}
	if got := strings.Join(runner.calls[1].args, " "); got != "terminal close --worktree path:/worktrees/run-1 --all --json" {
		t.Errorf("bulk close args = %q", got)
	}
}

func TestHideRepo(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{output: `{"ok":true,"result":{}}`}}}

	if err := NewClient(runner).HideRepo(ctx, "repo-1"); err != nil {
		t.Fatalf("HideRepo() unexpected error: %v", err)
	}
	want := "repo hide --repo id:repo-1 --json"
	if got := strings.Join(runner.calls[0].args, " "); got != want {
		t.Errorf("hide args = %q, want %q", got, want)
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
	onCall    func(callIndex int, args []string)
}

func (r *fakeRunner) Output(ctx context.Context, args ...string) (string, error) {
	index := len(r.calls)
	r.calls = append(r.calls, call{args: args})
	if r.onCall != nil {
		r.onCall(index, args)
	}
	if len(r.responses) == 0 {
		return "", fmt.Errorf("unexpected orca call: orca %s", strings.Join(args, " "))
	}
	next := r.responses[0]
	r.responses = r.responses[1:]
	return next.output, next.err
}

func flagValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func TestFailureDetail(t *testing.T) {
	cases := []struct {
		name, stderr, stdout, want string
	}{
		{"stderr wins", "boom", `{"ok":false,"error":{"code":"timeout","message":"timeout"}}`, "boom"},
		{"json timeout on stdout", "", `{"ok":false,"error":{"code":"timeout","message":"timeout"}}`, "timeout"},
		{"json code and message", "", `{"ok":false,"error":{"code":"invalid_argument","message":"Missing value for --terminal"}}`, "invalid_argument: Missing value for --terminal"},
		{"plain stdout", "", "something broke\n", "something broke"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := failureDetail([]byte(tc.stderr), []byte(tc.stdout)); got != tc.want {
				t.Errorf("failureDetail() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWaitIdleMapsJSONTimeoutToUnsatisfiedWait(t *testing.T) {
	// Orca reports a wait timeout as {"error":{"code":"timeout"}} on stdout
	// with an empty stderr; it must not count as a failed wait.
	runner := &fakeRunner{responses: []response{{
		err: &cliError{
			args:   []string{"terminal", "wait", "--terminal", "term_abc", "--for", "tui-idle", "--timeout-ms", "1000", "--json"},
			detail: failureDetail(nil, []byte(`{"ok":false,"error":{"code":"timeout","message":"timeout"}}`)),
		},
	}}}
	result, err := NewClient(runner).WaitIdle(context.Background(), "term_abc", time.Second)
	if err != nil {
		t.Fatalf("WaitIdle() unexpected error on timeout: %v", err)
	}
	if result.Satisfied || !result.TimedOut {
		t.Errorf("result = %+v, want unsatisfied timed out", result)
	}
}

func TestIsTerminalGoneSeesJSONSelectorError(t *testing.T) {
	err := &cliError{
		args:   []string{"terminal", "read", "--terminal", "term_abc", "--json"},
		detail: failureDetail(nil, []byte(`{"ok":false,"error":{"code":"selector_not_found","message":"selector_not_found"}}`)),
	}
	if !isTerminalGone(err) {
		t.Errorf("isTerminalGone(%q) = false, want true", err)
	}
}
