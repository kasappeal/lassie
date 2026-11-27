package git_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/Collie/internal/adapters/git"
	"github.com/kasappeal/Collie/internal/app"
)

func TestInspect(t *testing.T) {
	t.Run("runs git commands in the project path and records the info", func(t *testing.T) {
		repo := t.TempDir()
		runner := &fakeRunner{responses: []response{
			{output: "true"},
			{output: repo},
			{output: "abc123"},
			{output: "main"},
		}}

		info, err := git.NewClient(runner).Inspect(context.Background(), repo)
		if err != nil {
			t.Fatalf("Inspect() unexpected error: %v", err)
		}
		if info.CommitSHA != "abc123" {
			t.Errorf("CommitSHA = %q, want %q", info.CommitSHA, "abc123")
		}
		if info.Branch != "main" {
			t.Errorf("Branch = %q, want %q", info.Branch, "main")
		}
		if info.Detached {
			t.Error("Detached = true, want false")
		}

		wantCalls := [][]string{
			{"rev-parse", "--is-inside-work-tree"},
			{"rev-parse", "--show-toplevel"},
			{"rev-parse", "HEAD"},
			{"rev-parse", "--abbrev-ref", "HEAD"},
		}
		if len(runner.calls) != len(wantCalls) {
			t.Fatalf("Inspect() made %d git calls, want %d", len(runner.calls), len(wantCalls))
		}
		for position, wantArgs := range wantCalls {
			call := runner.calls[position]
			if call.dir != repo {
				t.Errorf("call %d ran in %q, want %q", position, call.dir, repo)
			}
			if strings.Join(call.args, " ") != strings.Join(wantArgs, " ") {
				t.Errorf("call %d args = %v, want %v", position, call.args, wantArgs)
			}
		}
	})

	t.Run("records a detached head", func(t *testing.T) {
		repo := t.TempDir()
		runner := &fakeRunner{responses: []response{
			{output: "true"},
			{output: repo},
			{output: "abc123"},
			{output: "HEAD"},
		}}

		info, err := git.NewClient(runner).Inspect(context.Background(), repo)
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

	t.Run("reports a not-a-repository error", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{err: fmt.Errorf("git rev-parse --is-inside-work-tree: fatal: not a git repository (or any of the parent directories): .git")},
		}}

		_, err := git.NewClient(runner).Inspect(context.Background(), t.TempDir())
		if !errors.Is(err, app.ErrNotAGitRepository) {
			t.Fatalf("Inspect() error = %v, want app.ErrNotAGitRepository", err)
		}
	})

	t.Run("treats a non-working-tree answer as a bare repository", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: "false"}}}

		_, err := git.NewClient(runner).Inspect(context.Background(), t.TempDir())
		if !errors.Is(err, app.ErrNotAGitRepository) {
			t.Fatalf("Inspect() error = %v, want app.ErrNotAGitRepository", err)
		}
	})

	t.Run("rejects a project path that is not the repository root", func(t *testing.T) {
		repo := t.TempDir()
		subdirectory := filepath.Join(repo, "internal")
		if err := os.MkdirAll(subdirectory, 0o755); err != nil {
			t.Fatalf("create subdirectory: %v", err)
		}
		runner := &fakeRunner{responses: []response{
			{output: "true"},
			{output: repo},
		}}

		_, err := git.NewClient(runner).Inspect(context.Background(), subdirectory)
		if err == nil {
			t.Fatal("Inspect() error = nil, want error for non-root path")
		} else if !strings.Contains(err.Error(), "repository root") {
			t.Errorf("Inspect() error = %v, want message about the repository root", err)
		}
	})

	t.Run("rejects an empty commit at HEAD", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{output: "true"},
			{output: t.TempDir()},
			{output: ""},
		}}

		_, err := git.NewClient(runner).Inspect(context.Background(), t.TempDir())
		if err == nil {
			t.Fatal("Inspect() error = nil, want error for empty commit")
		}
	})

	t.Run("passes through unrelated runner errors", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: boomError}}}

		_, err := git.NewClient(runner).Inspect(context.Background(), t.TempDir())
		if !errors.Is(err, boomError) {
			t.Fatalf("Inspect() error = %v, want boomError", err)
		}
	})
}

