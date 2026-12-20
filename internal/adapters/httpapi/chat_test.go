package httpapi_test

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	herdrexecutor "github.com/kasappeal/lassie/internal/adapters/executor/herdr"
	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// chatServer returns a test server whose "pi" harness is a shell script that
// prints its working directory and arguments, records its pid, then echoes
// its input.
func chatServer(t *testing.T, chatHarness string) (*httptest.Server, string, string) {
	t.Helper()
	bin := t.TempDir()
	pidFile := filepath.Join(t.TempDir(), "pid")
	script := "#!/bin/sh\necho $$ > " + pidFile + "\necho \"cwd=$(pwd) args=$*\"\n" +
		"echo \"env_PATH=$PATH\"\n" +
		"echo \"env_LASSIE_BIN=${LASSIE_BIN-unset}\"\n" +
		"echo \"env_LASSIE_RUN_ID=${LASSIE_RUN_ID-unset}\"\nexec cat\n"
	if err := os.WriteFile(filepath.Join(bin, "pi"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))

	serviceDir := t.TempDir()
	binary := filepath.Join(serviceDir, "lassie")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	project := t.TempDir()
	cfg := domain.Config{
		Harnesses: map[string]domain.HarnessProfile{"explore": {Type: "pi", Args: []string{"--read-only"}}},
		Defaults:  domain.Defaults{Executor: domain.ExecutorFake, Harness: "explore", Chat: domain.ChatDefaults{Harness: chatHarness}},
		Projects:  map[string]domain.Project{"demo": {Name: "demo", Path: project}},
	}
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, cfg, nil, nil)
	server.SetChat(app.ChatLauncher{
		LaunchArgs:       herdrexecutor.HarnessLaunchArgs,
		SystemPromptArgs: herdrexecutor.HarnessSystemPromptArgs,
		Binary:           binary,
	})
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return ts, pidFile, binary
}

func dialChat(t *testing.T, ts *httptest.Server, query string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/v1/chat/terminal?"+query, nil)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func readUntil(t *testing.T, conn *websocket.Conn, want string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var got strings.Builder
	for !strings.Contains(got.String(), want) {
		_, data, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("read error = %v; output so far %q, want %q", err, got.String(), want)
		}
		got.Write(data)
	}
	return got.String()
}

func TestChatTerminalRunsHarnessInProject(t *testing.T) {
	t.Setenv("LASSIE_RUN_ID", "run-parent")
	ts, pidFile, binary := chatServer(t, "explore")
	conn := dialChat(t, ts, "project=demo&cols=100&rows=30")

	out := readUntil(t, conn, "env_LASSIE_RUN_ID=unset")
	if !strings.Contains(out, "cwd=") {
		t.Errorf("output = %q, want the working directory", out)
	}
	if !strings.Contains(out, "env_PATH="+filepath.Dir(binary)+":") {
		t.Errorf("output = %q, want PATH prefixed with %q", out, filepath.Dir(binary))
	}
	if !strings.Contains(out, "env_LASSIE_BIN="+binary) {
		t.Errorf("output = %q, want LASSIE_BIN=%q", out, binary)
	}
	if strings.Contains(out, "env_LASSIE_RUN_ID=run-parent") {
		t.Errorf("output = %q, LASSIE_RUN_ID must be unset", out)
	}
	promptFlag := strings.Index(out, "--append-system-prompt")
	profileArg := strings.Index(out, "--read-only")
	if promptFlag < 0 || profileArg < 0 || promptFlag > profileArg {
		t.Errorf("output = %q, want --append-system-prompt before --read-only", out)
	}

	// Input reaches the process and its echo comes back.
	if err := conn.Write(context.Background(), websocket.MessageBinary, []byte("hello chat\n")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, conn, "hello chat")

	// A resize message is accepted.
	if err := conn.Write(context.Background(), websocket.MessageText, []byte(`{"type":"resize","cols":120,"rows":40}`)); err != nil {
		t.Fatal(err)
	}

	// Closing the socket kills the process.
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	var pid int
	for _, c := range strings.TrimSpace(string(raw)) {
		pid = pid*10 + int(c-'0')
	}
	conn.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("process %d still running after the socket closed", pid)
}

func TestChatTerminalReportsFailuresAsCloseReason(t *testing.T) {
	tests := []struct {
		name        string
		chatHarness string
		query       string
		want        string
	}{
		{"not configured", "", "project=demo", "defaults.chat.harness"},
		{"unknown project", "explore", "project=nope", "unknown project"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts, _, _ := chatServer(t, tt.chatHarness)
			conn := dialChat(t, ts, tt.query)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, err := conn.Read(ctx)
			if got := websocket.CloseStatus(err); got != websocket.StatusPolicyViolation {
				t.Fatalf("close status = %d (%v), want policy violation", got, err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want reason containing %q", err, tt.want)
			}
		})
	}
}

func TestXtermAssetsAreServed(t *testing.T) {
	ts, _, _ := chatServer(t, "explore")
	for file, wantType := range map[string]string{"xterm.js": "javascript", "addon-fit.js": "javascript", "xterm.css": "css"} {
		res, err := ts.Client().Get(ts.URL + "/assets/xterm/" + file)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), wantType) {
			t.Errorf("%s: status %d type %q", file, res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
	res, _ := ts.Client().Get(ts.URL + "/assets/xterm/other.js")
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Errorf("unknown asset status = %d, want 404", res.StatusCode)
	}
}
