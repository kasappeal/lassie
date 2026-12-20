// Package orca drives coding agents through the Orca CLI. It owns only the
// Orca conversation: project repos, run worktrees, terminals, typed launch commands,
// messages, and terminal output. Orchestration of runs stays in the
// application layer.
package orca

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CommandRunner runs one Orca CLI command and returns its standard output.
// It is the test seam: tests provide canned answers instead of the real CLI.
type CommandRunner interface {
	Output(ctx context.Context, args ...string) (string, error)
}

type execRunner struct {
	lookPath func(name string) (string, error)
	once     sync.Once
	binary   string
	err      error
}

// cliError is a non-zero Orca CLI exit with its command line and failure
// detail kept separate so callers classify failures by the detail, never by
// flags in argv.
type cliError struct {
	args   []string
	detail string
}

func (e *cliError) Error() string {
	return fmt.Sprintf("orca %s: %s", strings.Join(e.args, " "), e.detail)
}

// failureDetail describes a failed Orca command. With --json, Orca prints its
// error as a JSON envelope on standard output and leaves standard error
// empty, so the envelope's code and message are used when stderr says nothing.
func failureDetail(stderr, stdout []byte) string {
	if detail := strings.TrimSpace(string(stderr)); detail != "" {
		return detail
	}
	var env struct {
		Error *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(stdout, &env) != nil || env.Error == nil {
		return strings.TrimSpace(string(stdout))
	}
	if env.Error.Message == "" || env.Error.Message == env.Error.Code {
		return env.Error.Code
	}
	return env.Error.Code + ": " + env.Error.Message
}

// command returns the Orca CLI command with a working directory the child can
// start in. A valid Lassie working directory is kept so relative paths behave
// as before; when it has been removed (for example, the worktree the service
// was started from), Orca's Node CLI fails at startup, so use a stable one.
func (r *execRunner) command(ctx context.Context, args ...string) (*exec.Cmd, error) {
	r.once.Do(func() {
		lookPath := r.lookPath
		if lookPath == nil {
			lookPath = exec.LookPath
		}
		r.binary, r.err = resolveBinary(lookPath)
	})
	if r.err != nil {
		return nil, r.err
	}
	cmd := exec.CommandContext(ctx, r.binary, args...)
	if cwd, err := os.Getwd(); err == nil {
		cmd.Dir = cwd
	} else if runtime.GOOS == "windows" && os.Getenv("SystemRoot") != "" {
		cmd.Dir = os.Getenv("SystemRoot")
	} else {
		cmd.Dir = string(os.PathSeparator)
	}
	return cmd, nil
}

// Output runs Orca through exec.CommandContext after resolving the binary
// once. Exiting commands include Orca's failure detail in the returned
// message because it describes the problem better than exit codes.
func (r *execRunner) Output(ctx context.Context, args ...string) (string, error) {
	cmd, err := r.command(ctx, args...)
	if err != nil {
		return "", err
	}
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", &cliError{args: args, detail: failureDetail(exitErr.Stderr, output)}
		}
		return "", fmt.Errorf("orca %s: %w", strings.Join(args, " "), err)
	}
	return string(bytes.TrimSpace(output)), nil
}

// resolveBinary finds Orca's CLI on PATH: on Linux only orca-ide, because
// "orca" there is GNOME's screen reader; elsewhere orca comes first and
// orca-ide is the fallback.
func resolveBinary(lookPath func(name string) (string, error)) (string, error) {
	names := []string{"orca", "orca-ide"}
	if runtime.GOOS == "linux" {
		names = []string{"orca-ide"}
	}
	for _, name := range names {
		if path, err := lookPath(name); err == nil && path != "" {
			return path, nil
		}
	}
	return "", fmt.Errorf("orca CLI not found: %s not on PATH", strings.Join(names, ", "))
}

type Client struct {
	runner CommandRunner
}

// Workspace is an Orca worktree or folder workspace and its repo id.
// Terminals address it through the path: selector, so no pane or tab ids are
// needed. AutoNamed reports that Orca still names it automatically (after its
// branch), so no display name was ever set.
type Workspace struct {
	ID        string
	RepoID    string
	AutoNamed bool
}

// NewClient returns a Client backed by the Orca binary. Tests pass a custom
// runner with canned answers.
func NewClient(runner ...CommandRunner) Client {
	if len(runner) > 0 && runner[0] != nil {
		return Client{runner: runner[0]}
	}
	return Client{runner: &execRunner{lookPath: exec.LookPath}}
}

