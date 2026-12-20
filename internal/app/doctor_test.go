package app_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

const (
	doctorConfigPath  = "/config/lassie/config.yaml"
	doctorPromptPath  = "/config/lassie/prompts/reviewer.md"
	doctorProjectPath = "/projects/api"
)

type doctorFixture struct {
	env       *fakeDoctorEnv
	workflows *fakeDoctorWorkflows
	git       *fakeGit
}

func baselineDoctorFixture() *doctorFixture {
	cfg := domain.Config{
		Version: 1,
		Limits:  domain.Limits{MaxParallelRuns: 2},
		Harnesses: map[string]domain.HarnessProfile{
			"pi":     {Type: "pi"},
			"unused": {Type: "claude"},
		},
		Defaults: domain.Defaults{
			Harness:  "pi",
			Executor: domain.ExecutorFake,
			Coordinator: domain.CoordinatorDefaults{
				Harness:   "pi",
				MaxDeaths: 2,
			},
		},
		Coordinators: map[string]domain.Coordinator{
			"reviewer": {
				ID:         "reviewer",
				PromptFile: "prompts/reviewer.md",
				Harness:    "pi",
				MaxDeaths:  2,
			},
		},
		Projects: map[string]domain.Project{
			"api": {
				Name:      "api",
				Path:      doctorProjectPath,
				Workflows: []string{"quick-fix"},
			},
		},
	}
	return &doctorFixture{
		env: &fakeDoctorEnv{
			config: cfg,
			goos:   "linux",
			files: map[string]fakeDoctorFile{
				doctorPromptPath:  {data: "Review carefully.", mode: 0o644},
				doctorProjectPath: {dir: true, mode: os.ModeDir | 0o755},
			},
			binaries: map[string]string{
				"git": "/usr/bin/git",
				"pi":  "/usr/local/bin/pi",
			},
		},
		workflows: &fakeDoctorWorkflows{
			names: []string{"quick-fix"},
			snapshots: map[string]domain.WorkflowSnapshot{
				"quick-fix": {
					Name:        "quick-fix",
					Description: "Quick fix workflow.",
					Steps: []domain.WorkflowStep{{
						ID:     "plan",
						Type:   domain.StepTypeAgent,
						Prompt: "Plan the fix.",
					}},
				},
			},
		},
		git: &fakeGit{},
	}
}

func (f *doctorFixture) run() app.DoctorReport {
	doctor := app.NewDoctor(doctorConfigPath, f.env, f.workflows, f.git)
	return doctor.Run(context.Background())
}

func checkNames(report app.DoctorReport) []string {
	names := make([]string, 0, len(report.Checks))
	for _, check := range report.Checks {
		names = append(names, check.Name)
	}
	return names
}

func findCheck(t *testing.T, report app.DoctorReport, name string) app.DoctorCheck {
	t.Helper()
	for _, check := range report.Checks {
		if check.Name == name {
			return check
		}
	}
	t.Fatalf("check %q not found in %v", name, checkNames(report))
	return app.DoctorCheck{}
}

func worktreePtr(value bool) *bool {
	return &value
}

type fakeDoctorFile struct {
	data string
	mode os.FileMode
	dir  bool
	err  error
}

type fakeFileInfo struct {
	name  string
	mode  os.FileMode
	size  int64
	isDir bool
}

