// Package sqlite provides Collie's SQLite persistence adapter.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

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
	// Collie has one local service. One connection keeps PRAGMA settings and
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
	return store, nil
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
		applied_at INTEGER NOT NULL
	)`); err != nil {
		return fmt.Errorf("create migration table: %w", err)
	}

	migrations, err := embeddedMigrations()
	if err != nil {
		return err
	}
	for _, current := range migrations {
		if err := s.applyMigration(ctx, current); err != nil {
			return err
		}
	}
	return nil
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
	var applied bool
	err := s.db.QueryRowContext(ctx,
		"SELECT EXISTS(SELECT 1 FROM schema_migrations WHERE version = ?)",
		current.version,
	).Scan(&applied)
	if err != nil {
		return fmt.Errorf("check migration %d: %w", current.version, err)
	}
	if applied {
		return nil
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
		"INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)",
		current.version, time.Now().UTC().UnixNano(),
	); err != nil {
		return fmt.Errorf("record migration %d: %w", current.version, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migration %d: %w", current.version, err)
	}
	return nil
}
