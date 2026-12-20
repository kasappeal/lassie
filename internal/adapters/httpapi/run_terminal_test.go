package httpapi_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

type fakeAttacher struct {
	err      error
	sessions []string
	script   string
}

func (f *fakeAttacher) AttachCommand(session string) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.sessions = append(f.sessions, session)
	return []string{f.script, session}, nil
}

func attachServer(t *testing.T, attacher app.SessionAttacher) *httptest.Server {
	t.Helper()
	runs := &fakeRuns{runs: map[string]domain.TaskRun{
		"run-1": {ID: "run-1", Project: "demo", Status: domain.RunRunning, Metadata: map[string]string{
			"agent_name":         "lassie-run1",
			"agent_name.build":   "lassie-run1-build",
			"agent_name.noagent": "",
		}},
	}}
	server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, domain.Config{}, nil, nil)
	if attacher != nil {
		server.SetSessionAttacher(attacher)
	}
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return ts
}

// attachScript stands in for `herdr agent attach` / `hc attach`: it records
// its pid and arguments, then echoes input.
func attachScript(t *testing.T) (script, pidFile string) {
	t.Helper()
	dir := t.TempDir()
	pidFile = filepath.Join(dir, "pid")
	script = filepath.Join(dir, "attach")
	body := "#!/bin/sh\necho $$ > " + pidFile + "\necho \"attached to $1\"\nexec cat\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return script, pidFile
}

func dialRunTerminal(t *testing.T, ts *httptest.Server, path string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+path, nil)
	if err != nil {
		t.Fatalf("Dial() error = %v", err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	return conn
}

func TestRunTerminalAttachesCoordinatorAndStep(t *testing.T) {
	script, pidFile := attachScript(t)
	attacher := &fakeAttacher{script: script}
	ts := attachServer(t, attacher)

	for _, tt := range []struct{ path, session string }{
		{"/v1/runs/run-1/terminal", "lassie-run1"},
		{"/v1/runs/run-1/terminal?step=build", "lassie-run1-build"},
	} {
		conn := dialRunTerminal(t, ts, tt.path)
		readUntil(t, conn, "attached to "+tt.session)
		// Typing is allowed: input reaches the attached process.
		if err := conn.Write(context.Background(), websocket.MessageBinary, []byte("typed\n")); err != nil {
			t.Fatal(err)
		}
		readUntil(t, conn, "typed")

		raw, _ := os.ReadFile(pidFile)
		var pid int
		for _, c := range strings.TrimSpace(string(raw)) {
			pid = pid*10 + int(c-'0')
		}
		conn.Close(websocket.StatusNormalClosure, "")
		deadline := time.Now().Add(5 * time.Second)
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(deadline) {
				t.Fatalf("attach client %d still running after the socket closed", pid)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	if len(attacher.sessions) != 2 {
		t.Errorf("sessions attached = %v, want coordinator then step", attacher.sessions)
	}
}

func TestRunTerminalFailuresAreCloseReasons(t *testing.T) {
	script, _ := attachScript(t)
	tests := []struct {
		name     string
		attacher app.SessionAttacher
		path     string
		want     string
	}{
		{"no attacher", nil, "/v1/runs/run-1/terminal", "not supported"},
		{"unsupported executor", &fakeAttacher{err: app.ErrAttachUnsupported}, "/v1/runs/run-1/terminal", "not supported"},
		{"unknown run", &fakeAttacher{script: script}, "/v1/runs/nope/terminal", "not found"},
		{"step without a session", &fakeAttacher{script: script}, "/v1/runs/run-1/terminal?step=other", "has no live session"},
		{"step with a cleared session", &fakeAttacher{script: script}, "/v1/runs/run-1/terminal?step=noagent", "no live session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := attachServer(t, tt.attacher)
			conn := dialRunTerminal(t, ts, tt.path)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, err := conn.Read(ctx)
			if websocket.CloseStatus(err) != websocket.StatusPolicyViolation || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("read error = %v, want policy violation containing %q", err, tt.want)
			}
		})
	}
}

func TestRunResponseReportsAttachable(t *testing.T) {
	script, _ := attachScript(t)
	tests := []struct {
		name     string
		attacher app.SessionAttacher
		want     bool
	}{
		{"attachable executor", &fakeAttacher{script: script}, true},
		{"orca-like executor", &fakeAttacher{err: app.ErrAttachUnsupported}, false},
		{"fake executor", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ts := attachServer(t, tt.attacher)
			res, err := http.Get(ts.URL + "/v1/runs/run-1")
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			var got struct {
				Attachable bool `json:"attachable"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatal(err)
			}
			if got.Attachable != tt.want {
				t.Errorf("attachable = %v, want %v (body %s)", got.Attachable, tt.want, body)
			}
		})
	}
}
