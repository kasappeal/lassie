// Package git reads committed state from Git repositories and will manage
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
	"strings"

	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

// ErrNotARepository reports that a project path is not a Git working tree.
var ErrNotARepository = errors.New("not a git repository")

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

type Inspector struct {
	runner CommandRunner
}

// NewInspector returns an Inspector backed by the Git binary. Tests pass a
// custom runner to provide canned Git answers.
func NewInspector(runner ...CommandRunner) Inspector {
	var injected CommandRunner
	if len(runner) > 0 {
		injected = runner[0]
	}
	return Inspector{runner: injected}
}

var _ app.Git = NewInspector()

func (i Inspector) runnerOrDefault() CommandRunner {
	if i.runner == nil {
		return execRunner{}
	}
	return i.runner
}

func (i Inspector) Inspect(ctx context.Context, projectPath string) (domain.GitInfo, error) {
	runner := i.runnerOrDefault()

	entry, err := os.Stat(projectPath)
	if err != nil {
		return domain.GitInfo{}, fmt.Errorf("project path %q: %w", projectPath, err)
	}
	if !entry.IsDir() {
		return domain.GitInfo{}, fmt.Errorf("project path %q: %w", projectPath, ErrNotARepository)
	}

	inside, err := runner.Output(ctx, projectPath, "rev-parse", "--is-inside-work-tree")
	if err != nil {
		if strings.Contains(err.Error(), "not a git repository") {
			return domain.GitInfo{}, fmt.Errorf("project path %q: %w", projectPath, ErrNotARepository)
		}
		return domain.GitInfo{}, err
	}
	if inside != "true" {
		return domain.GitInfo{}, fmt.Errorf("project path %q: %w (bare repository)", projectPath, ErrNotARepository)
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
