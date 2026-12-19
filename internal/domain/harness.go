package domain

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// harnessThinkingLevels lists the harnesses Lassie can launch and the
// thinking levels each one accepts. The launch adapters translate a level
// into the harness's own flag and check it again when a session starts.
var harnessThinkingLevels = map[string][]string{
	"pi":     {"off", "minimal", "low", "medium", "high", "xhigh", "max"},
	"claude": {"low", "medium", "high", "xhigh", "max"},
}

// ValidateHarness checks that harness is one Lassie can launch and that it
// accepts the thinking level. An empty thinking level is always accepted.
func ValidateHarness(harness, thinking string) error {
	levels, ok := harnessThinkingLevels[harness]
	if !ok {
		return fmt.Errorf("unsupported harness %q (supported: %s)", harness, strings.Join(supportedHarnesses(), ", "))
	}
	if thinking != "" && !slices.Contains(levels, thinking) {
		return fmt.Errorf("unsupported thinking level %q (harness %s accepts %s)", thinking, harness, strings.Join(levels, ", "))
	}
	return nil
}

// knownThinkingLevel reports whether any harness accepts the level. A step
// that names no harness is checked this way, because its harness comes from
// config.yaml, which workflow validation does not see; the launch adapter
// checks the level against the real harness when the session starts.
func knownThinkingLevel(thinking string) bool {
	for _, levels := range harnessThinkingLevels {
		if slices.Contains(levels, thinking) {
			return true
		}
	}
	return false
}

func supportedHarnesses() []string {
	names := make([]string, 0, len(harnessThinkingLevels))
	for name := range harnessThinkingLevels {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
