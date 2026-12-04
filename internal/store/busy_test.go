package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// These tests cover the lock-contention retry helpers (M1-R-016): isBusy classification, the
// sleepCtx backoff, and the retry loops of beginImmediate and connBusy. The contention is real -
// another connection holds the SQLite write lock - and every DSN here is store.dsn with a much
// smaller busy_timeout so a single attempt fails in milliseconds instead of the production 5s.

const (
	// fastTimeoutMs keeps a single busy attempt short.
	fastTimeoutMs = 5
	// slowTimeoutMs is used where an attempt must take visible time.
	slowTimeoutMs = 30
	// holdMs is how long a test keeps the write lock while the retry loop waits on it.
	holdMs = 120

	// totalBackoff is the sum of the sleepCtx steps the 20-attempt loops can take:
	// (attempt+1)*10ms for attempts 0..19 = 2100ms.
	totalBackoff = time.Duration(10*(20*21/2)) * time.Millisecond
)

// busyDSN returns the production DSN for path with busy_timeout replaced by timeoutMs.
func busyDSN(t *testing.T, path string, timeoutMs int) string {
	t.Helper()
	want := fmt.Sprintf("busy_timeout(%d)", timeoutMs)
	d := strings.Replace(dsn(path), "busy_timeout(5000)", want, 1)
	if !strings.Contains(d, want) {
		t.Fatalf("busy_timeout not found in %q", dsn(path))
	}
	return d
}

// newPool opens a single-connection pool, so the connection returned by Conn is always a fresh one
// that applied the DSN pragmas.
func newPool(t *testing.T, dsnStr string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", dsnStr)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)
	return db
}