func TestCreateWorktree(t *testing.T) {
	t.Run("runs worktree add in the project path and records the result", func(t *testing.T) {
		project := t.TempDir()
		worktrees := t.TempDir()
		runner := &fakeRunner{responses: []response{{output: "prepared worktree"}}}

		info, err := git.NewClient(runner).CreateWorktree(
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

				_, err := git.NewClient(runner).CreateWorktree(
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

		_, err := git.NewClient(runner).CreateWorktree(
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

		_, err := git.NewClient().CreateWorktree(
			context.Background(), t.TempDir(), "abc123def", "run-1", worktrees,
		)
		if !errors.Is(err, git.ErrWorktreeExists) {
			t.Fatalf("CreateWorktree() error = %v, want ErrWorktreeExists", err)
		}
	})

	t.Run("passes through unrelated runner errors", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: boomError}}}

		_, err := git.NewClient(runner).CreateWorktree(
			context.Background(), t.TempDir(), "abc123def", "run-1", t.TempDir(),
		)
		if !errors.Is(err, boomError) {
			t.Fatalf("CreateWorktree() error = %v, want boomError", err)
		}
	})

	t.Run("removes a stale branch from an interrupted attempt and retries", func(t *testing.T) {
		project := t.TempDir()
		worktrees := t.TempDir()
		runner := &fakeRunner{responses: []response{
			{err: staleBranchError},
			{output: "deleted branch"},
			{output: "prepared worktree"},
		}}

		info, err := git.NewClient(runner).CreateWorktree(
			context.Background(), project, "abc123def", "run-1", worktrees,
		)
		if err != nil {
			t.Fatalf("CreateWorktree() unexpected error: %v", err)
		}
		if info.Branch != "collie/run-1" {
			t.Errorf("Branch = %q, want %q", info.Branch, "collie/run-1")
		}

		if len(runner.calls) != 3 {
			t.Fatalf("CreateWorktree() made %d git calls, want 3", len(runner.calls))
		}
		wantSequences := [][]string{
			{"worktree", "add", "-b", "collie/run-1", filepath.Join(worktrees, "run-1"), "abc123def"},
			{"branch", "-D", "collie/run-1"},
			{"worktree", "add", "-b", "collie/run-1", filepath.Join(worktrees, "run-1"), "abc123def"},
		}
		for position, wantArgs := range wantSequences {
			call := runner.calls[position]
			if call.dir != project {
				t.Errorf("call %d ran in %q, want %q", position, call.dir, project)
			}
			if strings.Join(call.args, " ") != strings.Join(wantArgs, " ") {
				t.Errorf("call %d args = %v, want %v", position, call.args, wantArgs)
			}
		}
	})

	t.Run("does not retry when the stale branch cannot be removed", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{
			{err: staleBranchError},
			{err: errors.New("git branch -D collie/run-1: error: the branch 'collie/run-1' is checked out at '/elsewhere/run-1'")},
		}}

		_, err := git.NewClient(runner).CreateWorktree(
			context.Background(), t.TempDir(), "abc123def", "run-1", t.TempDir(),
		)
		if err == nil {
			t.Fatal("CreateWorktree() error = nil, want error for undeletable branch")
		}
		if !strings.Contains(err.Error(), "checked out") {
			t.Errorf("CreateWorktree() error = %v, want git message about a checked out branch", err)
		}
		if len(runner.calls) != 2 {
			t.Errorf("CreateWorktree() made %d git calls, want 2", len(runner.calls))
		}
	})
}

