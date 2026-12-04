package httpapi

import (
	_ "embed"
	"net/http"
)

//go:embed ui.html
var uiHTML []byte

// lassieMarkSVG is the brand mark served as the app favicon. It mirrors
// assets/branding/lassie-mark.svg without the C2PA metadata block.
//
//go:embed lassie-mark.svg
var lassieMarkSVG []byte

func (s *Server) handleUI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(uiHTML)
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(lassieMarkSVG)
}