// lockVia opens a write transaction on a dedicated connection and inserts a row, so SQLite really
// holds the write lock. Pass the connection to release when done.
func lockVia(t *testing.T, ctx context.Context, pool *sql.DB, table string) *sql.Conn {
	t.Helper()
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("writer conn: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		_ = conn.Close()
		t.Fatalf("writer begin: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO `+table+` VALUES (1)`); err != nil {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		_ = conn.Close()
		t.Fatalf("writer insert: %v", err)
	}
	return conn
}

// release rolls the writer transaction back. It reports with Errorf, not Fatalf, because it also
// runs from the goroutines that release the lock while a retry loop is waiting.
func release(t *testing.T, conn *sql.Conn) {
	t.Helper()
	if _, err := conn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
		t.Errorf("writer rollback: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Errorf("writer conn close: %v", err)
	}
}

// releaseAfter releases the writer lock shortly after the retry loop has started waiting.
func releaseAfter(t *testing.T, conn *sql.Conn, ms int) {
	time.Sleep(time.Duration(ms) * time.Millisecond)
	release(t, conn)
}

// commitAfter commits the writer transaction (so its row is visible) after ms, letting a waiting
// retry loop succeed. Reports via Errorf because it runs in another goroutine.
func commitAfter(t *testing.T, conn *sql.Conn, ms int) {
	time.Sleep(time.Duration(ms) * time.Millisecond)
	if _, err := conn.ExecContext(context.Background(), `COMMIT`); err != nil {
		t.Errorf("writer commit: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Errorf("writer conn close: %v", err)
	}
}

// lockedWALDB returns the path of a WAL database whose write lock is held by another connection.
func lockedWALDB(t *testing.T, ctx context.Context, name string, timeoutMs int) (path string, writer *sql.Conn) {
	t.Helper()
	path = filepath.Join(t.TempDir(), name)
	if err := preCreate(path); err != nil {
		t.Fatal(err)
	}
	pool := newPool(t, busyDSN(t, path, timeoutMs))
	if _, err := pool.ExecContext(ctx, `CREATE TABLE busy_probe (x INTEGER)`); err != nil {
		t.Fatalf("create busy_probe: %v", err)
	}
	return path, lockVia(t, ctx, pool, "busy_probe")
}

// lockedRollbackDB returns a rollback-journal database whose write lock is held. A new connection
// on it fails at the DSN's WAL switch, which is the path connBusy retries (M1-R-016).
func lockedRollbackDB(t *testing.T, ctx context.Context, name string) (path string, writer *sql.Conn) {
	t.Helper()
	path = filepath.Join(t.TempDir(), name)
	if err := preCreate(path); err != nil {
		t.Fatal(err)
	}
	pool := newPool(t, "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)")
	if _, err := pool.ExecContext(ctx, `CREATE TABLE busy_probe (x INTEGER)`); err != nil {
		t.Fatalf("create busy_probe: %v", err)
	}
	return path, lockVia(t, ctx, pool, "busy_probe")
}

func TestIsBusyClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"locked", errors.New("database is locked (5) (SQLITE_BUSY)"), true},
		{"table busy", errors.New("database table is busy"), true},
		{"upper case", errors.New("DATABASE IS LOCKED"), true},
		{"wrapped", fmt.Errorf("store: migrate begin: %w", errors.New("database is locked (5)")), true},
		{"unique", errors.New("constraint failed: UNIQUE constraint failed: servers.id"), false},
		{"foreign key", errors.New("FOREIGN KEY constraint failed"), false},
		{"disk", errors.New("database or disk is full"), false},
		{"no such table", errors.New("no such table: servers"), false},
		{"canceled", context.Canceled, false},
		{"empty", errors.New(""), false},
	}
	for _, tc := range cases {
		if got := isBusy(tc.err); got != tc.want {
			t.Errorf("isBusy(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}

	// Once MapError has replaced the text, the client-safe message is not a retry trigger any
	// more: mapping happens on the way out and mapped errors are not retried twice.
	err := MapError(errors.New("database is locked (5)"))
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("MapError(busy) = %v, want a Problem", err)
	}
	if isBusy(err) {
		t.Errorf("isBusy(%v) = true, want the mapped error not to look retryable to isBusy", err)
	}
}

func TestSleepCtxBacksOffPerAttempt(t *testing.T) {
	ctx := context.Background()
	for attempt, minWait := range map[int]time.Duration{0: 10 * time.Millisecond, 3: 40 * time.Millisecond} {
		start := time.Now()
		if err := sleepCtx(ctx, attempt); err != nil {
			t.Fatalf("sleepCtx(%d): %v", attempt, err)
		}
		if el := time.Since(start); el < minWait {
			t.Errorf("sleepCtx(%d) returned after %v, want at least %v", attempt, el, minWait)
		}
	}
}

func TestSleepCtxHonoursContext(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := sleepCtx(cancelled, 5); !errors.Is(err, context.Canceled) {
		t.Fatalf("sleepCtx(canceled) = %v, want context.Canceled", err)
	}
	if el := time.Since(start); el > time.Second {
		t.Fatalf("sleepCtx(canceled) took %v, want an immediate return", el)
	}

	// The deadline lands inside the 300ms wait for attempt 29.
	expired, cancelExpired := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancelExpired()
	start = time.Now()
	if err := sleepCtx(expired, 29); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("sleepCtx(expiring) = %v, want context.DeadlineExceeded", err)
	}
	if el := time.Since(start); el > 250*time.Millisecond {
		t.Fatalf("sleepCtx(expiring) waited %v, want it to stop at the deadline", el)
	}
}

