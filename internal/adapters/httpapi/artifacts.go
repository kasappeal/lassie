package httpapi

import (
	"context"
	"errors"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

// multipartMemory is how much of a multipart body is kept in memory; the
// rest of the uploaded files is written to temporary files on disk.
const multipartMemory = 32 << 20

type artifactResponse struct {
	ID          string    `json:"id"`
	Origin      string    `json:"origin"`
	Step        string    `json:"step,omitempty"`
	Attempt     int       `json:"attempt,omitempty"`
	Name        string    `json:"name"`
	Size        int64     `json:"size"`
	ContentType string    `json:"content_type"`
	CreatedAt   time.Time `json:"created_at"`
}

func artifactResponsesFrom(artifacts []app.Artifact) []artifactResponse {
	responses := make([]artifactResponse, 0, len(artifacts))
	for _, artifact := range artifacts {
		responses = append(responses, artifactResponse{
			ID:          artifact.ID,
			Origin:      artifact.Origin,
			Step:        artifact.Step,
			Attempt:     artifact.Attempt,
			Name:        artifact.Name,
			Size:        artifact.Size,
			ContentType: artifact.ContentType,
			CreatedAt:   artifact.CreatedAt,
		})
	}
	return responses
}

// SetArtifactsDir enables serving artifact files from dir/<run-id>/.
func (s *Server) SetArtifactsDir(dir string) {
	s.artifactsDir = dir
}

// runArtifacts reads a run's visible artifacts from its ledger events.
func (s *Server) runArtifacts(ctx context.Context, run domain.TaskRun) ([]app.Artifact, error) {
	events, err := s.runs.TaskRunEvents(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	return app.RunArtifacts(run, events), nil
}

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	run, err := s.runs.GetTaskRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeGetRunError(w, err)
		return
	}
	artifacts, err := s.runArtifacts(r.Context(), run)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, artifactResponsesFrom(artifacts))
}

// handleGetArtifact serves one artifact's content. Text is served as plain
// text and every response is sandboxed, so an uploaded HTML or SVG file
// never runs scripts in the Web UI's origin. ?download=1 asks the browser
// to save the file instead of showing it.
func (s *Server) handleGetArtifact(w http.ResponseWriter, r *http.Request) {
	run, err := s.runs.GetTaskRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeGetRunError(w, err)
		return
	}
	events, err := s.runs.TaskRunEvents(r.Context(), run.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	artifact, err := app.FindArtifact(run, events, r.PathValue("artifact"))
	if err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	file, err := os.Open(filepath.Join(s.artifactsDir, run.ID, artifact.Path))
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	contentType := artifact.ContentType
	if strings.HasPrefix(contentType, "text/") {
		contentType = "text/plain; charset=utf-8"
	}
	disposition := "inline"
	if r.URL.Query().Get("download") != "" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": artifact.Name}))
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, artifact.Name, info.ModTime(), file)
}

func (s *Server) handleAddArtifacts(w http.ResponseWriter, r *http.Request) {
	if !s.coordinatorAvailable(w, r) {
		return
	}
	uploads, cleanup, err := artifactUploads(r)
	if err != nil {
		writeMessage(w, http.StatusBadRequest, err.Error())
		return
	}
	defer cleanup()
	artifacts, err := s.coordinator.AddArtifacts(r.Context(), r.PathValue("id"), r.FormValue("step"), uploads)
	if err != nil {
		writeCoordinatorError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, artifactResponsesFrom(artifacts))
}

// isMultipart reports whether the request carries a multipart form.
func isMultipart(r *http.Request) bool {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return mediaType == "multipart/form-data"
}

// artifactUploads parses a multipart form and opens its "file" parts. The
// returned cleanup closes the files and removes the temporary ones.
func artifactUploads(r *http.Request) ([]app.ArtifactUpload, func(), error) {
	if !isMultipart(r) {
		return nil, nil, errors.New("expected a multipart/form-data body")
	}
	if err := r.ParseMultipartForm(multipartMemory); err != nil {
		return nil, nil, errors.New("invalid multipart body: " + err.Error())
	}
	var files []multipart.File
	cleanup := func() {
		for _, file := range files {
			file.Close()
		}
		r.MultipartForm.RemoveAll()
	}
	var uploads []app.ArtifactUpload
	for _, header := range r.MultipartForm.File["file"] {
		file, err := header.Open()
		if err != nil {
			cleanup()
			return nil, nil, errors.New("read uploaded file: " + err.Error())
		}
		files = append(files, file)
		uploads = append(uploads, app.ArtifactUpload{Name: header.Filename, Content: file})
	}
	return uploads, cleanup, nil
}
