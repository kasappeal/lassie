// Package t3 drives coding agents through the T3 Code CLI. It owns only the
// T3 conversation: threads, messages, states, and reads. Orchestration of runs
// stays in the application layer.
package t3

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
)

// CommandRunner runs one T3 CLI command and returns its standard output,
// standard error, and exit code. Non-zero exits are data, not errors, because
// `thread send --wait` uses exit codes 1 and 2 as outcomes. The error return
// is reserved for failures to start or execute the command.
type CommandRunner interface {
	Run(ctx context.Context, args ...string) (stdout, stderr string, exitCode int, err error)
}

// Client is the seam wrapping the `t3 thread` CLI. Tests inject a hand-written
// fake; all knowledge of T3's text formats and state spellings stays in this
// file.
type Client interface {
	// StartThread runs `t3 thread start <project> <msg> --provider ... --model
	// ... --option k=v ... --title ... --json` without --wait and returns the
	// new thread id.
	StartThread(ctx context.Context, req StartRequest) (threadID string, err error)
	// Send delivers a message without waiting. A busy thread queues it as its
	// next turn; a thread waiting on a question takes it as the answer.
	Send(ctx context.Context, threadID, message string) error
	// SendWait delivers a message and waits for the turn to end:
	// exit 0 -> TurnDone, 1 -> TurnFailed, 2 -> TurnBlocked.
	SendWait(ctx context.Context, threadID, message string) (TurnResult, error)
	// Show reads a thread's state and messages.
	Show(ctx context.Context, threadID string) (Thread, error)
}

// StartRequest is everything `thread start` needs.
type StartRequest struct {
	Project  string // the run directory (Lassie's worktree), never T3's --worktree
	Message  string
	Provider string
	Model    string
	Options  map[string]string // --option k=v, sorted for stable argv
	Title    string
}

// TurnState is the outcome of one waited turn.
type TurnState string

const (
	TurnDone    TurnState = "done"
	TurnFailed  TurnState = "failed"
	TurnBlocked TurnState = "blocked"
)

// TurnResult is a waited turn's outcome and any T3 detail that came with it.
type TurnResult struct {
	State  TurnState
	Detail string
}

// ThreadState is T3's thread state normalized to Lassie's vocabulary.
type ThreadState string

const (
	ThreadRunning    ThreadState = "running"
	ThreadIdle       ThreadState = "idle"
	ThreadNeedsInput ThreadState = "needs_input"
	ThreadFailed     ThreadState = "failed"
	ThreadStopped    ThreadState = "stopped"
	ThreadUnknown    ThreadState = "unknown"
)

// Message is one thread message with a normalized role ("user" or "assistant").
type Message struct {
	Role string
	Text string
}

// Thread is one T3 thread as `thread show --json` reports it.
type Thread struct {
	ID       string
	Title    string
	Project  string
	State    ThreadState
	Detail   string
	Messages []Message
}

// ErrThreadNotFound reports that a thread id does not exist in T3.
var ErrThreadNotFound = errors.New("t3 thread not found")

// serverUnreachableHint is the actionable hint attached when T3's server is
// not running or not answering.
const serverUnreachableHint = `t3 server is not reachable — start it with "t3 serve" or "t3 service install"`

// maxMessageArgBytes is the conservative ceiling for a message passed in
// argv. Longer messages are written to a file in the run directory and the
// thread is told to read it. Argv only: a message is never interpolated into
// a shell.
const maxMessageArgBytes = 100 * 1024

// cliError is a non-zero T3 CLI exit with its command line and failure detail
// kept separate so callers classify failures by the detail, never by flags in
// argv.
type cliError struct {
	args     []string
	detail   string
	exitCode int
}

func (e *cliError) Error() string {
	return fmt.Sprintf("t3 %s: %s", strings.Join(e.args, " "), e.detail)
}

