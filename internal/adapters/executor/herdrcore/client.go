// Package herdrcore drives coding agents through the herdr-core CLI (hc).
// It owns only the herdr-core conversation: named terminals, prompts, waits,
// and reads. Orchestration of runs stays in the application layer.
package herdrcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// CommandRunner runs one hc command and returns its standard output. It is
// the test seam: tests provide canned answers instead of the real CLI.
type CommandRunner interface {
	Output(ctx context.Context, args ...string) (string, error)
}

type execRunner struct{}

// Output runs hc through exec.CommandContext. Exiting commands include hc's
// standard error in the returned message because it describes the problem
// better than exit codes.
func (execRunner) Output(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "hc", args...)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("hc %s: %s", strings.Join(args, " "), bytes.TrimSpace(exitErr.Stderr))
		}
		return "", fmt.Errorf("hc %s: %w", strings.Join(args, " "), err)
	}
	return string(bytes.TrimSpace(output)), nil
}

type Client struct {
	runner CommandRunner
}

// Status is the program's OSC 7501 root record as hc nests it in a terminal.
// hc run --bg shortens it to the bare state word, so decoding accepts both.
type Status struct {
	State   string `json:"state"`
	Message string `json:"msg"`
}

func (s *Status) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		return json.Unmarshal(trimmed, &s.State)
	}
	type plain Status
	return json.Unmarshal(trimmed, (*plain)(s))
}

// Terminal is one herdr-core terminal record as hc reports it. herdr-core has
// a flat namespace: the terminal name is also the session identifier.
type Terminal struct {
	Address  string            `json:"address"`
	Name     string            `json:"name"`
	Labels   map[string]string `json:"labels"`
	Cwd      string            `json:"cwd"`
	State    string            `json:"state"`
	Status   *Status           `json:"status"`
	Reported bool              `json:"reported"`
	Turn     int               `json:"turn"`
	ExitCode int               `json:"exit_code"`
	Reason   string            `json:"reason"`
}

// WaitResult is what hc wait reports: whether the wait ended, and the
// terminal status or exit code that ended it. Ended:false is a timeout
// check-in, not a state.
type WaitResult struct {
	Ended    bool   `json:"ended"`
	Reason   string `json:"reason"`
	Status   string `json:"status"`
	ExitCode int    `json:"exit_code"`
	Signal   *int   `json:"signal"`
	Turn     int    `json:"turn"`
	Message  string `json:"message"`
}

// SendResult is what hc send reports, including the wait result when --wait
// was passed.
type SendResult struct {
	Turn    int        `json:"turn"`
	Started bool       `json:"started"`
	Status  string     `json:"status"`
	Wait    WaitResult `json:"wait"`
}

// NewClient returns a Client backed by the hc binary. Tests pass a custom
// runner with canned answers.
func NewClient(runner ...CommandRunner) Client {
	var injected CommandRunner
	if len(runner) > 0 {
		injected = runner[0]
	}
	return Client{runner: injected}
}

func (c Client) runnerOrDefault() CommandRunner {
	if c.runner == nil {
		return execRunner{}
	}
	return c.runner
}

// RunTerminal starts a background terminal, optionally labeled with the run,
// and runs argv as its program. With no argv the machine's shell starts.
// extraLabels are appended after the run label as additional --label flags.
func (c Client) RunTerminal(ctx context.Context, name, cwd, runID string, argv []string, extraLabels ...string) (Terminal, error) {
	args := []string{
		"run", "--bg",
		"--name", name,
		"--cwd", cwd,
		"--label", "lassie-run=" + runID,
	}
	for _, label := range extraLabels {
		args = append(args, "--label", label)
	}
	if len(argv) > 0 {
		args = append(args, "--")
		args = append(args, argv...)
	}
	output, err := c.runnerOrDefault().Output(ctx, args...)
	if err != nil {
		return Terminal{}, fmt.Errorf("run terminal %q: %w", name, err)
	}
	terminal, err := decodeResult[Terminal](output)
	if err != nil {
		return Terminal{}, fmt.Errorf("parse run response: %w", err)
	}
	return terminal, nil
}

// Get returns one terminal's record. It is the readiness probe and recovery
// lookup.
func (c Client) Get(ctx context.Context, name string) (Terminal, error) {
	output, err := c.runnerOrDefault().Output(ctx, "get", name)
	if err != nil {
		return Terminal{}, fmt.Errorf("get terminal %q: %w", name, err)
	}
	terminal, err := decodeResult[Terminal](output)
	if err != nil {
		return Terminal{}, fmt.Errorf("parse get response: %w", err)
	}
	return terminal, nil
}

