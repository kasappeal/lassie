package app_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestChatCommand(t *testing.T) {
	launch := func(kind, model, thinking string) ([]string, error) {
		return []string{"--model", model, "--thinking", thinking}, nil
	}
	cfg := domain.Config{
		Harnesses: map[string]domain.HarnessProfile{
			"explore": {Type: "pi", Model: "m", Thinking: "low", Args: []string{"--tools", "read,grep"}},
		},
		Defaults: domain.Defaults{Chat: domain.ChatDefaults{Harness: "explore"}},
		Projects: map[string]domain.Project{"demo": {Name: "demo", Path: "/work/demo"}},
	}

	argv, dir, err := app.ChatCommand(cfg, "demo", launch)
	if err != nil {
		t.Fatalf("ChatCommand() error = %v", err)
	}
	want := []string{"pi", "--model", "m", "--thinking", "low", "--tools", "read,grep"}
	if !slices.Equal(argv, want) || dir != "/work/demo" {
		t.Errorf("ChatCommand() = %q in %q, want %q in /work/demo", argv, dir, want)
	}

	if _, _, err := app.ChatCommand(cfg, "nope", launch); err == nil || !strings.Contains(err.Error(), "unknown project") {
		t.Errorf("unknown project error = %v", err)
	}
	cfg.Defaults.Chat.Harness = ""
	if _, _, err := app.ChatCommand(cfg, "demo", launch); !errors.Is(err, app.ErrChatNotConfigured) {
		t.Errorf("unconfigured error = %v, want ErrChatNotConfigured", err)
	}
}
