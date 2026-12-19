package herdrcore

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