func (i fakeFileInfo) Name() string       { return i.name }
func (i fakeFileInfo) Size() int64        { return i.size }
func (i fakeFileInfo) Mode() os.FileMode  { return i.mode }
func (i fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (i fakeFileInfo) IsDir() bool        { return i.isDir }
func (i fakeFileInfo) Sys() any           { return nil }

type fakeDoctorEnv struct {
	config   domain.Config
	loadErr  error
	files    map[string]fakeDoctorFile
	binaries map[string]string
	goos     string
}

func (f *fakeDoctorEnv) LoadConfig() (domain.Config, error) {
	if f.loadErr != nil {
		return domain.Config{}, f.loadErr
	}
	return f.config, nil
}

func (f *fakeDoctorEnv) Stat(path string) (os.FileInfo, error) {
	file, ok := f.files[path]
	if !ok {
		return nil, &os.PathError{Op: "stat", Path: path, Err: os.ErrNotExist}
	}
	if file.err != nil {
		return nil, file.err
	}
	mode := file.mode
	if file.dir {
		mode |= os.ModeDir
	}
	return fakeFileInfo{name: path, mode: mode, size: int64(len(file.data)), isDir: file.dir}, nil
}

func (f *fakeDoctorEnv) ReadFile(path string) ([]byte, error) {
	file, ok := f.files[path]
	if !ok {
		return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrNotExist}
	}
	if file.err != nil {
		return nil, file.err
	}
	return []byte(file.data), nil
}

func (f *fakeDoctorEnv) LookPath(name string) (string, error) {
	if path, ok := f.binaries[name]; ok {
		return path, nil
	}
	return "", fmt.Errorf("%s not found", name)
}

func (f *fakeDoctorEnv) GOOS() string {
	if f.goos == "" {
		return "linux"
	}
	return f.goos
}

type fakeDoctorWorkflows struct {
	names      []string
	snapshots  map[string]domain.WorkflowSnapshot
	listErr    error
	resolveErr map[string]error
}

func (f *fakeDoctorWorkflows) List() ([]string, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return append([]string(nil), f.names...), nil
}

