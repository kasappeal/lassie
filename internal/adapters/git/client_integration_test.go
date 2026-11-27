//go:build integration

package git_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/Collie/internal/adapters/git"
	"github.com/kasappeal/Collie/internal/app"
)

// TestInspectWithRealGit verifies Client against a real Git binary,
// validating the canned outputs the unit tests assume.
func TestInspectWithRealGit(t *testing.T) {
	ctx := context.Background()

	t.Run("records branch and committed head", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")

		info, err := git.NewClient().Inspect(ctx, repo)
		if err != nil {
			t.Fatalf("Inspect() unexpected error: %v", err)
		}
		if info.CommitSHA != sha {
			t.Errorf("CommitSHA = %q, want %q", info.CommitSHA, sha)
		}
		if info.Branch != "main" {
			t.Errorf("Branch = %q, want %q", info.Branch, "main")
		}
		if info.Detached {
			t.Error("Detached = true, want false")
		}
	})

	t.Run("ignores uncommitted changes", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("dirty"), 0o600); err != nil {
			t.Fatalf("write uncommitted change: %v", err)
		}

		info, err := git.NewClient().Inspect(ctx, repo)
		if err != nil {
			t.Fatalf("Inspect() unexpected error: %v", err)
		}
		if info.CommitSHA != sha {
			t.Errorf("CommitSHA = %q, want committed head %q", info.CommitSHA, sha)
		}
	})

	t.Run("records detached head", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")
		run(t, repo, "checkout", "--detach", sha)

		info, err := git.NewClient().Inspect(ctx, repo)
		if err != nil {
			t.Fatalf("Inspect() unexpected error: %v", err)
		}
		if info.Branch != "" {
			t.Errorf("Branch = %q, want empty", info.Branch)
		}
		if !info.Detached {
			t.Error("Detached = false, want true")
		}
	})

	t.Run("rejects repository without commits", func(t *testing.T) {
		repo := initRepo(t)

		if _, err := git.NewClient().Inspect(ctx, repo); err == nil {
			t.Fatal("Inspect() error = nil, want error for unborn head")
		}
	})

	t.Run("rejects repository root given as subdirectory", func(t *testing.T) {
		repo := initRepo(t)
		subdirectory := filepath.Join(repo, "internal")
		if err := os.MkdirAll(subdirectory, 0o755); err != nil {
			t.Fatalf("create subdirectory: %v", err)
		}

		if _, err := git.NewClient().Inspect(ctx, subdirectory); err == nil {
			t.Fatal("Inspect() error = nil, want error for non-root path")
		} else if !strings.Contains(err.Error(), "repository root") {
			t.Errorf("Inspect() error = %v, want message about the repository root", err)
		}
	})

	t.Run("rejects path outside a repository", func(t *testing.T) {
		_, err := git.NewClient().Inspect(ctx, t.TempDir())
		if !errors.Is(err, app.ErrNotAGitRepository) {
			t.Fatalf("Inspect() error = %v, want app.ErrNotAGitRepository", err)
		}
	})

	t.Run("rejects bare repository", func(t *testing.T) {
		path := t.TempDir()
		run(t, path, "init", "--bare")

		_, err := git.NewClient().Inspect(ctx, path)
		if !errors.Is(err, app.ErrNotAGitRepository) {
			t.Fatalf("Inspect() error = %v, want app.ErrNotAGitRepository", err)
		}
	})

	t.Run("rejects missing directory", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")

		_, err := git.NewClient().Inspect(ctx, missing)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Inspect() error = %v, want fs.ErrNotExist", err)
		}
	})
}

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

	t.Run("removes worktree directory and branch even with uncommitted changes", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")
		worktrees := t.TempDir()

		info, err := git.NewClient().CreateWorktree(ctx, repo, sha, "run-1", worktrees)
		if err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		if err := os.WriteFile(filepath.Join(info.Path, "dirty.txt"), []byte("uncommitted"), 0o600); err != nil {
			t.Fatalf("write dirty file: %v", err)
		}

		if err := git.NewClient().RemoveWorktree(ctx, repo, "run-1", worktrees); err != nil {
			t.Fatalf("RemoveWorktree() unexpected error: %v", err)
		}
		if _, err := os.Stat(info.Path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("worktree directory %q still exists", info.Path)
		}
		branches := run(t, repo, "branch", "--list", "collie/run-1")
		if branches != "" {
			t.Errorf("branch collie/run-1 still exists: %q", branches)
		}

		// Calling RemoveWorktree a second time is idempotent.
		if err := git.NewClient().RemoveWorktree(ctx, repo, "run-1", worktrees); err != nil {
			t.Fatalf("second RemoveWorktree() unexpected error: %v", err)
		}
	})
}

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s in %q: %v", strings.Join(args, " "), dir, err)
	}
	return strings.TrimSpace(string(output))
}

func initRepo(t *testing.T) string {
	t.Helper()

	repo := t.TempDir()
	run(t, repo, "init", "-b", "main")
	run(t, repo, "config", "user.email", "collie@example.com")
	run(t, repo, "config", "user.name", "Collie Test")
	return repo
}

func commitAll(t *testing.T, repo, message string) string {
	t.Helper()

	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte(message), 0o600); err != nil {
		t.Fatalf("write tracked file: %v", err)
	}
	run(t, repo, "add", "-A")
	run(t, repo, "commit", "-m", message)
	return run(t, repo, "rev-parse", "HEAD")
}
