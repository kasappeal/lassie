package domain

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

const (
	DefaultMaxParallelRuns      = 2
	DefaultExecutor             = "fake"
	DefaultMaxCoordinatorDeaths = 2
	DefaultCoordinatorCloseTabs = true
)

// Supported executors. "fake" runs the deterministic fake executor; "herdr"
// drives real pi sessions through the Herdr CLI; "herdr-core" drives real pi
// sessions through the herdr-core `hc` CLI; "herdr-app" adds Herdr Desktop
// spaces and tabs on top of herdr-core; "orca" drives terminal sessions through
// the Orca CLI; "t3" drives threads through the T3 Code CLI.
const (
	ExecutorFake      = "fake"
	ExecutorHerdr     = "herdr"
	ExecutorHerdrcore = "herdr-core"
	ExecutorHerdrapp  = "herdr-app"
	ExecutorOrca      = "orca"
	ExecutorT3        = "t3"
)

type Config struct {
	Version      int
	Limits       Limits
	Harnesses    map[string]HarnessProfile
	Defaults     Defaults
	Coordinators map[string]Coordinator
	Projects     map[string]Project
}

type Limits struct {
	MaxParallelRuns int
}

// HarnessProfile is a named way to launch an agent: the harness type that
// selects the launch adapter, plus the model, thinking level, and extra launch
// arguments. Every harness field in the configuration and in workflows names
// a profile.
type HarnessProfile struct {
	Type     string
	Model    string
	Thinking string
	Args     []string
}

// Profile returns the harness profile with the given name.
func (c Config) Profile(name string) (HarnessProfile, error) {
	profile, ok := c.Harnesses[name]
	if !ok {
		return HarnessProfile{}, fmt.Errorf("unknown harness profile %q", name)
	}
	return profile, nil
}

type Defaults struct {
	Harness        string
	Executor       string
	SetupScript    string
	StepScript     string
	TeardownScript string
	Coordinator    CoordinatorDefaults
	Chat           ChatDefaults
}

// ChatDefaults configures the Web UI's chat terminal. An empty Harness means
// chat is not configured.
type ChatDefaults struct {
	Harness string
}

// CoordinatorDefaults are the inherited values for every declared
// coordinator; the loader applies them, so domain code sees resolved fields.
type CoordinatorDefaults struct {
	Harness   string
	MaxDeaths int
	CloseTabs bool
}

// Coordinator is a named manager persona. A project references one by ID;
// an empty project reference means Lassie's built-in default persona, which
// has no entry in the registry.
// MaxDeaths is how many consecutively dead coordinators a run tolerates
// before the run waits for the user.
type Coordinator struct {
	ID         string
	Prompt     string
	PromptFile string
	Harness    string
	MaxDeaths  int
	CloseTabs  bool
}

type Project struct {
	Name           string
	Path           string
	Worktree       *bool
	Coordinator    string
	Workflows      []string
	SetupScript    string
	StepScript     string
	TeardownScript string
}

// WorktreeMode is the resolved worktree setting of a project. WorktreeAuto
// (the zero value) means the setting was not declared: worktrees apply to git
// repositories and git-less projects run directly in their path.
type WorktreeMode int

const (
	WorktreeAuto WorktreeMode = iota
	WorktreeAlways
	WorktreeNever
)

func (p Project) WorktreeMode() WorktreeMode {
	switch {
	case p.Worktree == nil:
		return WorktreeAuto
	case *p.Worktree:
		return WorktreeAlways
	default:
		return WorktreeNever
	}
}

// CloseTabsFor resolves whether step execution tabs are closed on step success
// for the given project: the project's configured coordinator setting when the
// project references one, or the coordinator default otherwise.
func (c Config) CloseTabsFor(project string) bool {
	if p, ok := c.Projects[project]; ok && p.Coordinator != "" {
		if coordinator, ok := c.Coordinators[p.Coordinator]; ok {
			return coordinator.CloseTabs
		}
	}
	return c.Defaults.Coordinator.CloseTabs
}

// checkProfile rejects a harness profile name that is not configured.
func (c Config) checkProfile(where, name string) error {
	if _, err := c.Profile(name); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	return nil
}