func (c Client) runnerOrDefault() CommandRunner {
	if c.runner == nil {
		return &execRunner{lookPath: exec.LookPath}
	}
	return c.runner
}

// ShowWorkspace returns the Orca workspace at path: a worktree of a
// registered repo (an external one included) or a folder workspace. It fails
// when no registered repo knows the path.
func (c Client) ShowWorkspace(ctx context.Context, path string) (Workspace, error) {
	output, err := c.runnerOrDefault().Output(ctx, "worktree", "show", "--worktree", "path:"+path, "--json")
	if err != nil {
		return Workspace{}, err
	}
	data, err := decodeResult[workspaceData](output)
	if err != nil {
		return Workspace{}, fmt.Errorf("parse worktree show response: %w", err)
	}
	workspace := data.workspace()
	if workspace.ID == "" {
		return Workspace{}, fmt.Errorf("worktree show response has no workspace id")
	}
	return workspace, nil
}

// AddRepo registers the project at path as an Orca repo and returns its id.
// Orca answers with the existing repo when the path is already registered. A
// path that is not a Git repository is registered as a folder instead.
func (c Client) AddRepo(ctx context.Context, path string) (string, error) {
	runner := c.runnerOrDefault()
	output, err := runner.Output(ctx, "repo", "add", "--path", path, "--json")
	if err != nil {
		var folderErr error
		output, folderErr = runner.Output(ctx, "repo", "add", "--path", path, "--kind", "folder", "--json")
		if folderErr != nil {
			return "", fmt.Errorf("register repo %q: %w", path, err)
		}
	}
	data, err := decodeResult[workspaceData](output)
	if err != nil {
		return "", fmt.Errorf("parse repo add response: %w", err)
	}
	repoID := data.workspace().RepoID
	if repoID == "" {
		return "", fmt.Errorf("repo add response has no repo id")
	}
	return repoID, nil
}

// ShowExternalWorktrees makes Orca list the repo's worktrees that Orca did
// not create, so Lassie's run worktrees appear under their project.
func (c Client) ShowExternalWorktrees(ctx context.Context, repoID string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "repo", "set", "--repo", "id:"+repoID,
		"--external-worktree-visibility", "show", "--json"); err != nil {
		return fmt.Errorf("show external worktrees of repo %q: %w", repoID, err)
	}
	return nil
}

// SetWorkspaceName sets the display name of the Orca workspace at path.
func (c Client) SetWorkspaceName(ctx context.Context, path, name string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "worktree", "set",
		"--worktree", "path:"+path, "--display-name", name, "--json"); err != nil {
		return fmt.Errorf("name workspace %q: %w", path, err)
	}
	return nil
}

// CreateTerminal opens a terminal in the Orca workspace at worktreePath
// and returns its handle.
func (c Client) CreateTerminal(ctx context.Context, worktreePath, title string) (string, error) {
	output, err := c.runnerOrDefault().Output(ctx, "terminal", "create",
		"--worktree", "path:"+worktreePath, "--title", title, "--json")
	if err != nil {
		return "", fmt.Errorf("create terminal %q: %w", title, err)
	}
	result, err := decodeResult[terminalEnvelope](output)
	if err != nil {
		return "", fmt.Errorf("parse terminal create response: %w", err)
	}
	handle := result.payload().Handle
	if handle == "" {
		return "", fmt.Errorf("terminal create response has no handle")
	}
	return handle, nil
}

// SendTerminal types text into a terminal and presses Enter.
func (c Client) SendTerminal(ctx context.Context, handle, text string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "terminal", "send",
		"--terminal", handle, "--text", text, "--enter", "--json"); err != nil {
		return fmt.Errorf("send to terminal %q: %w", handle, err)
	}
	return nil
}

// WaitResult is Orca's terminal wait verdict. An unsatisfied wait is a chunk
// timeout, not an error; callers loop until their own deadline.
type WaitResult struct {
	Satisfied     bool
	Status        string
	TimedOut      bool
	BlockedReason string
}

