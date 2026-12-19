package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/kasappeal/lassie/internal/domain"
)

// ProjectAllowlistEntry is one allowlisted workflow with its catalog
// description for the project detail view.
type ProjectAllowlistEntry struct {
	Name        string
	Description string
}

// ProjectInheritedDefaults are the config defaults a project inherits when
// its own fields are empty.
type ProjectInheritedDefaults struct {
	SetupScript    string
	StepScript     string
	TeardownScript string
	Coordinator    string
	WorktreeMode   string
}

// ProjectDetail is a project file entry plus derived catalog information.
type ProjectDetail struct {
	ProjectFileEntry
	AllowlistDetails  []ProjectAllowlistEntry
	InheritedDefaults ProjectInheritedDefaults
}

// ProjectEditor owns project catalog reads, diagnostics, candidate
// validation, and reload orchestration on top of ProjectStore.
type ProjectEditor struct {
	store     ProjectStore
	config    *ConfigSource
	reloader  Reloader
	workflows WorkflowSource
	counter   ActiveRunCounter
}

func NewProjectEditor(store ProjectStore, config *ConfigSource, reloader Reloader, workflows WorkflowSource, counter ActiveRunCounter) *ProjectEditor {
	return &ProjectEditor{store: store, config: config, reloader: reloader, workflows: workflows, counter: counter}
}

func (e *ProjectEditor) Catalog(ctx context.Context) ([]ProjectDetail, error) {
	entries, err := e.store.Catalog()
	if err != nil {
		return nil, err
	}
	details := make([]ProjectDetail, 0, len(entries))
	for _, entry := range entries {
		detail, err := e.decorate(ctx, entry)
		if err != nil {
			return nil, err
		}
		details = append(details, detail)
	}
	return details, nil
}

func (e *ProjectEditor) Get(ctx context.Context, name string) (ProjectDetail, error) {
	entry, err := e.store.Get(name)
	if err != nil {
		return ProjectDetail{}, err
	}
	return e.decorate(ctx, entry)
}

func (e *ProjectEditor) Create(ctx context.Context, candidate ProjectCandidate) (ProjectDetail, error) {
	if err := e.precheck(candidate); err != nil {
		return ProjectDetail{}, err
	}
	if e.reloader == nil {
		return ProjectDetail{}, ErrReloadNotEnabled
	}
	entry, err := e.store.Create(candidate)
	if err != nil {
		return ProjectDetail{}, err
	}
	return e.reloaded(ctx, entry)
}

func (e *ProjectEditor) Update(ctx context.Context, candidate ProjectCandidate, revision string) (ProjectDetail, error) {
	if err := e.precheck(candidate); err != nil {
		return ProjectDetail{}, err
	}
	if e.reloader == nil {
		return ProjectDetail{}, ErrReloadNotEnabled
	}
	entry, err := e.store.Update(candidate, revision)
	if err != nil {
		return ProjectDetail{}, err
	}
	return e.reloaded(ctx, entry)
}

func (e *ProjectEditor) Delete(ctx context.Context, name, revision string) error {
	if e.reloader == nil {
		return ErrReloadNotEnabled
	}
	if err := e.store.Delete(name, revision); err != nil {
		return err
	}
	if _, err := e.reloader.Reload(ctx); err != nil {
		return fmt.Errorf("config entry for project %q was written but the reload rejected it: %v; the previously active configuration is unchanged", name, err)
	}
	return nil
}

func (e *ProjectEditor) precheck(candidate ProjectCandidate) error {
	base := e.config.Current()
	project := projectFromCandidate(candidate, base.Defaults)
	candidateCfg := domain.Config{
		Coordinators: base.Coordinators,
		Projects:     map[string]domain.Project{candidate.Name: project},
	}
	fieldErrs := candidateCfg.ProjectFieldErrors()

	if e.workflows != nil {
		names, err := e.workflows.List()
		if err != nil {
			return err
		}
		inCatalog := make(map[string]bool, len(names))
		for _, name := range names {
			inCatalog[name] = true
		}
		seen := map[string]bool{}
		for index, name := range candidate.Workflows {
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			field := fmt.Sprintf("projects.%s.workflows[%d]", candidate.Name, index)
			if !inCatalog[name] {
				fieldErrs = append(fieldErrs, domain.FieldError{Field: field, Message: fmt.Sprintf("workflow %q does not exist", name)})
				continue
			}
			snapshot, err := e.workflows.Resolve(name)
			if err != nil {
				fieldErrs = append(fieldErrs, domain.FieldError{Field: field, Message: fmt.Sprintf("workflow %q: %v", name, err)})
				continue
			}
			if snapshot.Description == "" {
				fieldErrs = append(fieldErrs, domain.FieldError{Field: field, Message: fmt.Sprintf("workflow %q has no description", name)})
			}
		}
	}

	if len(fieldErrs) > 0 {
		return &ValidationError{Fields: fieldErrs}
	}

	// Run the shared reload validation rules on the resulting config when a
	// valid active config and config directory are available.
	if e.workflows != nil && base.Version == 1 && base.Validate() == nil {
		if dir := e.configDir(); dir != "" {
			full := base
			full.Projects = make(map[string]domain.Project, len(base.Projects)+1)
			for name, existing := range base.Projects {
				full.Projects[name] = existing
			}
			full.Projects[candidate.Name] = project
			if err := validateLoaded(dir, full, e.workflows); err != nil {
				return &ValidationError{Fields: []domain.FieldError{{
					Field:   fmt.Sprintf("projects.%s", candidate.Name),
					Message: err.Error(),
				}}}
			}
		}
	}
	return nil
}

