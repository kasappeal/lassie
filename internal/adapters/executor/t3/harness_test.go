package t3

import (
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/domain"
)

func harnessConfig() domain.Config {
	return domain.Config{
		Harnesses: map[string]domain.HarnessProfile{
			"pi":           {Type: "pi", Model: "provider/id"},
			"pi-default":   {Type: "pi"},
			"pi-thinking":  {Type: "pi", Thinking: "high"},
			"claude":       {Type: "claude", Model: "sonnet", Thinking: "high"},
			"claude-zero":  {Type: "claude"},
			"claude-bad":   {Type: "claude", Thinking: "off"},
			"claude-args":  {Type: "claude", Args: []string{"--yolo"}},
			"unknown-type": {Type: "codex"},
		},
	}
}

func TestProfileLaunchMapping(t *testing.T) {
	cfg := harnessConfig()
	tests := []struct {
		name     string
		profile  string
		provider string
		model    string
		options  map[string]string
	}{
		{"pi with model", "pi", "pi", "provider/id", nil},
		{"pi default model", "pi-default", "pi", "", nil},
		{"claude with effort", "claude", "claude", "sonnet", map[string]string{"effort": "high"}},
		{"claude without settings", "claude-zero", "claude", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := profileLaunch(cfg, tt.profile)
			if err != nil {
				t.Fatalf("profileLaunch() error: %v", err)
			}
			if spec.Provider != tt.provider || spec.Model != tt.model {
				t.Errorf("spec = %+v, want provider %q model %q", spec, tt.provider, tt.model)
			}
			if len(spec.Options) != len(tt.options) {
				t.Fatalf("options = %v, want %v", spec.Options, tt.options)
			}
			for key, want := range tt.options {
				if spec.Options[key] != want {
					t.Errorf("option %q = %q, want %q", key, spec.Options[key], want)
				}
			}
		})
	}
}

func TestProfileLaunchRejections(t *testing.T) {
	cfg := harnessConfig()
	tests := []struct {
		name    string
		profile string
		wantErr string
	}{
		{"pi thinking", "pi-thinking", "pi thinking is not supported under the t3 executor"},
		{"args", "claude-args", "args are terminal flags and are not supported under the t3 executor"},
		{"unknown type", "unknown-type", `harness "codex" has no T3 provider`},
		{"invalid claude thinking", "claude-bad", "does not accept thinking level"},
		{"unknown profile", "missing", `unknown harness profile "missing"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := profileLaunch(cfg, tt.profile)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("profileLaunch() error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}
