package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
	"gopkg.in/yaml.v3"
)

var _ app.WorkflowStore = Directory{}

// Catalog returns every workflow file in the directory, including invalid
// files (with valid false and the load error as a diagnostic).
func (d Directory) Catalog() ([]app.WorkflowFileEntry, error) {
	files, err := os.ReadDir(d.dir)
	if err != nil {
		return nil, fmt.Errorf("list workflows in %q: %w", d.dir, err)
	}
	names := make([]string, 0, len(files))
	for _, file := range files {
		if file.IsDir() || filepath.Ext(file.Name()) != ".yaml" {
			continue
		}
		names = append(names, strings.TrimSuffix(file.Name(), ".yaml"))
	}
	sort.Strings(names)

	entries := make([]app.WorkflowFileEntry, 0, len(names))
	for _, name := range names {
		entry, err := d.entry(name)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Get returns one workflow file entry; unknown or invalid names are reported
// through app.ErrWorkflowNotFound.
func (d Directory) Get(name string) (app.WorkflowFileEntry, error) {
	if !workflowNamePattern.MatchString(name) {
		return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}
	entry, err := d.entry(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
		}
		return app.WorkflowFileEntry{}, err
	}
	return entry, nil
}

func (d Directory) entry(name string) (app.WorkflowFileEntry, error) {
	path := filepath.Join(d.dir, name+".yaml")
	raw, err := os.ReadFile(path)
	if err != nil {
		return app.WorkflowFileEntry{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return app.WorkflowFileEntry{}, err
	}

	entry := app.WorkflowFileEntry{
		Name:             name,
		Path:             path,
		Revision:         revisionOf(raw),
		Modified:         info.ModTime().UTC().Format(time.RFC3339),
		Diagnostics:      []string{},
		AllowingProjects: []string{},
	}
	loaded, loadErr := Load(path)
	if loadErr != nil {
		entry.Diagnostics = append(entry.Diagnostics, loadErr.Error())
		return entry, nil
	}
	entry.Valid = true
	entry.Description = loaded.Description
	entry.Steps = loaded.Steps
	return entry, nil
}

// Create validates and atomically writes a new workflow file.
func (d Directory) Create(candidate app.WorkflowCandidate) (app.WorkflowFileEntry, error) {
	data, err := d.candidateYAML(candidate)
	if err != nil {
		return app.WorkflowFileEntry{}, err
	}
	if !workflowNamePattern.MatchString(candidate.Name) {
		return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowNameInvalid, candidate.Name)
	}
	if err := os.MkdirAll(d.dir, 0o755); err != nil {
		return app.WorkflowFileEntry{}, fmt.Errorf("create workflow directory %q: %w", d.dir, err)
	}
	path := filepath.Join(d.dir, candidate.Name+".yaml")
	if _, err := os.Stat(path); err == nil {
		return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowExists, candidate.Name)
	} else if !errors.Is(err, os.ErrNotExist) {
		return app.WorkflowFileEntry{}, err
	}
	if err := d.writeAtomic(candidate.Name, data); err != nil {
		return app.WorkflowFileEntry{}, err
	}
	return d.Get(candidate.Name)
}

// Update validates the candidate, checks the revision, and atomically writes
// the workflow file. A revision mismatch leaves the file untouched.
func (d Directory) Update(candidate app.WorkflowCandidate, revision string) (app.WorkflowFileEntry, error) {
	if !workflowNamePattern.MatchString(candidate.Name) {
		return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, candidate.Name)
	}
	data, err := d.candidateYAML(candidate)
	if err != nil {
		return app.WorkflowFileEntry{}, err
	}
	path := filepath.Join(d.dir, candidate.Name+".yaml")
	current, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return app.WorkflowFileEntry{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, candidate.Name)
		}
		return app.WorkflowFileEntry{}, err
	}
	if revisionOf(current) != revision {
		return app.WorkflowFileEntry{}, fmt.Errorf("workflow %q %w", candidate.Name, app.ErrWorkflowStale)
	}
	if err := d.writeAtomic(candidate.Name, data); err != nil {
		return app.WorkflowFileEntry{}, err
	}
	return d.Get(candidate.Name)
}

// Delete removes one workflow file.
func (d Directory) Delete(name string) error {
	if !workflowNamePattern.MatchString(name) {
		return fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}
	if err := os.Remove(filepath.Join(d.dir, name+".yaml")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
		}
		return err
	}
	return nil
}

func (d Directory) candidateYAML(candidate app.WorkflowCandidate) ([]byte, error) {
	steps, fieldErrs := normalizeCandidateSteps(candidate.Steps, "steps")
	workflow := domain.Workflow{
		Version:     1,
		Name:        candidate.Name,
		Description: candidate.Description,
		Steps:       steps,
	}
	fieldErrs = append(fieldErrs, workflow.FieldErrors()...)
	if len(fieldErrs) > 0 {
		return nil, &app.ValidationError{Fields: fieldErrs}
	}

	if promptErrs := checkPromptFiles(d.dir, steps, "steps"); len(promptErrs) > 0 {
		return nil, &app.ValidationError{Fields: promptErrs}
	}

	raw := saveWorkflow{
		Version:     1,
		Name:        candidate.Name,
		Description: candidate.Description,
		Steps:       saveSteps(steps),
	}
	data, err := yaml.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("marshal workflow %q: %w", candidate.Name, err)
	}
	return data, nil
}