// Send submits text to a terminal without waiting for its turn. It never
// forces delivery past a blocked program: hc refuses that with an error.
func (c Client) Send(ctx context.Context, target, text string) (SendResult, error) {
	output, err := c.runnerOrDefault().Output(ctx, "send", target, text)
	if err != nil {
		return SendResult{}, fmt.Errorf("send to terminal %q: %w", target, err)
	}
	result, err := decodeResult[SendResult](output)
	if err != nil {
		return SendResult{}, fmt.Errorf("parse send response: %w", err)
	}
	return result, nil
}

// SendWait submits text and waits for the turn the send started. Timeout
// check-ins are ended:false, so the wait loops with hc wait until the turn
// actually ends or ctx is done.
func (c Client) SendWait(ctx context.Context, target, text string, timeout time.Duration) (WaitResult, error) {
	runner := c.runnerOrDefault()
	seconds := timeoutSeconds(timeout)

	output, err := runner.Output(ctx, "send", target, text, "--wait", "--timeout", seconds)
	if err != nil {
		return WaitResult{}, fmt.Errorf("send to terminal %q: %w", target, err)
	}
	result, err := decodeResult[SendResult](output)
	if err != nil {
		return WaitResult{}, fmt.Errorf("parse send response: %w", err)
	}
	wait := result.Wait
	for !wait.Ended {
		if err := ctx.Err(); err != nil {
			return WaitResult{}, err
		}
		output, err = runner.Output(ctx, "wait", target, "--timeout", seconds)
		if err != nil {
			return WaitResult{}, fmt.Errorf("wait on terminal %q: %w", target, err)
		}
		wait, err = decodeResult[WaitResult](output)
		if err != nil {
			return WaitResult{}, fmt.Errorf("parse wait response: %w", err)
		}
	}
	return wait, nil
}

// Wait waits once for a terminal to stop working or exit. A timeout check-in
// returns Ended:false; the caller decides whether to wait again.
func (c Client) Wait(ctx context.Context, target string, timeout time.Duration) (WaitResult, error) {
	output, err := c.runnerOrDefault().Output(ctx, "wait", target, "--timeout", timeoutSeconds(timeout))
	if err != nil {
		return WaitResult{}, fmt.Errorf("wait on terminal %q: %w", target, err)
	}
	result, err := decodeResult[WaitResult](output)
	if err != nil {
		return WaitResult{}, fmt.Errorf("parse wait response: %w", err)
	}
	return result, nil
}

// Read returns the terminal's screen plus a number of history lines as plain
// text.
func (c Client) Read(ctx context.Context, target string, lines int) (string, error) {
	output, err := c.runnerOrDefault().Output(ctx, "read", target, "--lines", strconv.Itoa(lines))
	if err != nil {
		return "", fmt.Errorf("read terminal %q: %w", target, err)
	}
	return output, nil
}

// CloseTerminal ends and removes a terminal, tolerating terminals that are
// already gone.
func (c Client) CloseTerminal(ctx context.Context, name string) error {
	runner := c.runnerOrDefault()
	if _, err := runner.Output(ctx, "kill", name); err != nil && !isNotFound(err) {
		return fmt.Errorf("kill terminal %q: %w", name, err)
	}
	if _, err := runner.Output(ctx, "rm", name); err != nil && !isNotFound(err) {
		return fmt.Errorf("remove terminal %q: %w", name, err)
	}
	return nil
}

func isNotFound(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not_found") || strings.Contains(msg, "not found")
}

func timeoutSeconds(timeout time.Duration) string {
	return strconv.Itoa(int(timeout / time.Second))
}

type hcError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
	Hint    string `json:"hint"`
}

func (e *hcError) Error() string {
	msg := e.Kind
	if e.Message != "" {
		msg += ": " + e.Message
	}
	if e.Hint != "" {
		msg += " (" + e.Hint + ")"
	}
	return msg
}

type envelope struct {
	ID     string          `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *hcError        `json:"error"`
}

func decodeResult[T any](raw string) (T, error) {
	var zero T
	var env envelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return zero, fmt.Errorf("decode hc response: %w", err)
	}
	if env.Error != nil {
		return zero, env.Error
	}
	payload := env.Result
	if len(payload) == 0 {
		payload = json.RawMessage(raw)
	}
	var result T
	if err := json.Unmarshal(payload, &result); err != nil {
		return zero, fmt.Errorf("decode hc result: %w", err)
	}
	return result, nil
}
