// Package git reads committed state from Git repositories and manages
// Collie-owned worktrees for task runs.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

var (
	// ErrWorktreeExists reports that a run worktree already occupies its
	// target path.
	ErrWorktreeExists = errors.New("worktree already exists")

	// ErrWorktreeInvalid reports that a path that should hold a run worktree
	// does not contain a valid Collie worktree.
	ErrWorktreeInvalid = errors.New("not a collie worktree")

	// ErrWorktreeNotFound reports that no run worktree exists at its
	// expected path.
	ErrWorktreeNotFound = errors.New("worktree not found")
)

// The run ID becomes both a Git branch name and a directory name, so it must
// use characters that are safe in both. It also rules out path traversal.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// CommandRunner runs one Git command and returns its trimmed standard output.
// It is the test seam: tests can provide a runner with canned answers instead
// of the real Git binary.
type CommandRunner interface {
	Output(ctx context.Context, dir string, args ...string) (string, error)
}

type execRunner struct{}

// Output runs Git through exec.CommandContext. For exiting Git commands the
// error text includes Git's standard error, because Git's messages describe
// the problem better than exit codes.
func (execRunner) Output(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), bytes.TrimSpace(exitErr.Stderr))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return string(bytes.TrimSpace(output)), nil
}

type Client struct {
	runner CommandRunner
}

// NewClient returns a Client backed by the Git binary. Tests pass a
// custom runner to provide canned Git answers.
func NewClient(runner ...CommandRunner) Client {
	var injected CommandRunner
	if len(runner) > 0 {
		injected = runner[0]
	}
	return Client{runner: injected}
}

var _ app.Git = NewClient()

func (c Client) runnerOrDefault() CommandRunner {
	if c.runner == nil {
		return execRunner{}
	}
	return c.runner
}

// Inspect reads the committed state of a project repository. Uncommitted
// changes are invisible by definition: only HEAD and the branch name are
// recorded.
func (c Client) Inspect(ctx context.Context, projectPath string) (domain.GitInfo, error) {
	runner := c.runnerOrDefault()

	entry, err := os.Stat(projectPath)
	if err != nil {
		return domain.GitInfo{}, fmt.Errorf("project path %q: %w", projectPath, err)
	}
	if !entry.IsDir() {
		return domain.GitInfo{}, fmt.Errorf("project path %q: %w", projectPath, app.ErrNotAGitRepository)
	}

	inside, err := runner.Output(ctx, projectPath, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return domain.GitInfo{}, fmt.Errorf("project path %q: %w", projectPath, app.ErrNotAGitRepository)
		}
		return domain.GitInfo{}, err
	}
	if inside != "true" {
		return domain.GitInfo{}, fmt.Errorf("project path %q: %w (bare repository)", projectPath, app.ErrNotAGitRepository)
	}

	root, err := runner.Output(ctx, projectPath, "rev-parse", "--show-toplevel")
	if err != nil {
		return domain.GitInfo{}, err
	}
	if resolvePath(projectPath) != resolvePath(root) {
		return domain.GitInfo{}, fmt.Errorf(
			"project path %q is not the repository root; the repository root is %q",
			projectPath, root,
		)
	}

	commitSHA, err := runner.Output(ctx, projectPath, "rev-parse", "HEAD")
	if err != nil {
		return domain.GitInfo{}, err
	}
	if commitSHA == "" {
		return domain.GitInfo{}, fmt.Errorf("repository %q has no commit at HEAD", projectPath)
	}

	branch, err := runner.Output(ctx, projectPath, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return domain.GitInfo{}, err
	}

	info := domain.GitInfo{
		CommitSHA: commitSHA,
		Branch:    branch,
	}
	if branch == "HEAD" {
		info.Branch = ""
		info.Detached = true
	}
	return info, nil
}

// GetWorktree returns the existing Collie worktree of a run. The worktree path
// is derived from worktreesDir and the run ID, the same derivation used when
// creating it, so a restart reattaches without persisted worktree paths.
// GetWorktree modifies nothing; recovery decisions belong to callers.
func (c Client) GetWorktree(ctx context.Context, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	runner := c.runnerOrDefault()

	if err := checkRunID(runID); err != nil {
		return domain.WorktreeInfo{}, err
	}
	path := filepath.Join(worktreesDir, runID)

	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.WorktreeInfo{}, fmt.Errorf("%s: %w", path, ErrWorktreeNotFound)
		}
		return domain.WorktreeInfo{}, fmt.Errorf("check worktree path: %w", err)
	}

	branch, err := runner.Output(ctx, path, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return domain.WorktreeInfo{}, fmt.Errorf("%s: %w", path, ErrWorktreeInvalid)
		}
		return domain.WorktreeInfo{}, err
	}

	expected := "collie/" + runID
	if branch != expected {
		return domain.WorktreeInfo{}, fmt.Errorf("%s: %w: its branch is %q, want %q", path, ErrWorktreeInvalid, branch, expected)
	}

	commitSHA, err := runner.Output(ctx, path, "rev-parse", "HEAD")
	if err != nil {
		return domain.WorktreeInfo{}, err
	}
	if commitSHA == "" {
		return domain.WorktreeInfo{}, fmt.Errorf("%s: %w: no commit at HEAD", path, ErrWorktreeInvalid)
	}
	return domain.WorktreeInfo{Path: path, Branch: branch, CommitSHA: commitSHA}, nil
}

