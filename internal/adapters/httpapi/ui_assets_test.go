package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/domain"
)

func TestUIAssets(t *testing.T) {
	server := httpapi.New(&fakeSubmitter{}, &fakeRuns{}, &fakeWorkflows{}, domain.Config{}, nil, nil)

	t.Run("styles.css is served with explicit headers", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ui/styles.css", nil))

		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /ui/styles.css status = %d, want 200", recorder.Code)
		}
		if got := recorder.Header().Get("Content-Type"); got != "text/css; charset=utf-8" {
			t.Errorf("Content-Type = %q, want text/css; charset=utf-8", got)
		}
		if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-cache" {
			t.Errorf("Cache-Control = %q, want no-cache", got)
		}
		if recorder.Body.Len() == 0 {
			t.Error("GET /ui/styles.css returned an empty body")
		}
	})

	t.Run("javascript modules are served with explicit headers", func(t *testing.T) {
		for _, name := range []string{
			"main.js", "state.js", "format.js", "markdown.js", "composers.js",
			"components.js", "toast.js", "header.js", "board.js", "drawer.js",
			"router.js", "workflows.js", "projects.js", "events.js", "modals.js", "keyboard.js", "settings.js",
		} {
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/ui/"+name, nil))

			if recorder.Code != http.StatusOK {
				t.Errorf("GET /ui/%s status = %d, want 200", name, recorder.Code)
				continue
			}
			if got := recorder.Header().Get("Content-Type"); got != "text/javascript; charset=utf-8" {
				t.Errorf("GET /ui/%s Content-Type = %q, want text/javascript; charset=utf-8", name, got)
			}
			if got := recorder.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("GET /ui/%s X-Content-Type-Options = %q, want nosniff", name, got)
			}
			if got := recorder.Header().Get("Cache-Control"); got != "no-cache" {
				t.Errorf("GET /ui/%s Cache-Control = %q, want no-cache", name, got)
			}
			if recorder.Body.Len() == 0 {
				t.Errorf("GET /ui/%s returned an empty body", name)
			}
		}
	})

	t.Run("disallowed and missing asset names return 404", func(t *testing.T) {
		for _, path := range []string{"/ui/index.html", "/ui/nope.css", "/ui/missing.js", "/ui/", "/ui/README"} {
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
			if recorder.Code != http.StatusNotFound {
				t.Errorf("GET %s status = %d, want 404", path, recorder.Code)
			}
		}
	})

	t.Run("non-GET asset requests return 405", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/ui/styles.css", nil))
		if recorder.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST /ui/styles.css status = %d, want 405", recorder.Code)
		}
	})

	t.Run("GET / links the stylesheet and module, and has no inline app script", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET / status = %d, want 200", recorder.Code)
		}
		body := recorder.Body.String()
		for _, want := range []string{
			`<link rel="stylesheet" href="/ui/styles.css">`,
			`<script type="module" src="/ui/main.js"></script>`,
			`localStorage.getItem("lassie.theme")`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("GET / body is missing %q", want)
			}
		}
		if strings.Contains(body, "<style>") {
			t.Error("GET / body still contains a <style> block")
		}
		if got := strings.Count(body, "<script>"); got != 1 {
			t.Errorf("GET / body has %d bare <script> tags, want only the theme-init one", got)
		}
		if strings.Contains(body, `"use strict"`) {
			t.Error("GET / body still contains the inline app script")
		}
	})
}