func normalizeCandidateSteps(raw []domain.WorkflowStep, prefix string) ([]domain.WorkflowStep, []domain.FieldError) {
	steps := make([]domain.WorkflowStep, 0, len(raw))
	var errs []domain.FieldError
	for index, step := range raw {
		base := fmt.Sprintf("%s[%d]", prefix, index)
		if step.Type == domain.StepTypeParallel {
			if step.MaxAttempts != 0 {
				errs = append(errs, domain.FieldError{
					Field:   base + ".max_attempts",
					Message: fmt.Sprintf("step %q: max_attempts belongs on the group's children, not on the group", step.ID),
				})
			}
			step.MaxAttempts = 0
		} else {
			switch {
			case step.MaxAttempts < 0:
				errs = append(errs, domain.FieldError{
					Field:   base + ".max_attempts",
					Message: fmt.Sprintf("step %q: max_attempts must be at least 1, got %d", step.ID, step.MaxAttempts),
				})
				step.MaxAttempts = 0
			case step.MaxAttempts == 0:
				step.MaxAttempts = domain.DefaultMaxStepAttempts
			}
		}
		if len(step.Steps) > 0 {
			children, childErrs := normalizeCandidateSteps(step.Steps, base+".steps")
			step.Steps = children
			errs = append(errs, childErrs...)
		}
		steps = append(steps, step)
	}
	return steps, errs
}

func checkPromptFiles(dir string, steps []domain.WorkflowStep, prefix string) []domain.FieldError {
	var errs []domain.FieldError
	for index, step := range steps {
		base := fmt.Sprintf("%s[%d]", prefix, index)
		if len(step.Steps) > 0 {
			errs = append(errs, checkPromptFiles(dir, step.Steps, base+".steps")...)
		}
		if step.PromptFile == "" {
			continue
		}
		path, pathErr := domain.PromptFilePath(dir, step.PromptFile)
		if pathErr != nil {
			errs = append(errs, domain.FieldError{
				Field:   base + ".prompt_file",
				Message: fmt.Sprintf("step %q: %v", step.ID, pathErr),
			})
			continue
		}
		if _, err := os.ReadFile(path); err != nil {
			errs = append(errs, domain.FieldError{
				Field:   base + ".prompt_file",
				Message: fmt.Sprintf("read prompt for step %q: %v", step.ID, err),
			})
		}
	}
	return errs
}

type saveWorkflow struct {
	Version     int        `yaml:"version"`
	Name        string     `yaml:"name"`
	Description string     `yaml:"description,omitempty"`
	Steps       []saveStep `yaml:"steps"`
}

type saveStep struct {
	ID      string `yaml:"id"`
	Type    string `yaml:"type"`
	Harness string `yaml:"harness,omitempty"`
	// HarnessParams is a pointer so an explicit empty list, which clears
	// the inherited params, survives a save.
	HarnessParams *[]string  `yaml:"harness_params,omitempty"`
	Model         string     `yaml:"model,omitempty"`
	Thinking      string     `yaml:"thinking,omitempty"`
	Prompt        string     `yaml:"prompt,omitempty"`
	PromptFile    string     `yaml:"prompt_file,omitempty"`
	Title         string     `yaml:"title,omitempty"`
	Message       string     `yaml:"message,omitempty"`
	Run           string     `yaml:"run,omitempty"`
	MaxAttempts   *int       `yaml:"max_attempts,omitempty"`
	Steps         []saveStep `yaml:"steps,omitempty"`
}

func saveSteps(steps []domain.WorkflowStep) []saveStep {
	saved := make([]saveStep, 0, len(steps))
	for _, step := range steps {
		item := saveStep{
			ID:         step.ID,
			Type:       string(step.Type),
			Harness:    step.Harness,
			Model:      step.Model,
			Thinking:   step.Thinking,
			Prompt:     step.Prompt,
			PromptFile: step.PromptFile,
			Title:      step.Title,
			Message:    step.Message,
			Run:        step.Run,
		}
		if step.HarnessParams != nil {
			params := step.HarnessParams
			item.HarnessParams = &params
		}
		if step.Type != domain.StepTypeParallel && step.MaxAttempts > domain.DefaultMaxStepAttempts {
			attempts := step.MaxAttempts
			item.MaxAttempts = &attempts
		}
		if len(step.Steps) > 0 {
			item.Steps = saveSteps(step.Steps)
		}
		saved = append(saved, item)
	}
	return saved
}

func (d Directory) writeAtomic(name string, data []byte) error {
	path := filepath.Join(d.dir, name+".yaml")
	mode := os.FileMode(0o644)
	if info, err := os.Stat(path); err == nil {
		mode = info.Mode().Perm()
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stat workflow %q: %w", path, err)
	}

	tmpPath := filepath.Join(d.dir, "."+name+".yaml.tmp")
	file, err := os.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("write temporary workflow %q: %w", tmpPath, err)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temporary workflow %q: %w", tmpPath, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write temporary workflow %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace workflow %q: %w", path, err)
	}
	return nil
}

func revisionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
