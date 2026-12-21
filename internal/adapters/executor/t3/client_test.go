package t3

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type runnerResponse struct {
	stdout, stderr string
	exitCode       int
	err            error
}

type runnerCall struct {
	args []string
}

type fakeRunner struct {
	responses []runnerResponse
	calls     []runnerCall
}

func (r *fakeRunner) Run(ctx context.Context, args ...string) (string, string, int, error) {
	r.calls = append(r.calls, runnerCall{args: append([]string(nil), args...)})
	if len(r.responses) == 0 {
		return "", "", -1, fmt.Errorf("unexpected call: %v", args)
	}
	response := r.responses[0]
	r.responses = r.responses[1:]
	return response.stdout, response.stderr, response.exitCode, response.err
}

func TestStartThread(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []runnerResponse{
		{stdout: `{"id":"thread-1","unknownField":true}`},
	}}
	client := NewClient(runner)
	id, err := client.StartThread(ctx, StartRequest{
		Project:  "/run/dir",
		Message:  "bootstrap",
		Provider: "claude",
		Model:    "sonnet",
		Options:  map[string]string{"effort": "high", "zeta": "last", "alpha": "first"},
		Title:    "🐶 Fix it · coordinator",
	})
	if err != nil {
		t.Fatalf("StartThread() unexpected error: %v", err)
	}
	if id != "thread-1" {
		t.Errorf("thread id = %q, want thread-1", id)
	}
	want := []string{
		"thread", "start", "/run/dir", "bootstrap",
		"--provider", "claude", "--model", "sonnet",
		"--option", "alpha=first", "--option", "effort=high", "--option", "zeta=last",
		"--title", "🐶 Fix it · coordinator", "--json",
	}
	if got := strings.Join(runner.calls[0].args, "\x00"); got != strings.Join(want, "\x00") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, want)
	}
}

func TestStartThreadTolerantIDShapes(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name   string
		stdout string
		want   string
	}{
		{"bare JSON string", `"thread-2"`, "thread-2"},
		{"plain id", "thread-3\n", "thread-3"},
		{"nested thread", `{"thread":{"id":"thread-4"},"extra":1}`, "thread-4"},
		{"result wrapper", `{"result":{"threadId":"thread-5"}}`, "thread-5"},
		{"thread_id field", `{"thread_id":"thread-6"}`, "thread-6"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &fakeRunner{responses: []runnerResponse{{stdout: tt.stdout}}}
			id, err := NewClient(runner).StartThread(ctx, StartRequest{Project: "/run", Message: "hi", Provider: "pi"})
			if err != nil {
				t.Fatalf("StartThread() error: %v", err)
			}
			if id != tt.want {
				t.Errorf("id = %q, want %q", id, tt.want)
			}
		})
	}

	t.Run("missing id", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{stdout: `{"ok":true}`}}}
		if _, err := NewClient(runner).StartThread(ctx, StartRequest{Project: "/run", Message: "hi"}); err == nil || !strings.Contains(err.Error(), "no thread id") {
			t.Fatalf("StartThread() error = %v, want no thread id error", err)
		}
	})
}

func TestSend(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []runnerResponse{{}}}
	if err := NewClient(runner).Send(ctx, "thread-1", "Fix the bug"); err != nil {
		t.Fatalf("Send() unexpected error: %v", err)
	}
	want := []string{"thread", "send", "thread-1", "Fix the bug"}
	if got := strings.Join(runner.calls[0].args, "\x00"); got != strings.Join(want, "\x00") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, want)
	}
}