// ProfileNames returns the names of the configured harness profiles, sorted.
func (c Config) ProfileNames() []string {
	names := make([]string, 0, len(c.Harnesses))
	for name := range c.Harnesses {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// CheckWorkflowHarnesses reports the steps of a workflow whose harness is not
// a configured profile. Workflow validation cannot see config.yaml, so this
// runs wherever a workflow meets a configuration.
func (c Config) CheckWorkflowHarnesses(steps []WorkflowStep) error {
	for _, step := range steps {
		if step.Harness != "" {
			if _, err := c.Profile(step.Harness); err != nil {
				return fmt.Errorf("step %q: %w", step.ID, err)
			}
		}
		if err := c.CheckWorkflowHarnesses(step.Steps); err != nil {
			return err
		}
	}
	return nil
}

// CheckExecutorProfiles enforces the harness profile limits of the selected
// executor for every profile a run can launch: the defaults, named
// coordinators, and the given workflow steps. Chat profiles are excluded
// because chat is a direct child of the service and ignores the executor.
func (c Config) CheckExecutorProfiles(steps []WorkflowStep) error {
	if c.Defaults.Executor != ExecutorT3 {
		return nil
	}
	var names []string
	if c.Defaults.Harness != "" {
		names = append(names, c.Defaults.Harness)
	}
	if c.Defaults.Coordinator.Harness != "" {
		names = append(names, c.Defaults.Coordinator.Harness)
	}
	coordinatorIDs := make([]string, 0, len(c.Coordinators))
	for id := range c.Coordinators {
		coordinatorIDs = append(coordinatorIDs, id)
	}
	sort.Strings(coordinatorIDs)
	for _, id := range coordinatorIDs {
		if name := c.Coordinators[id].Harness; name != "" {
			names = append(names, name)
		}
	}
	var collect func([]WorkflowStep)
	collect = func(workflowSteps []WorkflowStep) {
		for _, step := range workflowSteps {
			if step.Harness != "" {
				names = append(names, step.Harness)
			}
			collect(step.Steps)
		}
	}
	collect(steps)
	for _, name := range names {
		profile, ok := c.Harnesses[name]
		if !ok {
			continue
		}
		if len(profile.Args) > 0 {
			return fmt.Errorf("harness profile %q: args are terminal flags and are not supported under the t3 executor (T3 owns the agent's permissions and tools)", name)
		}
		if profile.Type == "pi" && profile.Thinking != "" {
			return fmt.Errorf("harness profile %q: pi thinking is not supported under the t3 executor", name)
		}
	}
	return nil
}

func (c Config) Validate() error {
	if c.Version != 1 {
		return fmt.Errorf("config version must be 1, got %d", c.Version)
	}
	if c.Limits.MaxParallelRuns < 1 {
		return fmt.Errorf("max_parallel_runs must be at least 1, got %d", c.Limits.MaxParallelRuns)
	}
	if len(c.Harnesses) == 0 {
		return fmt.Errorf("harnesses: at least one harness profile is required")
	}
	for name, profile := range c.Harnesses {
		if name == "" {
			return fmt.Errorf("harnesses: profile name is required")
		}
		if err := ValidateHarness(profile.Type, profile.Thinking); err != nil {
			return fmt.Errorf("harness profile %q: %w", name, err)
		}
	}
	if c.Defaults.Harness == "" {
		return fmt.Errorf("default harness is required")
	}
	if c.Defaults.Executor == "" {
		return fmt.Errorf("default executor is required")
	}
	switch c.Defaults.Executor {
	case ExecutorFake, ExecutorHerdr, ExecutorHerdrcore, ExecutorHerdrapp, ExecutorOrca, ExecutorT3:
	default:
		return fmt.Errorf("default executor must be %q, %q, %q, %q, %q, or %q, got %q", ExecutorFake, ExecutorHerdr, ExecutorHerdrcore, ExecutorHerdrapp, ExecutorOrca, ExecutorT3, c.Defaults.Executor)
	}
	if err := c.checkProfile("defaults", c.Defaults.Harness); err != nil {
		return err
	}
	if c.Defaults.Chat.Harness != "" {
		if err := c.checkProfile("default chat", c.Defaults.Chat.Harness); err != nil {
			return err
		}
	}
	if len(c.Projects) == 0 {
		return fmt.Errorf("at least one project is required")
	}
	if c.Defaults.Coordinator.Harness == "" {
		return fmt.Errorf("default coordinator harness is required")
	}
	if err := c.checkProfile("default coordinator", c.Defaults.Coordinator.Harness); err != nil {
		return err
	}
	if c.Defaults.Coordinator.MaxDeaths < 1 {
		return fmt.Errorf("default coordinator max_deaths must be at least 1, got %d", c.Defaults.Coordinator.MaxDeaths)
	}
	for id, coordinator := range c.Coordinators {
		if id == "" {
			return fmt.Errorf("coordinator id is required")
		}
		if (coordinator.Prompt == "") == (coordinator.PromptFile == "") {
			return fmt.Errorf("coordinator %q: exactly one of prompt or prompt_file is required", id)
		}
		if filepath.IsAbs(coordinator.PromptFile) {
			return fmt.Errorf("coordinator %q: prompt_file must be relative to the config file", id)
		}
		if coordinator.Harness == "" {
			return fmt.Errorf("coordinator %q: harness is required", id)
		}
		if err := c.checkProfile(fmt.Sprintf("coordinator %q", id), coordinator.Harness); err != nil {
			return err
		}
		if coordinator.MaxDeaths < 1 {
			return fmt.Errorf("coordinator %q: max_deaths must be at least 1, got %d", id, coordinator.MaxDeaths)
		}
	}
	for name, project := range c.Projects {
		if name == "" {
			return fmt.Errorf("project name is required")
		}
		if project.Path == "" {
			return fmt.Errorf("project %q: path is required", name)
		}
		if !filepath.IsAbs(project.Path) {
			return fmt.Errorf("project %q: path must be absolute, got %q", name, project.Path)
		}
		if project.Coordinator != "" {
			if _, ok := c.Coordinators[project.Coordinator]; !ok {
				return fmt.Errorf("project %q: references unknown coordinator %q", name, project.Coordinator)
			}
		}
		for field, script := range map[string]string{
			"setup_script":    project.SetupScript,
			"step_script":     project.StepScript,
			"teardown_script": project.TeardownScript,
		} {
			if script != "" && !filepath.IsAbs(script) {
				return fmt.Errorf("project %q: %s must resolve to an absolute path, got %q", name, field, script)
			}
		}
		if c.Defaults.Executor == ExecutorT3 && project.StepScript != "" {
			return fmt.Errorf("project %q: step_script is not supported under the t3 executor", name)
		}
		seen := make(map[string]bool, len(project.Workflows))
		for _, workflow := range project.Workflows {
			if workflow == "" {
				return fmt.Errorf("project %q: workflow names in the allowlist must not be empty", name)
			}
			if seen[workflow] {
				return fmt.Errorf("project %q: workflow %q appears twice in the allowlist", name, workflow)
			}
			seen[workflow] = true
		}
	}
	if err := c.CheckExecutorProfiles(nil); err != nil {
		return err
	}
	return nil
}

// ProjectFieldErrors collects validation violations for every project in
// sorted name order. It does not include config-level defaults or coordinator
// definition checks; those stay in Validate.
func (c Config) ProjectFieldErrors() []FieldError {
	names := make([]string, 0, len(c.Projects))
	for name := range c.Projects {
		names = append(names, name)
	}
	sort.Strings(names)

	var errs []FieldError
	add := func(name, field, format string, args ...any) {
		errs = append(errs, FieldError{
			Field:   fmt.Sprintf("projects.%s.%s", name, field),
			Message: fmt.Sprintf(format, args...),
		})
	}
	for _, name := range names {
		project := c.Projects[name]
		if name == "" {
			add(name, "name", "project name is required")
		} else {
			if strings.TrimSpace(name) != name {
				add(name, "name", "project name must not have leading or trailing spaces")
			}
			if strings.Contains(name, "/") {
				add(name, "name", "project name must not contain %q", "/")
			}
		}
		if project.Path == "" {
			add(name, "path", "project %q: path is required", name)
		} else if !filepath.IsAbs(project.Path) {
			add(name, "path", "project %q: path must be absolute, got %q", name, project.Path)
		}
		if project.Coordinator != "" {
			if _, ok := c.Coordinators[project.Coordinator]; !ok {
				add(name, "coordinator", "project %q: references unknown coordinator %q", name, project.Coordinator)
			}
		}
		seen := make(map[string]bool, len(project.Workflows))
		for index, workflow := range project.Workflows {
			field := fmt.Sprintf("workflows[%d]", index)
			if workflow == "" {
				add(name, field, "project %q: workflow names in the allowlist must not be empty", name)
				continue
			}
			if seen[workflow] {
				add(name, field, "project %q: workflow %q appears twice in the allowlist", name, workflow)
				continue
			}
			seen[workflow] = true
		}
		for _, script := range []struct {
			field string
			value string
		}{
			{"setup_script", project.SetupScript},
			{"step_script", project.StepScript},
			{"teardown_script", project.TeardownScript},
		} {
			if script.value != "" && !filepath.IsAbs(script.value) {
				add(name, script.field, "project %q: %s must resolve to an absolute path, got %q", name, script.field, script.value)
			}
		}
	}
	return errs
}
