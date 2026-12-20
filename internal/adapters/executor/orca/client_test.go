package orca

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestShowWorkspace(t *testing.T) {
	ctx := context.Background()

	t.Run("reads the worktree, its repo, and whether Orca still names it", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"ok":true,"result":{"worktree":{"id":"repo-1::/worktrees/run-1","repoId":"repo-1","path":"/worktrees/run-1","displayNameMode":"automatic"}}}`},
		}}

		workspace, err := NewClient(runner).ShowWorkspace(ctx, "/worktrees/run-1")
		if err != nil {
			t.Fatalf("ShowWorkspace() unexpected error: %v", err)
		}
		want := Workspace{ID: "repo-1::/worktrees/run-1", RepoID: "repo-1", AutoNamed: true}
		if workspace != want {
			t.Errorf("workspace = %+v, want %+v", workspace, want)
		}
		if got := strings.Join(runner.calls[0].args, " "); got != "worktree show --worktree path:/worktrees/run-1 --json" {
			t.Errorf("show args = %q", got)
		}
	})

	t.Run("a named worktree is not auto-named", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"ok":true,"result":{"worktree":{"id":"repo-1::/w","repoId":"repo-1","displayNameMode":"fixed"}}}`},
		}}
		workspace, err := NewClient(runner).ShowWorkspace(ctx, "/w")
		if err != nil {
			t.Fatalf("ShowWorkspace() unexpected error: %v", err)
		}
		if workspace.AutoNamed {
			t.Error("AutoNamed = true, want false for a fixed display name")
		}
	})

	t.Run("fails for an unknown path", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: errors.New("selector_not_found")}}}
		if _, err := NewClient(runner).ShowWorkspace(ctx, "/nowhere"); err == nil {
			t.Fatal("ShowWorkspace() error = nil, want the show error")
		}
	})
}

func TestAddRepo(t *testing.T) {
	ctx := context.Background()

	t.Run("registers a git repo", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: `{"ok":true,"result":{"repo":{"id":"repo-1","kind":"git"}}}`},
		}}
		repoID, err := NewClient(runner).AddRepo(ctx, "/project")
		if err != nil {
			t.Fatalf("AddRepo() unexpected error: %v", err)
		}
		if repoID != "repo-1" {
			t.Errorf("repo id = %q, want repo-1", repoID)
		}
		if got := strings.Join(runner.calls[0].args, " "); got != "repo add --path /project --json" {
			t.Errorf("add args = %q", got)
		}
	})

	t.Run("falls back to a folder for a path that is not a git repo", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{err: errors.New("Not a valid git repository: /project")},
			{output: `{"ok":true,"result":{"repo":{"id":"repo-2","kind":"folder"}}}`},
		}}
		repoID, err := NewClient(runner).AddRepo(ctx, "/project")
		if err != nil {
			t.Fatalf("AddRepo() unexpected error: %v", err)
		}
		if repoID != "repo-2" {
			t.Errorf("repo id = %q, want repo-2", repoID)
		}
		if got := strings.Join(runner.calls[1].args, " "); got != "repo add --path /project --kind folder --json" {
			t.Errorf("folder add args = %q", got)
		}
	})

	t.Run("reports the git error when both fail", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{err: errors.New("git boom")},
			{err: errors.New("folder boom")},
		}}
		_, err := NewClient(runner).AddRepo(ctx, "/project")
		if err == nil || !strings.Contains(err.Error(), "git boom") {
			t.Fatalf("AddRepo() error = %v, want the git error", err)
		}
	})
}

func TestShowExternalWorktrees(t *testing.T) {
	runner := &fakeRunner{responses: []response{{output: `{"ok":true,"result":{}}`}}}
	if err := NewClient(runner).ShowExternalWorktrees(context.Background(), "repo-1"); err != nil {
		t.Fatalf("ShowExternalWorktrees() unexpected error: %v", err)
	}
	want := "repo set --repo id:repo-1 --external-worktree-visibility show --json"
	if got := strings.Join(runner.calls[0].args, " "); got != want {
		t.Errorf("set args = %q, want %q", got, want)
	}
}

func TestExecRunnerUsesExistingDirWhenCwdIsGone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("removing the working directory is not portable on Windows")
	}
	oldwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd() error: %v", err)
	}
	gone := filepath.Join(t.TempDir(), "gone")
	if err := os.Mkdir(gone, 0o755); err != nil {
		t.Fatalf("Mkdir() error: %v", err)
	}
	if err := os.Chdir(gone); err != nil {
		t.Fatalf("Chdir() error: %v", err)
	}
	defer func() {
		if err := os.Chdir(oldwd); err != nil {
			t.Errorf("restore cwd: %v", err)
		}
	}()
	if err := os.Remove(gone); err != nil {
		t.Fatalf("Remove() error: %v", err)
	}

	runner := &execRunner{lookPath: func(string) (string, error) {
		return "/bin/orca-ide", nil
	}}
	cmd, err := runner.command(context.Background(), "repo", "list", "--json")
	if err != nil {
		t.Fatalf("command() error: %v", err)
	}
	if cmd.Dir == "" {
		t.Fatal("cmd.Dir is empty; Orca would inherit the removed cwd")
	}
	if _, err := os.Stat(cmd.Dir); err != nil {
		t.Errorf("cmd.Dir %q is not usable: %v", cmd.Dir, err)
	}
}

func TestBinaryResolution(t *testing.T) {
	names := []string{"orca", "orca-ide"}
	if runtime.GOOS == "linux" {
		names = []string{"orca-ide"}
	}

	t.Run("finds "+names[0], func(t *testing.T) {
		var asked []string
		path, err := resolveBinary(func(name string) (string, error) {
			asked = append(asked, name)
			if name == names[0] {
				return "/usr/local/bin/" + name, nil
			}
			return "", errors.New("not found")
		})
		if err != nil {
			t.Fatalf("resolveBinary() unexpected error: %v", err)
		}
		if path != "/usr/local/bin/"+names[0] {
			t.Errorf("path = %q, want /usr/local/bin/%s", path, names[0])
		}
		if strings.Join(asked, " ") != names[0] {
			t.Errorf("asked = %v, want %s only", asked, names[0])
		}
	})

	t.Run("never runs the screen reader on Linux", func(t *testing.T) {
		if runtime.GOOS != "linux" {
			t.Skip("orca is Orca's CLI outside Linux")
		}
		_, err := resolveBinary(func(name string) (string, error) {
			if name == "orca" {
				return "/usr/bin/orca", nil
			}
			return "", errors.New("not found")
		})
		if err == nil {
			t.Fatal("resolveBinary() error = nil, want orca-ide not found")
		}
	})

	t.Run("falls back to orca-ide outside Linux", func(t *testing.T) {
		if runtime.GOOS == "linux" {
			t.Skip("Linux only looks for orca-ide")
		}
		path, err := resolveBinary(func(name string) (string, error) {
			if name == "orca-ide" {
				return "/usr/bin/orca-ide", nil
			}
			return "", errors.New("not found")
		})
		if err != nil || path != "/usr/bin/orca-ide" {
			t.Errorf("resolveBinary() = %q, %v, want /usr/bin/orca-ide", path, err)
		}
	})

	t.Run("fails clearly when the binary is not on PATH", func(t *testing.T) {
		_, err := resolveBinary(func(name string) (string, error) {
			return "", errors.New("not found")
		})
		if err == nil {
			t.Fatal("resolveBinary() error = nil, want a not-found error")
		}
		if !strings.Contains(err.Error(), "orca-ide") {
			t.Errorf("error = %q, want the binary name", err)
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
