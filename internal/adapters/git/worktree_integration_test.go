//go:build integration

package git_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/Collie/internal/adapters/git"
)

// TestCreateWorktreeWithRealGit validates the command outputs the unit tests
// assume, against a real Git binary.
func TestCreateWorktreeWithRealGit(t *testing.T) {
	ctx := context.Background()

	t.Run("creates a branch and worktree at the base commit", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")
		worktrees := t.TempDir()

		info, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", worktrees)
		if err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}

		wantPath := filepath.Join(worktrees, "run-1")
		if info.Path != wantPath {
			t.Errorf("Path = %q, want %q", info.Path, wantPath)
		}
		if info.Branch != "collie/run-1" {
			t.Errorf("Branch = %q, want %q", info.Branch, "collie/run-1")
		}
		if info.CommitSHA != sha {
			t.Errorf("CommitSHA = %q, want %q", info.CommitSHA, sha)
		}
		if run(t, wantPath, "rev-parse", "HEAD") != sha {
			t.Errorf("worktree checked out %s, want %s", run(t, wantPath, "rev-parse", "HEAD"), sha)
		}
		if run(t, wantPath, "rev-parse", "--abbrev-ref", "HEAD") != "collie/run-1" {
			t.Errorf("worktree branch = %q, want %q", run(t, wantPath, "rev-parse", "--abbrev-ref", "HEAD"), "collie/run-1")
		}
		if run(t, repo, "rev-parse", "--abbrev-ref", "HEAD") != "main" {
			t.Error("the source repository changed its checked out branch")
		}
	})

	t.Run("keeps changes isolated inside the worktree", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")

		info, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", t.TempDir())
		if err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		if err := os.WriteFile(filepath.Join(info.Path, "tracked.txt"), []byte("changed in worktree"), 0o600); err != nil {
			t.Fatalf("write in worktree: %v", err)
		}

		content, err := os.ReadFile(filepath.Join(repo, "tracked.txt"))
		if err != nil {
			t.Fatalf("read source file: %v", err)
		}
		if string(content) != "initial commit" {
			t.Errorf("source repository file changed: %q", content)
		}
	})

	t.Run("refuses an existing worktree path", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")
		worktrees := t.TempDir()

		if _, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", worktrees); err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		_, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", worktrees)
		if !errors.Is(err, git.ErrWorktreeExists) {
			t.Fatalf("CreateWorktree() error = %v, want ErrWorktreeExists", err)
		}
	})

	t.Run("fails when the branch is checked out by another worktree", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")

		if _, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", t.TempDir()); err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		_, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", t.TempDir())
		if err == nil {
			t.Fatal("CreateWorktree() error = nil, want error because the branch is checked out")
		}
		if !strings.Contains(err.Error(), "used by worktree") {
			t.Errorf("CreateWorktree() error = %v, want git message about a checked out branch", err)
		}
	})

	t.Run("reuses an existing worktree with progress after a restart", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")
		worktrees := t.TempDir()

		info, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", worktrees)
		if err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		if err := os.WriteFile(filepath.Join(info.Path, "progress.txt"), []byte("work in progress"), 0o600); err != nil {
			t.Fatalf("write progress file: %v", err)
		}
		run(t, info.Path, "add", "-A")
		run(t, info.Path, "commit", "-m", "progress")
		advancedSHA := run(t, info.Path, "rev-parse", "HEAD")
		if advancedSHA == sha {
			t.Fatal("the progress commit did not advance head")
		}

		reconnected, err := git.NewClient().GetWorktree(ctx, "run-1", worktrees)
		if err != nil {
			t.Fatalf("GetWorktree() unexpected error: %v", err)
		}
		if reconnected.Path != info.Path {
			t.Errorf("Path = %q, want %q", reconnected.Path, info.Path)
		}
		if reconnected.Branch != "collie/run-1" {
			t.Errorf("Branch = %q, want %q", reconnected.Branch, "collie/run-1")
		}
		if reconnected.CommitSHA != advancedSHA {
			t.Errorf("CommitSHA = %q, want %q", reconnected.CommitSHA, advancedSHA)
		}
	})

	t.Run("recovers a leftover branch from an interrupted attempt", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")
		run(t, repo, "branch", "collie/run-1", sha)

		worktrees := t.TempDir()
		info, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", worktrees)
		if err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		if run(t, info.Path, "rev-parse", "--abbrev-ref", "HEAD") != "collie/run-1" {
			t.Errorf("worktree branch = %q, want %q", run(t, info.Path, "rev-parse", "--abbrev-ref", "HEAD"), "collie/run-1")
		}
	})

	t.Run("reports a worktree whose branch no longer matches", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")
		worktrees := t.TempDir()

		info, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", worktrees)
		if err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		run(t, info.Path, "checkout", "--detach")

		_, err = git.NewClient().GetWorktree(ctx, "run-1", worktrees)
		if !errors.Is(err, git.ErrWorktreeInvalid) {
			t.Fatalf("GetWorktree() error = %v, want ErrWorktreeInvalid", err)
		}
	})

	t.Run("reports a missing worktree", func(t *testing.T) {
		_, err := git.NewClient().GetWorktree(ctx, "run-1", t.TempDir())
		if !errors.Is(err, git.ErrWorktreeNotFound) {
			t.Fatalf("GetWorktree() error = %v, want ErrWorktreeNotFound", err)
		}
	})
}