func TestGetWorktree(t *testing.T) {
	t.Run("returns the info of an existing Collie worktree", func(t *testing.T) {
		worktrees := t.TempDir()
		path := filepath.Join(worktrees, "run-1")
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatalf("create worktree path: %v", err)
		}
		runner := &fakeRunner{responses: []response{
			{output: "collie/run-1"},
			{output: "abc123def"},
		}}

		info, err := git.NewClient(runner).GetWorktree(context.Background(), "run-1", worktrees)
		if err != nil {
			t.Fatalf("GetWorktree() unexpected error: %v", err)
		}
		if info.Path != path {
			t.Errorf("Path = %q, want %q", info.Path, path)
		}
		if info.Branch != "collie/run-1" {
			t.Errorf("Branch = %q, want %q", info.Branch, "collie/run-1")
		}
		if info.CommitSHA != "abc123def" {
			t.Errorf("CommitSHA = %q, want %q", info.CommitSHA, "abc123def")
		}

		wantCalls := [][]string{
			{"rev-parse", "--abbrev-ref", "HEAD"},
			{"rev-parse", "HEAD"},
		}
		if len(runner.calls) != len(wantCalls) {
			t.Fatalf("GetWorktree() made %d git calls, want %d", len(runner.calls), len(wantCalls))
		}
		for position, wantArgs := range wantCalls {
			call := runner.calls[position]
			if call.dir != path {
				t.Errorf("call %d ran in %q, want %q", position, call.dir, path)
			}
			if strings.Join(call.args, " ") != strings.Join(wantArgs, " ") {
				t.Errorf("call %d args = %v, want %v", position, call.args, wantArgs)
			}
		}
	})

	t.Run("reports a missing worktree without calling git", func(t *testing.T) {
		runner := &fakeRunner{}

		_, err := git.NewClient(runner).GetWorktree(context.Background(), "run-1", t.TempDir())
		if !errors.Is(err, git.ErrWorktreeNotFound) {
			t.Fatalf("GetWorktree() error = %v, want ErrWorktreeNotFound", err)
		}
		if len(runner.calls) != 0 {
			t.Errorf("GetWorktree() made %d git calls, want 0", len(runner.calls))
		}
	})

	t.Run("rejects a path that is not a git worktree", func(t *testing.T) {
		worktrees, _ := existingWorktreeDir(t)
		runner := &fakeRunner{responses: []response{
			{err: errors.New("git rev-parse --abbrev-ref HEAD: fatal: not a git repository (or any of the parent directories): .git")},
		}}

		_, err := git.NewClient(runner).GetWorktree(context.Background(), "run-1", worktrees)
		if !errors.Is(err, git.ErrWorktreeInvalid) {
			t.Fatalf("GetWorktree() error = %v, want ErrWorktreeInvalid", err)
		}
	})

	t.Run("rejects worktrees on other branches", func(t *testing.T) {
		worktrees, _ := existingWorktreeDir(t)
		for _, branch := range []string{"main", "HEAD"} {
			t.Run("on "+branch, func(t *testing.T) {
				runner := &fakeRunner{responses: []response{{output: branch}}}

				_, err := git.NewClient(runner).GetWorktree(context.Background(), "run-1", worktrees)
				if !errors.Is(err, git.ErrWorktreeInvalid) {
					t.Fatalf("GetWorktree() error = %v, want ErrWorktreeInvalid", err)
				}
				if !strings.Contains(err.Error(), "collie/run-1") {
					t.Errorf("GetWorktree() error = %v, want message about the expected branch", err)
				}
			})
		}
	})

	t.Run("rejects a worktree without a commit at head", func(t *testing.T) {
		worktrees, _ := existingWorktreeDir(t)
		runner := &fakeRunner{responses: []response{
			{output: "collie/run-1"},
			{output: ""},
		}}

		_, err := git.NewClient(runner).GetWorktree(context.Background(), "run-1", worktrees)
		if !errors.Is(err, git.ErrWorktreeInvalid) {
			t.Fatalf("GetWorktree() error = %v, want ErrWorktreeInvalid", err)
		}
	})
}