func (f *fakeDoctorWorkflows) Resolve(name string) (domain.WorkflowSnapshot, error) {
	if err := f.resolveErr[name]; err != nil {
		return domain.WorkflowSnapshot{}, err
	}
	snapshot, ok := f.snapshots[name]
	if !ok {
		return domain.WorkflowSnapshot{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}
	return snapshot, nil
}

func TestDoctorBaselineAndDeterminism(t *testing.T) {
	fixture := baselineDoctorFixture()
	report := fixture.run()
	if !report.OK {
		t.Fatalf("baseline report OK = false, checks = %+v", report.Checks)
	}
	wantNames := []string{
		"config.yaml",
		"coordinator:reviewer",
		"workflows directory",
		"workflow:quick-fix",
		"project:api allowlist",
		"project:api path",
		"git",
		"harness:pi",
	}
	if got := checkNames(report); !reflect.DeepEqual(got, wantNames) {
		t.Fatalf("check names = %v, want %v", got, wantNames)
	}
	for _, check := range report.Checks {
		if !check.OK {
			t.Errorf("check %q unexpectedly failed: %s", check.Name, check.Detail)
		}
		if check.Detail == "" {
			t.Errorf("check %q has an empty detail", check.Name)
		}
	}
	if report.Checks[0].Detail != doctorConfigPath {
		t.Errorf("config detail = %q, want %q", report.Checks[0].Detail, doctorConfigPath)
	}
	if got := findCheck(t, report, "workflow:quick-fix").Detail; got != "ok" {
		t.Errorf("workflow detail = %q, want ok", got)
	}
	if got := findCheck(t, report, "project:api allowlist").Detail; got != "1 workflows" {
		t.Errorf("allowlist detail = %q, want 1 workflows", got)
	}
	if got := findCheck(t, report, "project:api path").Detail; got != doctorProjectPath {
		t.Errorf("project path detail = %q, want %q", got, doctorProjectPath)
	}
	if got := findCheck(t, report, "git").Detail; got != "/usr/bin/git" {
		t.Errorf("git detail = %q, want /usr/bin/git", got)
	}
	for _, name := range checkNames(report) {
		if name == "harness:claude" {
			t.Errorf("unreferenced profile added check %q", name)
		}
	}

	first := fixture.run()
	second := fixture.run()
	if !reflect.DeepEqual(first, second) {
		t.Errorf("two runs differ:\nfirst  = %+v\nsecond = %+v", first, second)
	}
}

func TestDoctorCheckFailures(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*doctorFixture)
		wantFailed string
		wantDetail string
		wantNames  []string
	}{
		{
			name: "config load error reports only config",
			mutate: func(f *doctorFixture) {
				f.env.loadErr = errors.New("validate config: broken")
			},
			wantFailed: "config.yaml",
			wantDetail: "validate config: broken",
			wantNames:  []string{"config.yaml"},
		},
		{
			name: "coordinator prompt unreadable",
			mutate: func(f *doctorFixture) {
				f.env.files[doctorPromptPath] = fakeDoctorFile{err: errors.New("permission denied")}
			},
			wantFailed: "coordinator:reviewer",
			wantDetail: `read prompt_file "prompts/reviewer.md": permission denied`,
			wantNames: []string{
				"config.yaml", "coordinator:reviewer", "workflows directory",
				"workflow:quick-fix", "project:api allowlist", "project:api path",
				"git", "harness:pi",
			},
		},
		{
			name: "coordinator prompt is not a regular file",
			mutate: func(f *doctorFixture) {
				f.env.files[doctorPromptPath] = fakeDoctorFile{mode: os.ModeNamedPipe | 0o644}
			},
			wantFailed: "coordinator:reviewer",
			wantDetail: `read prompt_file "prompts/reviewer.md": not a regular file`,
			wantNames: []string{
				"config.yaml", "coordinator:reviewer", "workflows directory",
				"workflow:quick-fix", "project:api allowlist", "project:api path",
				"git", "harness:pi",
			},
		},
		{
			name: "workflows list error skips workflow and allowlist checks",
			mutate: func(f *doctorFixture) {
				f.workflows.listErr = errors.New("list workflows: no such directory")
			},
			wantFailed: "workflows directory",
			wantDetail: "list workflows: no such directory",
			wantNames:  []string{"config.yaml", "coordinator:reviewer", "workflows directory", "project:api path", "git", "harness:pi"},
		},
		{
			name: "workflow resolve error",
			mutate: func(f *doctorFixture) {
				f.workflows.resolveErr = map[string]error{"quick-fix": errors.New("decode workflow: broken")}
			},
			wantFailed: "workflow:quick-fix",
			wantDetail: "decode workflow: broken",
		},
		{
			name: "workflow unknown harness profile",
			mutate: func(f *doctorFixture) {
				snapshot := f.workflows.snapshots["quick-fix"]
				snapshot.Steps = []domain.WorkflowStep{{ID: "plan", Type: domain.StepTypeAgent, Prompt: "Plan", Harness: "missing"}}
				f.workflows.snapshots["quick-fix"] = snapshot
			},
			wantFailed: "workflow:quick-fix",
			wantDetail: `workflow "quick-fix": step "plan": unknown harness profile "missing"`,
		},
		{
			name: "allowlist missing workflow",
			mutate: func(f *doctorFixture) {
				project := f.env.config.Projects["api"]
				project.Workflows = []string{"missing"}
				f.env.config.Projects["api"] = project
			},
			wantFailed: "project:api allowlist",
			wantDetail: `workflow "missing" does not exist`,
		},
		{
			name: "allowlist workflow without description",
			mutate: func(f *doctorFixture) {
				snapshot := f.workflows.snapshots["quick-fix"]
				snapshot.Description = ""
				f.workflows.snapshots["quick-fix"] = snapshot
			},
			wantFailed: "project:api allowlist",
			wantDetail: `workflow "quick-fix" has no description`,
		},
		{
			name: "workflow no project allowlists still fails",
			mutate: func(f *doctorFixture) {
				project := f.env.config.Projects["api"]
				project.Workflows = nil
				f.env.config.Projects["api"] = project
				snapshot := f.workflows.snapshots["quick-fix"]
				snapshot.Steps = []domain.WorkflowStep{{ID: "plan", Type: domain.StepTypeAgent, Prompt: "Plan", Harness: "missing"}}
				f.workflows.snapshots["quick-fix"] = snapshot
			},
			wantFailed: "workflow:quick-fix",
			wantDetail: `workflow "quick-fix": step "plan": unknown harness profile "missing"`,
		},
		{
			name: "project path missing",
			mutate: func(f *doctorFixture) {
				delete(f.env.files, doctorProjectPath)
			},
			wantFailed: "project:api path",
			wantDetail: doctorProjectPath + ": does not exist",
		},
		{
			name: "project path is not a directory",
			mutate: func(f *doctorFixture) {
				f.env.files[doctorProjectPath] = fakeDoctorFile{data: "file", mode: 0o644}
			},
			wantFailed: "project:api path",
			wantDetail: doctorProjectPath + ": not a directory",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := baselineDoctorFixture()
			tc.mutate(fixture)
			report := fixture.run()
			if report.OK {
				t.Fatalf("report OK = true, want false")
			}
			check := findCheck(t, report, tc.wantFailed)
			if check.OK {
				t.Fatalf("check %q OK = true, want false", tc.wantFailed)
			}
			if check.Detail != tc.wantDetail {
				t.Errorf("check %q detail = %q, want %q", tc.wantFailed, check.Detail, tc.wantDetail)
			}
			if tc.wantNames != nil {
				if got := checkNames(report); !reflect.DeepEqual(got, tc.wantNames) {
					t.Errorf("check names = %v, want %v", got, tc.wantNames)
				}
			}
			if tc.name == "allowlist missing workflow" {
				// A missing allowlist entry must not be repeated as a workflow failure.
				want := []string{
					"config.yaml", "coordinator:reviewer", "workflows directory",
					"workflow:quick-fix", "project:api allowlist", "project:api path",
					"git", "harness:pi",
				}
				if got := checkNames(report); !reflect.DeepEqual(got, want) {
					t.Errorf("check names = %v, want %v", got, want)
				}
			}
			if tc.name == "workflow no project allowlists still fails" {
				for _, name := range checkNames(report) {
					if strings.HasPrefix(name, "project:api allowlist") {
						t.Errorf("unexpected allowlist check %q for project without workflows", name)
					}
				}
			}
		})
	}
}