// WaitIdle waits up to timeout for the terminal to reach tui-idle.
func (c Client) WaitIdle(ctx context.Context, handle string, timeout time.Duration) (WaitResult, error) {
	output, err := c.runnerOrDefault().Output(ctx, "terminal", "wait",
		"--terminal", handle, "--for", "tui-idle",
		"--timeout-ms", strconv.FormatInt(timeout.Milliseconds(), 10), "--json")
	if err != nil {
		if ctx.Err() != nil {
			return WaitResult{}, ctx.Err()
		}
		if isTimeoutError(err) {
			return WaitResult{Satisfied: false, TimedOut: true}, nil
		}
		return WaitResult{}, fmt.Errorf("wait for terminal %q: %w", handle, err)
	}
	result, err := decodeResult[waitEnvelope](output)
	if err != nil {
		return WaitResult{}, fmt.Errorf("parse terminal wait response: %w", err)
	}
	payload := result.payload()
	return WaitResult{
		Satisfied:     payload.Satisfied,
		Status:        payload.Status,
		TimedOut:      payload.TimedOut,
		BlockedReason: payload.BlockedReason,
	}, nil
}

// TerminalRead is one page of a terminal stream read.
type TerminalRead struct {
	Text         string
	Status       string
	NextCursor   string
	LatestCursor string
	Limited      bool
	Truncated    bool
	Source       string
}

func readResult(result terminalEnvelope) TerminalRead {
	payload := result.payload()
	return TerminalRead{
		Text:         strings.Join(payload.Tail, "\n"),
		Status:       payload.Status,
		NextCursor:   payload.NextCursor,
		LatestCursor: payload.LatestCursor,
		Limited:      payload.Limited,
		Truncated:    payload.Truncated,
		Source:       payload.Source,
	}
}

// ReadScreen reads the terminal's current rendered frame.
func (c Client) ReadScreen(ctx context.Context, handle string) (string, error) {
	output, err := c.runnerOrDefault().Output(ctx, "terminal", "read",
		"--terminal", handle, "--screen", "--json")
	if err != nil {
		return "", fmt.Errorf("read screen of terminal %q: %w", handle, err)
	}
	result, err := decodeResult[terminalEnvelope](output)
	if err != nil {
		return "", fmt.Errorf("parse terminal screen response: %w", err)
	}
	return readResult(result).Text, nil
}

// ReadStream reads the terminal's accumulated output. An empty cursor reads
// the current retained tail; a non-empty cursor reads only new output since
// that cursor.
func (c Client) ReadStream(ctx context.Context, handle, cursor string) (TerminalRead, error) {
	args := []string{"terminal", "read", "--terminal", handle}
	if cursor != "" {
		args = append(args, "--cursor", cursor)
	}
	args = append(args, "--json")
	output, err := c.runnerOrDefault().Output(ctx, args...)
	if err != nil {
		return TerminalRead{}, fmt.Errorf("read terminal %q: %w", handle, err)
	}
	result, err := decodeResult[terminalEnvelope](output)
	if err != nil {
		return TerminalRead{}, fmt.Errorf("parse terminal read response: %w", err)
	}
	return readResult(result), nil
}

// CloseTerminal closes one terminal by handle.
func (c Client) CloseTerminal(ctx context.Context, handle string) error {
	if handle == "" {
		return nil
	}
	if _, err := c.runnerOrDefault().Output(ctx, "terminal", "close",
		"--terminal", handle, "--json"); err != nil {
		return fmt.Errorf("close terminal %q: %w", handle, err)
	}
	return nil
}

// CloseWorktreeTerminals durably closes every terminal in the folder
// workspace at worktreePath.
func (c Client) CloseWorktreeTerminals(ctx context.Context, worktreePath string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "terminal", "close",
		"--worktree", "path:"+worktreePath, "--all", "--json"); err != nil {
		return fmt.Errorf("close terminals of %q: %w", worktreePath, err)
	}
	return nil
}

// SetPaneTitle sets a terminal's pane title.
func (c Client) SetPaneTitle(ctx context.Context, handle, title string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "terminal", "set-pane-title",
		"--terminal", handle, "--title", title, "--json"); err != nil {
		return fmt.Errorf("set pane title of terminal %q: %w", handle, err)
	}
	return nil
}

type envelope struct {
	OK     *bool           `json:"ok"`
	Result json.RawMessage `json:"result"`
}

