package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/persistence/sqlite"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestRunSubmitterSubmit(t *testing.T) {
	ctx := context.Background()

	snapshot := domain.WorkflowSnapshot{
		Version: 1,
		Name:    "quick-fix",
		Steps: []domain.WorkflowStep{
			{ID: "implement", Type: domain.StepTypeAgent, Prompt: "Fix {{ task.input }}"},
		},
	}
	workflows := fakeWorkflows{"quick-fix": snapshot}
	input := "Fix the validation error"

	t.Run("creates a worktree and stores the run for a git project", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{
			inspectInfo: domain.GitInfo{CommitSHA: "abc123def", Branch: "main"},
			createInfo: domain.WorktreeInfo{
				Path:      filepath.Join(dir, "worktrees", "run-1"),
				Branch:    "lassie/run-1",
				CommitSHA: "abc123def",
			},
		}
		projects := projectConfig("lassie", domain.WorktreeAuto)
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		submission, err := submitter.Submit(ctx, "lassie", "quick-fix", input)
		run := submission.Run
		if err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}

		if run.Status != domain.RunQueued {
			t.Errorf("run status = %q, want queued", run.Status)
		}
		if run.BaseCommit != "abc123def" {
			t.Errorf("base commit = %q, want abc123def", run.BaseCommit)
		}
		if len(run.Steps) != 1 || run.Steps[0].Status != domain.StepPending {
			t.Errorf("steps = %+v, want one pending step", run.Steps)
		}
		if gitClient.inspectPath != "/project" {
			t.Errorf("Inspect() ran on %q, want the project path", gitClient.inspectPath)
		}
		if len(gitClient.created) != 1 {
			t.Fatalf("CreateWorktree() calls = %d, want 1", len(gitClient.created))
		}
		created := gitClient.created[0]
		if created.baseCommit != "abc123def" || created.runID != "run-1" {
			t.Errorf("CreateWorktree() = %+v, want base abc123def for run-1", created)
		}

		stored, err := store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun() unexpected error: %v", err)
		}
		if stored.Project != "lassie" || stored.BaseCommit != "abc123def" {
			t.Errorf("stored run = %+v, want project lassie and base abc123def", stored)
		}

		events, err := store.TaskRunEvents(ctx, run.ID)
		if err != nil {
			t.Fatalf("TaskRunEvents() unexpected error: %v", err)
		}
		var createdEvent app.RunCreatedEvent
		if err := json.Unmarshal(events[0].Data, &createdEvent); err != nil {
			t.Fatalf("decode run_created event: %v", err)
		}
		if !createdEvent.Worktree || createdEvent.BaseCommit != "abc123def" {
			t.Errorf("run_created payload = %+v, want worktree and base commit", createdEvent)
		}
	})

	t.Run("runs without git when the project is not a repository", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{inspectErr: fmt.Errorf("project path %q: %w", "/project", app.ErrNotAGitRepository)}
		projects := projectConfig("lassie", domain.WorktreeAuto)
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		submission, err := submitter.Submit(ctx, "lassie", "quick-fix", input)
		run := submission.Run
		if err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}
		if run.BaseCommit != "" {
			t.Errorf("base commit = %q, want empty without worktree", run.BaseCommit)
		}
		if len(gitClient.created) != 0 {
			t.Errorf("CreateWorktree() calls = %d, want 0", len(gitClient.created))
		}

		events, err := store.TaskRunEvents(ctx, run.ID)
		if err != nil {
			t.Fatalf("TaskRunEvents() unexpected error: %v", err)
		}
		var createdEvent app.RunCreatedEvent
		if err := json.Unmarshal(events[0].Data, &createdEvent); err != nil {
			t.Fatalf("decode run_created event: %v", err)
		}
		if createdEvent.Worktree {
			t.Error("run_created payload claims a worktree for a non-git project")
		}
	})

	t.Run("fails worktree-only projects that are not git repositories", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{inspectErr: fmt.Errorf("project path %q: %w", "/project", app.ErrNotAGitRepository)}
		projects := projectConfig("lassie", domain.WorktreeAlways)
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		_, err := submitter.Submit(ctx, "lassie", "quick-fix", input)
		if !errors.Is(err, app.ErrNotAGitRepository) {
			t.Fatalf("Submit() error = %v, want app.ErrNotAGitRepository", err)
		}
		if _, err := store.GetTaskRun(ctx, "run-1"); !errors.Is(err, app.ErrTaskRunNotFound) {
			t.Errorf("GetTaskRun() error = %v, want no persisted run", err)
		}
	})

	t.Run("runs in the project path when worktrees are disabled", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{}
		projects := projectConfig("lassie", domain.WorktreeNever)
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		submission, err := submitter.Submit(ctx, "lassie", "quick-fix", input)
		run := submission.Run
		if err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}
		if len(gitClient.inspectedProjects) != 0 {
			t.Error("Inspect() was called although worktrees are disabled")
		}
		if len(gitClient.created) != 0 {
			t.Error("CreateWorktree() was called although worktrees are disabled")
		}
		if run.BaseCommit != "" {
			t.Errorf("base commit = %q, want empty", run.BaseCommit)
		}

		stored, err := store.GetTaskRun(ctx, run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun() unexpected error: %v", err)
		}
		if stored.Status != domain.RunQueued {
			t.Errorf("stored status = %q, want queued", stored.Status)
		}
	})

	t.Run("stores the source with the run", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		projects := projectConfig("lassie", domain.WorktreeNever)
		submitter := app.NewRunSubmitter(store, &fakeGit{}, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		source := "github-personal:kasappeal/lassie#12"
		submission, err := submitter.SubmitRun(ctx, app.SubmitRequest{Project: "lassie", Input: input, Source: source})
		if err != nil {
			t.Fatalf("SubmitRun() unexpected error: %v", err)
		}
		stored, err := store.GetTaskRun(ctx, submission.Run.ID)
		if err != nil {
			t.Fatalf("GetTaskRun() unexpected error: %v", err)
		}
		if submission.Run.Source != source || stored.Source != source {
			t.Errorf("source = %q (stored %q), want %q", submission.Run.Source, stored.Source, source)
		}
	})

	t.Run("rejects a second run on a worktree-less project", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{}
		projects := projectConfig("lassie", domain.WorktreeNever)

		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))
		if _, err := submitter.Submit(ctx, "lassie", "quick-fix", input); err != nil {
			t.Fatalf("first Submit() unexpected error: %v", err)
		}

		submitter = app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-2", "task-2", "step-2", "event-2"))
		_, err := submitter.Submit(ctx, "lassie", "quick-fix", input)
		if !errors.Is(err, app.ErrProjectActiveRun) {
			t.Fatalf("second Submit() error = %v, want app.ErrProjectActiveRun", err)
		}
	})

	t.Run("reports unknown projects and workflows", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{}
		projects := projectConfig("lassie", domain.WorktreeNever)
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		if _, err := submitter.Submit(ctx, "unknown", "quick-fix", input); !errors.Is(err, app.ErrProjectNotFound) {
			t.Errorf("Submit() error = %v, want app.ErrProjectNotFound", err)
		}
		if _, err := submitter.Submit(ctx, "lassie", "missing", input); !errors.Is(err, app.ErrWorkflowNotFound) {
			t.Errorf("Submit() error = %v, want app.ErrWorkflowNotFound", err)
		}
	})

	t.Run("plans one step per parallel group child", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		parallel := fakeWorkflows{"verify": domain.WorkflowSnapshot{
			Version: 1,
			Name:    "verify",
			Steps: []domain.WorkflowStep{{ID: "checks", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
				{ID: "test", Type: domain.StepTypeCommand, Run: "make test"},
				{ID: "lint", Type: domain.StepTypeCommand, Run: "make lint"},
			}}},
		}}
		submitter := app.NewRunSubmitter(store, &fakeGit{}, parallel, projectConfig("lassie", domain.WorktreeNever),
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "step-2", "event-1"))

		submission, err := submitter.Submit(ctx, "lassie", "verify", input)
		if err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}
		steps := submission.Run.Steps
		if len(steps) != 2 || steps[0].StepID != "test" || steps[1].StepID != "lint" {
			t.Errorf("steps = %+v, want the group's children test and lint", steps)
		}
	})

	t.Run("submits prompt-only runs without a workflow", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{
			inspectInfo: domain.GitInfo{CommitSHA: "abc123def", Branch: "main"},
			createInfo: domain.WorktreeInfo{
				Path:      filepath.Join(dir, "worktrees", "run-1"),
				Branch:    "lassie/run-1",
				CommitSHA: "abc123def",
			},
		}
		projects := projectConfig("lassie", domain.WorktreeAuto)
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		submission, err := submitter.Submit(ctx, "lassie", "", "Fix the count of changes")
		if err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}
		run := submission.Run

		if run.Status != domain.RunQueued {
			t.Errorf("run status = %q, want queued", run.Status)
		}
		if run.Workflow.Name != "" || len(run.Steps) != 0 {
			t.Errorf("workflow = %q steps = %v, want a plan-less coordinated run", run.Workflow.Name, run.Steps)
		}
		if run.BaseCommit != "abc123def" {
			t.Errorf("base commit = %q, want the worktree created for coordinated runs too", run.BaseCommit)
		}
		if len(submission.Warnings) != 0 {
			t.Errorf("warnings = %v, want none", submission.Warnings)
		}
	})

	t.Run("creates a run with the workflow preselected", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{}
		projects := projectConfig("lassie", domain.WorktreeNever)
		allowed := projects.Projects["lassie"]
		allowed.Workflows = []string{"quick-fix"}
		projects.Projects["lassie"] = allowed
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		submission, err := submitter.Submit(ctx, "lassie", "quick-fix", input)
		if err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}
		run := submission.Run
		if run.Workflow.Name != "quick-fix" {
			t.Errorf("workflow = %q, want the preselected workflow", run.Workflow.Name)
		}
		if len(run.Steps) != len(snapshot.Steps) {
			t.Errorf("steps = %d, want one pending step per snapshot step", len(run.Steps))
		}
		for _, step := range run.Steps {
			if step.Status != domain.StepPending {
				t.Errorf("step %q status = %q, want pending", step.StepID, step.Status)
			}
		}
		if len(run.Metadata) != 0 {
			t.Errorf("metadata = %v, want none (no role bookkeeping)", run.Metadata)
		}
		if len(submission.Warnings) != 0 {
			t.Errorf("warnings = %v, want none inside the allowlist", submission.Warnings)
		}
	})

	t.Run("warns when the preselected workflow is outside the allowlist", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{}
		projects := projectConfig("lassie", domain.WorktreeNever)
		allowlisted := projects.Projects["lassie"]
		allowlisted.Workflows = []string{"other-plan"}
		projects.Projects["lassie"] = allowlisted
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		submission, err := submitter.Submit(ctx, "lassie", "quick-fix", input)
		if err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}
		if len(submission.Warnings) != 1 || !strings.Contains(submission.Warnings[0], `"quick-fix"`) {
			t.Errorf("warnings = %v, want the out-of-allowlist note", submission.Warnings)
		}
	})

	t.Run("requires task input", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{}
		projects := projectConfig("lassie", domain.WorktreeNever)
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		if _, err := submitter.Submit(ctx, "lassie", "quick-fix", ""); !errors.Is(err, app.ErrTaskInputRequired) {
			t.Fatalf("Submit() error = %v, want ErrTaskInputRequired", err)
		}
	})

	t.Run("derives task title and slug by default and accepts explicit override", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{}
		projects := projectConfig("lassie", domain.WorktreeNever)
		submitter := app.NewRunSubmitter(store, gitClient, workflows, projects,
			filepath.Join(dir, "worktrees"), sequentialIDs("run-1", "task-1", "step-1", "event-1"))

		submission, err := submitter.Submit(ctx, "lassie", "", "Fix the count of changes: it only shows changed programs")
		if err != nil {
			t.Fatalf("Submit() unexpected error: %v", err)
		}
		if submission.Run.Task.Title != "Fix the count of changes" || submission.Run.Task.Slug != "fix-the-count-of-changes" {
			t.Errorf("default title/slug = %q / %q, want Fix the count of changes / fix-the-count-of-changes",
				submission.Run.Task.Title, submission.Run.Task.Slug)
		}

		// Explicit title override
		dir2 := t.TempDir()
		store2 := openTestStore(t, dir2)
		submitter2 := app.NewRunSubmitter(store2, gitClient, workflows, projects,
			filepath.Join(dir2, "worktrees"), sequentialIDs("run-2", "task-2", "step-2", "event-2"))

		submission2, err := submitter2.Submit(ctx, "lassie", "quick-fix", "Long detailed multi-line prompt\nwith steps", "  Custom Concise Title  ")
		if err != nil {
			t.Fatalf("Submit(explicit title) unexpected error: %v", err)
		}
		if submission2.Run.Task.Title != "Custom Concise Title" || submission2.Run.Task.Slug != "custom-concise-title" {
			t.Errorf("explicit title/slug = %q / %q, want Custom Concise Title / custom-concise-title",
				submission2.Run.Task.Title, submission2.Run.Task.Slug)
		}
	})
}

