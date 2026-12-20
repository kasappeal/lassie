package domain

import (
	"reflect"
	"strings"
	"testing"
)

func projectFieldTestConfig() Config {
	return Config{
		Version:   1,
		Limits:    Limits{MaxParallelRuns: 1},
		Harnesses: map[string]HarnessProfile{"pi": {Type: "pi"}},
		Defaults:  Defaults{Harness: "pi", Executor: "fake", Coordinator: CoordinatorDefaults{Harness: "pi", MaxDeaths: 1}},
		Projects: map[string]Project{
			"lassie": {Name: "lassie", Path: "/lassie"},
		},
	}
}

func TestProjectFieldErrors_Name(t *testing.T) {
	tests := []struct {
		name      string
		project   string
		wantField string
		wantMsg   string
	}{
		{name: "empty", project: "", wantField: "projects..name", wantMsg: "project name is required"},
		{name: "leading space", project: " lassie", wantField: "projects. lassie.name", wantMsg: "leading or trailing spaces"},
		{name: "trailing space", project: "lassie ", wantField: "projects.lassie .name", wantMsg: "leading or trailing spaces"},
		{name: "slash", project: "team/lassie", wantField: "projects.team/lassie.name", wantMsg: `must not contain "/"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := projectFieldTestConfig()
			delete(cfg.Projects, "lassie")
			cfg.Projects[tt.project] = Project{Name: tt.project, Path: "/lassie"}
			errs := cfg.ProjectFieldErrors()
			if len(errs) != 1 || errs[0].Field != tt.wantField || !strings.Contains(errs[0].Message, tt.wantMsg) {
				t.Fatalf("ProjectFieldErrors() = %+v, want field %q containing %q", errs, tt.wantField, tt.wantMsg)
			}
		})
	}
}

func TestProjectFieldErrors_Path(t *testing.T) {
	for _, tc := range []struct {
		name  string
		path  string
		field string
	}{
		{name: "empty", path: "", field: "projects.lassie.path"},
		{name: "relative", path: "Projects/Lassie", field: "projects.lassie.path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := projectFieldTestConfig()
			cfg.Projects["lassie"] = Project{Name: "lassie", Path: tc.path}
			errs := cfg.ProjectFieldErrors()
			if len(errs) != 1 || errs[0].Field != tc.field {
				t.Fatalf("ProjectFieldErrors() = %+v, want one error on %s", errs, tc.field)
			}
		})
	}
}

func TestProjectFieldErrors_Coordinator(t *testing.T) {
	cfg := projectFieldTestConfig()
	cfg.Projects["lassie"] = Project{Name: "lassie", Path: "/lassie", Coordinator: "missing"}
	errs := cfg.ProjectFieldErrors()
	if len(errs) != 1 || errs[0].Field != "projects.lassie.coordinator" || !strings.Contains(errs[0].Message, `unknown coordinator "missing"`) {
		t.Fatalf("ProjectFieldErrors() = %+v, want unknown coordinator field error", errs)
	}

	cfg.Coordinators = map[string]Coordinator{"known": {ID: "known"}}
	cfg.Projects["lassie"] = Project{Name: "lassie", Path: "/lassie", Coordinator: "known"}
	if errs := cfg.ProjectFieldErrors(); len(errs) != 0 {
		t.Fatalf("ProjectFieldErrors() with registered coordinator = %+v, want none", errs)
	}
	cfg.Projects["lassie"] = Project{Name: "lassie", Path: "/lassie", Coordinator: ""}
	if errs := cfg.ProjectFieldErrors(); len(errs) != 0 {
		t.Fatalf("ProjectFieldErrors() with built-in coordinator = %+v, want none", errs)
	}
}

func TestProjectFieldErrors_Allowlist(t *testing.T) {
	cfg := projectFieldTestConfig()
	cfg.Projects["lassie"] = Project{Name: "lassie", Path: "/lassie", Workflows: []string{"", "quick-fix", "quick-fix"}}
	errs := cfg.ProjectFieldErrors()
	want := []string{"projects.lassie.workflows[0]", "projects.lassie.workflows[2]"}
	if len(errs) != len(want) {
		t.Fatalf("ProjectFieldErrors() = %+v, want %d errors", errs, len(want))
	}
	for i, field := range want {
		if errs[i].Field != field {
			t.Errorf("errs[%d].Field = %q, want %q", i, errs[i].Field, field)
		}
	}
	if !strings.Contains(errs[0].Message, "must not be empty") || !strings.Contains(errs[1].Message, "appears twice") {
		t.Errorf("messages = %+v", errs)
	}
}

func TestProjectFieldErrors_Scripts(t *testing.T) {
	for _, field := range []string{"setup_script", "step_script", "teardown_script"} {
		t.Run(field, func(t *testing.T) {
			cfg := projectFieldTestConfig()
			project := cfg.Projects["lassie"]
			switch field {
			case "setup_script":
				project.SetupScript = "scripts/setup.sh"
			case "step_script":
				project.StepScript = "scripts/step.sh"
			case "teardown_script":
				project.TeardownScript = "scripts/teardown.sh"
			}
			cfg.Projects["lassie"] = project
			errs := cfg.ProjectFieldErrors()
			wantField := "projects.lassie." + field
			if len(errs) != 1 || errs[0].Field != wantField || !strings.Contains(errs[0].Message, "must resolve to an absolute path") {
				t.Fatalf("ProjectFieldErrors() = %+v, want one error on %s", errs, wantField)
			}

			project.SetupScript, project.StepScript, project.TeardownScript = "/bin/setup", "/bin/step", "/bin/teardown"
			cfg.Projects["lassie"] = project
			if errs := cfg.ProjectFieldErrors(); len(errs) != 0 {
				t.Fatalf("ProjectFieldErrors() with absolute scripts = %+v, want none", errs)
			}
		})
	}
}

func TestProjectFieldErrors_SortedByName(t *testing.T) {
	cfg := projectFieldTestConfig()
	cfg.Projects = map[string]Project{
		"zeta":  {Name: "zeta", Path: "relative/zeta"},
		"alpha": {Name: "alpha", Path: "relative/alpha"},
		"mid":   {Name: "mid", Path: "/mid"},
	}
	errs := cfg.ProjectFieldErrors()
	wantFields := []string{"projects.alpha.path", "projects.zeta.path"}
	gotFields := make([]string, len(errs))
	for i, err := range errs {
		gotFields[i] = err.Field
	}
	if !reflect.DeepEqual(gotFields, wantFields) {
		t.Fatalf("fields = %v, want %v", gotFields, wantFields)
	}
}

func TestValidateUnchangedWithProjectFieldErrors(t *testing.T) {
	cfg := projectFieldTestConfig()
	cfg.Projects = map[string]Project{
		"team/lassie": {Name: "team/lassie", Path: "/lassie"},
	}
	// New project-name rules live in ProjectFieldErrors only; Validate keeps
	// its previous behavior.
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil (unchanged behavior)", err)
	}
	if errs := cfg.ProjectFieldErrors(); len(errs) != 1 || errs[0].Field != "projects.team/lassie.name" {
		t.Fatalf("ProjectFieldErrors() = %+v, want slash name error", errs)
	}

	cfg.Projects = map[string]Project{"lassie": {Name: "lassie", Path: "relative"}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "path must be absolute") {
		t.Fatalf("Validate() = %v, want relative path error", err)
	}
}
