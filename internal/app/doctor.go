package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
)

// DoctorCheck is one named pass/fail line of a DoctorReport.
type DoctorCheck struct {
	Name   string
	OK     bool
	Detail string
}

// DoctorReport is the result of reviewing the setup.
type DoctorReport struct {
	OK     bool
	Checks []DoctorCheck
}

// DoctorEnvironment is the machine the setup checker looks at.
type DoctorEnvironment interface {
	LoadConfig() (domain.Config, error)
	Stat(path string) (os.FileInfo, error)
	ReadFile(path string) ([]byte, error)
	LookPath(name string) (string, error)
	GOOS() string
}

// Doctor reviews the setup on disk and reports one check per thing that can
// make a run fail.
type Doctor struct {
	ConfigPath string
	Env        DoctorEnvironment
	Workflows  WorkflowSource
	Git        Git
}

// NewDoctor builds a setup checker over the given environment, workflow
// source, and Git port.
func NewDoctor(configPath string, env DoctorEnvironment, workflows WorkflowSource, git Git) *Doctor {
	return &Doctor{
		ConfigPath: configPath,
		Env:        env,
		Workflows:  workflows,
		Git:        git,
	}
}

// Run checks the configuration, workflows, projects, scripts, binaries, and
// harness references. It always returns at least the config.yaml check.
func (d *Doctor) Run(ctx context.Context) DoctorReport {
	cfg, err := d.Env.LoadConfig()
	if err != nil {
		return DoctorReport{
			OK: false,
			Checks: []DoctorCheck{{
				Name:   "config.yaml",
				OK:     false,
				Detail: err.Error(),
			}},
		}
	}

	checks := []DoctorCheck{{
		Name:   "config.yaml",
		OK:     true,
		Detail: d.ConfigPath,
	}}

	_, gitErr := d.Env.LookPath("git")
	gitOK := gitErr == nil

	checks = append(checks, d.coordinatorChecks(cfg)...)

	workflowChecks, resolved, listed, dirOK := d.workflowChecks(cfg)
	checks = append(checks, workflowChecks...)
	checks = append(checks, allowlistChecks(cfg, listed, resolved, dirOK)...)
	checks = append(checks, d.projectChecks(ctx, cfg, gitOK)...)

	report := DoctorReport{
		OK:     true,
		Checks: make([]DoctorCheck, 0, len(checks)),
	}
	for _, check := range checks {
		if !check.OK {
			report.OK = false
		}
		report.Checks = append(report.Checks, check)
	}
	return report
}

