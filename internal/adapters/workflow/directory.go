// Package workflow loads Collie's workflow definitions and creates per-run
// snapshots.
package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"

	"github.com/kasappeal/Collie/internal/app"
	"github.com/kasappeal/Collie/internal/domain"
)

// The workflow name selects a file in the workflows directory, so it must not
// contain path separators.
var workflowNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Directory serves the workflows defined in Collie's global workflows
// directory. The file name without the .yaml extension is the workflow name.
type Directory struct {
	dir string
}

func NewDirectory(dir string) Directory {
	return Directory{dir: dir}
}

func (d Directory) Resolve(name string) (domain.WorkflowSnapshot, error) {
	if !workflowNamePattern.MatchString(name) {
		return domain.WorkflowSnapshot{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
	}

	snapshot, err := Snapshot(filepath.Join(d.dir, name+".yaml"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return domain.WorkflowSnapshot{}, fmt.Errorf("%w: %q", app.ErrWorkflowNotFound, name)
		}
		return domain.WorkflowSnapshot{}, err
	}
	return snapshot, nil
}
