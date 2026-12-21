package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/kasappeal/lassie/internal/domain"
)

// ConfigLoader reads and validates configuration from disk.
type ConfigLoader func(path string) (domain.Config, error)

// ReloadOutcome summarizes the active configuration after a successful reload.
type ReloadOutcome struct {
	MaxParallelRuns int
	Projects        []string
	Workflows       []string
}

// ConfigReloader reloads config.yaml and validates every workflow definition
// on disk before applying the new configuration atomically.
type ConfigReloader struct {
	configPath string
	load       ConfigLoader
	source     *ConfigSource
	workflows  WorkflowSource
	scheduler  *RunScheduler
}

// NewConfigReloader wires the live reload use case.
func NewConfigReloader(
	configPath string,
	load ConfigLoader,
	source *ConfigSource,
	workflows WorkflowSource,
	scheduler *RunScheduler,
) *ConfigReloader {
	return &ConfigReloader{
		configPath: configPath,
		load:       load,
		source:     source,
		workflows:  workflows,
		scheduler:  scheduler,
	}
}

// Reload validates config.yaml, coordinator prompt files, and all workflow
// files on disk. If every check passes, it swaps the active configuration and
// updates the scheduler's concurrency limit, offering any newly available
// capacity to queued runs. Any failure returns the error and changes nothing.
func (r *ConfigReloader) Reload(ctx context.Context) (ReloadOutcome, error) {
	if r.load == nil {
		return ReloadOutcome{}, fmt.Errorf("no config loader configured")
	}

	loaded, err := r.load(r.configPath)
	if err != nil {
		return ReloadOutcome{}, err
	}

	current := r.source.Current()
	if current.Defaults.Executor != "" && loaded.Defaults.Executor != current.Defaults.Executor {
		return ReloadOutcome{}, fmt.Errorf(
			"defaults.executor cannot be changed by reload (running %q, config has %q); restart the service to switch executors",
			current.Defaults.Executor, loaded.Defaults.Executor,
		)
	}

	configDir := filepath.Dir(r.configPath)
	if err := validateLoaded(configDir, loaded, r.workflows); err != nil {
		return ReloadOutcome{}, err
	}

	projectNames := make([]string, 0, len(loaded.Projects))
	for name := range loaded.Projects {
		projectNames = append(projectNames, name)
	}
	sort.Strings(projectNames)
	workflowNames := []string{}
	if r.workflows != nil {
		names, err := r.workflows.List()
		if err != nil {
			return ReloadOutcome{}, err
		}
		sort.Strings(names)
		workflowNames = names
	}

	if r.source != nil {
		r.source.Replace(loaded)
	}
	if r.scheduler != nil {
		r.scheduler.SetMaxParallelRuns(loaded.Limits.MaxParallelRuns)
		if err := r.scheduler.ProcessQueued(ctx); err != nil {
			return ReloadOutcome{}, fmt.Errorf("process queued runs after reload: %w", err)
		}
	}

	return ReloadOutcome{
		MaxParallelRuns: loaded.Limits.MaxParallelRuns,
		Projects:        projectNames,
		Workflows:       workflowNames,
	}, nil
}

// validateLoaded checks the reload rules for a loaded configuration:
// configuration validity, coordinator prompt files, every workflow definition,
// and that every allowlisted workflow exists and has a description.
func validateLoaded(configDir string, cfg domain.Config, workflows WorkflowSource) error {
	if err := cfg.Validate(); err != nil {
		return err
	}

	coordinatorIDs := make([]string, 0, len(cfg.Coordinators))
	for id := range cfg.Coordinators {
		coordinatorIDs = append(coordinatorIDs, id)
	}
	sort.Strings(coordinatorIDs)
	for _, id := range coordinatorIDs {
		coordinator := cfg.Coordinators[id]
		if coordinator.PromptFile == "" {
			continue
		}
		promptPath := filepath.Join(configDir, coordinator.PromptFile)
		if _, err := os.ReadFile(promptPath); err != nil {
			return fmt.Errorf("coordinator %q: read prompt_file %q: %w", id, coordinator.PromptFile, err)
		}
	}

	resolvedWorkflows := map[string]domain.WorkflowSnapshot{}
	if workflows != nil {
		names, err := workflows.List()
		if err != nil {
			return err
		}
		sort.Strings(names)
		for _, name := range names {
			snapshot, err := workflows.Resolve(name)
			if err != nil {
				return fmt.Errorf("workflow %q: %w", name, err)
			}
			if err := cfg.CheckWorkflowHarnesses(snapshot.Steps); err != nil {
				return fmt.Errorf("workflow %q: %w", name, err)
			}
			if err := cfg.CheckExecutorProfiles(snapshot.Steps); err != nil {
				return fmt.Errorf("workflow %q: %w", name, err)
			}
			resolvedWorkflows[name] = snapshot
		}
	}

	projectNames := make([]string, 0, len(cfg.Projects))
	for name := range cfg.Projects {
		projectNames = append(projectNames, name)
	}
	sort.Strings(projectNames)
	for _, projectName := range projectNames {
		project := cfg.Projects[projectName]
		for _, allowed := range project.Workflows {
			snapshot, ok := resolvedWorkflows[allowed]
			if !ok {
				return fmt.Errorf("project %q: allowlisted workflow %q does not exist", projectName, allowed)
			}
			if snapshot.Description == "" {
				return fmt.Errorf("project %q: allowlisted workflow %q has no description", projectName, allowed)
			}
		}
	}
	return nil
}
