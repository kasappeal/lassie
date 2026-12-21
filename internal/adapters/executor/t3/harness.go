package t3

import (
	"fmt"

	"github.com/kasappeal/lassie/internal/domain"
)

// LaunchSpec is the T3 provider, model, and options for one harness profile.
type LaunchSpec struct {
	Provider string
	Model    string
	Options  map[string]string
}

// providerFor maps a Lassie harness type to its T3 provider id. The ids are a
// guess until checked against a real T3 CLI, so they live in one table.
func providerFor(kind string) (string, bool) {
	switch kind {
	case "pi":
		return "pi", true
	case "claude":
		return "claude", true
	default:
		return "", false
	}
}

// profileLaunch turns a harness profile into T3 launch settings. The adapter
// owns the flag language, so it re-checks the t3 profile limits as the
// authority after domain validation.
func profileLaunch(cfg domain.Config, name string) (LaunchSpec, error) {
	profile, err := cfg.Profile(name)
	if err != nil {
		return LaunchSpec{}, err
	}
	if len(profile.Args) > 0 {
		return LaunchSpec{}, fmt.Errorf("harness profile %q: args are terminal flags and are not supported under the t3 executor (T3 owns the agent's permissions and tools)", name)
	}
	provider, ok := providerFor(profile.Type)
	if !ok {
		return LaunchSpec{}, fmt.Errorf("harness %q has no T3 provider", profile.Type)
	}
	spec := LaunchSpec{Provider: provider, Model: profile.Model}
	switch profile.Type {
	case "pi":
		if profile.Thinking != "" {
			return LaunchSpec{}, fmt.Errorf("harness profile %q: pi thinking is not supported under the t3 executor", name)
		}
	case "claude":
		if profile.Thinking != "" {
			switch profile.Thinking {
			case "low", "medium", "high", "xhigh", "max":
				spec.Options = map[string]string{"effort": profile.Thinking}
			default:
				return LaunchSpec{}, fmt.Errorf("harness profile %q: claude does not accept thinking level %q", name, profile.Thinking)
			}
		}
	}
	return spec, nil
}