func TestDoctorWorktreeMatrix(t *testing.T) {
	t.Run("unset on non-git path passes without inspecting", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		fixture.git.inspectErr = app.ErrNotAGitRepository
		report := fixture.run()
		if !report.OK {
			t.Fatalf("report OK = false, checks = %+v", report.Checks)
		}
		if len(fixture.git.inspectedProjects) != 0 {
			t.Errorf("Inspect called %d times, want 0", len(fixture.git.inspectedProjects))
		}
		for _, name := range checkNames(report) {
			if strings.Contains(name, "git repository") {
				t.Errorf("unexpected git repository check %q", name)
			}
		}
	})

	t.Run("false never invokes Inspect", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		project := fixture.env.config.Projects["api"]
		project.Worktree = worktreePtr(false)
		fixture.env.config.Projects["api"] = project
		fixture.git.inspectErr = app.ErrNotAGitRepository
		report := fixture.run()
		if !report.OK {
			t.Fatalf("report OK = false, checks = %+v", report.Checks)
		}
		if len(fixture.git.inspectedProjects) != 0 {
			t.Errorf("Inspect called %d times, want 0", len(fixture.git.inspectedProjects))
		}
	})

	t.Run("true invokes Inspect once and passes", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		project := fixture.env.config.Projects["api"]
		project.Worktree = worktreePtr(true)
		fixture.env.config.Projects["api"] = project
		report := fixture.run()
		if !report.OK {
			t.Fatalf("report OK = false, checks = %+v", report.Checks)
		}
		if len(fixture.git.inspectedProjects) != 1 || fixture.git.inspectedProjects[0] != doctorProjectPath {
			t.Errorf("inspected = %v, want [%s]", fixture.git.inspectedProjects, doctorProjectPath)
		}
		check := findCheck(t, report, "project:api git repository")
		if !check.OK || check.Detail != "ok" {
			t.Errorf("git repository check = %+v, want ok/ok", check)
		}
	})

	t.Run("timeout detail carries the context error", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		project := fixture.env.config.Projects["api"]
		project.Worktree = worktreePtr(true)
		fixture.env.config.Projects["api"] = project
		fixture.git.inspectErr = context.DeadlineExceeded
		report := fixture.run()
		if report.OK {
			t.Fatal("report OK = true, want false")
		}
		check := findCheck(t, report, "project:api git repository")
		if check.OK || !strings.Contains(check.Detail, context.DeadlineExceeded.Error()) {
			t.Errorf("git repository check = %+v, want failure with %q", check, context.DeadlineExceeded.Error())
		}
	})

	t.Run("missing project path suppresses the git check", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		project := fixture.env.config.Projects["api"]
		project.Worktree = worktreePtr(true)
		fixture.env.config.Projects["api"] = project
		delete(fixture.env.files, doctorProjectPath)
		report := fixture.run()
		if len(fixture.git.inspectedProjects) != 0 {
			t.Errorf("Inspect called %d times, want 0", len(fixture.git.inspectedProjects))
		}
		for _, name := range checkNames(report) {
			if strings.Contains(name, "git repository") {
				t.Errorf("unexpected git repository check %q", name)
			}
		}
	})

	t.Run("missing git binary suppresses every repository check", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		project := fixture.env.config.Projects["api"]
		project.Worktree = worktreePtr(true)
		fixture.env.config.Projects["api"] = project
		delete(fixture.env.binaries, "git")
		fixture.git.inspectErr = errors.New("should not be called")
		report := fixture.run()
		if len(fixture.git.inspectedProjects) != 0 {
			t.Errorf("Inspect called %d times, want 0", len(fixture.git.inspectedProjects))
		}
		for _, name := range checkNames(report) {
			if strings.Contains(name, "git repository") {
				t.Errorf("unexpected git repository check %q", name)
			}
		}
	})
}