// TestBeginImmediateWaitsForTheWriteLock is the contention regression: BEGIN IMMEDIATE fails while
// another connection holds the write lock, and beginImmediate has to retry until the lock frees.
func TestBeginImmediateWaitsForTheWriteLock(t *testing.T) {
	ctx := context.Background()
	path, writer := lockedWALDB(t, ctx, "smush.db", slowTimeoutMs)
	go releaseAfter(t, writer, holdMs)

	pool := newPool(t, busyDSN(t, path, slowTimeoutMs))
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer conn.Close()

	start := time.Now()
	if err := beginImmediate(ctx, conn); err != nil {
		t.Fatalf("beginImmediate under contention: %v", err)
	}
	if el := time.Since(start); el < 15*time.Millisecond {
		t.Errorf("beginImmediate succeeded after %v, want at least one busy attempt plus backoff", el)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO busy_probe VALUES (2)`); err != nil {
		t.Errorf("write inside the retried transaction: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		t.Fatalf("commit retried txn: %v", err)
	}
}

// TestBeginImmediateStopsAtContextDeadline covers the short-timeout caller: with the lock held for
// the whole retry window the context wins, so the loop reports the context error instead of a
// driver error and never burns the full budget.
func TestBeginImmediateStopsAtContextDeadline(t *testing.T) {
	ctx := context.Background()
	path, writer := lockedWALDB(t, ctx, "smush.db", fastTimeoutMs)
	defer release(t, writer)

	pool := newPool(t, busyDSN(t, path, fastTimeoutMs))
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer conn.Close()

	// ~120ms lands inside one of the later backoff steps (attempts fail after ~5ms).
	deadlined, cancel := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = beginImmediate(deadlined, conn)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("beginImmediate = %v, want context.DeadlineExceeded", err)
	}
	if isBusy(err) {
		t.Errorf("beginImmediate = %v, want the context error rather than busy text", err)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Fatalf("beginImmediate kept retrying for %v after the deadline", el)
	}
}

// TestBeginImmediateGivesUpAfterBudget pins the other exit: an unbounded context gives up after the
// 20 attempts with the last busy error, which MapError turns into a retryable UNAVAILABLE.
func TestBeginImmediateGivesUpAfterBudget(t *testing.T) {
	ctx := context.Background()
	path, writer := lockedWALDB(t, ctx, "smush.db", fastTimeoutMs)
	defer release(t, writer)

	pool := newPool(t, busyDSN(t, path, fastTimeoutMs))
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer conn.Close()

	start := time.Now()
	err = beginImmediate(ctx, conn)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("beginImmediate succeeded, want the retry budget to run out")
	}
	if !isBusy(err) {
		t.Fatalf("beginImmediate = %v, want the last busy error", err)
	}
	if elapsed < totalBackoff-200*time.Millisecond {
		t.Errorf("retry budget took %v, want at least ~%v of backoff", elapsed, totalBackoff)
	}

	mapped := MapError(fmt.Errorf("store: migrate begin: %w", err))
	var p *httpx.Problem
	if !errors.As(mapped, &p) {
		t.Fatalf("MapError(%v) = %v, want a Problem", err, mapped)
	}
	if p.Code != httpx.CodeUnavailable || !p.Retryable {
		t.Errorf("problem = %+v, want retryable UNAVAILABLE", p)
	}
	if p.Message != "database is busy; retry" {
		t.Errorf("problem message %q, want the generic text without driver details", p.Message)
	}
	if cause := errors.Unwrap(mapped); cause == nil || !strings.Contains(cause.Error(), "database is locked") {
		t.Errorf("Unwrap = %v, want the driver error kept for the log line", cause)
	}
}

// TestBeginImmediateReturnsNonBusyErrorWithoutRetry covers the isBusy guard on the error path: an
// error retrying cannot fix must leave on the first attempt.
func TestBeginImmediateReturnsNonBusyErrorWithoutRetry(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "smush.db")
	if err := preCreate(path); err != nil {
		t.Fatal(err)
	}
	pool := newPool(t, busyDSN(t, path, fastTimeoutMs))
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatalf("conn: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatalf("inner begin: %v", err)
	}
	defer func() {
		if _, err := conn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
			t.Fatalf("rollback: %v", err)
		}
	}()

	start := time.Now()
	err = beginImmediate(ctx, conn) // already inside a transaction
	if err == nil {
		t.Fatal("beginImmediate inside an open transaction = nil, want an error")
	}
	if isBusy(err) {
		t.Fatalf("beginImmediate = %v, want the non-busy transaction error", err)
	}
	if el := time.Since(start); el > 500*time.Millisecond {
		t.Errorf("beginImmediate took %v, want an immediate return on a non-busy error", el)
	}
}

// TestConnBusyReturnsAfterBusyBackoff covers the connect-time path: a brand-new connection applies
// the DSN pragmas, and the WAL switch reports SQLITE_BUSY while another connection holds the write
// lock on a rollback-journal database. connBusy must back off and hand back a usable connection.
func TestConnBusyReturnsAfterBusyBackoff(t *testing.T) {
	ctx := context.Background()
	path, writer := lockedRollbackDB(t, ctx, "smush.db")
	go commitAfter(t, writer, holdMs)

	wal := newPool(t, busyDSN(t, path, slowTimeoutMs))
	start := time.Now()
	conn, err := connBusy(ctx, wal)
	if err != nil {
		t.Fatalf("connBusy: %v", err)
	}
	defer conn.Close()
	if el := time.Since(start); el < 15*time.Millisecond {
		t.Errorf("connBusy returned after %v, want at least one busy attempt plus backoff", el)
	}

	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM busy_probe`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("locked row through the retried connection: n=%d err=%v, want the writer's row", n, err)
	}
	var mode string
	if err := conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("journal_mode: %v", err)
	}
	if !strings.EqualFold(mode, "wal") {
		t.Errorf("journal_mode = %q, want wal after the retried switch", mode)
	}
}