func (e *ProjectEditor) configDir() string {
	entries, err := e.store.Catalog()
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.ConfigPath != "" {
			return filepath.Dir(entry.ConfigPath)
		}
	}
	return ""
}

func projectFromCandidate(candidate ProjectCandidate, defaults domain.Defaults) domain.Project {
	path := candidate.Path
	if path != "" {
		path = filepath.Clean(path)
	}
	setup := defaults.SetupScript
	if candidate.SetupScript != "" {
		setup = resolveCandidateScript(path, candidate.SetupScript)
	}
	step := defaults.StepScript
	if candidate.StepScript != "" {
		step = resolveCandidateScript(path, candidate.StepScript)
	}
	teardown := defaults.TeardownScript
	if candidate.TeardownScript != "" {
		teardown = resolveCandidateScript(path, candidate.TeardownScript)
	}
	return domain.Project{
		Name:           candidate.Name,
		Path:           path,
		Worktree:       candidate.Worktree,
		Coordinator:    candidate.Coordinator,
		Workflows:      candidate.Workflows,
		SetupScript:    setup,
		StepScript:     step,
		TeardownScript: teardown,
	}
}

func resolveCandidateScript(projectPath, script string) string {
	if script == "" {
		return ""
	}
	if filepath.IsAbs(script) {
		return filepath.Clean(script)
	}
	if !filepath.IsAbs(projectPath) {
		return script
	}
	return filepath.Join(projectPath, script)
}

func (e *ProjectEditor) reloaded(ctx context.Context, entry ProjectFileEntry) (ProjectDetail, error) {
	if _, err := e.reloader.Reload(ctx); err != nil {
		return ProjectDetail{}, fmt.Errorf("config entry for project %q was written but the reload rejected it: %v; the previously active configuration is unchanged", entry.Name, err)
	}
	return e.decorate(ctx, entry)
}

func (e *ProjectEditor) decorate(ctx context.Context, entry ProjectFileEntry) (ProjectDetail, error) {
	if entry.Diagnostics == nil {
		entry.Diagnostics = []string{}
	} else {
		entry.Diagnostics = append([]string{}, entry.Diagnostics...)
	}
	if entry.Workflows == nil {
		entry.Workflows = []string{}
	}
	if entry.Path != "" {
		if _, err := os.Stat(entry.Path); err != nil {
			entry.Diagnostics = append(entry.Diagnostics, fmt.Sprintf("project %q: path %q is not accessible: %v", entry.Name, entry.Path, err))
		}
	}

	defaults := e.config.Current().Defaults
	detail := ProjectDetail{
		ProjectFileEntry: entry,
		AllowlistDetails: []ProjectAllowlistEntry{},
		InheritedDefaults: ProjectInheritedDefaults{
			SetupScript:    defaults.SetupScript,
			StepScript:     defaults.StepScript,
			TeardownScript: defaults.TeardownScript,
			Coordinator:    "",
			WorktreeMode:   "auto",
		},
	}

	if e.workflows != nil {
		names, err := e.workflows.List()
		if err != nil {
			return ProjectDetail{}, err
		}
		inCatalog := make(map[string]bool, len(names))
		for _, name := range names {
			inCatalog[name] = true
		}
		for _, name := range entry.Workflows {
			item := ProjectAllowlistEntry{Name: name}
			if !inCatalog[name] {
				detail.Diagnostics = append(detail.Diagnostics, fmt.Sprintf("project %q: allowlisted workflow %q does not exist", entry.Name, name))
				detail.AllowlistDetails = append(detail.AllowlistDetails, item)
				continue
			}
			snapshot, err := e.workflows.Resolve(name)
			if err != nil {
				detail.Diagnostics = append(detail.Diagnostics, fmt.Sprintf("project %q: allowlisted workflow %q: %v", entry.Name, name, err))
				detail.AllowlistDetails = append(detail.AllowlistDetails, item)
				continue
			}
			item.Description = snapshot.Description
			if snapshot.Description == "" {
				detail.Diagnostics = append(detail.Diagnostics, fmt.Sprintf("project %q: allowlisted workflow %q has no description", entry.Name, name))
			}
			detail.AllowlistDetails = append(detail.AllowlistDetails, item)
		}
	}

	if e.counter != nil {
		count, err := e.counter.CountActiveRunsByProject(ctx, entry.Name)
		if err != nil {
			return ProjectDetail{}, err
		}
		detail.ActiveRuns = count
	}
	detail.Diagnostics = append([]string{}, detail.Diagnostics...)
	return detail, nil
}
