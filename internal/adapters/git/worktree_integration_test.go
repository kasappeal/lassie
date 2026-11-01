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

		info, err := git.NewInspector().CreateWorktree(ctx, repo, sha, "run-1", worktrees)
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

		info, err := git.NewInspector().CreateWorktree(ctx, repo, sha, "run-1", t.TempDir())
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

		if _, err := git.NewInspector().CreateWorktree(ctx, repo, sha, "run-1", worktrees); err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		_, err := git.NewInspector().CreateWorktree(ctx, repo, sha, "run-1", worktrees)
		if !errors.Is(err, git.ErrWorktreeExists) {
			t.Fatalf("CreateWorktree() error = %v, want ErrWorktreeExists", err)
		}
	})

	t.Run("fails when the branch already exists", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")

		if _, err := git.NewInspector().CreateWorktree(ctx, repo, sha, "run-1", t.TempDir()); err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		_, err := git.NewInspector().CreateWorktree(ctx, repo, sha, "run-1", t.TempDir())
		if err == nil {
			t.Fatal("CreateWorktree() error = nil, want error for existing branch")
		}
		if !strings.Contains(err.Error(), "already exists") {
			t.Errorf("CreateWorktree() error = %v, want git message about an existing branch", err)
		}
	})
}