func TestMessagesStartingWithDashAreNotParsedAsFlags(t *testing.T) {
	ctx := context.Background()
	for _, message := range []string{"- yes, go ahead", "--force", "-"} {
		runner := &fakeRunner{responses: []runnerResponse{{}, {}, {stdout: `{"id":"thread-1"}`}}}
		c := NewClient(runner)
		if err := c.Send(ctx, "thread-1", message); err != nil {
			t.Fatalf("Send(%q) unexpected error: %v", message, err)
		}
		if _, err := c.SendWait(ctx, "thread-1", message); err != nil {
			t.Fatalf("SendWait(%q) unexpected error: %v", message, err)
		}
		if _, err := c.StartThread(ctx, StartRequest{Project: "/project", Message: message}); err != nil {
			t.Fatalf("StartThread(%q) unexpected error: %v", message, err)
		}
		positions := []int{3, 3, 3}
		for i, call := range runner.calls {
			got := call.args[positions[i]]
			if want := " " + message; got != want {
				t.Errorf("call %d message argv = %q, want %q (leading space keeps it from reading as a flag)", i, got, want)
			}
		}
	}
}

func TestSendWaitExitCodes(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name       string
		exitCode   int
		stdout     string
		stderr     string
		wantState  TurnState
		wantDetail string
	}{
		{"done", 0, `{"detail":"finished"}`, "", TurnDone, "finished"},
		{"failed", 1, "", "tests failed", TurnFailed, "tests failed"},
		{"blocked", 2, `{"error":{"code":"needs_input","message":"approve?"}}`, "", TurnBlocked, "needs_input: approve?"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &fakeRunner{responses: []runnerResponse{{stdout: tt.stdout, stderr: tt.stderr, exitCode: tt.exitCode}}}
			result, err := NewClient(runner).SendWait(ctx, "thread-1", "briefing")
			if err != nil {
				t.Fatalf("SendWait() error: %v", err)
			}
			if result.State != tt.wantState || result.Detail != tt.wantDetail {
				t.Errorf("result = %+v, want state %q detail %q", result, tt.wantState, tt.wantDetail)
			}
			want := []string{"thread", "send", "thread-1", "briefing", "--wait", "--json"}
			if got := strings.Join(runner.calls[0].args, "\x00"); got != strings.Join(want, "\x00") {
				t.Errorf("args = %v, want %v", runner.calls[0].args, want)
			}
		})
	}

	t.Run("unexpected exit code is classified", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{exitCode: 7, stderr: "boom"}}}
		if _, err := NewClient(runner).SendWait(ctx, "thread-1", "briefing"); err == nil || !strings.Contains(err.Error(), "boom") {
			t.Fatalf("SendWait() error = %v, want boom", err)
		}
	})
}

func TestShowParsing(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []runnerResponse{{
		stdout: `{
			"thread": {
				"id": "thread-1",
				"title": "🐶 Fix it",
				"project": "/run/dir",
				"state": "needs input",
				"unknown": {"nested": true},
				"messages": [
					{"role": "user", "text": "do it", "extra": 1},
					{"role": "assistant", "content": [{"type":"text","text":"done"}]},
					{"author": "agent", "content": "plain content"}
				]
			},
			"ignored": 42
		}`,
	}}}
	thread, err := NewClient(runner).Show(ctx, "thread-1")
	if err != nil {
		t.Fatalf("Show() error: %v", err)
	}
	if thread.ID != "thread-1" || thread.Title != "🐶 Fix it" || thread.Project != "/run/dir" || thread.State != ThreadNeedsInput {
		t.Errorf("thread = %+v", thread)
	}
	if len(thread.Messages) != 3 {
		t.Fatalf("messages = %+v, want 3", thread.Messages)
	}
	if thread.Messages[0].Role != "user" || thread.Messages[0].Text != "do it" ||
		thread.Messages[1].Role != "assistant" || thread.Messages[1].Text != "done" ||
		thread.Messages[2].Role != "assistant" || thread.Messages[2].Text != "plain content" {
		t.Errorf("messages = %+v", thread.Messages)
	}
	want := []string{"thread", "show", "thread-1", "--json"}
	if got := strings.Join(runner.calls[0].args, "\x00"); got != strings.Join(want, "\x00") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, want)
	}
}

