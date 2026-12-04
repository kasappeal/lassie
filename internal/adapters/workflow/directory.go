// Package workflow loads Lassie's workflow definitions and creates per-run
// snapshots.
package workflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// The workflow name selects a file in the workflows directory, so it must not
// contain path separators.
var workflowNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// Directory serves the workflows defined in Lassie's global workflows
// directory. The file name without the .yaml extension is the workflow name.
type Directory struct {
	dir string
}

func NewDirectory(dir string) Directory {
	return Directory{dir: dir}
}

// List returns the workflow names available in the directory, sorted. A name
// is the file name without its .yaml extension.
func (d Directory) List() ([]string, error) {
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		return nil, fmt.Errorf("list workflows in %q: %w", d.dir, err)
	}

	var names []string
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".yaml" {
			continue
		}
		names = append(names, strings.TrimSuffix(entry.Name(), ".yaml"))
	}
	sort.Strings(names)
	return names, nil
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
