package app

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kasappeal/lassie/internal/domain"
)

// WorkflowEditor owns workflow catalog reads, config-derived diagnostics,
// save validation, and reload orchestration on top of WorkflowStore.
type WorkflowEditor struct {
	store    WorkflowStore
	config   *ConfigSource
	reloader Reloader
}

func NewWorkflowEditor(store WorkflowStore, config *ConfigSource, reloader Reloader) *WorkflowEditor {
	return &WorkflowEditor{store: store, config: config, reloader: reloader}
}

func (e *WorkflowEditor) Catalog(ctx context.Context) ([]WorkflowDetail, error) {
	entries, err := e.store.Catalog()
	if err != nil {
		return nil, err
	}
	details := make([]WorkflowDetail, 0, len(entries))
	for _, entry := range entries {
		details = append(details, e.decorate(entry))
	}
	return details, nil
}

func (e *WorkflowEditor) Get(ctx context.Context, name string) (WorkflowDetail, error) {
	entry, err := e.store.Get(name)
	if err != nil {
		return WorkflowDetail{}, err
	}
	return e.decorate(entry), nil
}

func (e *WorkflowEditor) Create(ctx context.Context, candidate WorkflowCandidate) (WorkflowDetail, error) {
	if err := e.precheck(candidate); err != nil {
		return WorkflowDetail{}, err
	}
	if e.reloader == nil {
		return WorkflowDetail{}, ErrReloadNotEnabled
	}
	entry, err := e.store.Create(candidate)
	if err != nil {
		return WorkflowDetail{}, err
	}
	return e.reloaded(ctx, entry)
}

func (e *WorkflowEditor) Update(ctx context.Context, candidate WorkflowCandidate, revision string) (WorkflowDetail, error) {
	if err := e.precheck(candidate); err != nil {
		return WorkflowDetail{}, err
	}
	if e.reloader == nil {
		return WorkflowDetail{}, ErrReloadNotEnabled
	}
	entry, err := e.store.Update(candidate, revision)
	if err != nil {
		return WorkflowDetail{}, err
	}
	return e.reloaded(ctx, entry)
}

func (e *WorkflowEditor) Delete(ctx context.Context, name string) error {
	if allowing := e.allowingProjects(name); len(allowing) > 0 {
		return fmt.Errorf("workflow %q %w: %s", name, ErrWorkflowAllowlisted, strings.Join(allowing, ", "))
	}
	return e.store.Delete(name)
}

func (e *WorkflowEditor) precheck(candidate WorkflowCandidate) error {
	if e.config != nil {
		if err := e.config.Current().CheckWorkflowHarnesses(candidate.Steps); err != nil {
			return &ValidationError{Fields: []domain.FieldError{{Field: "steps", Message: err.Error()}}}
		}
		if err := e.config.Current().CheckExecutorProfiles(candidate.Steps); err != nil {
			return &ValidationError{Fields: []domain.FieldError{{Field: "steps", Message: err.Error()}}}
		}
	}
	allowing := e.allowingProjects(candidate.Name)
	if len(allowing) > 0 && strings.TrimSpace(candidate.Description) == "" {
		return &ValidationError{Fields: []domain.FieldError{{
			Field:   "description",
			Message: fmt.Sprintf("required while project(s) %s allowlist this workflow", strings.Join(allowing, ", ")),
		}}}
	}
	return nil
}

func (e *WorkflowEditor) reloaded(ctx context.Context, entry WorkflowFileEntry) (WorkflowDetail, error) {
	if _, err := e.reloader.Reload(ctx); err != nil {
		return WorkflowDetail{}, fmt.Errorf("workflow %q was written but the reload rejected it: %v; the previously active configuration is unchanged", entry.Name, err)
	}
	return e.decorate(entry), nil
}

func (e *WorkflowEditor) decorate(entry WorkflowFileEntry) WorkflowDetail {
	allowing := e.allowingProjects(entry.Name)
	if entry.Diagnostics == nil {
		entry.Diagnostics = []string{}
	}
	if entry.Valid {
		dir := filepath.Dir(entry.Path)
		collectPromptFileDiagnostics(entry.Name, dir, entry.Steps, &entry.Diagnostics)
	}
	entry.AllowingProjects = allowing
	if len(allowing) > 0 && entry.Description == "" {
		entry.Diagnostics = append(entry.Diagnostics, fmt.Sprintf("allowlisted workflow %q: %s", entry.Name, ErrWorkflowUndescribed))
	}
	return WorkflowDetail{WorkflowFileEntry: entry, StepSummary: stepSummary(entry.Steps)}
}

func (e *WorkflowEditor) allowingProjects(name string) []string {
	cfg := e.config.Current()
	allowing := make([]string, 0)
	for projectName, project := range cfg.Projects {
		for _, allowed := range project.Workflows {
			if allowed == name {
				allowing = append(allowing, projectName)
				break
			}
		}
	}
	sort.Strings(allowing)
	return allowing
}

func collectPromptFileDiagnostics(workflowName, dir string, steps []domain.WorkflowStep, diagnostics *[]string) {
	for _, step := range steps {
		collectPromptFileDiagnostics(workflowName, dir, step.Steps, diagnostics)
		if step.PromptFile == "" {
			continue
		}
		path, err := domain.PromptFilePath(dir, step.PromptFile)
		if err != nil {
			*diagnostics = append(*diagnostics, fmt.Sprintf("workflow %q: step %q: %v", workflowName, step.ID, err))
			continue
		}
		if _, err := os.ReadFile(path); err != nil {
			*diagnostics = append(*diagnostics, fmt.Sprintf("workflow %q: read prompt for step %q: %v", workflowName, step.ID, err))
		}
	}
}

func stepSummary(steps []domain.WorkflowStep) string {
	parts := make([]string, 0, len(steps))
	for _, step := range steps {
		if step.Type == domain.StepTypeParallel {
			parts = append(parts, fmt.Sprintf("%s (%d in parallel)", step.ID, len(step.Steps)))
			continue
		}
		parts = append(parts, step.ID)
	}
	return strings.Join(parts, " → ")
}
