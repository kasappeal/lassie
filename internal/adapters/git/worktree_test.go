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

func TestCreateWorktree(t *testing.T) {
	t.Run("runs worktree add in the project path and records the result", func(t *testing.T) {
		project := t.TempDir()
		worktrees := t.TempDir()
		runner := &fakeRunner{responses: []response{{output: "prepared worktree"}}}

		info, err := git.NewInspector(runner).CreateWorktree(
			context.Background(), project, "abc123def", "run-1", worktrees,
		)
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
		if info.CommitSHA != "abc123def" {
			t.Errorf("CommitSHA = %q, want %q", info.CommitSHA, "abc123def")
		}

		if len(runner.calls) != 1 {
			t.Fatalf("CreateWorktree() made %d git calls, want 1", len(runner.calls))
		}
		call := runner.calls[0]
		if call.dir != project {
			t.Errorf("git ran in %q, want project %q", call.dir, project)
		}
		wantArgs := []string{"worktree", "add", "-b", "collie/run-1", wantPath, "abc123def"}
		if strings.Join(call.args, " ") != strings.Join(wantArgs, " ") {
			t.Errorf("git args = %v, want %v", call.args, wantArgs)
		}
	})

	t.Run("rejects invalid run ids without calling git", func(t *testing.T) {
		for _, runID := range []string{"", "run 1", "run/1", "../escape", "-leading"} {
			t.Run(runID, func(t *testing.T) {
				runner := &fakeRunner{}

				_, err := git.NewInspector(runner).CreateWorktree(
					context.Background(), t.TempDir(), "abc123def", runID, t.TempDir(),
				)
				if err == nil {
					t.Fatal("CreateWorktree() error = nil, want error for invalid run id")
				}
				if len(runner.calls) != 0 {
					t.Errorf("CreateWorktree() made %d git calls, want 0", len(runner.calls))
				}
			})
		}
	})

	t.Run("rejects an empty base commit", func(t *testing.T) {
		runner := &fakeRunner{}

		_, err := git.NewInspector(runner).CreateWorktree(
			context.Background(), t.TempDir(), "", "run-1", t.TempDir(),
		)
		if err == nil {
			t.Fatal("CreateWorktree() error = nil, want error for empty base commit")
		}
		if len(runner.calls) != 0 {
			t.Errorf("CreateWorktree() made %d git calls, want 0", len(runner.calls))
		}
	})

	t.Run("refuses an existing worktree path", func(t *testing.T) {
		worktrees := t.TempDir()
		existing := filepath.Join(worktrees, "run-1")
		if err := os.MkdirAll(existing, 0o755); err != nil {
			t.Fatalf("create worktree path: %v", err)
		}

		_, err := git.NewInspector().CreateWorktree(
			context.Background(), t.TempDir(), "abc123def", "run-1", worktrees,
		)
		if !errors.Is(err, git.ErrWorktreeExists) {
			t.Fatalf("CreateWorktree() error = %v, want ErrWorktreeExists", err)
		}
	})

	t.Run("passes through unrelated runner errors", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: boomError}}}

		_, err := git.NewInspector(runner).CreateWorktree(
			context.Background(), t.TempDir(), "abc123def", "run-1", t.TempDir(),
		)
		if !errors.Is(err, boomError) {
			t.Fatalf("CreateWorktree() error = %v, want boomError", err)
		}
	})
}
