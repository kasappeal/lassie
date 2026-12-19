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
	RenameTab(ctx context.Context, tabID, name string) error
	CloseTab(ctx context.Context, tabID string) error
	ResolveTab(ctx context.Context, spaceID, terminalName string) (tabID string, err error)
}

const (
	// tabResolveAttempts bounds the ls-based tab resolution retry after launch.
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

// windowLabels returns the Herdr Desktop label for a terminal launch: the run
// space only. Herdr Desktop then opens a tab holding just that terminal; a
// pre-created tab would carry an extra shell pane beside it.
func (e Executor) windowLabels(run domain.TaskRun) []string {
	if e.window == nil {
		return nil
	}
	spaceID := run.Metadata["workspace_id"]
	if spaceID == "" {
		return nil
	}
	return []string{"herdr.space=" + spaceID}
}

// nameWindowTab runs after a launch: it resolves the tab Herdr Desktop opened
// for the terminal, with a small bounded retry, and renames it. It returns the
// resolved tab id, or "" when the run is headless or resolution fails.
func (e Executor) nameWindowTab(ctx context.Context, run domain.TaskRun, terminalName, name string) string {
	if e.window == nil {
		return ""
	}
	spaceID := run.Metadata["workspace_id"]
	if spaceID == "" {
		return ""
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