func TestRemoveWorktree(t *testing.T) {
	ctx := context.Background()

	t.Run("removes an existing worktree and deletes its branch", func(t *testing.T) {
		project := t.TempDir()
		worktrees, path := existingWorktreeDir(t)
		runner := &fakeRunner{responses: []response{
			{output: ""},
			{output: "Deleted branch collie/run-1"},
		}}

		if err := git.NewClient(runner).RemoveWorktree(ctx, project, "run-1", worktrees); err != nil {
			t.Fatalf("RemoveWorktree() unexpected error: %v", err)
		}

		wantCalls := [][]string{
			{"worktree", "remove", "--force", path},
			{"branch", "-D", "collie/run-1"},
		}
		if len(runner.calls) != len(wantCalls) {
			t.Fatalf("RemoveWorktree() made %d git calls, want %d", len(runner.calls), len(wantCalls))
		}
		for i, wantArgs := range wantCalls {
			call := runner.calls[i]
			if call.dir != project {
				t.Errorf("call %d ran in %q, want %q", i, call.dir, project)
			}
			if strings.Join(call.args, " ") != strings.Join(wantArgs, " ") {
				t.Errorf("call %d args = %v, want %v", i, call.args, wantArgs)
			}
		}
	})

	t.Run("falls back to os.RemoveAll and worktree prune when git worktree remove fails", func(t *testing.T) {
		project := t.TempDir()
		worktrees, path := existingWorktreeDir(t)
		runner := &fakeRunner{responses: []response{
			{err: errors.New("git worktree remove: fatal: not a working tree")},
			{output: ""},
			{output: "Deleted branch collie/run-1"},
		}}

		if err := git.NewClient(runner).RemoveWorktree(ctx, project, "run-1", worktrees); err != nil {
			t.Fatalf("RemoveWorktree() unexpected error: %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("worktree directory %q still exists after fallback removal", path)
		}

		wantCalls := [][]string{
			{"worktree", "remove", "--force", path},
			{"worktree", "prune"},
			{"branch", "-D", "collie/run-1"},
		}
		if len(runner.calls) != len(wantCalls) {
			t.Fatalf("RemoveWorktree() made %d git calls, want %d", len(runner.calls), len(wantCalls))
		}
		for i, wantArgs := range wantCalls {
			if strings.Join(runner.calls[i].args, " ") != strings.Join(wantArgs, " ") {
				t.Errorf("call %d args = %v, want %v", i, runner.calls[i].args, wantArgs)
			}
		}
	})

	t.Run("tolerates missing worktree directory and missing branch", func(t *testing.T) {
		project := t.TempDir()
		worktrees := t.TempDir()
		runner := &fakeRunner{responses: []response{
			{err: errors.New("git branch -D collie/run-1: error: branch 'collie/run-1' not found")},
		}}

		if err := git.NewClient(runner).RemoveWorktree(ctx, project, "run-1", worktrees); err != nil {
			t.Fatalf("RemoveWorktree() unexpected error: %v", err)
		}
		if len(runner.calls) != 1 {
			t.Fatalf("RemoveWorktree() made %d git calls, want 1", len(runner.calls))
		}
		wantArgs := []string{"branch", "-D", "collie/run-1"}
		if strings.Join(runner.calls[0].args, " ") != strings.Join(wantArgs, " ") {
			t.Errorf("args = %v, want %v", runner.calls[0].args, wantArgs)
		}
	})

	t.Run("removes directory when projectPath is empty", func(t *testing.T) {
		worktrees, path := existingWorktreeDir(t)
		runner := &fakeRunner{}

		if err := git.NewClient(runner).RemoveWorktree(ctx, "", "run-1", worktrees); err != nil {
			t.Fatalf("RemoveWorktree() unexpected error: %v", err)
		}
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("worktree directory %q still exists", path)
		}
		if len(runner.calls) != 0 {
			t.Errorf("RemoveWorktree() made %d git calls, want 0", len(runner.calls))
		}
	})

	t.Run("rejects invalid run id without calling git", func(t *testing.T) {
		runner := &fakeRunner{}
		if err := git.NewClient(runner).RemoveWorktree(ctx, t.TempDir(), "../escape", t.TempDir()); err == nil {
			t.Fatal("RemoveWorktree() error = nil, want error for invalid run id")
		}
		if len(runner.calls) != 0 {
			t.Errorf("RemoveWorktree() made %d git calls, want 0", len(runner.calls))
		}
	})
}

var boomError = errors.New("boom")

// existingWorktreeDir creates the derived run path so GetWorktree gets past
// its missing-path guard, letting the fake runner drive the git answers.
func existingWorktreeDir(t *testing.T) (worktrees, path string) {
	t.Helper()

	worktrees = t.TempDir()
	path = filepath.Join(worktrees, "run-1")
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("create worktree path: %v", err)
	}
	return worktrees, path
}

var staleBranchError = errors.New(
	"git worktree add -b collie/run-1: fatal: a branch named 'collie/run-1' already exists",
)

type response struct {
	output string
	err    error
}

type call struct {
	dir  string
	args []string
}

type fakeRunner struct {
	calls     []call
	responses []response
}

func (r *fakeRunner) Output(ctx context.Context, dir string, args ...string) (string, error) {
	r.calls = append(r.calls, call{dir: dir, args: args})
	if len(r.responses) == 0 {
		return "", fmt.Errorf("unexpected git call: git %s", strings.Join(args, " "))
	}
	next := r.responses[0]
	r.responses = r.responses[1:]
	return next.output, next.err
}
