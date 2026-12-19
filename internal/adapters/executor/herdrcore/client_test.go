package herdrcore_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/adapters/executor/herdrcore"
)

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
}

func (r *fakeRunner) Output(ctx context.Context, args ...string) (string, error) {
	r.calls = append(r.calls, call{args: args})
	if len(r.responses) == 0 {
		return "", fmt.Errorf("unexpected hc call: hc %s", strings.Join(args, " "))
	}
	next := r.responses[0]
	r.responses = r.responses[1:]
	return next.output, next.err
}

func TestRunTerminal(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"address":"t7","name":"lassie-run1","cwd":"/worktree","state":"live","status":"idle","turn":0,"exit_code":0,"reason":"","agent":"pi"}`,
	}}}

	terminal, err := herdrcore.NewClient(runner).RunTerminal(ctx, "lassie-run1", "/worktree", "run-1",
		[]string{"/usr/bin/env", "PI_PROGRAM_STATUS=1", "pi", "--model", "demo/model"})
	if err != nil {
		t.Fatalf("RunTerminal() unexpected error: %v", err)
	}
	if terminal.Address != "t7" || terminal.Name != "lassie-run1" || terminal.Cwd != "/worktree" ||
		terminal.State != "live" || terminal.Status == nil || terminal.Status.State != "idle" || terminal.Reason != "" {
		t.Errorf("terminal = %+v, want the short run record", terminal)
	}
	if terminal.Labels != nil || terminal.Reported {
		t.Errorf("terminal = %+v, want no labels or reported in the short run record", terminal)
	}
	wantArgs := []string{
		"run", "--bg", "--name", "lassie-run1", "--cwd", "/worktree",
		"--label", "lassie-run=run-1",
		"--", "/usr/bin/env", "PI_PROGRAM_STATUS=1", "pi", "--model", "demo/model",
	}
	if got := strings.Join(runner.calls[0].args, " "); got != strings.Join(wantArgs, " ") {
		t.Errorf("args = %v, want %v", runner.calls[0].args, wantArgs)
	}

	// With no argv the terminal starts a plain shell: no `--` separator.
	runner.responses = append(runner.responses, response{
		output: `{"address":"t8","name":"shell","state":"live","status":"working","agent":"bash"}`,
	})
	if _, err := herdrcore.NewClient(runner).RunTerminal(ctx, "shell", "/project", "run-1", nil); err != nil {
		t.Fatalf("RunTerminal(shell) unexpected error: %v", err)
	}
	wantShell := "run --bg --name shell --cwd /project --label lassie-run=run-1"
	if got := strings.Join(runner.calls[1].args, " "); got != wantShell {
		t.Errorf("shell args = %q, want %q", got, wantShell)
	}
}

func TestGet(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"address":"t7","name":"lassie-run1","state":"live","status":{"state":"idle"},"reported":true,"turn":2,"exit_code":0}`,
	}}}

	terminal, err := herdrcore.NewClient(runner).Get(ctx, "lassie-run1")
	if err != nil {
		t.Fatalf("Get() unexpected error: %v", err)
	}
	if !terminal.Reported || terminal.Status == nil || terminal.Status.State != "idle" || terminal.Turn != 2 {
		t.Errorf("terminal = %+v, want the readiness record", terminal)
	}
	if got := strings.Join(runner.calls[0].args, " "); got != "get lassie-run1" {
		t.Errorf("args = %q, want get lassie-run1", got)
	}
}

