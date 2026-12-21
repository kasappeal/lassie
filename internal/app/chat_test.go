package app_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
	"github.com/kasappeal/lassie/internal/prompts"
)

func TestChatCommand(t *testing.T) {
	t.Setenv("LASSIE_RUN_ID", "run-parent")
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("LASSIE_BIN", "/old/lassie")

	launch := func(kind, model, thinking string) ([]string, error) {
		return []string{"--model", model, "--thinking", thinking}, nil
	}
	systemPrompt := func(kind, text string) ([]string, error) {
		if kind != "pi" {
			t.Errorf("SystemPromptArgs kind = %q, want pi", kind)
		}
		return []string{"--append-system-prompt", text}, nil
	}
	cfg := domain.Config{
		Harnesses: map[string]domain.HarnessProfile{
			"explore": {Type: "pi", Model: "m", Thinking: "low", Args: []string{"--tools", "read,grep"}},
		},
		Defaults: domain.Defaults{Chat: domain.ChatDefaults{Harness: "explore"}},
		Projects: map[string]domain.Project{"demo": {Name: "demo", Path: "/work/demo"}},
	}
	chat := app.ChatLauncher{
		LaunchArgs:       launch,
		SystemPromptArgs: systemPrompt,
		Binary:           "/opt/lassie/bin/lassie",
	}

	session, err := app.ChatCommand(cfg, "demo", chat)
	if err != nil {
		t.Fatalf("ChatCommand() error = %v", err)
	}
	wantArgv := []string{
		"pi", "--model", "m", "--thinking", "low",
		"--append-system-prompt", prompts.ChatProtocol(),
		"--tools", "read,grep",
	}
	if !slices.Equal(session.Argv, wantArgv) || session.Dir != "/work/demo" {
		t.Errorf("ChatCommand() = %q in %q, want %q in /work/demo", session.Argv, session.Dir, wantArgv)
	}
	if got := envValue(session.Env, "PATH"); got != "/opt/lassie/bin:/usr/bin:/bin" {
		t.Errorf("PATH = %q, want the binary directory prepended", got)
	}
	if got := envValue(session.Env, "LASSIE_BIN"); got != "/opt/lassie/bin/lassie" {
		t.Errorf("LASSIE_BIN = %q, want the binary path", got)
	}
	if _, ok := lookupEnv(session.Env, "LASSIE_RUN_ID"); ok {
		t.Errorf("LASSIE_RUN_ID must be removed from the chat environment")
	}

	chat.Binary = ""
	session, err = app.ChatCommand(cfg, "demo", chat)
	if err != nil {
		t.Fatalf("ChatCommand() without binary error = %v", err)
	}
	if got := envValue(session.Env, "PATH"); got != "/usr/bin:/bin" {
		t.Errorf("PATH without binary = %q, want unchanged", got)
	}
	if _, ok := lookupEnv(session.Env, "LASSIE_RUN_ID"); ok {
		t.Errorf("LASSIE_RUN_ID must be removed even without a binary")
	}

	for _, binary := range []string{"lassie", "./bin/lassie", "/opt/a:b/lassie"} {
		chat.Binary = binary
		session, err = app.ChatCommand(cfg, "demo", chat)
		if err != nil {
			t.Fatalf("ChatCommand() with binary %q error = %v", binary, err)
		}
		if got := envValue(session.Env, "PATH"); got != "/usr/bin:/bin" {
			t.Errorf("PATH with binary %q = %q, want unchanged", binary, got)
		}
		if _, ok := lookupEnv(session.Env, "LASSIE_BIN"); ok && envValue(session.Env, "LASSIE_BIN") == binary {
			t.Errorf("LASSIE_BIN must not be set to the untrusted binary %q", binary)
		}
	}

	if _, err := app.ChatCommand(cfg, "nope", chat); err == nil || !strings.Contains(err.Error(), "unknown project") {
		t.Errorf("unknown project error = %v", err)
	}
	cfg.Defaults.Chat.Harness = ""
	if _, err := app.ChatCommand(cfg, "demo", chat); !errors.Is(err, app.ErrChatNotConfigured) {
		t.Errorf("unconfigured error = %v, want ErrChatNotConfigured", err)
	}
}

func envValue(env []string, name string) string {
	value, _ := lookupEnv(env, name)
	return value
}

func lookupEnv(env []string, name string) (string, bool) {
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value, true
		}
	}
	return "", false
}
