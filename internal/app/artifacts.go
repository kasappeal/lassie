package app

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
)

var ErrNoArtifactFiles = errors.New("at least one file is required")
var ErrArtifactNotFound = errors.New("artifact not found")
var ErrStepNotStarted = errors.New("step has not started")

// Artifact origins: who attached the file to the run.
const (
	ArtifactOriginTask = "task" // the user, when submitting the run
	ArtifactOriginRun  = "run"  // the coordinator, for the run as a whole
	ArtifactOriginStep = "step" // the coordinator, for one step
)

// Artifact is a file attached to a run and kept by Lassie under the run's
// artifacts directory. It is recorded in the ledger: task artifacts in the
// run_created event, the coordinator's in artifact_added events.
type Artifact struct {
	ID     string `json:"id"`
	Origin string `json:"origin"`
	Step   string `json:"step,omitempty"`
	// Attempt is the step's attempt (1-based) the artifact belongs to.
	Attempt int    `json:"attempt,omitempty"`
	Name    string `json:"name"`
	// Path is relative to the run's artifacts directory.
	Path        string    `json:"path"`
	Size        int64     `json:"size"`
	ContentType string    `json:"content_type"`
	CreatedAt   time.Time `json:"created_at"`
}

// ArtifactUpload is one file to store: its original name and its content.
type ArtifactUpload struct {
	Name    string
	Content io.Reader
}

// ArtifactAddedEvent records the artifacts the coordinator added in one call.
type ArtifactAddedEvent struct {
	Artifacts []Artifact `json:"artifacts"`
}

// RunArtifacts returns the visible artifacts of a run, read from its ledger
// events in order. A later artifact with the same origin, step, and name
// replaces an earlier one, and a step only shows the artifacts of its latest
// attempt. Replaced and older files stay on disk until the run is deleted.
func RunArtifacts(run domain.TaskRun, events []domain.Event) []Artifact {
	attempts := map[string]int{}
	for _, step := range run.Steps {
		attempts[step.StepID] = step.Attempts + 1
	}
	visible := []Artifact{}
	position := map[string]int{}
	for _, event := range events {
		var payload ArtifactAddedEvent
		if event.Type != "run_created" && event.Type != "artifact_added" {
			continue
		}
		if err := json.Unmarshal(event.Data, &payload); err != nil {
			continue
		}
		for _, artifact := range payload.Artifacts {
			if artifact.Origin == ArtifactOriginStep && artifact.Attempt != attempts[artifact.Step] {
				continue
			}
			key := artifact.Origin + "\x00" + artifact.Step + "\x00" + artifact.Name
			if index, ok := position[key]; ok {
				visible[index] = artifact
				continue
			}
			position[key] = len(visible)
			visible = append(visible, artifact)
		}
	}
	return visible
}

// FindArtifact returns the visible artifact with the given ID.
func FindArtifact(run domain.TaskRun, events []domain.Event, artifactID string) (Artifact, error) {
	for _, artifact := range RunArtifacts(run, events) {
		if artifact.ID == artifactID {
			return artifact, nil
		}
	}
	return Artifact{}, fmt.Errorf("%w: %q", ErrArtifactNotFound, artifactID)
}

// AddArtifacts stores files for a run (stepID empty) or for one of its steps,
// and records them in one artifact_added event. It works in any run state;
// a step must have started its current attempt.
func (s *CoordinatorService) AddArtifacts(ctx context.Context, runID, stepID string, uploads []ArtifactUpload) ([]Artifact, error) {
	if len(uploads) == 0 {
		return nil, ErrNoArtifactFiles
	}
	run, unlock, err := s.loadLockedRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	template := Artifact{Origin: ArtifactOriginRun}
	directory := filepath.Join("files", "run")
	if stepID != "" {
		step, err := s.stepByID(run, stepID)
		if err != nil {
			return nil, err
		}
		if step.Status == domain.StepPending {
			return nil, fmt.Errorf("%w: %q is pending", ErrStepNotStarted, stepID)
		}
		template = Artifact{Origin: ArtifactOriginStep, Step: stepID, Attempt: step.Attempts + 1}
		directory = filepath.Join("files", "steps", stepID, "attempt-"+strconv.Itoa(template.Attempt))
	}

	runDir := filepath.Join(s.artifacts, run.ID)
	artifacts, err := storeArtifacts(runDir, directory, template, uploads, s.newID)
	if err != nil {
		return nil, err
	}
	payload, err := json.Marshal(ArtifactAddedEvent{Artifacts: artifacts})
	if err != nil {
		return nil, fmt.Errorf("encode artifact added event: %w", err)
	}
	if err := s.saveRun(ctx, run, "artifact_added", payload); err != nil {
		removeArtifacts(runDir, artifacts)
		return nil, err
	}
	return artifacts, nil
}

