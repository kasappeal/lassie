package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kasappeal/lassie/internal/app"
	"github.com/kasappeal/lassie/internal/domain"
)

func artifactEvent(t *testing.T, eventType string, artifacts ...app.Artifact) domain.Event {
	t.Helper()
	data, err := json.Marshal(app.ArtifactAddedEvent{Artifacts: artifacts})
	if err != nil {
		t.Fatalf("encode artifacts: %v", err)
	}
	return domain.Event{Type: eventType, Data: data}
}

func TestRunArtifacts(t *testing.T) {
	run := domain.TaskRun{Steps: []domain.StepRun{
		{StepID: "plan", Attempts: 1}, // second attempt
		{StepID: "review"},
	}}
	task := app.Artifact{ID: "t1", Origin: app.ArtifactOriginTask, Name: "bug.png"}
	planOld := app.Artifact{ID: "p1", Origin: app.ArtifactOriginStep, Step: "plan", Attempt: 1, Name: "plan.md"}
	planNew := app.Artifact{ID: "p2", Origin: app.ArtifactOriginStep, Step: "plan", Attempt: 2, Name: "plan.md"}
	review := app.Artifact{ID: "r1", Origin: app.ArtifactOriginStep, Step: "review", Attempt: 1, Name: "notes.md"}
	reportOld := app.Artifact{ID: "o1", Origin: app.ArtifactOriginRun, Name: "report.md"}
	reportNew := app.Artifact{ID: "o2", Origin: app.ArtifactOriginRun, Name: "report.md"}
	sameNameOtherStep := app.Artifact{ID: "r2", Origin: app.ArtifactOriginStep, Step: "review", Attempt: 1, Name: "plan.md"}

	tests := []struct {
		name   string
		events []domain.Event
		want   []string
	}{
		{
			name:   "task artifacts come from run_created",
			events: []domain.Event{artifactEvent(t, "run_created", task)},
			want:   []string{"t1"},
		},
		{
			name:   "a step shows only its latest attempt",
			events: []domain.Event{artifactEvent(t, "artifact_added", planOld), artifactEvent(t, "artifact_added", planNew, review)},
			want:   []string{"p2", "r1"},
		},
		{
			name:   "the same name replaces the earlier artifact in place",
			events: []domain.Event{artifactEvent(t, "artifact_added", reportOld, review), artifactEvent(t, "artifact_added", reportNew)},
			want:   []string{"o2", "r1"},
		},
		{
			name:   "the same name in another step is a different artifact",
			events: []domain.Event{artifactEvent(t, "artifact_added", planNew, sameNameOtherStep)},
			want:   []string{"p2", "r2"},
		},
		{
			name:   "other events are ignored",
			events: []domain.Event{{Type: "step_reported", Data: []byte(`{"step":"plan"}`)}, {Type: "run_created"}},
			want:   []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := []string{}
			for _, artifact := range app.RunArtifacts(run, tt.events) {
				got = append(got, artifact.ID)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Errorf("RunArtifacts() = %v, want %v", got, tt.want)
			}
		})
	}
}

func uploads(files ...string) []app.ArtifactUpload {
	result := []app.ArtifactUpload{}
	for index := 0; index+1 < len(files); index += 2 {
		result = append(result, app.ArtifactUpload{Name: files[index], Content: strings.NewReader(files[index+1])})
	}
	return result
}

func readArtifact(t *testing.T, dir, runID string, artifact app.Artifact) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(dir, "artifacts", runID, artifact.Path))
	if err != nil {
		t.Fatalf("read artifact %s: %v", artifact.Path, err)
	}
	return string(content)
}