func openTestStore(t *testing.T, dir string) *sqlite.Store {
	t.Helper()

	store, err := sqlite.Open(context.Background(), filepath.Join(dir, "lassie.db"))
	if err != nil {
		t.Fatalf("open test store: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

// projectConfig builds a minimal config with one project and its worktree
// mode. The path is the fake target the fake Inspect records.
func projectConfig(name string, mode domain.WorktreeMode) domain.Config {
	project := domain.Project{Name: name, Path: "/project"}

	switch mode {
	case domain.WorktreeAlways:
		yes := true
		project.Worktree = &yes
	case domain.WorktreeNever:
		no := false
		project.Worktree = &no
	}

	return domain.Config{Version: 1, Projects: map[string]domain.Project{name: project}}
}

func sequentialIDs(ids ...string) func() string {
	position := 0
	return func() string {
		id := ids[position]
		position++
		return id
	}
}

type createCall struct {
	projectPath  string
	baseCommit   string
	runID        string
	worktreesDir string
}

type fakeGit struct {
	inspectPath       string
	inspectedProjects []string
	inspectInfo       domain.GitInfo
	inspectErr        error

	createInfo domain.WorktreeInfo
	createErr  error
	created    []createCall

	removeErr error
	removed   []string
}

func (f *fakeGit) Inspect(ctx context.Context, projectPath string) (domain.GitInfo, error) {
	f.inspectedProjects = append(f.inspectedProjects, projectPath)
	f.inspectPath = projectPath
	return f.inspectInfo, f.inspectErr
}

func (f *fakeGit) GetWorktree(ctx context.Context, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	return domain.WorktreeInfo{}, fmt.Errorf("unexpected GetWorktree call for run %q", runID)
}

func (f *fakeGit) CreateWorktree(ctx context.Context, projectPath, baseCommit, runID, worktreesDir string) (domain.WorktreeInfo, error) {
	f.created = append(f.created, createCall{
		projectPath:  projectPath,
		baseCommit:   baseCommit,
		runID:        runID,
		worktreesDir: worktreesDir,
	})
	return f.createInfo, f.createErr
}

func (f *fakeGit) RemoveWorktree(ctx context.Context, projectPath, runID, worktreesDir string) error {
	f.removed = append(f.removed, runID)
	return f.removeErr
}

type fakeWorkflows map[string]domain.WorkflowSnapshot

func (f fakeWorkflows) Resolve(name string) (domain.WorkflowSnapshot, error) {
	snapshot, ok := f[name]
	if !ok {
		return domain.WorkflowSnapshot{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}
	return snapshot, nil
}

func (f fakeWorkflows) List() ([]string, error) {
	names := make([]string, 0, len(f))
	for name := range f {
		names = append(names, name)
	}
	return names, nil
}
