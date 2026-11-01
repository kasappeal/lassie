package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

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

// GetWorktree returns the existing Collie worktree of a run. The worktree path
// is derived from worktreesDir and the run ID, the same derivation used when
// creating it, so a restart reattaches without persisted worktree paths.
// GetWorktree modifies nothing; recovery decisions belong to callers.
func (i Client) GetWorktree(ctx context.Context, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	runner := i.runnerOrDefault()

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
func (i Client) CreateWorktree(ctx context.Context, projectPath, baseCommit, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	runner := i.runnerOrDefault()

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
