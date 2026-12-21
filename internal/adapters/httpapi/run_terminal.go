package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/kasappeal/lassie/internal/app"
)

// handleRunTerminal upgrades to a WebSocket attached to one of a run's live
// agent sessions: the coordinator, or the worker of the step named by the
// `step` query parameter. It runs the executor's attach command in a PTY, so
// closing the socket only detaches the client; the agent keeps running.
// Anything typed goes straight to the agent and bypasses the ledger: it is not
// recorded as a user_messaged event.
func (s *Server) handleRunTerminal(w http.ResponseWriter, r *http.Request) {
	size := terminalSize{}
	if n, err := strconv.ParseUint(r.URL.Query().Get("cols"), 10, 16); err == nil {
		size.Cols = uint16(n)
	}
	if n, err := strconv.ParseUint(r.URL.Query().Get("rows"), 10, 16); err == nil {
		size.Rows = uint16(n)
	}
	argv, err := s.runAttachCommand(r)
	serveTerminal(w, r, argv, "", nil, size, err)
}

func (s *Server) runAttachCommand(r *http.Request) ([]string, error) {
	if s.attacher == nil {
		return nil, app.ErrAttachUnsupported
	}
	run, err := s.runs.GetTaskRun(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	key, what := "agent_name", "the coordinator"
	if step := r.URL.Query().Get("step"); step != "" {
		key, what = "agent_name."+step, fmt.Sprintf("step %q", step)
	}
	session := run.Metadata[key]
	if session == "" {
		return nil, errors.New(what + " has no live session")
	}
	return s.attacher.AttachCommand(session)
}
