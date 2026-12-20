package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/app"
)

const doctorJSONGolden = `{
  "ok": false,
  "checks": [
    {
      "name": "config.yaml",
      "ok": true,
      "detail": "/config/lassie/config.yaml"
    },
    {
      "name": "workflow:broken",
      "ok": false,
      "detail": "step \"plan\": unknown harness profile \"gpt\""
    }
  ]
}
`

func failingDoctorReport() app.DoctorReport {
	return app.DoctorReport{
		OK: false,
		Checks: []app.DoctorCheck{
			{Name: "config.yaml", OK: true, Detail: "/config/lassie/config.yaml"},
			{Name: "workflow:broken", OK: false, Detail: `step "plan": unknown harness profile "gpt"`},
		},
	}
}

func passingDoctorReport() app.DoctorReport {
	return app.DoctorReport{
		OK: true,
		Checks: []app.DoctorCheck{
			{Name: "config.yaml", OK: true, Detail: "/config/lassie/config.yaml"},
			{Name: "git", OK: true, Detail: "/usr/bin/git"},
		},
	}
}

type fakeDoctorRunner struct {
	report app.DoctorReport
}

func (f fakeDoctorRunner) Run(ctx context.Context) app.DoctorReport {
	return f.report
}

func TestRunDoctorText(t *testing.T) {
	cases := []struct {
		name    string
		report  app.DoctorReport
		wantOut string
		wantErr error
	}{
		{
			name:   "passing report",
			report: passingDoctorReport(),
			wantOut: "ok    config.yaml  /config/lassie/config.yaml\n" +
				"ok    git          /usr/bin/git\n" +
				"2 of 2 checks passed\n",
			wantErr: nil,
		},
		{
			name:   "failing report",
			report: failingDoctorReport(),
			wantOut: "ok    config.yaml      /config/lassie/config.yaml\n" +
				"FAIL  workflow:broken  step \"plan\": unknown harness profile \"gpt\"\n" +
				"1 of 2 checks passed\n",
			wantErr: errSilent,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := runDoctor(fakeDoctorRunner{report: tc.report}, &out, nil)
			if err != tc.wantErr {
				t.Errorf("error = %v, want %v", err, tc.wantErr)
			}
			if out.String() != tc.wantOut {
				t.Errorf("stdout = %q, want %q", out.String(), tc.wantOut)
			}
		})
	}
}

func TestRunDoctorJSON(t *testing.T) {
	var out strings.Builder
	err := runDoctor(fakeDoctorRunner{report: failingDoctorReport()}, &out, []string{"--json"})
	if err != errSilent {
		t.Errorf("error = %v, want errSilent", err)
	}
	if out.String() != doctorJSONGolden {
		t.Errorf("JSON output:\n%s\nwant:\n%s", out.String(), doctorJSONGolden)
	}

	out.Reset()
	err = runDoctor(fakeDoctorRunner{report: passingDoctorReport()}, &out, []string{"--json"})
	if err != nil {
		t.Errorf("passing JSON error = %v, want nil", err)
	}
	if !strings.Contains(out.String(), `"ok": true`) || !strings.HasSuffix(out.String(), "\n") {
		t.Errorf("passing JSON output = %q", out.String())
	}
}

func TestRunDoctorUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"extra"}, {"--nope"}} {
		var out strings.Builder
		err := runDoctor(fakeDoctorRunner{report: passingDoctorReport()}, &out, args)
		if err == nil || err.Error() != "usage: lassie doctor [--json]" {
			t.Errorf("args %v error = %v, want usage error", args, err)
		}
		if out.Len() != 0 {
			t.Errorf("args %v wrote output %q, want none", args, out.String())
		}
	}
}

func TestDoctorHelpListsCommand(t *testing.T) {
	output := captureStdout(t, func() {
		if err := dispatch([]string{"help"}); err != nil {
			t.Fatalf("dispatch(help): %v", err)
		}
	})
	if !strings.Contains(output, "doctor [--json]") {
		t.Errorf("help output missing doctor [--json]: %s", output)
	}
}

func TestRunDoctorCommandNeedsNoSocket(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "pi"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write pi stub: %v", err)
	}
	t.Setenv("PATH", binDir)

	configDir := filepath.Join(root, "config", "lassie")
	workflowsDir := filepath.Join(configDir, "workflows")
	if err := os.MkdirAll(workflowsDir, 0o755); err != nil {
		t.Fatalf("mkdir workflows: %v", err)
	}
	projectDir := filepath.Join(root, "project")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}
	configPath := filepath.Join(configDir, "config.yaml")
	configYAML := "version: 1\n" +
		"harnesses:\n  pi:\n    type: pi\n" +
		"defaults:\n  executor: fake\n  harness: pi\n  coordinator:\n    harness: pi\n" +
		"projects:\n  api:\n    path: " + projectDir + "\n    worktree: false\n"
	if err := os.WriteFile(configPath, []byte(configYAML), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	paths := runtimePaths{
		configPath:   configPath,
		workflowsDir: workflowsDir,
		socket:       filepath.Join(root, "missing", "lassie.sock"),
	}
	var err error
	output := captureStdout(t, func() {
		err = runDoctorCommand(paths, nil)
	})
	if err != nil {
		t.Fatalf("runDoctorCommand() error = %v, output = %s", err, output)
	}
	if !strings.Contains(output, "checks passed") {
		t.Errorf("output = %q, want a passing summary", output)
	}
}
