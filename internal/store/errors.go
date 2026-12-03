package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// MapError translates a raw SQLite error into an *httpx.Problem so domain packages stop
// surfacing driver text as 500 INTERNAL (M1-R-016). It is deliberately conservative: only errors
// it recognises are rewritten, everything else (including sql.ErrNoRows, which callers test for
// with errors.Is, and context errors, which httpx renders itself) is returned unchanged. An error
// that already carries a *httpx.Problem passes through untouched, so it is safe to call on every
// return path.
//
// The original driver text is kept inside the problem message: it names the violated constraint,
// which is what operators need, and callers that pattern-match on it (internal/jobs,
// internal/devices) keep working.
//
// FOREIGN KEY failures map to NOT_FOUND: SQLite reports the same text ("FOREIGN KEY constraint
// failed") whether a child row referenced a missing parent or a DELETE/UPDATE would orphan a
// child, and in both cases the request named a record that is not there in the shape the
// operation needed.
func MapError(err error) error {
	if err == nil {
		return nil
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		return err
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, ErrUnknownMigration) {
		return httpx.Errorf(httpx.CodeIncompatible, "%s", err)
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "foreign key constraint failed"):
		return httpx.Errorf(httpx.CodeNotFound, "references a record that does not exist: %s", msg)
	case strings.Contains(lower, "unique constraint failed"),
		strings.Contains(lower, "constraint failed: unique"),
		strings.Contains(lower, "primary key must be unique"):
		return httpx.Errorf(httpx.CodeConflict, "record already exists: %s", msg)
	case strings.Contains(lower, "not null constraint failed"),
		strings.Contains(lower, "constraint failed: not null"),
		strings.Contains(lower, "check constraint failed"),
		strings.Contains(lower, "constraint failed: check"):
		return httpx.Errorf(httpx.CodeInvalidArgument, "value fails a storage constraint: %s", msg)
	case strings.Contains(lower, "database is locked"), strings.Contains(lower, "database table is busy"):
		return httpx.Errorf(httpx.CodeUnavailable, "database is busy; retry: %s", msg)
	case strings.Contains(lower, "database or disk is full"), strings.Contains(lower, "disk i/o error"):
		return httpx.Errorf(httpx.CodeUnavailable, "database cannot be written: %s", msg)
	}
	return err
}

// beginImmediate starts a write transaction on conn. SQLite's DEFERRED default would let two
// processes both read the schema as "not migrated yet" and then fight over creating it, so
// anything that reads-then-writes schema must take the write lock up front (M1-R-016).
func beginImmediate(ctx context.Context, conn *sql.Conn) error {
	const attempts = 20
	var last error
	for attempt := 0; attempt < attempts; attempt++ {
		_, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`)
		if err == nil {
			return nil
		}
		last = err
		if !isBusy(err) {
			return err
		}
		if err := sleepCtx(ctx, attempt); err != nil {
			return err
		}
	}
	return last
}

// connBusy checks a connection out of the pool, backing off while another process holds the write
// lock. Picking a new connection applies the DSN pragmas, and the WAL switch reports SQLITE_BUSY
// outside the busy handler when a second process is mid-migration (M1-R-016).
func connBusy(ctx context.Context, db *sql.DB) (*sql.Conn, error) {
	var last error
	for attempt := 0; attempt < 20; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		conn, err := db.Conn(ctx)
		if err == nil {
			return conn, nil
		}
		last = err
		if !isBusy(err) {
			return nil, err
		}
		if err := sleepCtx(ctx, attempt); err != nil {
			return nil, err
		}
	}
	return nil, last
}

// isBusy reports a lock-contention error that retrying can clear. The DSN already sets
// busy_timeout(5000), so this only covers waits that outlived it.
func isBusy(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "database is locked") || strings.Contains(lower, "database table is busy")
}

// sleepCtx waits a backoff step unless ctx ended first.
func sleepCtx(ctx context.Context, attempt int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	timer := time.NewTimer(time.Duration(attempt+1) * 10 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
