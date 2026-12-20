package main

import (
	"os"
	"os/exec"
	"runtime"

	config "github.com/kasappeal/lassie/internal/adapters/config"
	"github.com/kasappeal/lassie/internal/adapters/git"
	workflow "github.com/kasappeal/lassie/internal/adapters/workflow"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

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
