package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kasappeal/lassie/internal/domain"
	"github.com/kasappeal/lassie/internal/prompts"
)

// ErrChatNotConfigured is returned when defaults.chat.harness is not set.
var ErrChatNotConfigured = errors.New("chat is not configured: set defaults.chat.harness")

// LaunchArgsFunc translates a harness type, model, and thinking level into the
// harness's own launch flags. The executors' launch adapters implement it.
type LaunchArgsFunc func(kind, model, thinking string) ([]string, error)

// SystemPromptArgsFunc translates a harness type and text into the harness's
// own system-prompt flag. The executors' launch adapters implement it.
type SystemPromptArgsFunc func(kind, text string) ([]string, error)

// ChatLauncher is what app.ChatCommand needs to launch a chat: the harness
// launch adapter, its system-prompt flag, and the running service binary.
type ChatLauncher struct {
	LaunchArgs       LaunchArgsFunc
	SystemPromptArgs SystemPromptArgsFunc
	Binary           string
}

// ChatSession is the process a chat terminal runs.
type ChatSession struct {
	Argv []string
	Dir  string
	Env  []string
}

// ChatCommand resolves the process a chat terminal runs: the harness of
// defaults.chat.harness with the profile's launch flags, the chat instructions
// appended to its system prompt, and the profile's args, in the project's
// checkout. It is not tied to any run or executor.
func ChatCommand(cfg domain.Config, project string, chat ChatLauncher) (ChatSession, error) {
	name := cfg.Defaults.Chat.Harness
	if name == "" {
		return ChatSession{}, ErrChatNotConfigured
	}
	p, ok := cfg.Projects[project]
	if !ok {
		return ChatSession{}, fmt.Errorf("unknown project %q", project)
	}
	profile, err := cfg.Profile(name)
	if err != nil {
		return ChatSession{}, err
	}
	args, err := chat.LaunchArgs(profile.Type, profile.Model, profile.Thinking)
	if err != nil {
		return ChatSession{}, err
	}
	promptArgs, err := chat.SystemPromptArgs(profile.Type, prompts.ChatProtocol())
	if err != nil {
		return ChatSession{}, err
	}
	argv := append([]string{profile.Type}, args...)
	argv = append(argv, promptArgs...)
	argv = append(argv, profile.Args...)
	return ChatSession{Argv: argv, Dir: p.Path, Env: chatEnv(chat.Binary)}, nil
}

// chatEnv is the service environment with LASSIE_RUN_ID removed and, when the
// binary is known, PATH prefixed by its directory and LASSIE_BIN set to it.
// The PATH entry is only added for an absolute path without a list separator:
// a relative directory would put the project's checkout (untrusted content) on
// PATH, and a separator would smuggle in extra entries.
func chatEnv(binary string) []string {
	if !filepath.IsAbs(binary) || strings.ContainsRune(binary, os.PathListSeparator) {
		binary = ""
	}
	environ := os.Environ()
	env := make([]string, 0, len(environ)+2)
	pathValue := ""
	hadPath := false
	for _, entry := range environ {
		key, value, _ := strings.Cut(entry, "=")
		if key == "LASSIE_RUN_ID" {
			continue
		}
		if binary != "" {
			switch key {
			case "PATH":
				pathValue = value
				hadPath = true
				continue
			case "LASSIE_BIN":
				continue
			}
		}
		env = append(env, entry)
	}
	if binary != "" {
		prefix := filepath.Dir(binary)
		if hadPath && pathValue != "" {
			prefix += string(os.PathListSeparator) + pathValue
		}
		env = append(env, "PATH="+prefix, "LASSIE_BIN="+binary)
	}
	return env
}