func TestDoctorScripts(t *testing.T) {
	const (
		defaultSetup = "/config/lassie/setup.sh"
		projectStep  = "/projects/api/step.sh"
	)

	cases := []struct {
		name       string
		mutate     func(*doctorFixture)
		wantFailed string
		wantDetail string
		wantAbsent string
	}{
		{
			name: "inherited default path is skipped",
			mutate: func(f *doctorFixture) {
				f.env.config.Defaults.SetupScript = defaultSetup
				project := f.env.config.Projects["api"]
				project.SetupScript = defaultSetup
				f.env.config.Projects["api"] = project
				f.env.files[defaultSetup] = fakeDoctorFile{data: "#!/bin/sh\n", mode: 0o755}
			},
			wantAbsent: "script:projects.api.setup_script",
		},
		{
			name: "differing project path is checked",
			mutate: func(f *doctorFixture) {
				f.env.config.Defaults.SetupScript = defaultSetup
				project := f.env.config.Projects["api"]
				project.SetupScript = projectStep
				f.env.config.Projects["api"] = project
				f.env.files[defaultSetup] = fakeDoctorFile{data: "#!/bin/sh\n", mode: 0o755}
			},
			wantFailed: "script:projects.api.setup_script",
			wantDetail: projectStep + ": does not exist",
		},
		{
			name: "directory fails",
			mutate: func(f *doctorFixture) {
				f.env.config.Defaults.SetupScript = defaultSetup
				f.env.files[defaultSetup] = fakeDoctorFile{dir: true, mode: os.ModeDir | 0o755}
			},
			wantFailed: "script:defaults.setup_script",
			wantDetail: defaultSetup + ": is a directory",
		},
		{
			name: "non-executable file fails",
			mutate: func(f *doctorFixture) {
				f.env.config.Defaults.SetupScript = defaultSetup
				f.env.files[defaultSetup] = fakeDoctorFile{data: "#!/bin/sh\n", mode: 0o644}
			},
			wantFailed: "script:defaults.setup_script",
			wantDetail: defaultSetup + ": not executable",
		},
		{
			name: "missing file fails",
			mutate: func(f *doctorFixture) {
				f.env.config.Defaults.SetupScript = defaultSetup
			},
			wantFailed: "script:defaults.setup_script",
			wantDetail: defaultSetup + ": does not exist",
		},
		{
			name: "executable file passes, including a modeled symlink target",
			mutate: func(f *doctorFixture) {
				f.env.config.Defaults.SetupScript = defaultSetup
				f.env.files[defaultSetup] = fakeDoctorFile{data: "#!/bin/sh\n", mode: 0o755}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := baselineDoctorFixture()
			tc.mutate(fixture)
			report := fixture.run()
			if tc.wantFailed == "" {
				if !report.OK {
					t.Fatalf("report OK = false, checks = %+v", report.Checks)
				}
			} else {
				if report.OK {
					t.Fatal("report OK = true, want false")
				}
				check := findCheck(t, report, tc.wantFailed)
				if check.OK || check.Detail != tc.wantDetail {
					t.Errorf("check = %+v, want failure %q", check, tc.wantDetail)
				}
			}
			if tc.wantAbsent != "" {
				for _, name := range checkNames(report) {
					if name == tc.wantAbsent {
						t.Errorf("unexpected check %q", name)
					}
				}
			}
		})
	}

	t.Run("empty paths produce no script check", func(t *testing.T) {
		report := baselineDoctorFixture().run()
		for _, name := range checkNames(report) {
			if strings.HasPrefix(name, "script:") {
				t.Errorf("unexpected script check %q with empty scripts", name)
			}
		}
	})

	t.Run("defaults first, config field order, then sorted projects", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		fixture.env.config.Defaults.SetupScript = "/config/lassie/setup.sh"
		fixture.env.config.Defaults.StepScript = "/config/lassie/step.sh"
		fixture.env.config.Defaults.TeardownScript = "/config/lassie/teardown.sh"
		for _, path := range []string{
			fixture.env.config.Defaults.SetupScript,
			fixture.env.config.Defaults.StepScript,
			fixture.env.config.Defaults.TeardownScript,
		} {
			fixture.env.files[path] = fakeDoctorFile{data: "#!/bin/sh\n", mode: 0o755}
		}
		b := fixture.env.config.Projects["api"]
		b.TeardownScript = "/projects/b/teardown.sh"
		a := fixture.env.config.Projects["api"]
		a.Name = "zeta"
		fixture.env.config.Projects = map[string]domain.Project{
			"api":   b,
			"alpha": {Name: "alpha", Path: doctorProjectPath, StepScript: "/projects/alpha/step.sh"},
		}
		_ = a
		fixture.env.config.Projects["alpha"] = domain.Project{Name: "alpha", Path: doctorProjectPath, StepScript: "/projects/alpha/step.sh"}
		for _, path := range []string{"/projects/alpha/step.sh", "/projects/b/teardown.sh"} {
			fixture.env.files[path] = fakeDoctorFile{data: "#!/bin/sh\n", mode: 0o755}
		}
		report := fixture.run()
		want := []string{
			"script:defaults.setup_script",
			"script:defaults.step_script",
			"script:defaults.teardown_script",
			"script:projects.alpha.step_script",
			"script:projects.api.teardown_script",
		}
		var got []string
		for _, name := range checkNames(report) {
			if strings.HasPrefix(name, "script:") {
				got = append(got, name)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("script checks = %v, want %v", got, want)
		}
	})
}

