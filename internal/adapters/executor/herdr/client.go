// Package herdr drives coding agents through the Herdr CLI. It owns only the
// Herdr conversation: find-or-create workspaces, tabs, agent sessions, and
// prompts. Orchestration of runs stays in the application layer.
package herdr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kasappeal/lassie/internal/app"
)

// CommandRunner runs one Herdr CLI command and returns its standard output.
// It is the test seam: tests provide canned answers instead of the real CLI.
type CommandRunner interface {
	Output(ctx context.Context, args ...string) (string, error)
}

type execRunner struct{}

// Output runs Herdr through exec.CommandContext. Exiting commands carry
// Herdr's standard error in a CLIError, because it describes the problem
// better than exit codes and carries a machine-readable error code.
func (execRunner) Output(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "herdr", args...)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", &CLIError{
				CommandLine: strings.Join(args, " "),
				Stderr:      string(bytes.TrimSpace(exitErr.Stderr)),
			}
		}
		return "", fmt.Errorf("herdr %s: %w", strings.Join(args, " "), err)
	}
	return string(bytes.TrimSpace(output)), nil
}

// CLIError is one failed Herdr CLI command: the command line and the standard
// error Herdr printed. Herdr reports server errors as a JSON envelope there,
// so failures can be classified without string matching on the message.
type CLIError struct {
	CommandLine string
	Stderr      string
}

func (e *CLIError) Error() string {
	return fmt.Sprintf("herdr %s: %s", e.CommandLine, e.Stderr)
}

// Code returns Herdr's machine-readable error code, e.g. "agent_not_found"
// when the target of an agent command no longer exists.
func (e *CLIError) Code() string {
	var parsed struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(e.Stderr), &parsed); err != nil {
		return ""
	}
	return parsed.Error.Code
}

// agentGone reports whether a failed CLI command failed because its agent
// target no longer exists: Herdr clears an agent's name when the agent
// exits, is released, or is replaced.
func agentGone(err error) bool {
	var cliErr *CLIError
	if !errors.As(err, &cliErr) {
		return false
	}
	return cliErr.Code() == "agent_not_found"
}

type Client struct {
	runner CommandRunner
}

// Workspace is a Herdr workspace and the pane and tab it was born with: the
// first tab's pane, the natural home for long-lived sessions like the
// coordinator. RootTab is set when Lassie created or opened the workspace;
// a workspace found by label carries no tab, because its first tab may have
// been closed.
type Workspace struct {
	ID       string
	RootPane string
	RootTab  string
}

// NewClient returns a Client backed by the Herdr binary. Tests pass a custom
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

// FindOrCreateWorkspace returns the workspace with the wanted label and
// whether it had to be created. A workspace found by label is reused as is;
// its root pane is looked up from the live tabs, because the tab it was born
// with may have been closed.
func (c Client) FindOrCreateWorkspace(ctx context.Context, label, cwd string) (Workspace, bool, error) {
	runner := c.runnerOrDefault()

	id, err := c.findWorkspace(ctx, runner, label)
	if err != nil {
		return Workspace{}, false, err
	}
	if id == "" {
		workspace, err := c.createWorkspace(ctx, runner, label, cwd)
		return workspace, true, err
	}
	rootPane, err := c.rootPane(ctx, runner, id)
	if err != nil {
		return Workspace{}, false, err
	}
	return Workspace{ID: id, RootPane: rootPane}, false, nil
}

// CreateWorkspace always creates a workspace rooted at cwd; callers that must
// not duplicate one detect it first.
func (c Client) CreateWorkspace(ctx context.Context, label, cwd string) (Workspace, error) {
	return c.createWorkspace(ctx, c.runnerOrDefault(), label, cwd)
}

func (c Client) findWorkspace(ctx context.Context, runner CommandRunner, label string) (string, error) {
	output, err := runner.Output(ctx, "workspace", "list")
	if err != nil {
		return "", err
	}
	workspaces, err := decodeJSON[workspaceListResult](output)
	if err != nil {
		return "", fmt.Errorf("parse workspace list: %w", err)
	}
	for _, workspace := range workspaces.Workspaces {
		if workspace.Label == label {
			return workspace.WorkspaceID, nil
		}
	}
	return "", nil
}

