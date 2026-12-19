package httpapi_test

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/adapters/httpapi"
	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// multipartRequest builds a multipart POST with fields and "file" parts
// given as name/content pairs.
func multipartRequest(t *testing.T, path string, fields map[string]string, files ...string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for key, value := range fields {
		form.WriteField(key, value)
	}
	for index := 0; index+1 < len(files); index += 2 {
		part, err := form.CreateFormFile("file", files[index])
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		part.Write([]byte(files[index+1]))
	}
	form.Close()
	request := httptest.NewRequest(http.MethodPost, path, &body)
	request.Header.Set("Content-Type", form.FormDataContentType())
	return request
}

func artifactsEvent(t *testing.T, eventType string, artifacts ...app.Artifact) domain.Event {
	t.Helper()
	data, err := json.Marshal(app.ArtifactAddedEvent{Artifacts: artifacts})
	if err != nil {
		t.Fatalf("encode artifacts: %v", err)
	}
	return domain.Event{ID: "e-" + eventType, TaskRunID: "run-1", Type: eventType, Data: data}
}

func TestSubmitRunWithArtifacts(t *testing.T) {
	run := domain.TaskRun{ID: "run-1", Project: "lassie", Status: domain.RunQueued}

	t.Run("a multipart form carries the fields and the files", func(t *testing.T) {
		submitter := &fakeSubmitter{run: run}
		server := httpapi.New(submitter, &fakeRuns{}, &fakeWorkflows{}, testProjects(), nil, nil)
		recorder := httptest.NewRecorder()
		request := multipartRequest(t, "/v1/runs",
			map[string]string{"project": "lassie", "input": "Fix the bug", "title": "Bug", "artifacts_from": "run-0"},
			"bug.png", "png-bytes", "log.txt", "log")
		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusCreated {
			t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body)
		}
		if submitter.lastInput != "Fix the bug" || submitter.lastTitle != "Bug" || submitter.lastArtifactsFrom != "run-0" {
			t.Errorf("submitted input %q, title %q, artifacts_from %q", submitter.lastInput, submitter.lastTitle, submitter.lastArtifactsFrom)
		}
		if submitter.lastArtifacts["bug.png"] != "png-bytes" || submitter.lastArtifacts["log.txt"] != "log" {
			t.Errorf("uploads = %v, want both files", submitter.lastArtifacts)
		}
	})

	t.Run("a JSON body carries artifacts_from", func(t *testing.T) {
		submitter := &fakeSubmitter{run: run}
		server := httpapi.New(submitter, &fakeRuns{}, &fakeWorkflows{}, testProjects(), nil, nil)
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/runs",
			strings.NewReader(`{"project":"lassie","input":"again","artifacts_from":"run-0"}`))
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusCreated || submitter.lastArtifactsFrom != "run-0" {
			t.Errorf("status = %d, artifacts_from = %q", recorder.Code, submitter.lastArtifactsFrom)
		}
	})
}

