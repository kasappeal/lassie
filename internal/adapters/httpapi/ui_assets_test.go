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

	t.Run("disallowed and missing asset names return 404", func(t *testing.T) {
		for _, path := range []string{"/ui/index.html", "/ui/nope.css", "/ui/main.js", "/ui/", "/ui/README"} {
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

	t.Run("GET / links the stylesheet and has no style block", func(t *testing.T) {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET / status = %d, want 200", recorder.Code)
		}
		body := recorder.Body.String()
		if !strings.Contains(body, `<link rel="stylesheet" href="/ui/styles.css">`) {
			t.Error(`GET / body is missing <link rel="stylesheet" href="/ui/styles.css">`)
		}
		if strings.Contains(body, "<style>") {
			t.Error("GET / body still contains a <style> block")
		}
	})
}