// rootPane finds the pane of the workspace's first tab, or returns an empty
// string if the first tab is no longer open. Tab identifiers are not
// positional (Herdr assigns them freely); the first tab is the one numbered 1,
// and a closed first tab is not replaced by a later one.
func (c Client) rootPane(ctx context.Context, runner CommandRunner, workspaceID string) (string, error) {
	output, err := runner.Output(ctx, "tab", "list", "--workspace", workspaceID)
	if err != nil {
		return "", fmt.Errorf("list tabs of workspace %q: %w", workspaceID, err)
	}
	tabs, err := decodeJSON[tabListResult](output)
	if err != nil {
		return "", fmt.Errorf("parse tab list: %w", err)
	}
	firstTab := ""
	for _, tab := range tabs.Tabs {
		if tab.TabID != "" && tab.Number == 1 {
			firstTab = tab.TabID
			break
		}
	}
	if firstTab == "" {
		return "", nil
	}

	output, err = runner.Output(ctx, "pane", "list", "--workspace", workspaceID)
	if err != nil {
		return "", fmt.Errorf("list panes of workspace %q: %w", workspaceID, err)
	}
	panes, err := decodeJSON[paneListResult](output)
	if err != nil {
		return "", fmt.Errorf("parse pane list: %w", err)
	}
	for _, pane := range panes.Panes {
		if pane.TabID == firstTab {
			return pane.PaneID, nil
		}
	}
	return "", nil
}

// PaneAvailable reports whether the pane hosts no live agent, so a shell
// pane can take a new session.
func (c Client) PaneAvailable(ctx context.Context, paneID string) bool {
	runner := c.runnerOrDefault()
	output, err := runner.Output(ctx, "agent", "get", paneID)
	if err != nil {
		return true // agent_not_found and friends mean: no live agent here
	}
	_, err = decodeJSON[agentStatusResult](output)
	return err != nil
}

func (c Client) createWorkspace(ctx context.Context, runner CommandRunner, label, cwd string) (Workspace, error) {
	output, err := runner.Output(ctx, "workspace", "create", "--label", label, "--cwd", cwd)
	if err != nil {
		return Workspace{}, fmt.Errorf("create workspace %q: %w", label, err)
	}
	result, err := decodeJSON[workspaceResult](output)
	if err != nil {
		return Workspace{}, fmt.Errorf("parse workspace create response: %w", err)
	}
	if result.Workspace.WorkspaceID == "" {
		return Workspace{}, fmt.Errorf("workspace create response has no workspace id")
	}
	return Workspace{
		ID:       result.Workspace.WorkspaceID,
		RootPane: result.RootPane.PaneID,
		RootTab:  result.Tab.TabID,
	}, nil
}

// WorktreeSource returns the workspace that owns the checkout at cwd, or an
// empty id when no workspace has it open. Herdr resolves the source from the
// repository itself, so a renamed project workspace is still found.
func (c Client) WorktreeSource(ctx context.Context, cwd string) (string, error) {
	output, err := c.runnerOrDefault().Output(ctx, "worktree", "list", "--cwd", cwd)
	if err != nil {
		return "", fmt.Errorf("list worktrees of %q: %w", cwd, err)
	}
	result, err := decodeJSON[worktreeListResult](output)
	if err != nil {
		return "", fmt.Errorf("parse worktree list: %w", err)
	}
	return result.Source.SourceWorkspaceID, nil
}

// OpenWorktree opens an existing Git worktree as a workspace nested under
// source, the tree Herdr renders under the project workspace. alreadyOpen
// reports a rerun or a restart that found the worktree already open.
func (c Client) OpenWorktree(ctx context.Context, sourceID, worktreePath, label string) (Workspace, bool, error) {
	output, err := c.runnerOrDefault().Output(ctx, "worktree", "open",
		"--workspace", sourceID, "--path", worktreePath, "--label", label, "--no-focus")
	if err != nil {
		return Workspace{}, false, fmt.Errorf("open worktree %q: %w", worktreePath, err)
	}
	result, err := decodeJSON[worktreeOpenResult](output)
	if err != nil {
		return Workspace{}, false, fmt.Errorf("parse worktree open response: %w", err)
	}
	if result.Workspace.WorkspaceID == "" {
		return Workspace{}, false, fmt.Errorf("worktree open response has no workspace id")
	}
	rootTab := result.Tab.TabID
	if rootTab == "" {
		rootTab = result.RootPane.TabID
	}
	return Workspace{
		ID:       result.Workspace.WorkspaceID,
		RootPane: result.RootPane.PaneID,
		RootTab:  rootTab,
	}, result.AlreadyOpen, nil
}