func TestDoctorExecutorChecks(t *testing.T) {
	t.Run("herdr missing binary fails", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		fixture.env.config.Defaults.Executor = domain.ExecutorHerdr
		report := fixture.run()
		if report.OK {
			t.Fatal("report OK = true, want false")
		}
		check := findCheck(t, report, "executor:herdr")
		if check.OK || check.Detail != "herdr not found on PATH" {
			t.Errorf("executor check = %+v", check)
		}
	})

	t.Run("herdr-app checks hc and herdr-app", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		fixture.env.config.Defaults.Executor = domain.ExecutorHerdrapp
		fixture.env.binaries["hc"] = "/usr/local/bin/hc"
		report := fixture.run()
		if report.OK {
			t.Fatal("report OK = true, want false")
		}
		if check := findCheck(t, report, "executor:hc"); !check.OK || check.Detail != "/usr/local/bin/hc" {
			t.Errorf("hc check = %+v", check)
		}
		if check := findCheck(t, report, "executor:herdr-app"); check.OK || check.Detail != "herdr-app not found on PATH" {
			t.Errorf("herdr-app check = %+v", check)
		}
	})

	t.Run("orca on linux never accepts orca", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		fixture.env.config.Defaults.Executor = domain.ExecutorOrca
		fixture.env.goos = "linux"
		fixture.env.binaries["orca"] = "/usr/bin/orca"
		report := fixture.run()
		if report.OK {
			t.Fatal("report OK = true, want false")
		}
		check := findCheck(t, report, "executor:orca-ide")
		if check.OK || check.Detail != "orca-ide not found on PATH" {
			t.Errorf("orca linux check = %+v", check)
		}
		for _, name := range checkNames(report) {
			if name == "executor:orca" || name == "executor:orca|orca-ide" {
				t.Errorf("unexpected check %q on linux", name)
			}
		}
	})

	t.Run("orca on darwin passes with either binary and names the one found", func(t *testing.T) {
		for _, binary := range []string{"orca", "orca-ide"} {
			t.Run(binary, func(t *testing.T) {
				fixture := baselineDoctorFixture()
				fixture.env.config.Defaults.Executor = domain.ExecutorOrca
				fixture.env.goos = "darwin"
				path := "/opt/homebrew/bin/" + binary
				fixture.env.binaries[binary] = path
				report := fixture.run()
				if !report.OK {
					t.Fatalf("report OK = false, checks = %+v", report.Checks)
				}
				check := findCheck(t, report, "executor:orca|orca-ide")
				if !check.OK || check.Detail != path {
					t.Errorf("orca check = %+v, want detail %q", check, path)
				}
			})
		}
	})
}

