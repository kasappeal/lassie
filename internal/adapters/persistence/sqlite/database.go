// Package sqlite provides Lassie's SQLite persistence adapter.
package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kasappeal/lassie/internal/domain"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

type migration struct {
	version int
	sql     string
}

type Store struct {
	db *sql.DB

	eventsMu      sync.Mutex
	eventsChanged chan struct{}
}

// Open opens a SQLite database and applies pending migrations.
func Open(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create database directory: %w", err)
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// Lassie has one local service. One connection keeps PRAGMA settings and
	// transaction behavior straightforward.
	db.SetMaxOpenConns(1)

	store := &Store{db: db}
	if err := store.configure(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := store.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	if err := store.backfillTaskTitlesAndSlugs(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return store, nil
}

// backfillTaskTitlesAndSlugs populates missing title and slug columns for
// historical task rows created before migration 003 so SQL slug lookups work
// across all runs.
func (s *Store) backfillTaskTitlesAndSlugs(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, "SELECT id, input, title, slug FROM tasks WHERE title = '' OR slug = ''")
	if err != nil {
		return fmt.Errorf("query tasks for title/slug backfill: %w", err)
	}
	defer rows.Close()

	type taskUpdate struct {
		id    string
		title string
		slug  string
	}
	var updates []taskUpdate
	for rows.Next() {
		var id, input, title, slug string
		if err := rows.Scan(&id, &input, &title, &slug); err != nil {
			return fmt.Errorf("scan task for title/slug backfill: %w", err)
		}
		newTitle := title
		if newTitle == "" {
			newTitle = domain.DeriveTaskTitle(input)
		}
		newSlug := slug
		if newSlug == "" {
			newSlug = domain.DeriveTaskSlug(newTitle)
		}
		if newTitle != title || newSlug != slug {
			updates = append(updates, taskUpdate{id: id, title: newTitle, slug: newSlug})
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read tasks for title/slug backfill: %w", err)
	}

	for _, u := range updates {
		if _, err := s.db.ExecContext(ctx,
			"UPDATE tasks SET title = ?, slug = ? WHERE id = ?",
			u.title, u.slug, u.id,
		); err != nil {
			return fmt.Errorf("backfill task %q title/slug: %w", u.id, err)
		}
	}
	return nil
}

// Close closes the database connection pool.
func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) configure(ctx context.Context) error {
	settings := []string{
		"PRAGMA foreign_keys = ON",
		"PRAGMA busy_timeout = 5000",
		"PRAGMA journal_mode = WAL",
	}
	for _, setting := range settings {
		if _, err := s.db.ExecContext(ctx, setting); err != nil {
			return fmt.Errorf("configure SQLite with %q: %w", setting, err)
		}
	}
	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		content_hash BLOB,
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}
	if _, err := s.db.ExecContext(ctx,
		"ALTER TABLE schema_migrations ADD COLUMN content_hash BLOB",
	); err != nil {
		// Pre-guard databases lack the column; adding it fails with
		// "duplicate column name" once it exists, which is fine.
	}

	migrations, err := embeddedMigrations()
	if err != nil {
		return err
	}
	return s.applyMigrations(ctx, migrations)
}

// applyMigrations applies pending migrations and verifies that applied files
// did not change.
func (s *Store) applyMigrations(ctx context.Context, migrations []migration) error {
	for _, current := range migrations {
		if err := s.applyMigration(ctx, current); err != nil {
			return err
		}
	}
	return nil
}

// contentHash identifies a migration file's exact content.
func contentHash(sql string) string {
	sum := sha256.Sum256([]byte(sql))
	return hex.EncodeToString(sum[:])
}

// embeddedMigrations loads the SQL migration files sorted by version. File
// names look like 001_initial.sql; the numeric prefix is the version.
func embeddedMigrations() ([]migration, error) {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return nil, fmt.Errorf("list embedded migrations: %w", err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	sort.Strings(names)

	migrations := make([]migration, 0, len(names))
	for _, name := range names {
		version, err := strconv.Atoi(strings.SplitN(name, "_", 2)[0])
		if err != nil {
			return nil, fmt.Errorf("migration file %q has no numeric version prefix", name)
		}
		content, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			return nil, fmt.Errorf("read embedded migration %q: %w", name, err)
		}
		migrations = append(migrations, migration{version: version, sql: string(content)})
	}
	return migrations, nil
}

func (s *Store) applyMigration(ctx context.Context, current migration) error {
	hash := contentHash(current.sql)

	var recordedHash *string
	err := s.db.QueryRowContext(ctx,
		"SELECT content_hash FROM schema_migrations WHERE version = ?",
		current.version,
	).Scan(&recordedHash)
	switch {
	case err == nil:
		// Already applied. Migrations are immutable once shipped: a changed
		// file under the same version would silently skip schema changes, so
		// starting is refused.
		if recordedHash != nil && *recordedHash != hash {
			return fmt.Errorf(
				"migration %d changed after being applied (recorded hash %s, file hash %s); migrations are immutable once shipped",
				current.version, *recordedHash, hash,
			)
		}
		if recordedHash == nil {
			// Pre-guard databases have no recorded hash; record it now.
			if _, err := s.db.ExecContext(ctx,
				"UPDATE schema_migrations SET content_hash = ? WHERE version = ?",
				hash, current.version,
			); err != nil {
				return fmt.Errorf("record hash for migration %d: %w", current.version, err)
			}
		}
		return nil
	case errors.Is(err, sql.ErrNoRows):
		// Continue below to apply the migration.
	default:
		return fmt.Errorf("check migration %d: %w", current.version, err)
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration %d: %w", current.version, err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, current.sql); err != nil {
		return fmt.Errorf("apply migration %d: %w", current.version, err)
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO schema_migrations (version, content_hash, applied_at) VALUES (?, ?, ?)",
		current.version, hash, time.Now().UTC().UnixNano(),
	); err != nil {
		return fmt.Errorf("record migration %d: %w", current.version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %d: %w", current.version, err)
	}
	return nil
}