func TestArtifactEndpoints(t *testing.T) {
	dir := t.TempDir()
	run := domain.TaskRun{ID: "run-1", Project: "lassie", Status: domain.RunRunning}
	files := map[string]string{
		"files/task/bug.png":    "\x89PNG\r\n\x1a\n",
		"files/run/report.md":   "# Report",
		"files/run/page.html":   "<script>alert(1)</script>",
		"files/run/report-2.md": "# Report v2",
	}
	for path, content := range files {
		full := filepath.Join(dir, "run-1", path)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	runs := &fakeRuns{
		runs: map[string]domain.TaskRun{"run-1": run},
		list: []domain.TaskRun{run},
		events: []domain.Event{
			artifactsEvent(t, "run_created", app.Artifact{ID: "a1", Origin: "task", Name: "bug.png", Path: "files/task/bug.png", Size: 8, ContentType: "image/png"}),
			artifactsEvent(t, "artifact_added",
				app.Artifact{ID: "a2", Origin: "run", Name: "report.md", Path: "files/run/report.md", ContentType: "text/markdown; charset=utf-8"},
				app.Artifact{ID: "a3", Origin: "run", Name: "page.html", Path: "files/run/page.html", ContentType: "text/html; charset=utf-8"}),
			artifactsEvent(t, "artifact_added",
				app.Artifact{ID: "a4", Origin: "run", Name: "report.md", Path: "files/run/report-2.md", ContentType: "text/markdown; charset=utf-8"}),
		},
	}
	coordinator := &fakeCoordinator{}
	server := httpapi.New(&fakeSubmitter{}, runs, &fakeWorkflows{}, testProjects(), nil, coordinator)
	server.SetArtifactsDir(dir)

	serve := func(request *http.Request) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		return recorder
	}
	ids := func(body []byte, t *testing.T) string {
		var artifacts []struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(body, &artifacts); err != nil {
			t.Fatalf("decode artifacts %s: %v", body, err)
		}
		var result []string
		for _, artifact := range artifacts {
			result = append(result, artifact.ID)
		}
		return strings.Join(result, ",")
	}

	t.Run("lists the visible artifacts", func(t *testing.T) {
		recorder := serve(httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/artifacts", nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body)
		}
		if got := ids(recorder.Body.Bytes(), t); got != "a1,a4,a3" {
			t.Errorf("artifacts = %s, want a1,a4,a3 (a4 replaced a2)", got)
		}
		if strings.Contains(recorder.Body.String(), `"path"`) {
			t.Errorf("artifacts must not expose server paths: %s", recorder.Body)
		}
	})

	t.Run("runs carry their artifacts", func(t *testing.T) {
		for _, path := range []string{"/v1/runs/run-1", "/v1/runs"} {
			recorder := serve(httptest.NewRequest(http.MethodGet, path, nil))
			if !strings.Contains(recorder.Body.String(), `"artifacts": [`) || !strings.Contains(recorder.Body.String(), `"id": "a4"`) {
				t.Errorf("GET %s = %s, want the artifacts", path, recorder.Body)
			}
		}
	})

	t.Run("serves an image inline and sandboxed", func(t *testing.T) {
		recorder := serve(httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/artifacts/a1", nil))
		if recorder.Code != http.StatusOK || recorder.Body.String() != files["files/task/bug.png"] {
			t.Fatalf("status = %d, body %q", recorder.Code, recorder.Body)
		}
		headers := recorder.Header()
		if headers.Get("Content-Type") != "image/png" || headers.Get("Content-Security-Policy") != "sandbox" ||
			headers.Get("Content-Disposition") != `inline; filename=bug.png` {
			t.Errorf("headers = %v", headers)
		}
	})

	t.Run("serves text and HTML as plain text", func(t *testing.T) {
		recorder := serve(httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/artifacts/a3", nil))
		if recorder.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("content type = %q, want plain text", recorder.Header().Get("Content-Type"))
		}
	})

	t.Run("download asks the browser to save the file", func(t *testing.T) {
		recorder := serve(httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/artifacts/a4?download=1", nil))
		if recorder.Body.String() != "# Report v2" || recorder.Header().Get("Content-Disposition") != `attachment; filename=report.md` {
			t.Errorf("body %q, disposition %q", recorder.Body, recorder.Header().Get("Content-Disposition"))
		}
	})

	t.Run("replaced and unknown artifacts are not found", func(t *testing.T) {
		for _, id := range []string{"a2", "nope"} {
			if recorder := serve(httptest.NewRequest(http.MethodGet, "/v1/runs/run-1/artifacts/"+id, nil)); recorder.Code != http.StatusNotFound {
				t.Errorf("GET artifact %s status = %d, want 404", id, recorder.Code)
			}
		}
	})

	t.Run("adds artifacts through the coordinator", func(t *testing.T) {
		recorder := serve(multipartRequest(t, "/v1/runs/run-1/artifacts", map[string]string{"step": "plan"}, "plan.md", "# Plan"))
		if recorder.Code != http.StatusCreated {
			t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body)
		}
		if len(coordinator.artifactSteps) != 1 || coordinator.artifactSteps[0] != "plan" || coordinator.artifactFiles["plan.md"] != "# Plan" {
			t.Errorf("coordinator got steps %v files %v", coordinator.artifactSteps, coordinator.artifactFiles)
		}
		if got := ids(recorder.Body.Bytes(), t); got != "a-plan.md" {
			t.Errorf("response artifacts = %s", got)
		}
	})

	t.Run("adding needs a multipart body", func(t *testing.T) {
		recorder := serve(httptest.NewRequest(http.MethodPost, "/v1/runs/run-1/artifacts", strings.NewReader(`{}`)))
		if recorder.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want 400", recorder.Code)
		}
	})

	t.Run("coordinator errors map to HTTP status", func(t *testing.T) {
		cases := map[error]int{
			app.ErrStepNotStarted:  http.StatusConflict,
			app.ErrStepNotFound:    http.StatusNotFound,
			app.ErrNoArtifactFiles: http.StatusBadRequest,
		}
		for err, want := range cases {
			coordinator.artifactErr = err
			recorder := serve(multipartRequest(t, "/v1/runs/run-1/artifacts", map[string]string{"step": "plan"}))
			if recorder.Code != want {
				t.Errorf("error %v: status = %d, want %d", err, recorder.Code, want)
			}
		}
		coordinator.artifactErr = nil
	})
}
