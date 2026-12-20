//go:build integration

package app_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	config "github.com/kasappeal/lassie/internal/adapters/config"
	"github.com/kasappeal/lassie/internal/adapters/git"
	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	workflow "github.com/kasappeal/lassie/internal/adapters/workflow"
	"github.com/kasappeal/lassie/internal/domain"
)

// TestMilestoneTwoWorktreeAcrossRestart walks the full chain:
// registered project, committed HEAD capture, run worktree creation, durable
// run record, and worktree reattachment after reopening the state.
func TestMilestoneTwoWorktreeAcrossRestart(t *testing.T) {
	ctx := context.Background()
	directory := t.TempDir()
	worktrees := filepath.Join(directory, "worktrees")
	repo := initProjectRepo(t, filepath.Join(directory, "project"))

	workflowPath := filepath.Join(directory, "workflows", "quick-fix.yaml")
	promptPath := filepath.Join(directory, "workflows", "prompts", "implement.md")
	copyFixture(t, "testdata/workflows/quick-fix.yaml", workflowPath)
	copyFixture(t, "testdata/workflows/prompts/implement.md", promptPath)

	configPath := filepath.Join(directory, "config.yaml")
	configContent := fmt.Sprintf(`
version: 1
harnesses:
  pi:
    type: pi
limits:
  max_parallel_runs: 2
defaults:
  harness: pi
  coordinator:
    harness: pi
projects:
  lassie:
    path: %q
`, repo)
	if err := os.WriteFile(configPath, []byte(configContent), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	loadedConfig, err := config.Load(configPath)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	snapshot, err := workflow.Snapshot(workflowPath)
	if err != nil {
		t.Fatalf("snapshot workflow: %v", err)
	}

	info, err := git.NewClient().Inspect(ctx, loadedConfig.Projects["lassie"].Path)
	if err != nil {
		t.Fatalf("inspect project: %v", err)
	}
	if info.Branch != "main" || info.CommitSHA == "" {
		t.Fatalf("inspect = %+v, want committed head on main", info)
	}

	createdAt := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	run := domain.TaskRun{
		ID: "run-worktree",
		Task: domain.Task{
			ID:        "task-worktree",
			Input:     "Fix the validation error",
			CreatedAt: createdAt,
		},
		Project:    "lassie",
		BaseCommit: info.CommitSHA,
		Workflow:   snapshot,
		Status:     domain.RunQueued,
		CreatedAt:  createdAt,
		Steps: []domain.StepRun{
			{ID: "step-run-implement", RunID: "run-worktree", StepID: "implement", Status: domain.StepPending},
		},
	}

	createdWorktree, err := git.NewClient().CreateWorktree(ctx, repo, run.BaseCommit, run.ID, worktrees)
	if err != nil {
		t.Fatalf("create worktree: %v", err)
	}
	if createdWorktree.Path != filepath.Join(worktrees, run.ID) {
		t.Errorf("worktree path = %q, want the derived path", createdWorktree.Path)
	}
	if createdWorktree.Branch != "lassie/"+run.ID {
		t.Errorf("worktree branch = %q, want lassie/%s", createdWorktree.Branch, run.ID)
	}
	if createdWorktree.CommitSHA != run.BaseCommit {
		t.Errorf("worktree commit = %q, want base commit %q", createdWorktree.CommitSHA, run.BaseCommit)
	}

	databasePath := filepath.Join(directory, "state", "lassie.db")
	store, err := sqlite.Open(ctx, databasePath)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	createdEvent := integrationEvent("event-1", run.ID, "run_created", run.CreatedAt)
	if err := store.CreateTaskRun(ctx, run, createdEvent); err != nil {
		store.Close()
		t.Fatalf("create task run: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}

	store, err = sqlite.Open(ctx, databasePath)
	if err != nil {
		t.Fatalf("reopen database: %v", err)
	}
	defer store.Close()

	stored, err := store.GetTaskRun(ctx, run.ID)
	if err != nil {
		t.Fatalf("get task run: %v", err)
	}
	if stored.Project != "lassie" {
		t.Errorf("project = %q, want lassie", stored.Project)
	}
	if stored.BaseCommit != run.BaseCommit {
		t.Errorf("base commit = %q, want %q", stored.BaseCommit, run.BaseCommit)
	}

	reconnected, err := git.NewClient().GetWorktree(ctx, run.ID, worktrees)
	if err != nil {
		t.Fatalf("get worktree: %v", err)
	}
	if reconnected.Path != createdWorktree.Path {
		t.Errorf("reattached path = %q, want %q", reconnected.Path, createdWorktree.Path)
	}
	if reconnected.Branch != "lassie/"+run.ID {
		t.Errorf("reattached branch = %q, want lassie/%s", reconnected.Branch, run.ID)
	}
	if reconnected.CommitSHA != run.BaseCommit {
		t.Errorf("reattached commit = %q, want %q", reconnected.CommitSHA, run.BaseCommit)
	}
	if !strings.Contains(runGit(t, repo, "branch", "--list", reconnected.Branch), reconnected.Branch) {
		t.Errorf("run branch %q missing in the source repository", reconnected.Branch)
	}
}

func initProjectRepo(t *testing.T, path string) string {
	t.Helper()

	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("create project directory: %v", err)
	}
	runGit(t, path, "init", "-b", "main")
	runGit(t, path, "config", "user.email", "lassie@example.com")
	runGit(t, path, "config", "user.name", "Lassie Test")
	if err := os.WriteFile(filepath.Join(path, "README.md"), []byte("Lassie test project\n"), 0o600); err != nil {
		t.Fatalf("write project file: %v", err)
	}
	runGit(t, path, "add", "-A")
	runGit(t, path, "commit", "-m", "initial commit")
	return path
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()

	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s in %q: %v", strings.Join(args, " "), dir, err)
	}
	return strings.TrimSpace(string(output))
}
