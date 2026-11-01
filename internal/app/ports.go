// Package app contains Collie's application use cases and ports.
package app

import (
	"context"
	"errors"

	"github.com/kasappeal/Collie/internal/domain"
)

var ErrTaskRunNotFound = errors.New("task run not found")

type GitInspector interface {
	Inspect(ctx context.Context, projectPath string) (domain.GitInfo, error)
}

type TaskRunRepository interface {
	CreateTaskRun(context.Context, domain.TaskRun, domain.Event) error
	GetTaskRun(context.Context, string) (domain.TaskRun, error)
	SaveTaskRun(context.Context, domain.TaskRun, domain.Event) error
	TaskRunEvents(context.Context, string) ([]domain.Event, error)
}
