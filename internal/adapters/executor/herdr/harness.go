package herdr

import "fmt"

// HarnessLaunchArgs translates harness settings into the arguments that go
// after `--` in `herdr agent start`. One adapter per harness kind: the kind
// owns its own flag language, so supporting another agent later means one
// registry entry, not a client change.
func HarnessLaunchArgs(kind, model, thinking string) ([]string, error) {
	switch kind {
	case "", "pi":
		return piLaunchArgs(model, thinking)
	case "claude":
		return claudeLaunchArgs(model, thinking)
	default:
		return nil, fmt.Errorf("harness %q has no launch adapter", kind)
	}
}

// HarnessSystemPromptArgs returns the harness's flag for appending text to its
// system prompt. Both supported harnesses accept the same flag.
func HarnessSystemPromptArgs(kind, text string) ([]string, error) {
	switch kind {
	case "", "pi", "claude":
		return []string{"--append-system-prompt", text}, nil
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

// claudeLaunchArgs builds Claude Code's launch arguments. The model passes
// through as Claude names it (an alias such as "sonnet" or a full model
// name); the thinking level becomes Claude's effort level, which has no
// "off" or "minimal".
func claudeLaunchArgs(model, thinking string) ([]string, error) {
	var args []string
	if model != "" {
		args = append(args, "--model", model)
	}
	if thinking != "" {
		switch thinking {
		case "low", "medium", "high", "xhigh", "max":
			args = append(args, "--effort", thinking)
		default:
			return nil, fmt.Errorf("claude does not accept thinking level %q", thinking)
		}
	}
	return args, nil
}