func (d *Doctor) coordinatorChecks(cfg domain.Config) []DoctorCheck {
	ids := make([]string, 0, len(cfg.Coordinators))
	for id := range cfg.Coordinators {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	checks := make([]DoctorCheck, 0, len(ids))
	configDir := filepath.Dir(d.ConfigPath)
	for _, id := range ids {
		coordinator := cfg.Coordinators[id]
		if coordinator.PromptFile == "" {
			continue
		}
		promptPath := filepath.Join(configDir, coordinator.PromptFile)
		if _, err := d.Env.ReadFile(promptPath); err != nil {
			checks = append(checks, DoctorCheck{
				Name:   "coordinator:" + id,
				OK:     false,
				Detail: fmt.Sprintf("read prompt_file %q: %v", coordinator.PromptFile, err),
			})
			continue
		}
		checks = append(checks, DoctorCheck{
			Name:   "coordinator:" + id,
			OK:     true,
			Detail: promptPath,
		})
	}
	return checks
}

func (d *Doctor) workflowChecks(cfg domain.Config) ([]DoctorCheck, map[string]domain.WorkflowSnapshot, []string, bool) {
	names, err := d.Workflows.List()
	if err != nil {
		return []DoctorCheck{{
			Name:   "workflows directory",
			OK:     false,
			Detail: err.Error(),
		}}, map[string]domain.WorkflowSnapshot{}, nil, false
	}
	sort.Strings(names)

	checks := []DoctorCheck{{
		Name:   "workflows directory",
		OK:     true,
		Detail: fmt.Sprintf("%d workflows", len(names)),
	}}
	resolved := make(map[string]domain.WorkflowSnapshot, len(names))
	for _, name := range names {
		snapshot, err := d.Workflows.Resolve(name)
		if err != nil {
			checks = append(checks, DoctorCheck{
				Name:   "workflow:" + name,
				OK:     false,
				Detail: err.Error(),
			})
			continue
		}
		resolved[name] = snapshot
		if err := cfg.CheckWorkflowHarnesses(snapshot.Steps); err != nil {
			checks = append(checks, DoctorCheck{
				Name:   "workflow:" + name,
				OK:     false,
				Detail: fmt.Sprintf("workflow %q: %v", name, err),
			})
			continue
		}
		checks = append(checks, DoctorCheck{
			Name:   "workflow:" + name,
			OK:     true,
			Detail: "ok",
		})
	}
	return checks, resolved, names, true
}

func allowlistChecks(cfg domain.Config, listed []string, resolved map[string]domain.WorkflowSnapshot, dirOK bool) []DoctorCheck {
	if !dirOK {
		return nil
	}
	listedSet := make(map[string]bool, len(listed))
	for _, name := range listed {
		listedSet[name] = true
	}

	projectNames := sortedProjectNames(cfg)
	checks := make([]DoctorCheck, 0, len(projectNames))
	for _, name := range projectNames {
		project := cfg.Projects[name]
		if len(project.Workflows) == 0 {
			continue
		}
		var problems []string
		for _, allowed := range project.Workflows {
			if !listedSet[allowed] {
				problems = append(problems, fmt.Sprintf("workflow %q does not exist", allowed))
				continue
			}
			if snapshot, ok := resolved[allowed]; ok && snapshot.Description == "" {
				problems = append(problems, fmt.Sprintf("workflow %q has no description", allowed))
			}
		}
		check := DoctorCheck{
			Name:   "project:" + name + " allowlist",
			OK:     true,
			Detail: fmt.Sprintf("%d workflows", len(project.Workflows)),
		}
		if len(problems) > 0 {
			check.OK = false
			check.Detail = strings.Join(problems, "; ")
		}
		checks = append(checks, check)
	}
	return checks
}

func (d *Doctor) projectChecks(ctx context.Context, cfg domain.Config, gitOK bool) []DoctorCheck {
	projectNames := sortedProjectNames(cfg)
	checks := make([]DoctorCheck, 0, len(projectNames)*2)
	for _, name := range projectNames {
		project := cfg.Projects[name]
		pathCheck := DoctorCheck{
			Name:   "project:" + name + " path",
			OK:     true,
			Detail: project.Path,
		}
		info, err := d.Env.Stat(project.Path)
		pathOK := false
		switch {
		case err != nil:
			pathCheck.OK = false
			if errors.Is(err, os.ErrNotExist) {
				pathCheck.Detail = fmt.Sprintf("%s: does not exist", project.Path)
			} else {
				pathCheck.Detail = err.Error()
			}
		case !info.IsDir():
			pathCheck.OK = false
			pathCheck.Detail = fmt.Sprintf("%s: not a directory", project.Path)
		default:
			pathOK = true
		}
		checks = append(checks, pathCheck)

		if project.WorktreeMode() != domain.WorktreeAlways || !pathOK || !gitOK {
			continue
		}
		gitCheck := DoctorCheck{
			Name:   "project:" + name + " git repository",
			OK:     true,
			Detail: "ok",
		}
		inspectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err = d.Git.Inspect(inspectCtx, project.Path)
		cancel()
		if err != nil {
			gitCheck.OK = false
			gitCheck.Detail = err.Error()
		}
		checks = append(checks, gitCheck)
	}
	return checks
}

func sortedProjectNames(cfg domain.Config) []string {
	names := make([]string, 0, len(cfg.Projects))
	for name := range cfg.Projects {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