func TestAddArtifacts(t *testing.T) {
	ctx := context.Background()
	workflow := describedWorkflows["two-step"]

	setup := func(t *testing.T, status domain.RunStatus) (*app.CoordinatorService, string, domain.TaskRun) {
		t.Helper()
		dir := t.TempDir()
		svc, _, store := newCoordinator(t, dir, describedWorkflows, coordinatorConfig(nil), &fakeSpawner{}, &fakeMessenger{})
		run := storePreselectedRun(t, store, status, workflow)
		run.Steps[0].Status = domain.StepSucceeded
		if err := store.SaveTaskRun(ctx, run, domain.Event{ID: "event-step", TaskRunID: run.ID, Type: "step_reported"}); err != nil {
			t.Fatalf("save run: %v", err)
		}
		return svc, dir, run
	}

	t.Run("stores step files under the attempt and records them", func(t *testing.T) {
		svc, dir, run := setup(t, domain.RunRunning)
		added, err := svc.AddArtifacts(ctx, run.ID, "first", uploads("plan.md", "# Plan", "shot.png", "\x89PNG\r\n\x1a\n"))
		if err != nil {
			t.Fatalf("AddArtifacts() error = %v", err)
		}
		if len(added) != 2 {
			t.Fatalf("added = %+v, want 2 artifacts", added)
		}
		plan := added[0]
		if plan.Origin != app.ArtifactOriginStep || plan.Step != "first" || plan.Attempt != 1 || plan.Size != 6 {
			t.Errorf("plan artifact = %+v, want step first, attempt 1, 6 bytes", plan)
		}
		if plan.Path != filepath.Join("files", "steps", "first", "attempt-1", "plan.md") {
			t.Errorf("plan path = %q", plan.Path)
		}
		if got := readArtifact(t, dir, run.ID, plan); got != "# Plan" {
			t.Errorf("stored plan = %q", got)
		}
		if added[1].ContentType != "image/png" {
			t.Errorf("shot content type = %q, want image/png", added[1].ContentType)
		}

		briefing, err := svc.Briefing(ctx, run.ID)
		if err != nil {
			t.Fatalf("Briefing() error = %v", err)
		}
		if len(briefing.Artifacts) != 2 || briefing.Artifacts[0].ID != plan.ID {
			t.Errorf("briefing artifacts = %+v, want the added artifacts", briefing.Artifacts)
		}
	})

	t.Run("keeps a replaced file on disk", func(t *testing.T) {
		svc, dir, run := setup(t, domain.RunRunning)
		first, err := svc.AddArtifacts(ctx, run.ID, "first", uploads("plan.md", "v1"))
		if err != nil {
			t.Fatalf("AddArtifacts() error = %v", err)
		}
		second, err := svc.AddArtifacts(ctx, run.ID, "first", uploads("plan.md", "v2"))
		if err != nil {
			t.Fatalf("AddArtifacts() error = %v", err)
		}
		if second[0].Path != filepath.Join("files", "steps", "first", "attempt-1", "plan-2.md") {
			t.Errorf("second path = %q, want a new name", second[0].Path)
		}
		if readArtifact(t, dir, run.ID, first[0]) != "v1" || readArtifact(t, dir, run.ID, second[0]) != "v2" {
			t.Errorf("both versions must stay on disk")
		}
		briefing, _ := svc.Briefing(ctx, run.ID)
		if len(briefing.Artifacts) != 1 || briefing.Artifacts[0].ID != second[0].ID {
			t.Errorf("visible artifacts = %+v, want only the latest plan.md", briefing.Artifacts)
		}
	})

	t.Run("run artifacts work after the run settled", func(t *testing.T) {
		svc, _, run := setup(t, domain.RunSucceeded)
		added, err := svc.AddArtifacts(ctx, run.ID, "", uploads("report.md", "done"))
		if err != nil {
			t.Fatalf("AddArtifacts() error = %v", err)
		}
		if added[0].Origin != app.ArtifactOriginRun || added[0].Path != filepath.Join("files", "run", "report.md") {
			t.Errorf("artifact = %+v, want a run artifact", added[0])
		}
	})

	t.Run("names never leave the artifacts directory", func(t *testing.T) {
		svc, _, run := setup(t, domain.RunRunning)
		added, err := svc.AddArtifacts(ctx, run.ID, "", uploads("../../etc/passwd", "x", "..", "y"))
		if err != nil {
			t.Fatalf("AddArtifacts() error = %v", err)
		}
		if added[0].Name != "passwd" || added[0].Path != filepath.Join("files", "run", "passwd") {
			t.Errorf("artifact = %+v, want the base name only", added[0])
		}
		if added[1].Name != "file" {
			t.Errorf("artifact = %+v, want a fallback name", added[1])
		}
	})

	errorCases := []struct {
		name    string
		step    string
		uploads []app.ArtifactUpload
		want    error
	}{
		{"refuses a pending step", "second", uploads("a.txt", "a"), app.ErrStepNotStarted},
		{"refuses an unknown step", "nope", uploads("a.txt", "a"), app.ErrStepNotFound},
		{"requires a file", "first", nil, app.ErrNoArtifactFiles},
	}
	for _, tt := range errorCases {
		t.Run(tt.name, func(t *testing.T) {
			svc, _, run := setup(t, domain.RunRunning)
			if _, err := svc.AddArtifacts(ctx, run.ID, tt.step, tt.uploads); !errors.Is(err, tt.want) {
				t.Errorf("AddArtifacts() error = %v, want %v", err, tt.want)
			}
		})
	}
}