// RenameWorkspace changes a workspace's display label. Naming is cosmetic:
// Lassie's state never depends on it.
func (c Client) RenameWorkspace(ctx context.Context, workspaceID, label string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "workspace", "rename", workspaceID, label); err != nil {
		return fmt.Errorf("rename workspace %q: %w", workspaceID, err)
	}
	return nil
}

// CloseWorkspace closes a Herdr workspace by ID, tolerating workspaces that
// have already been closed or do not exist.
func (c Client) CloseWorkspace(ctx context.Context, workspaceID string) error {
	if workspaceID == "" {
		return nil
	}
	if _, err := c.runnerOrDefault().Output(ctx, "workspace", "close", workspaceID); err != nil {
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "not found") || strings.Contains(msg, "workspace_not_found") {
			return nil
		}
		return fmt.Errorf("close workspace %q: %w", workspaceID, err)
	}
	return nil
}

// RenameTab changes a tab's display label.
func (c Client) RenameTab(ctx context.Context, tabID, label string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "tab", "rename", tabID, label); err != nil {
		return fmt.Errorf("rename tab %q: %w", tabID, err)
	}
	return nil
}

// ClosePane closes a pane (and its enclosing tab when it is the only pane).
func (c Client) ClosePane(ctx context.Context, paneID string) error {
	if _, err := c.runnerOrDefault().Output(ctx, "pane", "close", paneID); err != nil {
		return fmt.Errorf("close pane %q: %w", paneID, err)
	}
	return nil
}

// CloseTab closes a tab by ID.
func (c Client) CloseTab(ctx context.Context, tabID string) error {
	if tabID == "" {
		return nil
	}
	if _, err := c.runnerOrDefault().Output(ctx, "tab", "close", tabID); err != nil {
		return fmt.Errorf("close tab %q: %w", tabID, err)
	}
	return nil
}

// CreateTab opens a tab inside the workspace and returns its pane id. The tab
// starts at a plain shell prompt, ready for an agent to be installed.
func (c Client) CreateTab(ctx context.Context, workspaceID, cwd, label string, env map[string]string) (string, error) {
	runner := c.runnerOrDefault()

	args := []string{"tab", "create", "--workspace", workspaceID, "--cwd", cwd, "--label", label, "--no-focus"}
	keys := make([]string, 0, len(env))
	for key := range env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		args = append(args, "--env", key+"="+env[key])
	}

	output, err := runner.Output(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("create tab: %w", err)
	}
	result, err := decodeJSON[tabCreateResult](output)
	if err != nil {
		return "", fmt.Errorf("parse tab create response: %w", err)
	}
	if result.RootPane.PaneID == "" {
		return "", fmt.Errorf("tab create response has no pane id")
	}
	return result.RootPane.PaneID, nil
}

// StartAgent installs an agent of the given harness kind into a pane that
// sits at its shell prompt. launchArgs, when present, are passed through
// `--` unchanged to the agent executable — the harness adapter owns their
// translation.
func (c Client) StartAgent(ctx context.Context, name, paneID, harness string, launchArgs []string) error {
	runner := c.runnerOrDefault()

	args := []string{"agent", "start", name, "--kind", harness, "--pane", paneID}
	if len(launchArgs) > 0 {
		args = append(args, "--")
		args = append(args, launchArgs...)
	}
	if _, err := runner.Output(ctx, args...); err != nil {
		return fmt.Errorf("start agent %q: %w", name, err)
	}
	return nil
}

