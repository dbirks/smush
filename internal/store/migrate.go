package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// MigrationDir is the path of the embedded migration directory inside migrationsFS.
const MigrationDir = "migrations"

// Migration is one embedded SQL migration.
type Migration struct {
	Version string // file name without the .sql suffix, e.g. "001_init"
	SQL     string
}

// Migrations returns the embedded migrations in lexical (apply) order.
func Migrations() ([]Migration, error) {
	entries, err := migrationsFS.ReadDir(MigrationDir)
	if err != nil {
		return nil, fmt.Errorf("store: read embedded migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	out := make([]Migration, 0, len(names))
	for _, n := range names {
		b, err := migrationsFS.ReadFile(MigrationDir + "/" + n)
		if err != nil {
			return nil, fmt.Errorf("store: read migration %s: %w", n, err)
		}
		out = append(out, Migration{Version: strings.TrimSuffix(n, ".sql"), SQL: string(b)})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("store: no embedded migrations in %s", MigrationDir)
	}
	return out, nil
}

// Migrate applies every embedded migration that is not recorded in schema_migrations yet, each in its own
// transaction, in lexical order. It is idempotent and refuses to run against a database that was migrated
// by a newer binary (downgrade protection).
func Migrate(ctx context.Context, db *sql.DB) error {
	migs, err := Migrations()
	if err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx,
		`CREATE TABLE IF NOT EXISTS schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("store: create schema_migrations: %w", err)
	}
	applied, err := appliedVersions(ctx, db)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(migs))
	for _, m := range migs {
		known[m.Version] = true
	}
	var unknown []string
	for v := range applied {
		if !known[v] {
			unknown = append(unknown, v)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("%w: %s applied by a newer smush build", ErrUnknownMigration, strings.Join(unknown, ", "))
	}
	now := time.Now().UTC()
	for _, m := range migs {
		if applied[m.Version] {
			continue
		}
		err := Tx(ctx, db, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
				return fmt.Errorf("store: apply migration %s: %w", m.Version, err)
			}
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, m.Version, FormatTime(now)); err != nil {
				return fmt.Errorf("store: record migration %s: %w", m.Version, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// ErrUnknownMigration reports a schema_migrations row with no matching embedded migration: the database is
// newer than this binary, so migrating forward would corrupt it.
var ErrUnknownMigration = errors.New("store: database has unknown migration version")

func appliedVersions(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, fmt.Errorf("store: read schema_migrations: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out[v] = true
	}
	return out, rows.Err()
}
