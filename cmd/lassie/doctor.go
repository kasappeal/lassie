package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"

	config "github.com/kasappeal/lassie/internal/adapters/config"
	"github.com/kasappeal/lassie/internal/adapters/git"
	workflow "github.com/kasappeal/lassie/internal/adapters/workflow"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// doctorRunner is the one-method slice of the setup checker the CLI needs.
type doctorRunner interface {
	Run(ctx context.Context) app.DoctorReport
}

// osDoctorEnvironment is the doctor's view of the real machine running this
// process.
type osDoctorEnvironment struct {
	configPath string
}

func (e osDoctorEnvironment) LoadConfig() (domain.Config, error) {
	return config.Load(e.configPath)
}

func (e osDoctorEnvironment) Stat(path string) (os.FileInfo, error) {
	return os.Stat(path)
}

func (e osDoctorEnvironment) ReadFile(path string) ([]byte, error) {
	return os.ReadFile(path)
}

func (e osDoctorEnvironment) LookPath(name string) (string, error) {
	return exec.LookPath(name)
}

func (e osDoctorEnvironment) GOOS() string {
	return runtime.GOOS
}

var _ app.DoctorEnvironment = osDoctorEnvironment{}

// newDoctor composes the setup checker from the real environment, workflow
// directory, and Git client.
func newDoctor(paths runtimePaths) *app.Doctor {
	return app.NewDoctor(
		paths.configPath,
		osDoctorEnvironment{configPath: paths.configPath},
		workflow.NewDirectory(paths.workflowsDir),
		git.NewClient(),
	)
}

func runDoctorCommand(paths runtimePaths, args []string) error {
	return runDoctor(newDoctor(paths), os.Stdout, args)
}

func runDoctor(doctor doctorRunner, out io.Writer, args []string) error {
	flags := flag.NewFlagSet("doctor", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	asJSON := flags.Bool("json", false, "print the report as JSON")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("usage: lassie doctor [--json]")
	}
	if len(flags.Args()) > 0 {
		return fmt.Errorf("usage: lassie doctor [--json]")
	}

	report := doctor.Run(context.Background())
	if *asJSON {
		if err := printDoctorJSON(out, report); err != nil {
			return err
		}
	} else {
		printDoctorText(out, report)
	}
	if !report.OK {
		return errSilent
	}
	return nil
}

type doctorJSONCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

type doctorJSONReport struct {
	OK     bool              `json:"ok"`
	Checks []doctorJSONCheck `json:"checks"`
}

func printDoctorJSON(out io.Writer, report app.DoctorReport) error {
	checks := make([]doctorJSONCheck, 0, len(report.Checks))
	for _, check := range report.Checks {
		checks = append(checks, doctorJSONCheck{
			Name:   check.Name,
			OK:     check.OK,
			Detail: check.Detail,
		})
	}
	encoded, err := json.MarshalIndent(doctorJSONReport{OK: report.OK, Checks: checks}, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, string(encoded))
	return err
}

func printDoctorText(out io.Writer, report app.DoctorReport) {
	maxName := 0
	passed := 0
	for _, check := range report.Checks {
		if len(check.Name) > maxName {
			maxName = len(check.Name)
		}
		if check.OK {
			passed++
		}
	}
	for _, check := range report.Checks {
		status := "FAIL"
		if check.OK {
			status = "ok  "
		}
		fmt.Fprintf(out, "%s  %-*s  %s\n", status, maxName, check.Name, check.Detail)
	}
	fmt.Fprintf(out, "%d of %d checks passed\n", passed, len(report.Checks))
}