func TestSend(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"turn":3,"started":true,"status":"working","wait":{"ended":false,"reason":"timeout"}}`,
	}}}

	result, err := herdrcore.NewClient(runner).Send(ctx, "lassie-run1", "Fix the bug")
	if err != nil {
		t.Fatalf("Send() unexpected error: %v", err)
	}
	if result.Turn != 3 || !result.Started || result.Status != "working" || result.Wait.Ended {
		t.Errorf("result = %+v, want the send record", result)
	}
	if got := strings.Join(runner.calls[0].args, " "); got != "send lassie-run1 Fix the bug" {
		t.Errorf("args = %q, want send without --force or --wait", got)
	}
}

func TestSendWait(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{
		{output: `{"turn":3,"started":true,"status":"working","wait":{"ended":false,"reason":"timeout","turn":3}}`},
		{output: `{"ended":false,"reason":"timeout","turn":3}`},
		{output: `{"ended":true,"reason":"status","status":"done","turn":3}`},
	}}

	wait, err := herdrcore.NewClient(runner).SendWait(ctx, "lassie-run1", "Fix the bug", 60*time.Second)
	if err != nil {
		t.Fatalf("SendWait() unexpected error: %v", err)
	}
	if !wait.Ended || wait.Reason != "status" || wait.Status != "done" || wait.Turn != 3 {
		t.Errorf("wait = %+v, want the done turn", wait)
	}
	wantArgs := []string{
		"send lassie-run1 Fix the bug --wait --timeout 60",
		"wait lassie-run1 --timeout 60",
		"wait lassie-run1 --timeout 60",
	}
	if len(runner.calls) != len(wantArgs) {
		t.Fatalf("calls = %d, want %d", len(runner.calls), len(wantArgs))
	}
	for i, want := range wantArgs {
		if got := strings.Join(runner.calls[i].args, " "); got != want {
			t.Errorf("call %d args = %q, want %q", i, got, want)
		}
	}
}

func TestSendWaitHonorsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	client := herdrcore.NewClient(&timeoutRunner{cancel: cancel})
	_, err := client.SendWait(ctx, "lassie-run1", "hello", time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("SendWait() error = %v, want context.Canceled", err)
	}
}

type timeoutRunner struct {
	cancel context.CancelFunc
}

func (r *timeoutRunner) Output(ctx context.Context, args ...string) (string, error) {
	switch args[0] {
	case "send":
		return `{"turn":1,"started":true,"wait":{"ended":false,"reason":"timeout"}}`, nil
	case "wait":
		r.cancel()
		return `{"ended":false,"reason":"timeout"}`, nil
	default:
		return "", fmt.Errorf("unexpected hc call: %v", args)
	}
}

func TestWait(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"ended":true,"reason":"exit","exit_code":3,"turn":1}`,
	}}}

	wait, err := herdrcore.NewClient(runner).Wait(ctx, "lassie-run1", 15*time.Second)
	if err != nil {
		t.Fatalf("Wait() unexpected error: %v", err)
	}
	if !wait.Ended || wait.Reason != "exit" || wait.ExitCode != 3 {
		t.Errorf("wait = %+v, want exit 3", wait)
	}
	if got := strings.Join(runner.calls[0].args, " "); got != "wait lassie-run1 --timeout 15" {
		t.Errorf("args = %q, want wait with timeout", got)
	}
}

func TestRead(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{output: "all checks passed"}}}

	output, err := herdrcore.NewClient(runner).Read(ctx, "lassie-check", 100)
	if err != nil {
		t.Fatalf("Read() unexpected error: %v", err)
	}
	if output != "all checks passed" {
		t.Errorf("output = %q", output)
	}
	if got := strings.Join(runner.calls[0].args, " "); got != "read lassie-check --lines 100" {
		t.Errorf("args = %q, want read with line count", got)
	}
}

func TestCloseTerminal(t *testing.T) {
	ctx := context.Background()

	t.Run("kills then removes the terminal", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: `{}`}, {output: `{}`}}}
		if err := herdrcore.NewClient(runner).CloseTerminal(ctx, "lassie-run1"); err != nil {
			t.Fatalf("CloseTerminal() unexpected error: %v", err)
		}
		if len(runner.calls) != 2 {
			t.Fatalf("calls = %d, want kill then rm", len(runner.calls))
		}
		if got := strings.Join(runner.calls[0].args, " "); got != "kill lassie-run1" {
			t.Errorf("first args = %q, want kill", got)
		}
		if got := strings.Join(runner.calls[1].args, " "); got != "rm lassie-run1" {
			t.Errorf("second args = %q, want rm", got)
		}
	})

	t.Run("tolerates not_found from kill and rm", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{err: errors.New("hc kill lassie-run1: not_found: terminal not found")},
			{err: errors.New("hc rm lassie-run1: not_found: terminal not found")},
		}}
		if err := herdrcore.NewClient(runner).CloseTerminal(ctx, "lassie-run1"); err != nil {
			t.Fatalf("CloseTerminal() unexpected error for missing terminal: %v", err)
		}
	})

	t.Run("surfaces other errors", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: errors.New("hc kill lassie-run1: spawn_failed")}}}
		if err := herdrcore.NewClient(runner).CloseTerminal(ctx, "lassie-run1"); err == nil {
			t.Fatal("CloseTerminal() error = nil, want the kill failure")
		}
	})
}

