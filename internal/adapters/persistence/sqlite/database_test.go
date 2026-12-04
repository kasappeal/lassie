package sqlite

import (
	"context"
	"path/filepath"
	"testing"
)

func TestOpenCreatesSchema(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nested", "lassie.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	for _, table := range []string{"schema_migrations", "tasks", "task_runs", "step_runs", "events"} {
		var exists bool
		err := store.db.QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?)",
			table,
		).Scan(&exists)
		if err != nil {
			t.Fatalf("check table %q: %v", table, err)
		}
		if !exists {
			t.Errorf("table %q does not exist", table)
		}
	}

	var foreignKeys int
	if err := store.db.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("read foreign_keys setting: %v", err)
	}
	if foreignKeys != 1 {
		t.Errorf("foreign_keys = %d, want 1", foreignKeys)
	}

	var journalMode string
	if err := store.db.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("read journal_mode setting: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("journal_mode = %q, want wal", journalMode)
	}
}

func TestOpenAppliesMigrationsOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "lassie.db")

	for attempt := 0; attempt < 2; attempt++ {
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatalf("Open() attempt %d: %v", attempt+1, err)
		}

		var count int
		if err := store.db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM schema_migrations WHERE version IN (1, 2, 3)",
		).Scan(&count); err != nil {
			store.Close()
			t.Fatalf("count migrations: %v", err)
		}
		if count != 3 {
			store.Close()
			t.Fatalf("migration count = %d, want 3", count)
		}
		if err := store.Close(); err != nil {
			t.Fatalf("Close() attempt %d: %v", attempt+1, err)
		}
	}
}
