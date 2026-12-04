// Package store opens the Smush control database (SQLite via modernc.org/sqlite, no cgo), applies the
// embedded migrations and provides the shared transaction helper (S-02).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registered as "sqlite"
)

// ProtocolVersion is the wire protocol version this binary speaks (protocol/schemas).
const ProtocolVersion = 1

// timeLayout is the DB time format: RFC 3339 UTC, second precision, 'Z' suffix.
const timeLayout = "2006-01-02T15:04:05Z"

// dsn builds the driver data source name for path with the required pragmas (S-02): busy timeout,
// WAL, foreign keys and durable-enough synchronous mode. Pragmas given in the DSN are applied to every
// new connection in the pool, which per-connection EXEC cannot guarantee.
//
// Order matters: busy_timeout must be the first pragma, because the WAL switch reports SQLITE_BUSY
// immediately when another connection already holds the write lock - which is exactly what happens
// when two processes open the same database at the same time and one of them is mid-migration.
func dsn(path string) string {
	const pragmas = "?_pragma=busy_timeout(5000)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)" +
		"&_pragma=synchronous(NORMAL)" +
		// Transactions begin IMMEDIATE: a DEFERRED read-then-write transaction that loses the race
		// to another writer fails at its first write with SQLITE_BUSY_SNAPSHOT straight away, and
		// busy_timeout cannot help because the snapshot is already stale. Taking the write lock at
		// BEGIN makes the busy handler wait instead (seen as a flaky 503 on approve-phrase while
		// the job runner polled).
		"&_txlock=immediate"
	return "file:" + escapePath(path) + pragmas
}

// escapePath percent-encodes the characters that would otherwise be read as DSN punctuation. SQLite
// percent-decodes URIs itself, so this keeps paths containing ?, #, & and spaces working.
func escapePath(path string) string {
	const hex = "0123456789ABCDEF"
	var b []byte
	for i := 0; i < len(path); i++ {
		switch c := path[i]; c {
		case '?', '#', '&', ' ', '%':
			b = append(b, '%', hex[c>>4], hex[c&0xF])
		default:
			b = append(b, c)
		}
	}
	return string(b)
}

// preCreate makes sure the database file (and its parent directory) exist with restrictive permissions
// before SQLite opens it; SQLite itself creates new files with the process umask.
func preCreate(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("create database directory %s: %w", dir, err)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return fmt.Errorf("create database file %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Chmod(path, 0600)
}

// tighten removes group/other permissions from the database and its WAL sidecars (best effort on the
// sidecars, which only exist while a writer is active).
func tighten(path string) {
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if p := path + suffix; fileExists(p) {
			_ = os.Chmod(p, 0600)
		}
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Open opens (creating if needed) the control database at path, applies migrations and returns the pool.
//
// Concurrency: MaxOpenConns is 4 so readers are never starved; writer serialisation relies on SQLite's
// busy_timeout (5s) rather than on a single pooled connection. Callers must Close the returned DB.
func Open(ctx context.Context, path string) (*sql.DB, error) {
	if path == "" {
		return nil, errors.New("store: empty database path")
	}
	if err := preCreate(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)
	// The first connection applies the WAL switch, which is not covered by the busy handler when a
	// second process is mid-migration, so the ping itself is retried (M1-R-016).
	if err := pingBusy(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connect sqlite %s: %w", path, err)
	}
	tighten(path)
	if err := Migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	tighten(path)
	return db, nil
}

// pingBusy pings the pool, backing off while the database file is locked by another process. Once
// the first connection is established the DSN busy timeout covers later contention.
func pingBusy(ctx context.Context, db *sql.DB) error {
	var last error
	for attempt := 0; attempt < 20; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if last = db.PingContext(ctx); last == nil || !isBusy(last) {
			return last
		}
		if err := sleepCtx(ctx, attempt); err != nil {
			return err
		}
	}
	return last
}

// Tx runs fn inside a transaction, committing when it returns nil. It rolls back on error and on panic
// (the panic is re-raised). Errors go through MapError, so a raw SQLite constraint failure leaves here
// as an *httpx.Problem with a client-meaningful code (M1-R-016).
func Tx(ctx context.Context, db *sql.DB, fn func(tx *sql.Tx) error) (err error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return MapError(fmt.Errorf("store: begin: %w", err))
	}
	done := false
	defer func() {
		if p := recover(); p != nil {
			_ = tx.Rollback()
			panic(p)
		}
		if !done {
			_ = tx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return MapError(err)
	}
	if err := tx.Commit(); err != nil {
		return MapError(fmt.Errorf("store: commit: %w", err))
	}
	done = true
	return nil
}

// EnsureServer returns the id of the single servers row, inserting it on first run. Concurrent callers
// converge on one row; the id is stable across restarts.
func EnsureServer(ctx context.Context, db *sql.DB, now time.Time) (string, error) {
	var id string
	err := db.QueryRowContext(ctx, `SELECT id FROM servers ORDER BY created_at, id LIMIT 1`).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", MapError(fmt.Errorf("store: read server id: %w", err))
	}

	// Take the write lock up front so concurrent callers on pools opened without
	// _txlock=immediate (e.g. testutil.DB) cannot fail with SQLITE_BUSY_SNAPSHOT
	// when upgrading from the initial SELECT.
	conn, err := connBusy(ctx, db)
	if err != nil {
		return "", MapError(fmt.Errorf("store: server id conn: %w", err))
	}
	defer conn.Close()
	if err := beginImmediate(ctx, conn); err != nil {
		return "", MapError(fmt.Errorf("store: server id begin: %w", err))
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		}
	}()

	err = conn.QueryRowContext(ctx, `SELECT id FROM servers ORDER BY created_at, id LIMIT 1`).Scan(&id)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return "", MapError(fmt.Errorf("store: read server id: %w", err))
		}
		u, err := uuid.NewV7()
		if err != nil {
			return "", fmt.Errorf("store: generate server id: %w", err)
		}
		id = u.String()
		const q = `INSERT INTO servers (id, protocol_version, created_at)
			SELECT ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM servers)`
		if _, err := conn.ExecContext(ctx, q, id, ProtocolVersion, FormatTime(now)); err != nil {
			return "", MapError(fmt.Errorf("store: insert server: %w", err))
		}
		// A concurrent writer may have inserted its row first; keep the first row.
		if err := conn.QueryRowContext(ctx, `SELECT id FROM servers ORDER BY created_at, id LIMIT 1`).Scan(&id); err != nil {
			return "", MapError(fmt.Errorf("store: re-read server id: %w", err))
		}
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return "", MapError(fmt.Errorf("store: server id commit: %w", err))
	}
	committed = true
	return id, nil
}

// FormatTime renders t in the DB time format (RFC 3339 UTC, second precision, 'Z').
func FormatTime(t time.Time) string { return t.UTC().Format(timeLayout) }

// ParseTime parses a DB time. Values written by FormatTime round-trip exactly; other RFC 3339 forms are
// accepted as long as they denote UTC.
func ParseTime(s string) (time.Time, error) {
	t, err := time.Parse(timeLayout, s)
	if err == nil {
		return t, nil
	}
	t2, err2 := time.Parse(time.RFC3339Nano, s)
	if err2 == nil && t2.Location() == time.UTC {
		return t2, nil
	}
	return time.Time{}, fmt.Errorf("store: bad time %q: %w", s, err)
}
