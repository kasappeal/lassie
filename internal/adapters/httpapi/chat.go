package httpapi

import (
	"embed"
	"errors"
	"net/http"
	"strconv"

	"github.com/kasappeal/lassie/internal/app"
)

// xtermAssets is the vendored xterm.js terminal emulator (MIT) and its fit
// addon, served to the Web UI so it needs no CDN.
//
//go:embed vendor/xterm/xterm.js vendor/xterm/xterm.css vendor/xterm/addon-fit.js
var xtermAssets embed.FS

var xtermContentTypes = map[string]string{
	"xterm.js":     "text/javascript; charset=utf-8",
	"addon-fit.js": "text/javascript; charset=utf-8",
	"xterm.css":    "text/css; charset=utf-8",
}

func (s *Server) handleXtermAsset(w http.ResponseWriter, r *http.Request) {
	file := r.PathValue("file")
	contentType, ok := xtermContentTypes[file]
	if !ok {
		http.NotFound(w, r)
		return
	}
	data, err := xtermAssets.ReadFile("vendor/xterm/" + file)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(data)
}

// handleChatTerminal upgrades to a WebSocket running the chat harness in the
// named project's checkout (query: project, cols, rows). Chat sessions are not
// persisted: closing the socket kills the process.
func (s *Server) handleChatTerminal(w http.ResponseWriter, r *http.Request) {
	size := terminalSize{}
	if n, err := strconv.ParseUint(r.URL.Query().Get("cols"), 10, 16); err == nil {
		size.Cols = uint16(n)
	}
	if n, err := strconv.ParseUint(r.URL.Query().Get("rows"), 10, 16); err == nil {
		size.Rows = uint16(n)
	}
	if s.chatLaunchArgs == nil {
		serveTerminal(w, r, nil, "", size, errors.New("chat is not enabled on this server"))
		return
	}
	argv, dir, err := app.ChatCommand(s.currentConfig(), r.URL.Query().Get("project"), s.chatLaunchArgs)
	serveTerminal(w, r, argv, dir, size, err)
}
