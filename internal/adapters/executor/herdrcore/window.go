package herdrcore

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
)

// WindowClient is the optional Herdr Desktop integration of the herdrcore
// executor. All methods are best-effort at the executor call sites: the
// executor logs any error and continues headless.
type WindowClient interface {
	CreateSpace(ctx context.Context, name, folder string) (spaceID string, err error)
	RenameSpace(ctx context.Context, spaceID, name string) error
	CloseSpace(ctx context.Context, spaceID string) error
	CreateTab(ctx context.Context, spaceID, name string) (tabID string, err error)
	RenameTab(ctx context.Context, tabID, name string) error
	CloseTab(ctx context.Context, tabID string) error
	ResolveTab(ctx context.Context, spaceID, terminalName string) (tabID string, err error)
}

const (
	// tabResolveAttempts bounds the ls-based fallback retry after launch.
	tabResolveAttempts = 3
	// tabResolveDelay is the pause between fallback resolution attempts.
	tabResolveDelay = 25 * time.Millisecond
)

// ensureSpace creates the run's Herdr Desktop space and records its id before
// any terminal launches. Window failures are logged and leave the run
// headless. An existing workspace_id is reused, never recreated.
func (e Executor) ensureSpace(ctx context.Context, run *domain.TaskRun, folder string) string {
	if e.window == nil {
		return ""
	}
	if existing := run.Metadata["workspace_id"]; existing != "" {
		return existing
	}
	spaceID, err := e.window.CreateSpace(ctx, runWorkspaceLabel(*run), folder)
	if err != nil {
		log.Printf("herdr-app: create space for run %s: %v (continuing headless)", run.ID, err)
		return ""
	}
	if spaceID == "" {
		log.Printf("herdr-app: create space for run %s returned no id (continuing headless)", run.ID)
		return ""
	}
	run.Metadata["workspace_id"] = spaceID
	return spaceID
}

// windowLabels returns the Herdr Desktop labels for a terminal launch: the run
// space, plus the tab only when it was known before the launch.
func (e Executor) windowLabels(run domain.TaskRun, tabID string) []string {
	if e.window == nil {
		return nil
	}
	spaceID := run.Metadata["workspace_id"]
	if spaceID == "" {
		return nil
	}
	labels := []string{"herdr.space=" + spaceID}
	if tabID != "" {
		labels = append(labels, "herdr.tab="+tabID)
	}
	return labels
}

// prepareWindowTab tries the preferred pre-created named tab path. It returns
// the run's space id and the created tab id, or an empty tab id when the
// caller must fall back to resolving the launched tab from ls.
func (e Executor) prepareWindowTab(ctx context.Context, run domain.TaskRun, name, terminalName string) (spaceID, tabID string) {
	if e.window == nil {
		return "", ""
	}
	spaceID = run.Metadata["workspace_id"]
	if spaceID == "" {
		return "", ""
	}
	created, err := e.window.CreateTab(ctx, spaceID, name)
	if err != nil {
		log.Printf("herdr-app: create %s tab for %s: %v (falling back to ls resolution)", name, terminalName, err)
		return spaceID, ""
	}
	if created == "" {
		log.Printf("herdr-app: create %s tab for %s returned no id (falling back to ls resolution)", name, terminalName)
		return spaceID, ""
	}
	return spaceID, created
}

// finishWindowTab completes the fallback path after a launch: resolve the
// app-created tab by terminal name with a small bounded retry, then rename it.
// It returns the resolved tab id, or "" when resolution fails.
func (e Executor) finishWindowTab(ctx context.Context, spaceID, tabID, terminalName, name string) string {
	if spaceID == "" || tabID != "" {
		return tabID
	}
	return e.resolveAndRenameTab(ctx, spaceID, terminalName, name)
}

func (e Executor) resolveAndRenameTab(ctx context.Context, spaceID, terminalName, name string) string {
	var lastErr error
	for attempt := 0; attempt < tabResolveAttempts; attempt++ {
		tabID, err := e.window.ResolveTab(ctx, spaceID, terminalName)
		if err == nil && tabID != "" {
			if renameErr := e.window.RenameTab(ctx, tabID, name); renameErr != nil {
				log.Printf("herdr-app: rename tab %s to %q: %v", tabID, name, renameErr)
			}
			return tabID
		}
		lastErr = err
		if attempt < tabResolveAttempts-1 {
			select {
			case <-ctx.Done():
				return ""
			case <-time.After(tabResolveDelay):
			}
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no tab id returned")
	}
	log.Printf("herdr-app: resolve tab for terminal %q: %v (leaving tab unnamed)", terminalName, lastErr)
	return ""
}