// storeArtifacts copies uploads into runDir/directory and describes them.
// Files with the same name in one call get distinct names, so all of them
// stay visible. On disk, a file gets a new name when one with the same name
// already exists, so nothing is ever overwritten. On error, the files
// written so far are removed.
func storeArtifacts(runDir, directory string, template Artifact, uploads []ArtifactUpload, newID func() string) ([]Artifact, error) {
	if err := os.MkdirAll(filepath.Join(runDir, directory), 0o755); err != nil {
		return nil, fmt.Errorf("create artifacts directory: %w", err)
	}
	artifacts := make([]Artifact, 0, len(uploads))
	names := map[string]bool{}
	for _, upload := range uploads {
		original := artifactName(upload.Name)
		name := original
		for n := 2; names[name]; n++ {
			ext := filepath.Ext(original)
			name = strings.TrimSuffix(original, ext) + "-" + strconv.Itoa(n) + ext
		}
		names[name] = true
		artifact, err := storeArtifact(runDir, directory, template, name, upload.Content, newID)
		if err != nil {
			removeArtifacts(runDir, artifacts)
			return nil, err
		}
		artifacts = append(artifacts, artifact)
	}
	return artifacts, nil
}

func storeArtifact(runDir, directory string, template Artifact, name string, source io.Reader, newID func() string) (Artifact, error) {
	file, path, err := createUnique(runDir, directory, name)
	if err != nil {
		return Artifact{}, err
	}
	defer file.Close()

	content := bufio.NewReader(source)
	head, _ := content.Peek(512)
	size, err := io.Copy(file, content)
	if err == nil {
		err = file.Close()
	}
	if err != nil {
		os.Remove(filepath.Join(runDir, path))
		return Artifact{}, fmt.Errorf("store artifact %q: %w", name, err)
	}

	artifact := template
	artifact.ID = newID()
	artifact.Name = name
	artifact.Path = path
	artifact.Size = size
	artifact.ContentType = artifactContentType(name, head)
	artifact.CreatedAt = time.Now().UTC()
	return artifact, nil
}

// createUnique creates directory/name, or directory/<base>-2<ext> and so on
// when the name is taken. It returns the open file and its relative path.
func createUnique(runDir, directory, name string) (*os.File, string, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	candidate := name
	for n := 2; ; n++ {
		path := filepath.Join(directory, candidate)
		file, err := os.OpenFile(filepath.Join(runDir, path), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			return file, path, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, "", fmt.Errorf("create artifact %q: %w", name, err)
		}
		candidate = base + "-" + strconv.Itoa(n) + ext
	}
}

// artifactName keeps only the last element of an uploaded file name, so a
// name can never point outside the artifacts directory.
func artifactName(name string) string {
	name = filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == "/" || name == ".." || strings.TrimSpace(name) == "" {
		return "file"
	}
	return name
}

func artifactContentType(name string, head []byte) string {
	if contentType := mime.TypeByExtension(filepath.Ext(name)); contentType != "" {
		return contentType
	}
	return http.DetectContentType(head)
}

func removeArtifacts(runDir string, artifacts []Artifact) {
	for _, artifact := range artifacts {
		os.Remove(filepath.Join(runDir, artifact.Path))
	}
}
