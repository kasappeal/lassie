// Package herdrapp adds Herdr Desktop visibility to the herdrcore executor:
// it implements herdrcore's optional WindowClient over the herdr-app CLI.
package herdrapp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// CommandRunner runs one herdr-app command and returns its standard output.
// It is the test seam: tests provide canned answers instead of the real CLI.
type CommandRunner interface {
	Output(ctx context.Context, args ...string) (string, error)
}

type execRunner struct{}

// Output runs herdr-app through exec.CommandContext. Exiting commands include
// the CLI's standard error in the returned message because it describes the
// problem better than exit codes.
func (execRunner) Output(ctx context.Context, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "herdr-app", args...)
	output, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("herdr-app %s: %s", strings.Join(args, " "), bytes.TrimSpace(exitErr.Stderr))
		}
		return "", fmt.Errorf("herdr-app %s: %w", strings.Join(args, " "), err)
	}
	return string(bytes.TrimSpace(output)), nil
}