func TestDoctorHarnessChecks(t *testing.T) {
	t.Run("two profiles of one type give one check listing both", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		fixture.env.config.Harnesses = map[string]domain.HarnessProfile{
			"pi-a": {Type: "pi"},
			"pi-b": {Type: "pi"},
		}
		fixture.env.config.Defaults.Harness = "pi-a"
		fixture.env.config.Defaults.Coordinator.Harness = "pi-b"
		report := fixture.run()
		if !report.OK {
			t.Fatalf("report OK = false, checks = %+v", report.Checks)
		}
		check := findCheck(t, report, "harness:pi")
		want := `/usr/local/bin/pi; used by profile "pi-a" (defaults.harness, workflow:quick-fix step "plan"), profile "pi-b" (defaults.coordinator.harness)`
		if check.Detail != want {
			t.Errorf("harness detail = %q, want %q", check.Detail, want)
		}
	})

	t.Run("empty step harness counts defaults.harness", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		report := fixture.run()
		check := findCheck(t, report, "harness:pi")
		want := `/usr/local/bin/pi; used by profile "pi" (coordinators.reviewer.harness, defaults.coordinator.harness, defaults.harness, workflow:quick-fix step "plan")`
		if check.Detail != want {
			t.Errorf("harness detail = %q, want %q", check.Detail, want)
		}
	})

	t.Run("parallel group child counts while command and approval do not", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		fixture.env.config.Harnesses["claude-prof"] = domain.HarnessProfile{Type: "claude"}
		fixture.env.binaries["claude"] = "/usr/local/bin/claude"
		fixture.workflows.snapshots["quick-fix"] = domain.WorkflowSnapshot{
			Name:        "quick-fix",
			Description: "Quick fix workflow.",
			Steps: []domain.WorkflowStep{
				{ID: "plan", Type: domain.StepTypeAgent, Prompt: "Plan"},
				{ID: "group", Type: domain.StepTypeParallel, Steps: []domain.WorkflowStep{
					{ID: "cmd", Type: domain.StepTypeCommand, Run: "true"},
					{ID: "web", Type: domain.StepTypeAgent, Prompt: "Build", Harness: "claude-prof"},
				}},
				{ID: "approve", Type: domain.StepTypeApproval, Title: "Approve", Message: "Ok?"},
			},
		}
		report := fixture.run()
		if !report.OK {
			t.Fatalf("report OK = false, checks = %+v", report.Checks)
		}
		claudeCheck := findCheck(t, report, "harness:claude")
		wantClaude := `/usr/local/bin/claude; used by profile "claude-prof" (workflow:quick-fix step "web")`
		if claudeCheck.Detail != wantClaude {
			t.Errorf("claude detail = %q, want %q", claudeCheck.Detail, wantClaude)
		}
		piCheck := findCheck(t, report, "harness:pi")
		for _, unwanted := range []string{`step "cmd"`, `step "approve"`, `step "group"`} {
			if strings.Contains(piCheck.Detail, unwanted) {
				t.Errorf("pi detail unexpectedly contains %q: %s", unwanted, piCheck.Detail)
			}
		}
	})

	t.Run("checks run under fake and a missing binary lists uses", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		delete(fixture.env.binaries, "pi")
		report := fixture.run()
		if report.OK {
			t.Fatal("report OK = true, want false")
		}
		check := findCheck(t, report, "harness:pi")
		want := `pi not found on PATH; used by profile "pi" (coordinators.reviewer.harness, defaults.coordinator.harness, defaults.harness, workflow:quick-fix step "plan")`
		if check.OK || check.Detail != want {
			t.Errorf("harness check = %+v, want detail %q", check, want)
		}
	})

	t.Run("unreferenced profile of an uninstalled type adds no check", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		if _, ok := fixture.env.binaries["claude"]; ok {
			t.Fatal("fixture unexpectedly has claude installed")
		}
		report := fixture.run()
		if !report.OK {
			t.Fatalf("report OK = false, checks = %+v", report.Checks)
		}
		for _, name := range checkNames(report) {
			if name == "harness:claude" {
				t.Fatal("unreachable profile produced a harness:claude check")
			}
		}
	})
}

