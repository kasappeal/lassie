package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

// TestMigrateRejectsModifiedMigration proves that editing a migration file
// under an already applied version refuses to start instead of silently
// skipping schema changes.
func TestMigrateRejectsModifiedMigration(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "lassie.db"))
	if err != nil {
		t.Fatalf("Open() unexpected error: %v", err)
	}
	defer store.Close()

	embedded, err := embeddedMigrations()
	if err != nil {
		t.Fatalf("embeddedMigrations() unexpected error: %v", err)
	}
	tampered := []migration{
		{version: embedded[0].version, sql: embedded[0].sql + "\n-- changed after being applied\n"},
	}

	err = store.applyMigrations(ctx, tampered)
	if err == nil {
		t.Fatal("migrate() error = nil, want the immutability error")
	}
	if !strings.Contains(err.Error(), "changed after being applied") {
		t.Errorf("migrate() error = %v, want the immutability message", err)
	}
}