// StartAgentThrough launches the harness in a pane through a step script
// instead of `herdr agent start`, which can only type the bare harness name
// (the pane's shell resolves it through its own PATH and would skip the
// script). The harness kind is also its executable name. The wrapped command
// is typed into the pane, Herdr detects the agent on its own, and the agent
// gets its name once it is ready for input.
func (c Client) StartAgentThrough(ctx context.Context, name, paneID, script, harness string, launchArgs []string, timeout time.Duration) error {
	runner := c.runnerOrDefault()

	executable := harness
	if path, err := exec.LookPath(harness); err == nil {
		executable = path
	}
	words := append([]string{script, executable}, launchArgs...)
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = shellQuote(word)
	}
	if _, err := runner.Output(ctx, "pane", "run", paneID, strings.Join(quoted, " ")); err != nil {
		return fmt.Errorf("launch agent %q through %q: %w", name, script, err)
	}

	deadline := time.Now().Add(timeout)
	for {
		if output, err := runner.Output(ctx, "agent", "get", paneID); err == nil {
			if result, err := decodeJSON[agentStatusResult](output); err == nil && result.state() == "idle" {
				break
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("agent %q did not become ready through %q within %s", name, script, timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(agentReadyPollInterval):
		}
	}

	if _, err := runner.Output(ctx, "agent", "rename", paneID, name); err != nil {
		return fmt.Errorf("name agent %q: %w", name, err)
	}
	return nil
}

// agentReadyPollInterval is how often StartAgentThrough checks for the agent.
const agentReadyPollInterval = 500 * time.Millisecond

// Prompt submits a prompt and waits until the agent reaches one of the
// requested states, returning the state Herdr reported.
func (c Client) Prompt(ctx context.Context, target, text string, until ...string) (string, error) {
	runner := c.runnerOrDefault()

	args := []string{"agent", "prompt", target, text, "--wait"}
	for _, state := range until {
		args = append(args, "--until", state)
	}

	output, err := runner.Output(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("prompt agent %q: %w", target, err)
	}
	result, err := decodeJSON[agentStatusResult](output)
	if err != nil {
		return "", fmt.Errorf("parse prompt response: %w", err)
	}
	if result.state() == "" {
		return "", fmt.Errorf("prompt response has no agent status")
	}
	return result.state(), nil
}

// Submit delivers a message to an agent without waiting for the agent to
// process it. Message delivery is submission, never a blocking conversation.
func (c Client) Submit(ctx context.Context, target, text string) error {
	runner := c.runnerOrDefault()

	output, err := runner.Output(ctx, "agent", "prompt", target, text)
	if err != nil {
		if agentGone(err) {
			return fmt.Errorf("submit message to agent %q: %w", target, app.ErrAgentSessionGone)
		}
		return fmt.Errorf("submit message to agent %q: %w", target, err)
	}
	if _, err := decodeJSON[agentStatusResult](output); err != nil {
		return fmt.Errorf("parse submit response: %w", err)
	}
	return nil
}

// RunPaneCommand submits a shell command to a pane's shell. The pane must be
// at a shell prompt; the command is visible in the terminal as it runs.
func (c Client) RunPaneCommand(ctx context.Context, paneID, command string) error {
	runner := c.runnerOrDefault()

	if _, err := runner.Output(ctx, "pane", "run", paneID, command); err != nil {
		return fmt.Errorf("run command in pane %q: %w", paneID, err)
	}
	return nil
}

// PaneExit waits until the pane's output carries the exit-code sentinel and
// returns the command's exit code plus the visible output so far. The
// sentinel is appended by the caller to the submitted command, so a fresh
// pane can never pre-match.
func (c Client) PaneExit(ctx context.Context, paneID string, timeout time.Duration) (int, string, error) {
	runner := c.runnerOrDefault()

	output, err := runner.Output(ctx, "pane", "wait-output", paneID,
		"--regex", `LASSIE-EXIT:(\d+)`, "--timeout", fmt.Sprint(timeout.Milliseconds()))
	if err != nil {
		return 0, "", fmt.Errorf("wait for command exit in pane %q: %w", paneID, err)
	}
	result, err := decodeJSON[paneWaitResult](output)
	if err != nil {
		return 0, "", fmt.Errorf("parse pane wait response: %w", err)
	}
	var exitCode int
	if _, err := fmt.Sscanf(result.MatchedLine, "LASSIE-EXIT:%d", &exitCode); err != nil {
		return 0, "", fmt.Errorf("parse exit sentinel %q: %w", result.MatchedLine, err)
	}
	return exitCode, result.Read.Text, nil
}

// Wait waits for the agent to reach one of the requested states without
// submitting anything. Restarted runs re-observe their existing session this
// way; prompts are never resent.
func (c Client) Wait(ctx context.Context, target string, until ...string) (string, error) {
	runner := c.runnerOrDefault()

	args := []string{"agent", "wait", target}
	for _, state := range until {
		args = append(args, "--until", state)
	}

	output, err := runner.Output(ctx, args...)
	if err != nil {
		return "", fmt.Errorf("wait agent %q: %w", target, err)
	}
	result, err := decodeJSON[agentStatusResult](output)
	if err != nil {
		return "", fmt.Errorf("parse wait response: %w", err)
	}
	if result.state() == "" {
		return "", fmt.Errorf("wait response has no agent status")
	}
	return result.state(), nil
}

// Read returns the last lines of an agent's terminal, unwrapped, as text.
func (c Client) Read(ctx context.Context, target string, lines int) (string, error) {
	output, err := c.runnerOrDefault().Output(ctx, "agent", "read", target,
		"--source", "recent-unwrapped", "--lines", strconv.Itoa(lines))
	if err != nil {
		return "", fmt.Errorf("read agent %q: %w", target, err)
	}
	return output, nil
}

// Attach returns the command that connects the user's terminal to the agent.
func Attach(name string) []string {
	return []string{"herdr", "agent", "attach", name}
}

type envelope[T any] struct {
	ID     string `json:"id"`
	Result T      `json:"result"`
}

type workspaceListResult struct {
	Workspaces []workspace `json:"workspaces"`
}

type workspace struct {
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
}

type workspaceResult struct {
	Workspace workspace `json:"workspace"`
	RootPane  struct {
		PaneID string `json:"pane_id"`
		TabID  string `json:"tab_id"`
	} `json:"root_pane"`
	Tab struct {
		TabID string `json:"tab_id"`
	} `json:"tab"`
}

type tabListResult struct {
	Tabs []tab `json:"tabs"`
}

type tab struct {
	TabID  string `json:"tab_id"`
	Number int    `json:"number"`
}

type worktreeListResult struct {
	Source struct {
		SourceWorkspaceID string `json:"source_workspace_id"`
	} `json:"source"`
}

type worktreeOpenResult struct {
	AlreadyOpen bool      `json:"already_open"`
	Workspace   workspace `json:"workspace"`
	RootPane    struct {
		PaneID string `json:"pane_id"`
		TabID  string `json:"tab_id"`
	} `json:"root_pane"`
	Tab struct {
		TabID string `json:"tab_id"`
	} `json:"tab"`
}

type paneListResult struct {
	Panes []pane `json:"panes"`
}

type pane struct {
	PaneID string `json:"pane_id"`
	TabID  string `json:"tab_id"`
}

type paneWaitResult struct {
	MatchedLine string `json:"matched_line"`
	Read        struct {
		Text string `json:"text"`
	} `json:"read"`
}

type tabCreateResult struct {
	RootPane struct {
		PaneID string `json:"pane_id"`
	} `json:"root_pane"`
}

// agentStatusResult matches Herdr's agent info responses, where the state
// lives under result.agent.agent_status.
type agentStatusResult struct {
	Agent struct {
		AgentStatus string `json:"agent_status"`
	} `json:"agent"`
	Status string `json:"status"` // tolerated for forward compatibility
}

func (r agentStatusResult) state() string {
	if r.Agent.AgentStatus != "" {
		return r.Agent.AgentStatus
	}
	return r.Status
}

func decodeJSON[T any](raw string) (T, error) {
	var envelope envelope[T]
	if err := json.Unmarshal([]byte(raw), &envelope); err != nil {
		return envelope.Result, fmt.Errorf("decode Herdr response: %w", err)
	}
	return envelope.Result, nil
}