func TestErrorKindsSurface(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		call func(herdrcore.Client) error
		err  error
	}{
		{
			name: "name_taken",
			call: func(c herdrcore.Client) error {
				_, err := c.RunTerminal(ctx, "dup", "/project", "run-1", nil)
				return err
			},
			err: errors.New("hc run: name_taken: already live"),
		},
		{
			name: "blocked",
			call: func(c herdrcore.Client) error {
				_, err := c.Send(ctx, "target", "hello")
				return err
			},
			err: errors.New("hc send: blocked: target is blocked"),
		},
		{
			name: "finished",
			call: func(c herdrcore.Client) error {
				_, err := c.Send(ctx, "target", "hello")
				return err
			},
			err: errors.New("hc send: finished: target finished"),
		},
		{
			name: "not_found",
			call: func(c herdrcore.Client) error {
				_, err := c.Get(ctx, "missing")
				return err
			},
			err: errors.New("hc get: not_found: terminal missing"),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runner := &fakeRunner{responses: []response{{err: tc.err}}}
			err := tc.call(herdrcore.NewClient(runner))
			if err == nil || !strings.Contains(err.Error(), tc.name) {
				t.Fatalf("error = %v, want kind %q surfaced", err, tc.name)
			}
		})
	}

	t.Run("JSON error object surfaces", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{
			output: `{"id":"cli:send","error":{"kind":"blocked","message":"target is blocked","hint":"use --force"}}`,
		}}}
		_, err := herdrcore.NewClient(runner).Send(ctx, "target", "hello")
		if err == nil || !strings.Contains(err.Error(), "blocked") || !strings.Contains(err.Error(), "target is blocked") {
			t.Fatalf("error = %v, want the JSON error object surfaced", err)
		}
	})
}

func TestEnvelopeResultStillDecodes(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"id":"cli:get","result":{"address":"t7","name":"lassie-run1","state":"live","status":{"state":"idle"},"reported":true,"turn":2,"exit_code":0}}`,
	}}}

	terminal, err := herdrcore.NewClient(runner).Get(ctx, "lassie-run1")
	if err != nil {
		t.Fatalf("Get() unexpected error for envelope response: %v", err)
	}
	if terminal.Name != "lassie-run1" || !terminal.Reported || terminal.Status == nil || terminal.Status.State != "idle" {
		t.Errorf("terminal = %+v, want the enveloped get record", terminal)
	}
}

func TestRunTerminalExtraLabels(t *testing.T) {
	ctx := context.Background()
	runner := &fakeRunner{responses: []response{{
		output: `{"address":"t7","name":"lassie-run1","cwd":"/worktree","state":"live","status":"idle"}`,
	}}}
	_, err := herdrcore.NewClient(runner).RunTerminal(ctx, "lassie-run1", "/worktree", "run-1",
		[]string{"/bin/bash", "-c", "true"}, "herdr.space=space-1", "herdr.tab=tab-2")
	if err != nil {
		t.Fatalf("RunTerminal() unexpected error: %v", err)
	}
	wantArgs := "run --bg --name lassie-run1 --cwd /worktree --label lassie-run=run-1 --label herdr.space=space-1 --label herdr.tab=tab-2 -- /bin/bash -c true"
	if got := strings.Join(runner.calls[0].args, " "); got != wantArgs {
		t.Errorf("args = %q, want %q", got, wantArgs)
	}
}
