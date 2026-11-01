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
)

// TestInspectWithRealGit verifies Inspector against a real Git binary,
// validating the canned outputs the unit tests assume.
func TestInspectWithRealGit(t *testing.T) {
	t.Run("records branch and committed head", func(t *testing.T) {
		repo := initRepo(t)
		sha := commitAll(t, repo, "initial commit")

		info, err := git.NewInspector().Inspect(context.Background(), repo)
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

		info, err := git.NewInspector().Inspect(context.Background(), repo)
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

		info, err := git.NewInspector().Inspect(context.Background(), repo)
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

		if _, err := git.NewInspector().Inspect(context.Background(), repo); err == nil {
			t.Fatal("Inspect() error = nil, want error for unborn head")
		}
	})

	t.Run("rejects repository root given as subdirectory", func(t *testing.T) {
		repo := initRepo(t)
		subdirectory := filepath.Join(repo, "internal")
		if err := os.MkdirAll(subdirectory, 0o755); err != nil {
			t.Fatalf("create subdirectory: %v", err)
		}

		if _, err := git.NewInspector().Inspect(context.Background(), subdirectory); err == nil {
			t.Fatal("Inspect() error = nil, want error for non-root path")
		} else if !strings.Contains(err.Error(), "repository root") {
			t.Errorf("Inspect() error = %v, want message about the repository root", err)
		}
	})

	t.Run("rejects path outside a repository", func(t *testing.T) {
		path := t.TempDir()

		_, err := git.NewInspector().Inspect(context.Background(), path)
		if !errors.Is(err, git.ErrNotARepository) {
			t.Fatalf("Inspect() error = %v, want ErrNotARepository", err)
		}
	})

	t.Run("rejects bare repository", func(t *testing.T) {
		path := t.TempDir()
		run(t, path, "init", "--bare")

		_, err := git.NewInspector().Inspect(context.Background(), path)
		if !errors.Is(err, git.ErrNotARepository) {
			t.Fatalf("Inspect() error = %v, want ErrNotARepository", err)
		}
	})

	t.Run("rejects missing directory", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "missing")

		_, err := git.NewInspector().Inspect(context.Background(), missing)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("Inspect() error = %v, want fs.ErrNotExist", err)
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