func TestShowToleratesTopLevelAndUnknownFields(t *testing.T) {
	runner := &fakeRunner{responses: []runnerResponse{{stdout: `{"id":"t","status":"running","messages":[],"future":true}`}}}
	thread, err := NewClient(runner).Show(context.Background(), "t")
	if err != nil {
		t.Fatalf("Show() error: %v", err)
	}
	if thread.ID != "t" || thread.State != ThreadRunning {
		t.Errorf("thread = %+v, want id t running", thread)
	}
}

func TestStateNormalisation(t *testing.T) {
	cases := map[string]ThreadState{
		"running":           ThreadRunning,
		"in progress":       ThreadRunning,
		"idle":              ThreadIdle,
		"done":              ThreadIdle,
		"needs input":       ThreadNeedsInput,
		"needs_input":       ThreadNeedsInput,
		"NEEDS-INPUT":       ThreadNeedsInput,
		"blocked":           ThreadNeedsInput,
		"failed":            ThreadFailed,
		"error":             ThreadFailed,
		"stopped":           ThreadStopped,
		"cancelled":         ThreadStopped,
		"":                  ThreadUnknown,
		"some future state": ThreadUnknown,
	}
	for input, want := range cases {
		if got := normalizeState(input); got != want {
			t.Errorf("normalizeState(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFailureDetailAndClassification(t *testing.T) {
	ctx := context.Background()

	t.Run("stderr beats stdout", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{exitCode: 1, stdout: `{"error":{"code":"x"}}`, stderr: "stderr detail"}}}
		err := NewClient(runner).Send(ctx, "t", "m")
		var cliErr *cliError
		if !errors.As(err, &cliErr) || cliErr.detail != "stderr detail" {
			t.Fatalf("Send() error = %#v, want cliError with stderr detail", err)
		}
	})

	t.Run("stdout error envelope", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{exitCode: 1, stdout: `{"error":{"code":"bad_request","message":"nope"}}`}}}
		err := NewClient(runner).Send(ctx, "t", "m")
		var cliErr *cliError
		if !errors.As(err, &cliErr) || cliErr.detail != "bad_request: nope" {
			t.Fatalf("Send() error = %#v, want cliError from envelope", err)
		}
	})

	t.Run("thread not found", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{exitCode: 1, stderr: "Error: thread not found: t"}}}
		err := NewClient(runner).Send(ctx, "t", "m")
		if !errors.Is(err, ErrThreadNotFound) {
			t.Fatalf("Send() error = %v, want ErrThreadNotFound", err)
		}
	})

	t.Run("show thread not found", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{exitCode: 1, stderr: "no such thread"}}}
		if _, err := NewClient(runner).Show(ctx, "t"); !errors.Is(err, ErrThreadNotFound) {
			t.Fatalf("Show() error = %v, want ErrThreadNotFound", err)
		}
	})

	t.Run("server unreachable hint", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{exitCode: 1, stderr: "connect ECONNREFUSED 127.0.0.1:3773"}}}
		_, err := NewClient(runner).StartThread(ctx, StartRequest{Project: "/run", Message: "hi"})
		if err == nil || !strings.Contains(err.Error(), serverUnreachableHint) {
			t.Fatalf("StartThread() error = %v, want unreachable hint", err)
		}
	})

	t.Run("send wait exit 1 with unreachable stderr is an error", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{exitCode: 1, stderr: "connection refused"}}}
		if _, err := NewClient(runner).SendWait(ctx, "t", "m"); err == nil || !strings.Contains(err.Error(), serverUnreachableHint) {
			t.Fatalf("SendWait() error = %v, want unreachable error", err)
		}
	})
}

