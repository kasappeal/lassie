package herdr

import (
	"strings"
	"testing"
)

func TestHarnessLaunchArgs(t *testing.T) {
	t.Run("pi translates model and thinking", func(t *testing.T) {
		args, err := HarnessLaunchArgs("pi", "opencode-go/kimi-k3.1-pro", "high")
		if err != nil {
			t.Fatalf("HarnessLaunchArgs() unexpected error: %v", err)
		}
		if strings.Join(args, " ") != "--model opencode-go/kimi-k3.1-pro --thinking high" {
			t.Errorf("args = %v, want the pi flags", args)
		}
	})

	t.Run("claude translates model and thinking into effort", func(t *testing.T) {
		args, err := HarnessLaunchArgs("claude", "sonnet", "xhigh")
		if err != nil {
			t.Fatalf("HarnessLaunchArgs() unexpected error: %v", err)
		}
		if strings.Join(args, " ") != "--model sonnet --effort xhigh" {
			t.Errorf("args = %v, want the claude flags", args)
		}
	})

	t.Run("claude refuses levels it has no effort for", func(t *testing.T) {
		for _, level := range []string{"off", "minimal"} {
			if _, err := HarnessLaunchArgs("claude", "", level); err == nil {
				t.Errorf("HarnessLaunchArgs(claude, %q) unexpected nil error", level)
			}
		}
	})

	t.Run("empty settings launch nothing", func(t *testing.T) {
		args, err := HarnessLaunchArgs("pi", "", "")
		if err != nil {
			t.Fatalf("HarnessLaunchArgs() unexpected error: %v", err)
		}
		if len(args) != 0 {
			t.Errorf("args = %v, want none", args)
		}
	})

	t.Run("unknown levels are refused", func(t *testing.T) {
		if _, err := HarnessLaunchArgs("pi", "", "aggressive"); err == nil {
			t.Fatal("HarnessLaunchArgs() unexpected nil error for an unknown level")
		}
	})

	t.Run("unknown harnesses are refused", func(t *testing.T) {
		if _, err := HarnessLaunchArgs("codex", "gpt-5", ""); err == nil {
			t.Fatal("HarnessLaunchArgs() unexpected nil error for an adapter-less harness")
		}
	})
}

func TestHarnessSystemPromptArgs(t *testing.T) {
	tests := []struct {
		name    string
		kind    string
		want    string
		wantErr bool
	}{
		{name: "pi appends the prompt", kind: "pi", want: "--append-system-prompt hello"},
		{name: "claude appends the prompt", kind: "claude", want: "--append-system-prompt hello"},
		{name: "empty kind uses the default adapter", kind: "", want: "--append-system-prompt hello"},
		{name: "unknown harness is refused", kind: "codex", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args, err := HarnessSystemPromptArgs(tt.kind, "hello")
			if tt.wantErr {
				if err == nil {
					t.Fatal("HarnessSystemPromptArgs() unexpected nil error")
				}
				return
			}
			if err != nil {
				t.Fatalf("HarnessSystemPromptArgs() unexpected error: %v", err)
			}
			if strings.Join(args, " ") != tt.want {
				t.Errorf("args = %v, want %q", args, tt.want)
			}
		})
	}
}