func TestDoctorGitMissingAndRepositoryFailure(t *testing.T) {
	t.Run("worktree true on non-git path fails", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		project := fixture.env.config.Projects["api"]
		project.Worktree = worktreePtr(true)
		fixture.env.config.Projects["api"] = project
		fixture.git.inspectErr = fmt.Errorf("project path %q: %w", doctorProjectPath, app.ErrNotAGitRepository)
		report := fixture.run()
		if report.OK {
			t.Fatal("report OK = true, want false")
		}
		check := findCheck(t, report, "project:api git repository")
		if check.OK || !strings.Contains(check.Detail, app.ErrNotAGitRepository.Error()) {
			t.Errorf("git repository check = %+v, want not a git repository failure", check)
		}
	})

	t.Run("git missing only fails git and suppresses repository checks", func(t *testing.T) {
		fixture := baselineDoctorFixture()
		project := fixture.env.config.Projects["api"]
		project.Worktree = worktreePtr(true)
		fixture.env.config.Projects["api"] = project
		delete(fixture.env.binaries, "git")
		fixture.git.inspectErr = errors.New("should not be called")
		report := fixture.run()
		if report.OK {
			t.Fatal("report OK = true, want false")
		}
		var failed []string
		for _, check := range report.Checks {
			if !check.OK {
				failed = append(failed, check.Name)
			}
		}
		if !reflect.DeepEqual(failed, []string{"git"}) {
			t.Errorf("failed checks = %v, want [git]", failed)
		}
		if check := findCheck(t, report, "git"); check.Detail != "git not found on PATH" {
			t.Errorf("git check = %+v", check)
		}
		if len(fixture.git.inspectedProjects) != 0 {
			t.Errorf("Inspect called %d times, want 0", len(fixture.git.inspectedProjects))
		}
		for _, name := range checkNames(report) {
			if strings.Contains(name, "git repository") {
				t.Errorf("unexpected git repository check %q", name)
			}
		}
	})
}
