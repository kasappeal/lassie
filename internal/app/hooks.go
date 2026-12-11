package app

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/kasappeal/lassie/internal/domain"
)

// ExecLifecycleHookRunner runs setup_script and teardown_script as OS child
// processes with the run's LASSIE_* environment variables.
type ExecLifecycleHookRunner struct{}

func (ExecLifecycleHookRunner) RunHook(ctx context.Context, scriptPath, workDir string, env LifecycleHookEnv) error {
	cmd := exec.CommandContext(ctx, scriptPath)
	if workDir != "" {
		if info, err := os.Stat(workDir); err == nil && info.IsDir() {
			cmd.Dir = workDir
		} else if info, err := os.Stat(env.ProjectPath); err == nil && info.IsDir() {
			cmd.Dir = env.ProjectPath
		}
	}
	cmd.Env = append(os.Environ(),
		"LASSIE_RUN_ID="+env.RunID,
		"LASSIE_PROJECT="+env.Project,
		"LASSIE_PROJECT_PATH="+env.ProjectPath,
		"LASSIE_RUN_DIR="+env.RunDir,
		"LASSIE_RUN_SCRATCH="+env.ScratchDir,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		trimmed := bytes.TrimSpace(output)
		if len(trimmed) > 0 {
			return fmt.Errorf("%s: %w: %s", scriptPath, err, trimmed)
		}
		return fmt.Errorf("%s: %w", scriptPath, err)
	}
	return nil
}

func resolveRunDir(projects domain.Config, worktreesDir string, run domain.TaskRun) (domain.Project, string, error) {
	project, ok := projects.Projects[run.Project]
	if !ok {
		return domain.Project{}, "", fmt.Errorf("%w: %q", ErrProjectNotFound, run.Project)
	}
	if run.BaseCommit != "" && worktreesDir != "" {
		return project, filepath.Join(worktreesDir, run.ID), nil
	}
	return project, project.Path, nil
}

func runSetupHook(ctx context.Context, runner LifecycleHookRunner, projects domain.Config, run domain.TaskRun, runDir, scratchDir string) error {
	if runner == nil {
		return nil
	}
	project, ok := projects.Projects[run.Project]
	if !ok || project.SetupScript == "" {
		return nil
	}
	return runner.RunHook(ctx, project.SetupScript, runDir, LifecycleHookEnv{
		RunID:       run.ID,
		Project:     run.Project,
		ProjectPath: project.Path,
		RunDir:      runDir,
		ScratchDir:  scratchDir,
	})
}

func runTeardownHook(ctx context.Context, runner LifecycleHookRunner, projects domain.Config, worktreesDir string, run domain.TaskRun) error {
	if runner == nil {
		return nil
	}
	project, runDir, err := resolveRunDir(projects, worktreesDir, run)
	if err != nil || project.TeardownScript == "" {
		return nil
	}
	return runner.RunHook(ctx, project.TeardownScript, runDir, LifecycleHookEnv{
		RunID:       run.ID,
		Project:     run.Project,
		ProjectPath: project.Path,
		RunDir:      runDir,
		ScratchDir:  runScratchDir(worktreesDir, run.ID),
	})
}

// ScratchDir is a run's shared scratch directory: the one writable place every
// session and every command of the run can be given at the same absolute path,
// surviving step sessions and sandbox restarts. It lives beside the artifacts
// and worktrees, so deleting the run reclaims it.
func ScratchDir(dataDir, runID string) string {
	return filepath.Join(dataDir, "scratch", runID)
}

// runScratchDir derives a run's scratch directory from the worktrees
// directory's parent (the data dir); empty when there is no data dir.
func runScratchDir(worktreesDir, runID string) string {
	if worktreesDir == "" {
		return ""
	}
	return ScratchDir(filepath.Dir(worktreesDir), runID)
}