// failureDetail describes a failed T3 command. Stderr wins when present; with
// --json T3 may print an error envelope on stdout instead.
func failureDetail(stderr, stdout string) string {
	if detail := strings.TrimSpace(stderr); detail != "" {
		return detail
	}
	trimmed := strings.TrimSpace(stdout)
	if trimmed == "" {
		return "command failed"
	}
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal([]byte(trimmed), &envelope) == nil && len(envelope.Error) > 0 {
		var text string
		if json.Unmarshal(envelope.Error, &text) == nil && text != "" {
			return text
		}
		var object struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(envelope.Error, &object) == nil {
			switch {
			case object.Message == "" || object.Message == object.Code:
				return object.Code
			case object.Code == "":
				return object.Message
			default:
				return object.Code + ": " + object.Message
			}
		}
	}
	return trimmed
}

func threadNotFound(detail string) bool {
	lower := strings.ToLower(detail)
	for _, marker := range []string{
		"thread_not_found", "thread not found", "no such thread",
		"unknown thread", "thread does not exist", "missing thread",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func serverUnreachable(detail string) bool {
	lower := strings.ToLower(detail)
	for _, marker := range []string{
		"connection refused", "econnrefused", "server is not running",
		"server not running", "unable to connect", "could not connect",
		"cannot connect", "failed to connect", "connection failed",
		"fetch failed", "econnreset", "no server",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func classifyFailure(args []string, stdout, stderr string, exitCode int) error {
	detail := failureDetail(stderr, stdout)
	if threadNotFound(detail) {
		return fmt.Errorf("%w: %s", ErrThreadNotFound, detail)
	}
	cliErr := &cliError{args: args, detail: detail, exitCode: exitCode}
	if serverUnreachable(detail) {
		return fmt.Errorf("%s: %w", serverUnreachableHint, cliErr)
	}
	return cliErr
}

type execRunner struct {
	lookPath func(name string) (string, error)
	once     sync.Once
	binary   string
	err      error
}

func (r *execRunner) resolve(lookPath func(name string) (string, error)) (string, error) {
	r.once.Do(func() {
		if lookPath == nil {
			lookPath = exec.LookPath
		}
		r.binary, r.err = lookPath("t3")
		if r.err == nil && r.binary == "" {
			r.err = errors.New("t3 CLI not found: t3 not on PATH")
		} else if r.err != nil {
			r.err = fmt.Errorf("t3 CLI not found: t3 not on PATH: %w", r.err)
		}
	})
	return r.binary, r.err
}

// Run executes t3 with argv only. Non-zero exit codes are returned as data
// with a nil error.
func (r *execRunner) Run(ctx context.Context, args ...string) (string, string, int, error) {
	binary, err := r.resolve(r.lookPath)
	if err != nil {
		return "", "", -1, err
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return stdout.String(), stderr.String(), exitErr.ExitCode(), nil
	}
	return stdout.String(), stderr.String(), -1, fmt.Errorf("t3 %s: %w", strings.Join(args, " "), err)
}

type client struct {
	runner CommandRunner
	mu     sync.Mutex
	dirs   map[string]string
}

// NewClient returns a Client backed by the t3 binary. Tests pass a custom
// runner with canned answers.
func NewClient(runner ...CommandRunner) Client {
	var injected CommandRunner
	if len(runner) > 0 && runner[0] != nil {
		injected = runner[0]
	}
	return &client{runner: injected, dirs: map[string]string{}}
}

func (c *client) runnerOrDefault() CommandRunner {
	if c.runner == nil {
		return &execRunner{}
	}
	return c.runner
}

func (c *client) rememberDir(threadID, dir string) {
	if threadID == "" || dir == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dirs == nil {
		c.dirs = map[string]string{}
	}
	c.dirs[threadID] = dir
}

func (c *client) knownDir(threadID string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dirs[threadID]
}

// prepareMessage keeps short messages in argv and writes long ones to a file
// in the run directory, replacing the message with an instruction to read it.
func (c *client) prepareMessage(ctx context.Context, threadID, project, message string) (string, error) {
	if len(message) <= maxMessageArgBytes {
		return message, nil
	}
	dir := project
	if dir == "" {
		dir = c.knownDir(threadID)
	}
	if dir == "" && threadID != "" {
		if thread, err := c.Show(ctx, threadID); err == nil {
			dir = thread.Project
		}
	}
	if dir == "" {
		return "", fmt.Errorf("message is too long to pass in argv and the run directory is unknown")
	}
	file, err := os.CreateTemp(dir, ".lassie-t3-message-*.md")
	if err != nil {
		return "", fmt.Errorf("write long message to run directory %q: %w", dir, err)
	}
	if _, err := file.WriteString(message); err != nil {
		file.Close()
		os.Remove(file.Name())
		return "", fmt.Errorf("write long message file: %w", err)
	}
	if err := file.Close(); err != nil {
		os.Remove(file.Name())
		return "", fmt.Errorf("close long message file: %w", err)
	}
	return fmt.Sprintf("The message is too long to pass on the command line. Read the full message from %s and follow it.", file.Name()), nil
}

// StartThread creates a thread and returns its id. The start message is sent
// with the call, so callers keep it short (the executor's bootstrap).
func (c *client) StartThread(ctx context.Context, req StartRequest) (string, error) {
	message, err := c.prepareMessage(ctx, "", req.Project, req.Message)
	if err != nil {
		return "", err
	}
	args := []string{"thread", "start", req.Project, message}
	if req.Provider != "" {
		args = append(args, "--provider", req.Provider)
	}
	if req.Model != "" {
		args = append(args, "--model", req.Model)
	}
	if len(req.Options) > 0 {
		keys := make([]string, 0, len(req.Options))
		for key := range req.Options {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			args = append(args, "--option", key+"="+req.Options[key])
		}
	}
	if req.Title != "" {
		args = append(args, "--title", req.Title)
	}
	args = append(args, "--json")
	stdout, stderr, exitCode, err := c.runnerOrDefault().Run(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("start t3 thread: %w", err)
	}
	if exitCode != 0 {
		return "", classifyFailure(args, stdout, stderr, exitCode)
	}
	threadID, err := parseThreadID(stdout)
	if err != nil {
		return "", fmt.Errorf("parse thread start response: %w", err)
	}
	c.rememberDir(threadID, req.Project)
	return threadID, nil
}

// Send delivers a message without waiting.
func (c *client) Send(ctx context.Context, threadID, message string) error {
	prepared, err := c.prepareMessage(ctx, threadID, "", message)
	if err != nil {
		return err
	}
	args := []string{"thread", "send", threadID, prepared}
	stdout, stderr, exitCode, err := c.runnerOrDefault().Run(ctx, args...)
	if err != nil {
		return fmt.Errorf("send to t3 thread %q: %w", threadID, err)
	}
	if exitCode != 0 {
		return classifyFailure(args, stdout, stderr, exitCode)
	}
	return nil
}

// SendWait delivers a message and maps the wait exit code to a TurnState.
func (c *client) SendWait(ctx context.Context, threadID, message string) (TurnResult, error) {
	prepared, err := c.prepareMessage(ctx, threadID, "", message)
	if err != nil {
		return TurnResult{}, err
	}
	args := []string{"thread", "send", threadID, prepared, "--wait", "--json"}
	stdout, stderr, exitCode, err := c.runnerOrDefault().Run(ctx, args...)
	if err != nil {
		return TurnResult{}, fmt.Errorf("send to t3 thread %q: %w", threadID, err)
	}
	switch exitCode {
	case 0:
		return TurnResult{State: TurnDone, Detail: turnDetail(stdout, stderr)}, nil
	case 1, 2:
		detail := failureDetail(stderr, stdout)
		if threadNotFound(detail) {
			return TurnResult{}, fmt.Errorf("%w: %s", ErrThreadNotFound, detail)
		}
		if serverUnreachable(detail) {
			return TurnResult{}, fmt.Errorf("%s: %w", serverUnreachableHint, &cliError{args: args, detail: detail, exitCode: exitCode})
		}
		state := TurnFailed
		if exitCode == 2 {
			state = TurnBlocked
		}
		return TurnResult{State: state, Detail: detail}, nil
	default:
		return TurnResult{}, classifyFailure(args, stdout, stderr, exitCode)
	}
}

// turnDetail extracts an optional detail string from a successful waited turn,
// tolerating any output shape.
func turnDetail(stdout, stderr string) string {
	if detail := strings.TrimSpace(stderr); detail != "" {
		return detail
	}
	var raw any
	if json.Unmarshal([]byte(strings.TrimSpace(stdout)), &raw) != nil {
		return strings.TrimSpace(stdout)
	}
	if object, ok := raw.(map[string]any); ok {
		for _, key := range []string{"detail", "message", "result"} {
			if value, ok := object[key].(string); ok && value != "" {
				return value
			}
		}
	}
	return ""
}

// Show reads one thread and normalizes its state and message roles.
func (c *client) Show(ctx context.Context, threadID string) (Thread, error) {
	args := []string{"thread", "show", threadID, "--json"}
	stdout, stderr, exitCode, err := c.runnerOrDefault().Run(ctx, args...)
	if err != nil {
		return Thread{}, fmt.Errorf("show t3 thread %q: %w", threadID, err)
	}
	if exitCode != 0 {
		return Thread{}, classifyFailure(args, stdout, stderr, exitCode)
	}
	thread, err := parseThread(stdout)
	if err != nil {
		return Thread{}, fmt.Errorf("parse thread show response: %w", err)
	}
	if thread.ID == "" {
		thread.ID = threadID
	}
	c.rememberDir(threadID, thread.Project)
	return thread, nil
}

// parseThreadID extracts a thread id from the tolerant `thread start` JSON
// output: a bare string, a direct object, or a thread/result/data wrapper.
func parseThreadID(output string) (string, error) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return "", errors.New("empty response")
	}
	var raw any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		// A plain-text id is tolerated too.
		if isSimpleID(trimmed) {
			return trimmed, nil
		}
		return "", err
	}
	if text, ok := raw.(string); ok {
		text = strings.TrimSpace(text)
		if text == "" {
			return "", errors.New("response has no thread id")
		}
		return text, nil
	}
	if id := findThreadID(raw, 0); id != "" {
		return id, nil
	}
	return "", errors.New("response has no thread id")
}

func isSimpleID(text string) bool {
	if text == "" || strings.ContainsAny(text, " \n\t{}[]\"") {
		return false
	}
	return true
}

func findThreadID(raw any, depth int) string {
	if depth > 5 {
		return ""
	}
	switch value := raw.(type) {
	case string:
		return strings.TrimSpace(value)
	case []any:
		for _, item := range value {
			if id := findThreadID(item, depth+1); id != "" {
				return id
			}
		}
	case map[string]any:
		for _, key := range []string{"threadId", "thread_id", "id"} {
			if text, ok := value[key].(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
		for _, key := range []string{"thread", "result", "data"} {
			if nested, ok := value[key]; ok {
				if id := findThreadID(nested, depth+1); id != "" {
					return id
				}
			}
		}
	}
	return ""
}

type messageWire struct {
	Role    string          `json:"role"`
	Author  string          `json:"author"`
	Text    string          `json:"text"`
	Content json.RawMessage `json:"content"`
}

type threadWire struct {
	ID          string          `json:"id"`
	ThreadID    string          `json:"threadId"`
	ThreadIDAlt string          `json:"thread_id"`
	Title       string          `json:"title"`
	Project     string          `json:"project"`
	ProjectPath string          `json:"projectPath"`
	Cwd         string          `json:"cwd"`
	State       string          `json:"state"`
	Status      string          `json:"status"`
	Detail      string          `json:"detail"`
	Failure     string          `json:"failure"`
	Error       json.RawMessage `json:"error"`
	Messages    []messageWire   `json:"messages"`
	Latest      []messageWire   `json:"latestMessages"`
}

func (w threadWire) id() string {
	for _, value := range []string{w.ID, w.ThreadID, w.ThreadIDAlt} {
		if value != "" {
			return value
		}
	}
	return ""
}

func (w threadWire) project() string {
	for _, value := range []string{w.Project, w.ProjectPath, w.Cwd} {
		if value != "" {
			return value
		}
	}
	return ""
}

func (w threadWire) state() string {
	for _, value := range []string{w.State, w.Status} {
		if value != "" {
			return value
		}
	}
	return ""
}

func (w threadWire) messages() []messageWire {
	if len(w.Messages) > 0 {
		return w.Messages
	}
	return w.Latest
}

// parseThread decodes `thread show --json` tolerantly: the thread may sit at
// the top level or under thread/result/data, and unknown fields are ignored.
func findThreadNode(raw any, depth int) any {
	if depth > 5 {
		return raw
	}
	object, ok := raw.(map[string]any)
	if !ok {
		if list, ok := raw.([]any); ok && len(list) > 0 {
			return findThreadNode(list[0], depth+1)
		}
		return raw
	}
	for _, key := range []string{"id", "threadId", "thread_id", "state", "status", "messages", "title"} {
		if _, ok := object[key]; ok {
			return object
		}
	}
	for _, key := range []string{"thread", "result", "data"} {
		if nested, ok := object[key]; ok {
			return findThreadNode(nested, depth+1)
		}
	}
	return object
}

func parseThread(output string) (Thread, error) {
	trimmed := strings.TrimSpace(output)
	if trimmed == "" {
		return Thread{}, errors.New("empty response")
	}
	var raw any
	if err := json.Unmarshal([]byte(trimmed), &raw); err != nil {
		return Thread{}, err
	}
	node := findThreadNode(raw, 0)
	encoded, err := json.Marshal(node)
	if err != nil {
		return Thread{}, err
	}
	var wire threadWire
	if err := json.Unmarshal(encoded, &wire); err != nil {
		return Thread{}, err
	}
	messages := make([]Message, 0, len(wire.messages()))
	for _, item := range wire.messages() {
		messages = append(messages, Message{
			Role: normalizeRole(item.Role, item.Author),
			Text: messageText(item.Text, item.Content),
		})
	}
	return Thread{
		ID:       wire.id(),
		Title:    wire.Title,
		Project:  wire.project(),
		State:    normalizeState(wire.state()),
		Detail:   firstNonEmpty(wire.Detail, wire.Failure, rawString(wire.Error)),
		Messages: messages,
	}, nil
}

// normalizeState is the one place T3's state spellings become Lassie's
// vocabulary. It is a guess until checked against a real T3 CLI.
func normalizeState(text string) ThreadState {
	normalized := strings.ToLower(strings.TrimSpace(text))
	normalized = strings.NewReplacer("-", "_", " ", "_").Replace(normalized)
	switch normalized {
	case "running", "busy", "in_progress", "active", "working", "turn_running":
		return ThreadRunning
	case "idle", "ready", "done", "completed", "turn_done":
		return ThreadIdle
	case "needs_input", "needsinput", "needs_input_required", "waiting_for_input",
		"input_required", "awaiting_input", "blocked", "question", "waiting_for_answer":
		return ThreadNeedsInput
	case "failed", "error", "errored", "crashed":
		return ThreadFailed
	case "stopped", "cancelled", "canceled", "aborted", "interrupted":
		return ThreadStopped
	default:
		return ThreadUnknown
	}
}

func rawString(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var object struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &object) == nil {
		if object.Message != "" && object.Message != object.Code {
			if object.Code != "" {
				return object.Code + ": " + object.Message
			}
			return object.Message
		}
		return firstNonEmpty(object.Code, object.Message)
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func normalizeRole(role, author string) string {
	value := strings.ToLower(strings.TrimSpace(role))
	if value == "" {
		value = strings.ToLower(strings.TrimSpace(author))
	}
	switch value {
	case "assistant", "agent", "bot", "ai", "model":
		return "assistant"
	case "user", "human":
		return "user"
	default:
		return value
	}
}

func messageText(text string, content json.RawMessage) string {
	if strings.TrimSpace(text) != "" {
		return text
	}
	if len(content) == 0 {
		return ""
	}
	var plain string
	if json.Unmarshal(content, &plain) == nil {
		return plain
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) == nil {
		var parts []string
		for _, block := range blocks {
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	var object struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &object) == nil {
		return object.Text
	}
	return strings.TrimSpace(string(content))
}
