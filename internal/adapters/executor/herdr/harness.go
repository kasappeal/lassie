package herdr

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

const harnessShimScript = `#!/bin/sh
export PATH="${COLLIE_ORIG_PATH:-$PATH}"
if [ -n "$COLLIE_HARNESS_SCRIPT" ]; then
  exec "$COLLIE_HARNESS_SCRIPT" "${COLLIE_REAL_HARNESS:-pi}" "$@"
fi
exec "${COLLIE_REAL_HARNESS:-pi}" "$@"
`

// ensureHarnessShim writes the executable shim for kind into shimsDir so a
// pane with shimsDir prepended to PATH invokes COLLIE_HARNESS_SCRIPT when
// Herdr launches the harness executable.
func ensureHarnessShim(shimsDir, kind string) (string, error) {
	if kind == "" {
		kind = "pi"
	}
	if err := os.MkdirAll(shimsDir, 0o755); err != nil {
		return "", fmt.Errorf("create harness shims directory: %w", err)
	}
	shimPath := filepath.Join(shimsDir, kind)
	if err := os.WriteFile(shimPath, []byte(harnessShimScript), 0o755); err != nil {
		return "", fmt.Errorf("write harness shim %q: %w", shimPath, err)
	}
	return resolveRealHarness(kind, shimsDir), nil
}

func resolveRealHarness(kind, shimsDir string) string {
	cleanShims := filepath.Clean(shimsDir)
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || filepath.Clean(dir) == cleanShims {
			continue
		}
		candidate := filepath.Join(dir, kind)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	if path, err := exec.LookPath(kind); err == nil && filepath.Clean(filepath.Dir(path)) != cleanShims {
		return path
	}
	return kind
}

// HarnessLaunchArgs translates harness settings into the arguments that go
// after `--` in `herdr agent start`. One adapter per harness kind: the kind
// owns its own flag language, so supporting another agent later means one
// registry entry, not a client change.
func HarnessLaunchArgs(kind, model, thinking string) ([]string, error) {
	switch kind {
	case "", "pi":
		return piLaunchArgs(model, thinking)
	default:
		return nil, fmt.Errorf("harness %q has no launch adapter", kind)
	}
}

// piLaunchArgs builds pi's launch arguments. The model passes through as a
// pattern ("provider/id"); the thinking level is validated here too, even
// though the schema checks it, because the adapter is the authority on the
// flag language.
func piLaunchArgs(model, thinking string) ([]string, error) {
	var args []string
	if model != "" {
		args = append(args, "--model", model)
	}
	if thinking != "" {
		switch thinking {
		case "off", "minimal", "low", "medium", "high", "xhigh", "max":
			args = append(args, "--thinking", thinking)
		default:
			return nil, fmt.Errorf("pi does not accept thinking level %q", thinking)
		}
	}
	return args, nil
}
