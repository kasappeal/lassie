package herdrapp

import (
	"github.com/kasappeal/lassie/internal/adapters/executor/herdrcore"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// NewExecutor composes the herdrcore executor with the herdr-app window
// client: the same hc launch/send/wait/read behavior plus one Herdr Desktop
// space per run and named tabs per session.
func NewExecutor(repos app.TaskRunRepository, artifactsDir string, projects domain.Config, workflows app.WorkflowSource, configDir, socket, binaryPath string) herdrcore.Executor {
	return herdrcore.NewExecutor(herdrcore.NewClient(), repos, artifactsDir, projects, workflows, configDir, socket, binaryPath).
		WithWindowClient(NewClient())
}
