package git

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/kasappeal/Collie/internal/domain"
)

// ErrWorktreeExists reports that a run worktree already occupies its target
// path.
var ErrWorktreeExists = errors.New("worktree already exists")

// The run ID becomes both a Git branch name and a directory name, so it must
// use characters that are safe in both.
var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// CreateWorktree creates the branch collie/<runID> at baseCommit and checks it
// out into a new worktree under worktreesDir. It creates a fresh worktree only:
// recovering an interrupted run is separate logic.
func (i Inspector) CreateWorktree(ctx context.Context, projectPath, baseCommit, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	runner := i.runnerOrDefault()

	if !runIDPattern.MatchString(runID) {
		return domain.WorktreeInfo{}, fmt.Errorf(
			"run id %q is invalid: it must start with a letter or digit and use only letters, digits, dots, hyphens, and underscores",
			runID,
		)
	}
	if baseCommit == "" {
		return domain.WorktreeInfo{}, fmt.Errorf("base commit is empty")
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
		return domain.WorktreeInfo{}, err
	}
	return domain.WorktreeInfo{Path: path, Branch: branch, CommitSHA: baseCommit}, nil
}
