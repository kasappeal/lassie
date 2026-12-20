package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/creack/pty"
)

// terminalSize is the initial and resized size of a terminal.
type terminalSize struct {
	Cols uint16
	Rows uint16
}

// resizeMessage is the one text frame a client sends: binary frames are
// keyboard input, text frames are JSON control messages.
type resizeMessage struct {
	Type string `json:"type"`
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

// serveTerminal runs argv in a PTY in dir and bridges it over the WebSocket
// upgraded from r: binary frames carry input and output, a text frame
// {"type":"resize","cols":N,"rows":N} resizes the PTY. It knows nothing about
// runs or chats. The process is killed when the socket closes, and the socket
// closes when the process exits. Failures after the upgrade are sent as the
// close reason, since a browser cannot read an HTTP error from a failed
// WebSocket handshake.
func serveTerminal(w http.ResponseWriter, r *http.Request, argv []string, dir string, env []string, size terminalSize, startErr error) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept already replied
	}
	defer conn.CloseNow()

	if startErr != nil {
		conn.Close(websocket.StatusPolicyViolation, closeReason(startErr.Error()))
		return
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = dir
	if env == nil {
		env = os.Environ()
	}
	cmd.Env = append(env, "TERM=xterm-256color")
	if size.Cols == 0 || size.Rows == 0 {
		size = terminalSize{Cols: 80, Rows: 24}
	}
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: size.Cols, Rows: size.Rows})
	if err != nil {
		conn.Close(websocket.StatusInternalError, closeReason("start "+argv[0]+": "+err.Error()))
		return
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	defer func() {
		killProcessGroup(cmd, exited)
		_ = ptmx.Close()
	}()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// PTY output -> socket. A read error means the process ended.
	go func() {
		defer cancel()
		buf := make([]byte, 32*1024)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if werr := conn.Write(ctx, websocket.MessageBinary, buf[:n]); werr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()

	// Socket -> PTY.
	go func() {
		defer cancel()
		for {
			kind, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageBinary {
				if _, err := ptmx.Write(data); err != nil {
					return
				}
				continue
			}
			var msg resizeMessage
			if json.Unmarshal(data, &msg) == nil && msg.Type == "resize" && msg.Cols > 0 && msg.Rows > 0 {
				_ = pty.Setsize(ptmx, &pty.Winsize{Cols: msg.Cols, Rows: msg.Rows})
			}
		}
	}()

	<-ctx.Done()
	conn.Close(websocket.StatusNormalClosure, "session ended")
}

// killProcessGroup ends the terminal's process and everything it started: the
// PTY child is a session leader, so its group id is its pid.
func killProcessGroup(cmd *exec.Cmd, exited <-chan struct{}) {
	select {
	case <-exited:
		return
	default:
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-exited
	}
}

func closeReason(s string) string {
	if len(s) > 120 {
		s = s[:120]
	}
	return s
}