func TestStartThreadLongMessageWritesFileInProject(t *testing.T) {
	ctx := context.Background()
	runDir := t.TempDir()
	long := strings.Repeat("x", maxMessageArgBytes+100)
	runner := &fakeRunner{responses: []runnerResponse{{stdout: `"thread-1"`}}}
	_, err := NewClient(runner).StartThread(ctx, StartRequest{Project: runDir, Message: long, Provider: "pi"})
	if err != nil {
		t.Fatalf("StartThread() error: %v", err)
	}
	args := runner.calls[0].args
	instruction := args[3]
	if !strings.Contains(instruction, "Read the full message from ") {
		t.Fatalf("message arg = %q, want read-file instruction", instruction)
	}
	path := strings.TrimSuffix(strings.SplitN(instruction, "Read the full message from ", 2)[1], " and follow it.")
	if filepath.Dir(path) != runDir {
		t.Errorf("message file %q is not in run dir %q", path, runDir)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read message file: %v", err)
	}
	if string(data) != long {
		t.Errorf("message file contents differ from original message")
	}
}

func TestSendLongMessageUsesKnownDirThenShow(t *testing.T) {
	ctx := context.Background()
	runDir := t.TempDir()
	long := strings.Repeat("y", maxMessageArgBytes+1)

	t.Run("known from start", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{{stdout: `"thread-1"`}, {}}}
		client := NewClient(runner)
		if _, err := client.StartThread(ctx, StartRequest{Project: runDir, Message: "hi", Provider: "pi"}); err != nil {
			t.Fatalf("StartThread() error: %v", err)
		}
		if err := client.Send(ctx, "thread-1", long); err != nil {
			t.Fatalf("Send() error: %v", err)
		}
		if len(runner.calls) != 2 {
			t.Fatalf("calls = %d, want 2 (start and send, no show)", len(runner.calls))
		}
		instruction := runner.calls[1].args[3]
		if !strings.Contains(instruction, "Read the full message from ") {
			t.Fatalf("send arg = %q, want read-file instruction", instruction)
		}
	})

	t.Run("falls back to show", func(t *testing.T) {
		runner := &fakeRunner{responses: []runnerResponse{
			{stdout: `{"thread":{"id":"thread-2","project":"` + runDir + `","state":"idle"}}`},
			{},
		}}
		client := NewClient(runner)
		if err := client.Send(ctx, "thread-2", long); err != nil {
			t.Fatalf("Send() error: %v", err)
		}
		if len(runner.calls) != 2 || runner.calls[0].args[0] != "thread" || runner.calls[0].args[1] != "show" {
			t.Fatalf("calls = %v, want show then send", runner.calls)
		}
		instruction := runner.calls[1].args[3]
		if !strings.Contains(instruction, runDir) {
			t.Errorf("send arg = %q, want path in run dir %q", instruction, runDir)
		}
	})
}

func TestExecRunnerResolvesT3Once(t *testing.T) {
	calls := 0
	runner := &execRunner{lookPath: func(name string) (string, error) {
		calls++
		if name != "t3" {
			t.Errorf("looked up %q, want t3", name)
		}
		return "/usr/bin/t3", nil
	}}
	path, err := runner.resolve(runner.lookPath)
	if err != nil || path != "/usr/bin/t3" {
		t.Fatalf("resolve() = %q, %v, want /usr/bin/t3", path, err)
	}
	if _, err := runner.resolve(runner.lookPath); err != nil {
		t.Fatalf("second resolve() error: %v", err)
	}
	if calls != 1 {
		t.Errorf("lookPath calls = %d, want 1", calls)
	}

	missing := &execRunner{lookPath: func(string) (string, error) { return "", errors.New("not found") }}
	if _, err := missing.resolve(missing.lookPath); err == nil || !strings.Contains(err.Error(), "t3 CLI not found") {
		t.Fatalf("resolve(missing) error = %v, want not found", err)
	}
}

