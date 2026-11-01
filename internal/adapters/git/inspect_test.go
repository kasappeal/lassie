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

		info, err := git.NewInspector(runner).Inspect(context.Background(), repo)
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

		info, err := git.NewInspector(runner).Inspect(context.Background(), repo)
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

		_, err := git.NewInspector(runner).Inspect(context.Background(), t.TempDir())
		if !errors.Is(err, git.ErrNotARepository) {
			t.Fatalf("Inspect() error = %v, want ErrNotARepository", err)
		}
	})

	t.Run("treats a non-working-tree answer as a bare repository", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{output: "false"}}}

		_, err := git.NewInspector(runner).Inspect(context.Background(), t.TempDir())
		if !errors.Is(err, git.ErrNotARepository) {
			t.Fatalf("Inspect() error = %v, want ErrNotARepository", err)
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

		_, err := git.NewInspector(runner).Inspect(context.Background(), subdirectory)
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

		_, err := git.NewInspector(runner).Inspect(context.Background(), t.TempDir())
		if err == nil {
			t.Fatal("Inspect() error = nil, want error for empty commit")
		}
	})

	t.Run("passes through unrelated runner errors", func(t *testing.T) {
		runner := &fakeRunner{responses: []response{{err: boomError}}}

		_, err := git.NewInspector(runner).Inspect(context.Background(), t.TempDir())
		if !errors.Is(err, boomError) {
			t.Fatalf("Inspect() error = %v, want boomError", err)
		}
	})
}

var boomError = errors.New("boom")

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