// TestConnBusyGivesUpAfterBudget is the same contention with a lock that is never released.
func TestConnBusyGivesUpAfterBudget(t *testing.T) {
	ctx := context.Background()
	path, writer := lockedRollbackDB(t, ctx, "smush.db")
	defer release(t, writer)

	wal := newPool(t, busyDSN(t, path, fastTimeoutMs))
	start := time.Now()
	conn, err := connBusy(ctx, wal)
	if conn != nil {
		_ = conn.Close()
		t.Fatalf("connBusy returned %v, want no connection while the lock is held", conn)
	}
	if !isBusy(err) {
		t.Fatalf("connBusy = %v, want the last busy error", err)
	}
	if elapsed := time.Since(start); elapsed < totalBackoff-200*time.Millisecond {
		t.Errorf("connBusy gave up after %v, want at least ~%v of backoff", elapsed, totalBackoff)
	}
	if mapped := MapError(fmt.Errorf("store: migration connection: %w", err)); !retryableProblem(mapped, httpx.CodeUnavailable) {
		t.Errorf("MapError(connBusy failure) = %v, want retryable UNAVAILABLE", mapped)
	}
}

func TestConnBusyPropagatesContextErrors(t *testing.T) {
	ctx := context.Background()
	// A canceled context is noticed before the connection attempt, so no contention is needed.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	path, writer := lockedWALDB(t, ctx, "smush.db", slowTimeoutMs)
	defer release(t, writer)
	if conn, err := connBusy(cancelled, newPool(t, busyDSN(t, path, slowTimeoutMs))); conn != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("connBusy(canceled) = (%v, %v), want (nil, context.Canceled)", conn, err)
	}

	// A deadline that expires mid-backoff needs real contention at connect time.
	rlPath, rlWriter := lockedRollbackDB(t, ctx, "smush.db")
	defer release(t, rlWriter)
	deadlined, cancelDeadline := context.WithTimeout(ctx, 120*time.Millisecond)
	defer cancelDeadline()
	start := time.Now()
	conn, err := connBusy(deadlined, newPool(t, busyDSN(t, rlPath, fastTimeoutMs)))
	if conn != nil {
		_ = conn.Close()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("connBusy(deadline) = %v, want context.DeadlineExceeded", err)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("connBusy kept retrying for %v after the deadline", el)
	}
}

// TestConnBusyPropagatesNonBusyError checks an unopenable file: the failure is permanent, so the
// loop returns it at once instead of retrying twenty times.
func TestConnBusyPropagatesNonBusyError(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "missing-dir", "sub", "smush.db")
	pool := newPool(t, "file:"+bad+"?_pragma=busy_timeout(50)")

	start := time.Now()
	conn, err := connBusy(context.Background(), pool)
	if conn != nil {
		_ = conn.Close()
		t.Fatal("connBusy returned a connection for an unopenable file")
	}
	if err == nil || isBusy(err) {
		t.Fatalf("connBusy = (%v, %v), want a non-busy open failure", conn, err)
	}
	if el := time.Since(start); el > time.Second {
		t.Errorf("connBusy retried for %v on a permanent error, want an immediate return", el)
	}
}

func retryableProblem(err error, code string) bool {
	var p *httpx.Problem
	return errors.As(err, &p) && p.Code == code && p.Retryable
}