func TestUnsafeThreadIDsAreRejected(t *testing.T) {
	ctx := context.Background()
	unsafe := []string{"", "--help", "-x", "has space", "tab\tid", "new\nline", strings.Repeat("a", maxThreadIDBytes+1)}

	t.Run("from thread start output", func(t *testing.T) {
		for _, id := range []string{"--version", "-1"} {
			for _, stdout := range []string{id, `"` + id + `"`, `{"id":"` + id + `"}`} {
				runner := &fakeRunner{responses: []runnerResponse{{stdout: stdout}}}
				_, err := NewClient(runner).StartThread(ctx, StartRequest{Project: "/run/dir", Message: "hi", Provider: "pi"})
				if err == nil {
					t.Errorf("StartThread() with output %q accepted thread id %q", stdout, id)
				}
			}
		}
	})

	t.Run("at every entry point that passes the id to argv", func(t *testing.T) {
		for _, id := range unsafe {
			runner := &fakeRunner{}
			client := NewClient(runner)
			if err := client.Send(ctx, id, "hi"); err == nil {
				t.Errorf("Send(%q) = nil error", id)
			}
			if _, err := client.SendWait(ctx, id, "hi"); err == nil {
				t.Errorf("SendWait(%q) = nil error", id)
			}
			if _, err := client.Show(ctx, id); err == nil {
				t.Errorf("Show(%q) = nil error", id)
			}
			if len(runner.calls) != 0 {
				t.Errorf("id %q reached the t3 CLI: %v", id, runner.calls)
			}
		}
	})
}

func TestStartThreadRejectsFlagLikeOrRelativeArguments(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		req  StartRequest
	}{
		{"relative project", StartRequest{Project: "run/dir", Message: "hi", Provider: "pi"}},
		{"dash project", StartRequest{Project: "--worktree", Message: "hi", Provider: "pi"}},
		{"dash model", StartRequest{Project: "/run/dir", Message: "hi", Provider: "pi", Model: "--json"}},
		{"dash provider", StartRequest{Project: "/run/dir", Message: "hi", Provider: "-x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &fakeRunner{}
			if _, err := NewClient(runner).StartThread(ctx, tt.req); err == nil {
				t.Fatal("StartThread() = nil error, want rejection")
			}
			if len(runner.calls) != 0 {
				t.Errorf("rejected request reached the t3 CLI: %v", runner.calls)
			}
		})
	}
}

func TestLongMessageFileIsPrivateAndNeverUsesUntrustedProject(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("z", maxMessageArgBytes+1)

	t.Run("file mode is owner-only", func(t *testing.T) {
		runDir := t.TempDir()
		runner := &fakeRunner{responses: []runnerResponse{{stdout: `"thread-1"`}}}
		if _, err := NewClient(runner).StartThread(ctx, StartRequest{Project: runDir, Message: long, Provider: "pi"}); err != nil {
			t.Fatalf("StartThread() error: %v", err)
		}
		matches, _ := filepath.Glob(filepath.Join(runDir, ".lassie-t3-message-*.md"))
		if len(matches) != 1 {
			t.Fatalf("message files = %v, want 1", matches)
		}
		info, err := os.Stat(matches[0])
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("message file mode = %v, want 0600", info.Mode().Perm())
		}
	})

	t.Run("project path from show output must be a clean absolute existing directory", func(t *testing.T) {
		for _, project := range []string{"relative/dir", "/does/not/exist", "/tmp/../tmp", ""} {
			runner := &fakeRunner{responses: []runnerResponse{
				{stdout: `{"thread":{"id":"thread-2","project":"` + project + `","state":"idle"}}`},
			}}
			if err := NewClient(runner).Send(ctx, "thread-2", long); err == nil {
				t.Errorf("Send() with show project %q = nil error, want unknown run directory", project)
			}
			if len(runner.calls) != 1 {
				t.Errorf("calls = %v, want only the show call", runner.calls)
			}
		}
	})

	t.Run("show output cannot redirect the directory learned at start", func(t *testing.T) {
		runDir, other := t.TempDir(), t.TempDir()
		runner := &fakeRunner{responses: []runnerResponse{
			{stdout: `"thread-3"`},
			{stdout: `{"id":"thread-3","project":"` + other + `","state":"idle"}`},
			{},
		}}
		client := NewClient(runner)
		if _, err := client.StartThread(ctx, StartRequest{Project: runDir, Message: "hi", Provider: "pi"}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Show(ctx, "thread-3"); err != nil {
			t.Fatal(err)
		}
		if err := client.Send(ctx, "thread-3", long); err != nil {
			t.Fatal(err)
		}
		if matches, _ := filepath.Glob(filepath.Join(other, ".lassie-t3-message-*.md")); len(matches) != 0 {
			t.Errorf("message file written outside the run dir: %v", matches)
		}
		if matches, _ := filepath.Glob(filepath.Join(runDir, ".lassie-t3-message-*.md")); len(matches) != 1 {
			t.Errorf("message files in run dir = %v, want 1", matches)
		}
	})
}

