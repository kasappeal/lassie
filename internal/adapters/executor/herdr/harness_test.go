package herdr

import (
	"os"
	"os/exec"
	"path/filepath"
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

func TestEnsureHarnessShim(t *testing.T) {
	dir := t.TempDir()
	shimsDir := filepath.Join(dir, "shims")
	realBinDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(realBinDir, 0o755); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}

	realPi := filepath.Join(realBinDir, "pi")
	if err := os.WriteFile(realPi, []byte("#!/bin/sh\nprintf 'real-pi:%s' \"$*\"\n"), 0o755); err != nil {
		t.Fatalf("write fake pi: %v", err)
	}

	harnessScript := filepath.Join(dir, "harness.sh")
	// Verify PATH inside harness_script no longer starts with shimsDir and $@ starts with realPi.
	scriptBody := "#!/bin/sh\nprintf 'wrapped:%s|path:%s' \"$*\" \"$PATH\"\n"
	if err := os.WriteFile(harnessScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatalf("write harness script: %v", err)
	}

	t.Setenv("PATH", shimsDir+string(os.PathListSeparator)+realBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	resolved, err := ensureHarnessShim(shimsDir, "pi")
	if err != nil {
		t.Fatalf("ensureHarnessShim() unexpected error: %v", err)
	}
	if resolved != realPi {
		t.Fatalf("resolved real harness = %q, want %q", resolved, realPi)
	}

	origPath := realBinDir + string(os.PathListSeparator) + "/usr/bin:/bin"
	cmd := exec.Command(filepath.Join(shimsDir, "pi"), "--model", "sonnet", "--thinking", "high")
	cmd.Env = append(os.Environ(),
		"PATH="+shimsDir+string(os.PathListSeparator)+origPath,
		"COLLIE_ORIG_PATH="+origPath,
		"COLLIE_HARNESS_SCRIPT="+harnessScript,
		"COLLIE_REAL_HARNESS="+resolved,
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run shim: %v (%s)", err, output)
	}
	want := "wrapped:" + realPi + " --model sonnet --thinking high|path:" + origPath
	if string(output) != want {
		t.Errorf("shim output = %q, want %q", string(output), want)
	}
}
