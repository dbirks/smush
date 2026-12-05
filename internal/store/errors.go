package store

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// mappedError pairs the client-safe Problem MapError chose with the original driver error. The
// Problem is everything a client receives (httpx.WriteError finds it with errors.As); the driver
// text, which names tables and columns, is reachable only by unwrapping — for log lines — and is
// written to the log at mapping time so operators do not lose it.
type mappedError struct {
	problem *httpx.Problem
	cause   error
}

func (m *mappedError) Error() string { return m.problem.Error() }

// Unwrap returns the original driver error (or the wrapped error MapError was given).
func (m *mappedError) Unwrap() error { return m.cause }

// As reports the mapped Problem so errors.As keeps finding a *httpx.Problem, and code checks and
// rendering behave as if MapError had returned the Problem itself.
func (m *mappedError) As(target any) bool {
	if p, ok := target.(**httpx.Problem); ok {
		*p = m.problem
		return true
	}
	return false
}

// mapped logs the driver text that is no longer sent to the client and wraps it in the Problem.
func mapped(p *httpx.Problem, cause error) error {
	slog.Warn("store: mapped database error", "code", p.Code, "err", cause)
	return &mappedError{problem: p, cause: cause}
}

// MapError translates a raw SQLite error into an error carrying an *httpx.Problem so domain
// packages stop surfacing driver text as 500 INTERNAL (M1-R-016). It is deliberately conservative:
// only errors it recognises are rewritten, everything else (including sql.ErrNoRows, which callers
// test for with errors.Is, and context errors, which httpx renders itself) is returned unchanged.
// An error that already carries a *httpx.Problem passes through untouched, so it is safe to call on
// every return path.
//
// Client-visible messages are generic per code: the driver text can name the violated table and
// column, which is internals disclosure to an untrusted caller. It stays in the chain for Unwrap
// and goes to the log line. Callers that pattern-match raw driver text (internal/jobs,
// internal/devices, internal/registry, internal/idempotency) inspect the driver error before it is
// mapped, so they keep working.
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
		return mapped(httpx.Errorf(httpx.CodeIncompatible, "database schema is newer than this server"), err)
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "foreign key constraint failed"):
		return mapped(httpx.Errorf(httpx.CodeNotFound, "conflicting reference"), err)
	case strings.Contains(lower, "unique constraint failed"),
		strings.Contains(lower, "constraint failed: unique"),
		strings.Contains(lower, "primary key must be unique"):
		return mapped(httpx.Errorf(httpx.CodeConflict, "record already exists"), err)
	case strings.Contains(lower, "not null constraint failed"),
		strings.Contains(lower, "constraint failed: not null"),
		strings.Contains(lower, "check constraint failed"),
		strings.Contains(lower, "constraint failed: check"):
		return mapped(httpx.Errorf(httpx.CodeInvalidArgument, "value fails a storage constraint"), err)
	case httpx.IsRetryableDBError(err):
		// One classifier for the whole repo (RR35-004): httpx matches the driver's result code first
		// (SQLITE_BUSY, SQLITE_LOCKED and their extended codes), so a busy error whose text a driver or
		// a middleware changed on the way here still gets this verdict.
		return mapped(httpx.Errorf(httpx.CodeUnavailable, "database is busy; retry"), err)
	case strings.Contains(lower, "database or disk is full"), strings.Contains(lower, "disk i/o error"):
		return mapped(httpx.Errorf(httpx.CodeUnavailable, "database cannot be written"), err)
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
// busy_timeout(5000), so this only covers waits that outlived it. The predicate is deliberately
// narrower than httpx.IsRetryableDBError, which owns the client-visible verdict and also reads the
// driver result code: this one only ever sees the raw driver error straight off a store call (so the
// text the driver prints is always intact), and the retry loops must not start waiting on the
// SQLITE_LOCKED class the shared classifier accepts for UNAVAILABLE.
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
