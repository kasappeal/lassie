package app

import (
	"errors"
	"fmt"

	"github.com/kasappeal/lassie/internal/domain"
)

// ErrChatNotConfigured is returned when defaults.chat.harness is not set.
var ErrChatNotConfigured = errors.New("chat is not configured: set defaults.chat.harness")

// LaunchArgsFunc translates a harness type, model, and thinking level into the
// harness's own launch flags. The executors' launch adapters implement it.
type LaunchArgsFunc func(kind, model, thinking string) ([]string, error)

// ChatCommand resolves the process a chat terminal runs: the harness of
// defaults.chat.harness with the profile's launch flags and args, in the
// project's checkout. It is not tied to any run or executor.
func ChatCommand(cfg domain.Config, project string, launchArgs LaunchArgsFunc) (argv []string, dir string, err error) {
	name := cfg.Defaults.Chat.Harness
	if name == "" {
		return nil, "", ErrChatNotConfigured
	}
	p, ok := cfg.Projects[project]
	if !ok {
		return nil, "", fmt.Errorf("unknown project %q", project)
	}
	profile, err := cfg.Profile(name)
	if err != nil {
		return nil, "", err
	}
	args, err := launchArgs(profile.Type, profile.Model, profile.Thinking)
	if err != nil {
		return nil, "", err
	}
	argv = append([]string{profile.Type}, args...)
	argv = append(argv, profile.Args...)
	return argv, p.Path, nil
}