func decodeResult[T any](raw string) (T, error) {
	var zero T
	var env envelope
	if err := json.Unmarshal([]byte(raw), &env); err != nil {
		return zero, err
	}
	if len(env.Result) > 0 && string(env.Result) != "null" {
		if err := json.Unmarshal(env.Result, &zero); err != nil {
			return zero, err
		}
		return zero, nil
	}
	if err := json.Unmarshal([]byte(raw), &zero); err != nil {
		return zero, err
	}
	return zero, nil
}

type idNode struct {
	ID string `json:"id"`
}

type workspaceNode struct {
	ID              string  `json:"id"`
	WorktreeID      string  `json:"worktreeId"`
	WorkspaceID     string  `json:"workspaceId"`
	RepoID          string  `json:"repoId"`
	Repo            *idNode `json:"repo"`
	Path            string  `json:"path"`
	DisplayNameMode string  `json:"displayNameMode"`
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

type workspaceData struct {
	Worktree  *workspaceNode `json:"worktree"`
	Workspace *workspaceNode `json:"workspace"`
	Repo      *idNode        `json:"repo"`
	workspaceNode
}

func (d workspaceData) workspace() Workspace {
	var id, repoID, nameMode string
	for _, node := range []*workspaceNode{d.Worktree, d.Workspace} {
		if node == nil {
			continue
		}
		nameMode = firstNonEmpty(nameMode, node.DisplayNameMode)
		id = firstNonEmpty(id, node.ID, node.WorktreeID, node.WorkspaceID)
		repoID = firstNonEmpty(repoID, node.RepoID)
		if node.Repo != nil {
			repoID = firstNonEmpty(repoID, node.Repo.ID)
		}
	}
	id = firstNonEmpty(id, d.workspaceNode.ID, d.workspaceNode.WorktreeID, d.workspaceNode.WorkspaceID)
	repoID = firstNonEmpty(repoID, d.workspaceNode.RepoID)
	if d.Repo != nil {
		repoID = firstNonEmpty(repoID, d.Repo.ID)
	}
	if d.workspaceNode.Repo != nil {
		repoID = firstNonEmpty(repoID, d.workspaceNode.Repo.ID)
	}
	if repoID == "" && strings.Contains(id, "::") {
		repoID = strings.SplitN(id, "::", 2)[0]
	}
	return Workspace{ID: id, RepoID: repoID, AutoNamed: nameMode == "automatic"}
}

type terminalPayload struct {
	Handle       string   `json:"handle"`
	Status       string   `json:"status"`
	Tail         []string `json:"tail"`
	NextCursor   string   `json:"nextCursor"`
	LatestCursor string   `json:"latestCursor"`
	Limited      bool     `json:"limited"`
	Truncated    bool     `json:"truncated"`
	Source       string   `json:"source"`
}

type terminalEnvelope struct {
	Terminal *terminalPayload `json:"terminal"`
	terminalPayload
}

func (r terminalEnvelope) payload() terminalPayload {
	if r.Terminal != nil && (r.Terminal.Handle != "" || r.Terminal.Tail != nil ||
		r.Terminal.Status != "" || r.Terminal.NextCursor != "" ||
		r.Terminal.LatestCursor != "" || r.Terminal.Source != "") {
		return *r.Terminal
	}
	return r.terminalPayload
}

type waitPayload struct {
	Condition     string `json:"condition"`
	Satisfied     bool   `json:"satisfied"`
	Status        string `json:"status"`
	BlockedReason string `json:"blockedReason"`
	TimedOut      bool   `json:"timedOut"`
}

type waitEnvelope struct {
	Wait *waitPayload `json:"wait"`
	waitPayload
}

func (r waitEnvelope) payload() waitPayload {
	if r.Wait != nil {
		return *r.Wait
	}
	return r.waitPayload
}

// isTimeoutError reports whether a failed wait failed because its chunk
// timeout elapsed. The argv always carries --timeout-ms, so only the CLI's
// failure detail is inspected, never the whole message.
func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	var cli *cliError
	if errors.As(err, &cli) {
		msg = cli.detail
	} else if strings.HasPrefix(msg, "orca ") {
		if idx := strings.Index(msg, ": "); idx >= 0 {
			msg = msg[idx+2:]
		}
	}
	msg = strings.ToLower(msg)
	return strings.Contains(msg, "timeout") || strings.Contains(msg, "timed out")
}

func isTerminalGone(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range []string{
		"terminal_not_found", "terminal not found", "no such terminal",
		"unknown terminal", "selector_not_found", "stale handle",
		"terminal has exited", "terminal exited", "missing terminal",
	} {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}