func TestFailureDetailFromT3IsBounded(t *testing.T) {
	huge := strings.Repeat("é", maxDetailBytes) // multi-byte: the cut must stay valid UTF-8
	got := failureDetail(huge, "")
	if len(got) > maxDetailBytes+len("…") {
		t.Errorf("failure detail is %d bytes, want at most %d", len(got), maxDetailBytes+len("…"))
	}
	if !utf8.ValidString(got) {
		t.Error("truncated failure detail is not valid UTF-8")
	}
	if got := turnDetail(huge, ""); len(got) > maxDetailBytes+len("…") {
		t.Errorf("turn detail is %d bytes, want bounded", len(got))
	}
}

func TestExecRunnerBoundsOutputAndTime(t *testing.T) {
	ctx := context.Background()
	fakeT3 := func(t *testing.T, script string) *execRunner {
		t.Helper()
		path := filepath.Join(t.TempDir(), "t3")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return &execRunner{lookPath: func(string) (string, error) { return path, nil }}
	}

	t.Run("oversized output is an error, not unbounded memory", func(t *testing.T) {
		runner := fakeT3(t, `head -c 9437184 /dev/zero | tr '\0' x`)
		_, _, _, err := runner.Run(ctx, "thread", "show", "t-1", "--json")
		if err == nil || !strings.Contains(err.Error(), "output exceeded") {
			t.Fatalf("Run() error = %v, want output exceeded", err)
		}
	})

	t.Run("a hung non-wait command is killed at the quick timeout", func(t *testing.T) {
		old := quickCommandTimeout
		quickCommandTimeout = 200 * time.Millisecond
		defer func() { quickCommandTimeout = old }()
		runner := fakeT3(t, `exec sleep 30`)
		start := time.Now()
		_, _, _, err := runner.Run(ctx, "thread", "show", "t-1", "--json")
		if err == nil {
			t.Fatal("Run() = nil error, want timeout failure")
		}
		if elapsed := time.Since(start); elapsed > 10*time.Second {
			t.Errorf("Run() took %s, want it cut off near the timeout", elapsed)
		}
	})

	t.Run("a waited turn is not subject to the quick timeout", func(t *testing.T) {
		old := quickCommandTimeout
		quickCommandTimeout = 50 * time.Millisecond
		defer func() { quickCommandTimeout = old }()
		runner := fakeT3(t, `sleep 0.3; echo ok`)
		stdout, _, code, err := runner.Run(ctx, "thread", "send", "t-1", "msg", "--wait", "--json")
		if err != nil || code != 0 || !strings.Contains(stdout, "ok") {
			t.Fatalf("Run() = %q, %d, %v, want the waited turn to finish", stdout, code, err)
		}
	})

	t.Run("a message equal to --wait does not disable the timeout", func(t *testing.T) {
		if isWaitedTurn([]string{"thread", "send", "t-1", "--wait", "--json"}) {
			t.Error("isWaitedTurn() treated the message position as the --wait flag")
		}
	})
}
