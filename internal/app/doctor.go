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

	gitPath, gitErr := d.Env.LookPath("git")
	gitOK := gitErr == nil

	needGit := false
	for _, project := range cfg.Projects {
		if project.WorktreeMode() != domain.WorktreeNever {
			needGit = true
			break
		}
	}

	checks = append(checks, d.coordinatorChecks(cfg)...)

	workflowChecks, resolved, listed, dirOK := d.workflowChecks(cfg)
	checks = append(checks, workflowChecks...)
	checks = append(checks, allowlistChecks(cfg, listed, resolved, dirOK)...)
	checks = append(checks, d.projectChecks(ctx, cfg, gitOK)...)
	checks = append(checks, d.scriptChecks(cfg)...)
	checks = append(checks, d.executorChecks(cfg.Defaults.Executor, d.Env.GOOS())...)
	checks = append(checks, gitCheck(needGit, gitPath, gitErr)...)
	checks = append(checks, d.harnessChecks(cfg, resolved)...)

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
		// Stat first: reading a FIFO or device named by prompt_file would
		// block or never end, and this runs inside an HTTP handler.
		info, err := d.Env.Stat(promptPath)
		if err == nil && !info.Mode().IsRegular() {
			err = errors.New("not a regular file")
		}
		if err == nil {
			_, err = d.Env.ReadFile(promptPath)
		}
		if err != nil {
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
		repoCheck := DoctorCheck{
			Name:   "project:" + name + " git repository",
			OK:     true,
			Detail: "ok",
		}
		inspectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		_, err = d.Git.Inspect(inspectCtx, project.Path)
		cancel()
		if err != nil {
			repoCheck.OK = false
			repoCheck.Detail = err.Error()
		}
		checks = append(checks, repoCheck)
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

func (d *Doctor) scriptChecks(cfg domain.Config) []DoctorCheck {
	fields := []struct {
		name    string
		defPath string
		project func(domain.Project) string
	}{
		{"setup_script", cfg.Defaults.SetupScript, func(p domain.Project) string { return p.SetupScript }},
		{"step_script", cfg.Defaults.StepScript, func(p domain.Project) string { return p.StepScript }},
		{"teardown_script", cfg.Defaults.TeardownScript, func(p domain.Project) string { return p.TeardownScript }},
	}

	checks := []DoctorCheck{}
	for _, field := range fields {
		if field.defPath == "" {
			continue
		}
		checks = append(checks, d.checkScript("script:defaults."+field.name, field.defPath))
	}
	for _, projectName := range sortedProjectNames(cfg) {
		project := cfg.Projects[projectName]
		for _, field := range fields {
			path := field.project(project)
			if path == "" || path == field.defPath {
				continue
			}
			checks = append(checks, d.checkScript("script:projects."+projectName+"."+field.name, path))
		}
	}
	return checks
}

func (d *Doctor) checkScript(name, path string) DoctorCheck {
	check := DoctorCheck{Name: name, OK: true, Detail: path}
	info, err := d.Env.Stat(path)
	switch {
	case err != nil:
		check.OK = false
		if errors.Is(err, os.ErrNotExist) {
			check.Detail = fmt.Sprintf("%s: does not exist", path)
		} else {
			check.Detail = err.Error()
		}
	case info.IsDir():
		check.OK = false
		check.Detail = fmt.Sprintf("%s: is a directory", path)
	case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
		check.OK = false
		check.Detail = fmt.Sprintf("%s: not executable", path)
	}
	return check
}

func (d *Doctor) executorChecks(executor, goos string) []DoctorCheck {
	requirements := executorBinaries(executor, goos)
	checks := make([]DoctorCheck, 0, len(requirements))
	for _, alternatives := range requirements {
		label := strings.Join(alternatives, "|")
		check := DoctorCheck{
			Name:   "executor:" + label,
			OK:     false,
			Detail: label + " not found on PATH",
		}
		for _, binary := range alternatives {
			if path, err := d.Env.LookPath(binary); err == nil {
				check.OK = true
				check.Detail = path
				break
			}
		}
		checks = append(checks, check)
	}
	return checks
}

// executorBinaries maps a defaults.executor value and GOOS to the binaries
// that must be found on PATH. Each inner slice is one requirement; any
// alternative satisfies it. It deliberately mirrors the binary names
// hard-coded in internal/adapters/executor/herdr/client.go,
// internal/adapters/executor/herdrcore/client.go,
// internal/adapters/executor/herdrapp/runner.go, and
// internal/adapters/executor/orca/client.go. The app layer cannot import the
// adapters, so TestExecutorBinaries pins this table's contents, not the
// adapters': changing a binary name there means updating this table and that
// test together.
func executorBinaries(executor, goos string) [][]string {
	switch executor {
	case domain.ExecutorHerdr:
		return [][]string{{"herdr"}}
	case domain.ExecutorHerdrcore:
		return [][]string{{"hc"}}
	case domain.ExecutorHerdrapp:
		return [][]string{{"hc"}, {"herdr-app"}}
	case domain.ExecutorOrca:
		if goos == "linux" {
			return [][]string{{"orca-ide"}}
		}
		return [][]string{{"orca", "orca-ide"}}
	}
	return nil
}

func gitCheck(needGit bool, gitPath string, gitErr error) []DoctorCheck {
	if !needGit {
		return nil
	}
	check := DoctorCheck{Name: "git", OK: true, Detail: gitPath}
	if gitErr != nil {
		check.OK = false
		check.Detail = "git not found on PATH"
	}
	return []DoctorCheck{check}
}

func (d *Doctor) harnessChecks(cfg domain.Config, resolved map[string]domain.WorkflowSnapshot) []DoctorCheck {
	refs := map[string][]string{}
	add := func(profile, use string) {
		if profile == "" {
			return
		}
		refs[profile] = append(refs[profile], use)
	}
	add(cfg.Defaults.Harness, "defaults.harness")
	add(cfg.Defaults.Coordinator.Harness, "defaults.coordinator.harness")
	if cfg.Defaults.Chat.Harness != "" {
		add(cfg.Defaults.Chat.Harness, "defaults.chat.harness")
	}

	coordinatorIDs := make([]string, 0, len(cfg.Coordinators))
	for id := range cfg.Coordinators {
		coordinatorIDs = append(coordinatorIDs, id)
	}
	sort.Strings(coordinatorIDs)
	for _, id := range coordinatorIDs {
		add(cfg.Coordinators[id].Harness, "coordinators."+id+".harness")
	}

	workflowNames := make([]string, 0, len(resolved))
	for name := range resolved {
		workflowNames = append(workflowNames, name)
	}
	sort.Strings(workflowNames)
	for _, name := range workflowNames {
		collectWorkflowHarnessRefs(resolved[name].Steps, name, cfg.Defaults.Harness, add)
	}

	byType := map[string]map[string][]string{}
	for profileName, uses := range refs {
		profile, err := cfg.Profile(profileName)
		if err != nil {
			continue
		}
		if byType[profile.Type] == nil {
			byType[profile.Type] = map[string][]string{}
		}
		byType[profile.Type][profileName] = uses
	}

	types := make([]string, 0, len(byType))
	for harnessType := range byType {
		types = append(types, harnessType)
	}
	sort.Strings(types)

	checks := make([]DoctorCheck, 0, len(types))
	for _, harnessType := range types {
		profileNames := make([]string, 0, len(byType[harnessType]))
		for profileName := range byType[harnessType] {
			profileNames = append(profileNames, profileName)
		}
		sort.Strings(profileNames)

		usedBy := make([]string, 0, len(profileNames))
		for _, profileName := range profileNames {
			uses := append([]string(nil), byType[harnessType][profileName]...)
			sort.Strings(uses)
			usedBy = append(usedBy, fmt.Sprintf("profile %q (%s)", profileName, strings.Join(uses, ", ")))
		}
		usage := "used by " + strings.Join(usedBy, ", ")

		check := DoctorCheck{Name: "harness:" + harnessType}
		if path, err := d.Env.LookPath(harnessType); err == nil {
			check.OK = true
			check.Detail = path + "; " + usage
		} else {
			check.OK = false
			check.Detail = fmt.Sprintf("%s not found on PATH; %s", harnessType, usage)
		}
		checks = append(checks, check)
	}
	return checks
}

func collectWorkflowHarnessRefs(steps []domain.WorkflowStep, workflowName, defaultHarness string, add func(profile, use string)) {
	for _, step := range steps {
		if step.Type == domain.StepTypeAgent {
			profile := step.Harness
			if profile == "" {
				profile = defaultHarness
			}
			add(profile, fmt.Sprintf("workflow:%s step %q", workflowName, step.ID))
		}
		if len(step.Steps) > 0 {
			collectWorkflowHarnessRefs(step.Steps, workflowName, defaultHarness, add)
		}
	}
}