// CreateWorktree creates the branch collie/<runID> at baseCommit and checks it
// out into a new worktree under worktreesDir. If the branch survived an
// interrupted earlier attempt, it is deleted and creation is retried once.
// CreateWorktree never modifies an existing worktree directory.
func (c Client) CreateWorktree(ctx context.Context, projectPath, baseCommit, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	runner := c.runnerOrDefault()

	if err := checkRunID(runID); err != nil {
		return domain.WorktreeInfo{}, err
	}
	if err := checkBaseCommit(baseCommit); err != nil {
		return domain.WorktreeInfo{}, err
	}

	path := filepath.Join(worktreesDir, runID)
	branch := "collie/" + runID

	if err := os.MkdirAll(worktreesDir, 0o755); err != nil {
		return domain.WorktreeInfo{}, fmt.Errorf("create worktrees directory: %w", err)
	}
	if _, err := os.Stat(path); err == nil {
		return domain.WorktreeInfo{}, fmt.Errorf("%s: %w", path, ErrWorktreeExists)
	} else if !errors.Is(err, os.ErrNotExist) {
		return domain.WorktreeInfo{}, fmt.Errorf("check worktree path: %w", err)
	}

	if _, err := runner.Output(ctx, projectPath, "worktree", "add", "-b", branch, path, baseCommit); err != nil {
		if !strings.Contains(err.Error(), "already exists") {
			return domain.WorktreeInfo{}, err
		}

		// The branch references only worktrees we create, so a branch without
		// a worktree is a leftover from an interrupted attempt. branch -D
		// refuses to delete a branch that is checked out elsewhere.
		if _, err := runner.Output(ctx, projectPath, "branch", "-D", branch); err != nil {
			return domain.WorktreeInfo{}, err
		}
		if _, err := runner.Output(ctx, projectPath, "worktree", "add", "-b", branch, path, baseCommit); err != nil {
			return domain.WorktreeInfo{}, err
		}
	}
	return domain.WorktreeInfo{Path: path, Branch: branch, CommitSHA: baseCommit}, nil
}

// RemoveWorktree removes a run's worktree directory and its collie/<runID>
// branch. It tolerates missing worktree directories, unregistered directories,
// and missing branches (such as in-place runs that never created a worktree).
func (c Client) RemoveWorktree(ctx context.Context, projectPath, runID, worktreesDir string) error {
	runner := c.runnerOrDefault()

	if err := checkRunID(runID); err != nil {
		return err
	}

	if worktreesDir != "" {
		path := filepath.Join(worktreesDir, runID)
		if _, err := os.Stat(path); err == nil {
			removed := false
			if projectPath != "" {
				if _, err := runner.Output(ctx, projectPath, "worktree", "remove", "--force", path); err == nil {
					removed = true
				}
			}
			if !removed {
				if err := os.RemoveAll(path); err != nil {
					return fmt.Errorf("remove worktree directory %q: %w", path, err)
				}
				if projectPath != "" {
					_, _ = runner.Output(ctx, projectPath, "worktree", "prune")
				}
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("check worktree path: %w", err)
		}
	}

	if projectPath != "" {
		if _, err := runner.Output(ctx, projectPath, "branch", "-D", "collie/"+runID); err != nil {
			if !isIgnorableBranchDeleteError(err) {
				return err
			}
		}
	}
	return nil
}

func isIgnorableBranchDeleteError(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") ||
		strings.Contains(msg, "not a git repository") ||
		strings.Contains(msg, "no such file or directory")
}

func checkRunID(runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf(
			"run id %q is invalid: it must start with a letter or digit and use only letters, digits, dots, hyphens, and underscores",
			runID,
		)
	}
	return nil
}

func checkBaseCommit(baseCommit string) error {
	if baseCommit == "" {
		return fmt.Errorf("base commit is empty")
	}
	return nil
}

func resolvePath(path string) string {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return absolute
	}
	return resolved
}