func counterIDs() func() string {
	n := 0
	return func() string {
		n++
		return fmt.Sprintf("id-%d", n)
	}
}

func TestSubmitTaskArtifacts(t *testing.T) {
	ctx := context.Background()
	projects := projectConfig("lassie", domain.WorktreeNever)

	t.Run("stores uploads and records them in run_created", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		submitter := app.NewRunSubmitter(store, &fakeGit{}, fakeWorkflows{}, projects, filepath.Join(dir, "worktrees"), counterIDs()).
			WithArtifactsDir(filepath.Join(dir, "artifacts"))

		submission, err := submitter.SubmitRun(ctx, app.SubmitRequest{Project: "lassie", Input: "Fix it", Artifacts: uploads("bug.png", "png", "bug.png", "png2")})
		if err != nil {
			t.Fatalf("SubmitRun() error = %v", err)
		}
		events, _ := store.TaskRunEvents(ctx, submission.Run.ID)
		artifacts := app.RunArtifacts(submission.Run, events)
		if len(artifacts) != 2 {
			t.Fatalf("artifacts = %+v, want both uploads (same name, stored under two names)", artifacts)
		}
		if artifacts[0].Origin != app.ArtifactOriginTask || artifacts[0].Path != filepath.Join("files", "task", "bug.png") {
			t.Errorf("artifact = %+v, want a task artifact", artifacts[0])
		}
		if artifacts[1].Name != "bug-2.png" {
			t.Errorf("second artifact name = %q, want bug-2.png", artifacts[1].Name)
		}
	})

	t.Run("copies the task artifacts of another run", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		submitter := app.NewRunSubmitter(store, &fakeGit{}, fakeWorkflows{}, projects, filepath.Join(dir, "worktrees"), counterIDs()).
			WithArtifactsDir(filepath.Join(dir, "artifacts"))
		first, err := submitter.SubmitRun(ctx, app.SubmitRequest{Project: "lassie", Input: "Fix it", Artifacts: uploads("bug.png", "png")})
		if err != nil {
			t.Fatalf("SubmitRun() error = %v", err)
		}
		// Settle the first run: a path project allows one active run.
		first.Run.Status = domain.RunFailed
		if err := store.SaveTaskRun(ctx, first.Run, domain.Event{ID: "failed", TaskRunID: first.Run.ID, Type: "run_failed"}); err != nil {
			t.Fatalf("save run: %v", err)
		}

		second, err := submitter.SubmitRun(ctx, app.SubmitRequest{Project: "lassie", Input: "Fix it again", ArtifactsFrom: first.Run.ID, Artifacts: uploads("log.txt", "log")})
		if err != nil {
			t.Fatalf("SubmitRun() error = %v", err)
		}
		events, _ := store.TaskRunEvents(ctx, second.Run.ID)
		artifacts := app.RunArtifacts(second.Run, events)
		if len(artifacts) != 2 || artifacts[0].Name != "bug.png" || artifacts[1].Name != "log.txt" {
			t.Fatalf("artifacts = %+v, want the copy then the upload", artifacts)
		}
		if got := readArtifact(t, dir, second.Run.ID, artifacts[0]); got != "png" {
			t.Errorf("copied content = %q, want png", got)
		}
	})

	t.Run("an unknown source run fails before any worktree exists", func(t *testing.T) {
		dir := t.TempDir()
		store := openTestStore(t, dir)
		gitClient := &fakeGit{inspectInfo: domain.GitInfo{CommitSHA: "abc"}}
		submitter := app.NewRunSubmitter(store, gitClient, fakeWorkflows{}, projectConfig("lassie", domain.WorktreeAlways), filepath.Join(dir, "worktrees"), counterIDs()).
			WithArtifactsDir(filepath.Join(dir, "artifacts"))
		_, err := submitter.SubmitRun(ctx, app.SubmitRequest{Project: "lassie", Input: "Fix it", ArtifactsFrom: "missing"})
		if !errors.Is(err, app.ErrTaskRunNotFound) {
			t.Errorf("SubmitRun() error = %v, want ErrTaskRunNotFound", err)
		}
		if len(gitClient.created) != 0 {
			t.Errorf("CreateWorktree() calls = %d, want 0", len(gitClient.created))
		}
	})
}
