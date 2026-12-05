package store

// coverage2_test.go closes the remaining store seams: DSN path escaping and the
// file-level failures behind Open (S-02 restrictive permissions), the ping backoff
// in front of migrations, Tx's begin/commit mapping and EnsureServer's and
// Migrate's database-failure paths (M1-R-016). Every failure is provoked for
// real — a locked file, a read-only file, a colliding table, a trigger that
// refuses the statement, a closed pool — never by editing the product code.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// cov2LockedMigratedDB returns an opened (migrated) control database whose write
// lock is held by another pool, plus the pool the test should drive. The lock
// holder keeps its own connection, so readers still work while every
// BEGIN IMMEDIATE has to wait.
func cov2LockedMigratedDB(t *testing.T, ctx context.Context, name string) (db *sql.DB, releaseFn func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	boot, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("bootstrap open: %v", err)
	}
	if err := boot.Close(); err != nil {
		t.Fatalf("bootstrap close: %v", err)
	}

	writer, err := sql.Open("sqlite", busyDSN(t, path, slowTimeoutMs))
	if err != nil {
		t.Fatalf("writer pool: %v", err)
	}
	writer.SetMaxOpenConns(1)
	conn, err := writer.Conn(ctx)
	if err != nil {
		_ = writer.Close()
		t.Fatalf("writer conn: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		_ = conn.Close()
		_ = writer.Close()
		t.Fatalf("writer begin exclusive: %v", err)
	}
	releaseFn = func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
		_ = conn.Close()
		_ = writer.Close()
	}

	db, err = sql.Open("sqlite", busyDSN(t, path, fastTimeoutMs))
	if err != nil {
		releaseFn()
		t.Fatalf("test pool: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, releaseFn
}

func TestCov2EscapePathKeepsDSNLiteralsOutOfThePath(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"plain", "plain"},
		{"with space", "with%20space"},
		{"query?mark", "query%3Fmark"},
		{"hash#tag", "hash%23tag"},
		{"amp&amp", "amp%26amp"},
		{"pct%25", "pct%2525"},
	} {
		if got := escapePath(tc.in); got != tc.want {
			t.Errorf("escapePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// The escaping is what makes dsn() a file: URI for the literal path, so the
	// characters a filesystem allows but the URI parser owns must survive the round
	// trip: a database whose name contains them opens and migrates.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "sub dir", "we?ird#&%name.db")
	db, err := Open(context.Background(), path)
	if err != nil {
		t.Fatalf("Open(%q): %v", path, err)
	}
	defer db.Close()
	if n := migrationCount(t, db, "001_init"); n != 1 {
		t.Fatalf("001_init applied %d times for an escaped path, want 1", n)
	}
}

func TestCov2OpenRejectsEmptyPath(t *testing.T) {
	db, err := Open(context.Background(), "")
	if err == nil {
		_ = db.Close()
		t.Fatal("Open(\"\") = nil error, want a rejection")
	}
	if !strings.Contains(err.Error(), "empty database path") {
		t.Fatalf("Open(\"\") = %v, want it to name the empty path", err)
	}
}

func TestCov2OpenReportsFileLevelFailures(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	// The parent directory is a regular file: MkdirAll cannot succeed.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(ctx, filepath.Join(blocker, "smush.db"))
	if err == nil || !strings.Contains(err.Error(), "create database directory") {
		t.Fatalf("Open under a file parent = %v, want \"create database directory\"", err)
	}

	// The database path itself is a directory: OpenFile fails with EISDIR.
	asDir := filepath.Join(dir, "as-dir")
	if err := os.Mkdir(asDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_, err = Open(ctx, asDir)
	if err == nil || !strings.Contains(err.Error(), "create database file") {
		t.Fatalf("Open(directory) = %v, want \"create database file\"", err)
	}

	// preCreate is the only writer of the file mode: a stale 0644 database is
	// tightened back to 0600 on the next open (S-02).
	path := filepath.Join(dir, "loose.db")
	loose, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o666)
	if err != nil {
		t.Fatal(err)
	}
	_ = loose.Close()
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_ = db.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("database mode after Open = %o, want 600", fi.Mode().Perm())
	}
}

func TestCov2OpenFailsFastWhenTheContextIsDone(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Open(ctx, filepath.Join(t.TempDir(), "smush.db"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Open(cancelled) = %v, want context.Canceled", err)
	}
	if !strings.Contains(err.Error(), "connect sqlite") {
		t.Errorf("Open(cancelled) = %v, want the connect-context wrapper", err)
	}
}

// TestCov2PingBusyBacksOffWhileTheWriteLockIsHeld drives the retry loop in
// pingBusy: the pool is opened against a rollback-journal database another
// connection holds EXCLUSIVE on, so the connection-time WAL switch answers
// SQLITE_BUSY and the first ping must wait it out.
func TestCov2PingBusyBacksOffWhileTheWriteLockIsHeld(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "ping-lock.db")
	if err := preCreate(path); err != nil {
		t.Fatal(err)
	}
	writer, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	writer.SetMaxOpenConns(1)
	if _, err := writer.ExecContext(ctx, `CREATE TABLE cov2_probe (x INTEGER)`); err != nil {
		t.Fatal(err)
	}
	holder, err := writer.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		t.Fatalf("writer begin: %v", err)
	}
	if _, err := holder.ExecContext(ctx, `INSERT INTO cov2_probe VALUES (1)`); err != nil {
		t.Fatalf("writer insert: %v", err)
	}
	defer func() {
		_, _ = holder.ExecContext(context.WithoutCancel(ctx), `ROLLBACK`)
	}()

	pool, err := sql.Open("sqlite", busyDSN(t, path, fastTimeoutMs))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(0)

	dctx, cancel := context.WithTimeout(ctx, 45*time.Millisecond)
	defer cancel()
	start := time.Now()
	err = pingBusy(dctx, pool)
	if err == nil {
		t.Fatal("pingBusy under an exclusive lock = nil, want the wait to end in an error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("pingBusy under an exclusive lock = %v, want a context error after backing off", err)
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("pingBusy kept waiting %v after the deadline", el)
	}
}

func TestCov2TxMapsBeginAndCommitFailures(t *testing.T) {
	ctx := context.Background()

	// A closed pool cannot even start a transaction.
	closedPath := filepath.Join(t.TempDir(), "closed.db")
	closed, err := Open(ctx, closedPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	err = Tx(ctx, closed, func(*sql.Tx) error { return nil })
	if err == nil {
		t.Fatal("Tx on a closed pool = nil, want an error")
	}
	if !strings.Contains(err.Error(), "begin") {
		t.Errorf("Tx on a closed pool = %v, want the begin context", err)
	}

	// A deferred foreign key violation is reported at COMMIT, not at the statement,
	// so it must still leave Tx as a mapped Problem rather than driver text
	// (M1-R-016).
	db := open(t)
	err = Tx(ctx, db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys=ON`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO device_tokens (id, device_id, kind, token_hash, family_id,
			jwk_thumbprint, created_at, expires_at)
			VALUES ('cov2-token','cov2-missing-device','access','cov2-hash','cov2-family','cov2-thumb',
			'2026-01-02T03:04:05Z','2026-01-02T04:04:05Z')`)
		return err
	})
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("deferred FK through Tx = %v, want a mapped *httpx.Problem", err)
	}
	if p.Code != httpx.CodeNotFound {
		t.Errorf("deferred FK code = %s, want %s (%v)", p.Code, httpx.CodeNotFound, err)
	}
	// The violating row must not survive the failed commit.
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE id = 'cov2-token'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("device_tokens rows after the failed commit = %d, want 0", n)
	}
}

func TestCov2EnsureServerFailurePaths(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	// The first read is a plain SELECT: without the servers table the driver text
	// reaches the caller unchanged, because MapError only rewrites what it recognises.
	noServers := open(t)
	if _, err := noServers.Exec(`DROP TABLE servers`); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureServer(ctx, noServers, now); err == nil {
		t.Fatal("EnsureServer without the servers table = nil, want an error")
	} else if !strings.Contains(err.Error(), "read server id") {
		t.Errorf("EnsureServer error = %v, want the read context", err)
	}

	// A closed pool fails the same read, with the same wrapping.
	closed, err := Open(ctx, filepath.Join(t.TempDir(), "closed2.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureServer(ctx, closed, now); err == nil {
		t.Error("EnsureServer on a closed pool = nil, want an error")
	}

	// Write-locked pool: the read succeeds (WAL readers are never blocked) and the
	// BEGIN IMMEDIATE has to wait, so the deadline surfaces as the begin error and
	// no connection is left inside a transaction.
	db, release := cov2LockedMigratedDB(t, ctx, "locked.db")
	dctx, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	_, err = EnsureServer(dctx, db, now)
	release()
	if err == nil {
		t.Fatal("EnsureServer under a held write lock = nil, want an error")
	}
	if !strings.Contains(err.Error(), "server id begin") {
		t.Errorf("EnsureServer under a held write lock = %v, want the begin context", err)
	}
	// After the lock is gone the same pool converges on one server row.
	id, err := EnsureServer(ctx, db, now)
	if err != nil {
		t.Fatalf("EnsureServer after the lock was released: %v", err)
	}
	if id == "" {
		t.Error("EnsureServer after the lock returned an empty id")
	}

	// A trigger that refuses the insert: the transaction must be rolled back on the
	// way out and the error must name the insert.
	blocked := open(t)
	if _, err := blocked.Exec(`CREATE TRIGGER cov2_no_server BEFORE INSERT ON servers
		BEGIN SELECT RAISE(ABORT, 'cov2: servers insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureServer(ctx, blocked, now); err == nil {
		t.Error("EnsureServer with a blocking trigger = nil, want an error")
	} else if !strings.Contains(err.Error(), "insert server") {
		t.Errorf("EnsureServer blocked error = %v, want the insert context", err)
	}
	if n, err := countRows(blocked, "servers"); err != nil {
		t.Fatal(err)
	} else if n != 0 {
		t.Errorf("servers rows after the blocked insert = %d, want 0", n)
	}
	// An open write transaction left behind would make even the read fail.
	if _, err := EnsureServer(ctx, blocked, now); err == nil {
		t.Error("EnsureServer retry after the blocked insert = nil, want the trigger to still fire")
	}

	// A row that vanishes between the INSERT and the re-read is reported by the
	// re-read, not silently answered with the id that was not stored.
	vanish := open(t)
	if _, err := vanish.Exec(`CREATE TRIGGER cov2_vanish AFTER INSERT ON servers
		BEGIN DELETE FROM servers WHERE id = NEW.id; END`); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureServer(ctx, vanish, now); err == nil {
		t.Error("EnsureServer with a vanishing row = nil, want the re-read to fail")
	} else if !strings.Contains(err.Error(), "re-read server id") {
		t.Errorf("EnsureServer vanish error = %v, want the re-read context", err)
	}
}

func countRows(db *sql.DB, table string) (int, error) {
	var n int
	err := db.QueryRow(`SELECT count(*) FROM "` + table + `"`).Scan(&n)
	return n, err
}

func TestCov2ParseTimeAcceptsFractionalSecondsAndRefusesTheRest(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    time.Time
		wantErr bool
	}{
		{in: "2026-01-02T03:04:05Z", want: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)},
		{in: "2026-01-02T03:04:05.250Z", want: time.Date(2026, 1, 2, 3, 4, 5, 250000000, time.UTC)},
		{in: "2026-01-02T04:04:05+01:00", wantErr: true},
		{in: "2026-01-02 03:04:05", wantErr: true},
		{in: "", wantErr: true},
	} {
		got, err := ParseTime(tc.in)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseTime(%q) = %v, want an error", tc.in, got)
				continue
			}
			if !strings.Contains(err.Error(), "bad time") {
				t.Errorf("ParseTime(%q) error = %v, want \"bad time\"", tc.in, err)
			}
			if got != (time.Time{}) {
				t.Errorf("ParseTime(%q) returned %v alongside an error, want the zero time", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseTime(%q): %v", tc.in, err)
			continue
		}
		if !got.Equal(tc.want) {
			t.Errorf("ParseTime(%q) = %v, want %v", tc.in, got, tc.want)
		}
		// Everything the DB writes round-trips through FormatTime byte for byte.
		if got.Format(timeLayout) != tc.in && tc.in != "2026-01-02T03:04:05.250Z" {
			t.Errorf("FormatTime(ParseTime(%q)) = %q", tc.in, FormatTime(got))
		}
	}
}

func TestCov2MapErrorCoversTheRemainingCodes(t *testing.T) {
	// Disk-full and I/O failures are retryable capacity problems, not INTERNAL.
	for _, msg := range []string{"database or disk is full", "attempt to write a readonly database: disk I/O error"} {
		err := MapError(fmt.Errorf("insert: %w", errors.New(msg)))
		var p *httpx.Problem
		if !errors.As(err, &p) {
			t.Fatalf("MapError(%q) = %v, want a mapped Problem", msg, err)
		}
		if p.Code != httpx.CodeUnavailable || !p.Retryable {
			t.Errorf("MapError(%q) = %s retryable=%v, want retryable UNAVAILABLE", msg, p.Code, p.Retryable)
		}
		if strings.Contains(p.Message, msg) {
			t.Errorf("MapError(%q) leaked the driver text to the client: %q", msg, p.Message)
		}
	}

	// mappedError.As answers only for a **httpx.Problem target; every other
	// destination is left to errors.As' own walk.
	mappedErr := MapError(errors.New("unique constraint failed: apps.app_key"))
	var p *httpx.Problem
	if !errors.As(mappedErr, &p) || p.Code != httpx.CodeConflict {
		t.Fatalf("MapError(unique) = %v, want CONFLICT", mappedErr)
	}
	me, ok := mappedErr.(*mappedError)
	if !ok {
		t.Fatalf("MapError(unique) returned %T, want *mappedError", mappedErr)
	}
	var wrong **sqlErrorTarget
	if me.As(&wrong) {
		t.Error("mappedError.As accepted a non-Problem target")
	}
	// The driver text stays reachable for logs, out of the client-visible message.
	if !strings.Contains(errors.Unwrap(me).Error(), "apps.app_key") {
		t.Errorf("Unwrap(mapped) = %v, want the driver text", errors.Unwrap(me))
	}
	// An error that already carries a Problem is returned untouched.
	already := httpx.Errorf(httpx.CodeNotFound, "gone")
	wrap := fmt.Errorf("wrapped: %w", already)
	if got := MapError(wrap); got != error(wrap) {
		t.Errorf("MapError(already-mapped) = %v, want the error unchanged", got)
	}
	// sql.ErrNoRows is a control signal, not a failure.
	if got := MapError(sql.ErrNoRows); got != error(sql.ErrNoRows) {
		t.Errorf("MapError(sql.ErrNoRows) = %v, want it unchanged", got)
	}
}

type sqlErrorTarget struct{ msg string }

func (s *sqlErrorTarget) Error() string { return s.msg }

func TestCov2MigrateFailurePaths(t *testing.T) {
	ctx := context.Background()

	// A closed pool cannot hand out the connection the migration transaction needs.
	closed, err := Open(ctx, filepath.Join(t.TempDir(), "mig-closed.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	err = Migrate(ctx, closed)
	if err == nil || !strings.Contains(err.Error(), "migration connection") {
		t.Fatalf("Migrate on a closed pool = %v, want \"migration connection\"", err)
	}

	// A database that only half exists: schema_migrations is a view over a column
	// that is NULL, so the version read fails on the scan and Migrate reports the
	// read rather than applying anything.
	viewPath := filepath.Join(t.TempDir(), "mig-view.db")
	if err := preCreate(viewPath); err != nil {
		t.Fatal(err)
	}
	viewDB, err := sql.Open("sqlite", dsn(viewPath))
	if err != nil {
		t.Fatal(err)
	}
	defer viewDB.Close()
	if _, err := viewDB.Exec(`CREATE TABLE cov2_base (v TEXT);
		CREATE VIEW schema_migrations AS SELECT v AS version, '2026-01-02T03:04:05Z' AS applied_at FROM cov2_base;
		INSERT INTO cov2_base VALUES (NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, viewDB); err == nil {
		t.Error("Migrate over a NULL-valued schema_migrations view = nil, want an error")
	}
	if _, err := appliedVersions(ctx, viewDB); err == nil {
		t.Error("appliedVersions over a NULL version = nil, want a scan error")
	}

	// A missing schema_migrations table is a read failure too, reported with the
	// store prefix rather than raw driver text.
	freshPath := filepath.Join(t.TempDir(), "mig-fresh.db")
	if err := preCreate(freshPath); err != nil {
		t.Fatal(err)
	}
	fresh, err := sql.Open("sqlite", dsn(freshPath))
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if _, err := appliedVersions(ctx, fresh); err == nil ||
		!strings.Contains(err.Error(), "read schema_migrations") {
		t.Errorf("appliedVersions with no table = %v, want \"read schema_migrations\"", err)
	}

	// An already-populated schema collides with 001_init: Migrate must report the
	// apply step and leave the recorded versions alone.
	collidePath := filepath.Join(t.TempDir(), "mig-collide.db")
	if err := preCreate(collidePath); err != nil {
		t.Fatal(err)
	}
	collide, err := sql.Open("sqlite", dsn(collidePath))
	if err != nil {
		t.Fatal(err)
	}
	defer collide.Close()
	if _, err := collide.Exec(`CREATE TABLE servers (id TEXT PRIMARY KEY, protocol_version INTEGER NOT NULL,
		created_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, collide); err == nil ||
		!strings.Contains(err.Error(), "apply migration 001_init") {
		t.Errorf("Migrate over a colliding schema = %v, want \"apply migration 001_init\"", err)
	}
	// Open reports the same failure through the migration path (S-02 startup).
	if _, err := Open(ctx, collidePath); err == nil ||
		!strings.Contains(err.Error(), "apply migration 001_init") {
		t.Errorf("Open over a colliding schema = %v, want the migration failure", err)
	}

	// The bookkeeping insert is the last thing that can fail: the schema is applied
	// but nothing is recorded, so the transaction rolls everything back.
	recPath := filepath.Join(t.TempDir(), "mig-record.db")
	if err := preCreate(recPath); err != nil {
		t.Fatal(err)
	}
	rec, err := sql.Open("sqlite", dsn(recPath))
	if err != nil {
		t.Fatal(err)
	}
	defer rec.Close()
	if _, err := rec.Exec(`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL);
		CREATE TRIGGER cov2_no_record BEFORE INSERT ON schema_migrations
			BEGIN SELECT RAISE(ABORT, 'cov2: record blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, rec); err == nil ||
		!strings.Contains(err.Error(), "record migration") {
		t.Errorf("Migrate with blocked bookkeeping = %v, want \"record migration\"", err)
	}
	var n int
	if err := rec.QueryRow(`SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("schema_migrations rows after the blocked run = %d, want 0", n)
	}
	if _, err := rec.Exec(`DROP TRIGGER cov2_no_record`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, rec); err != nil {
		t.Fatalf("Migrate after clearing the trigger: %v", err)
	}

	// Downgrade protection is ErrUnknownMigration and maps to INCOMPATIBLE.
	unknownPath := filepath.Join(t.TempDir(), "mig-unknown.db")
	unknown, err := Open(ctx, unknownPath)
	if err != nil {
		t.Fatal(err)
	}
	defer unknown.Close()
	if _, err := unknown.Exec(`INSERT INTO schema_migrations (version, applied_at)
		VALUES ('999_from_the_future','2026-01-02T03:04:05Z')`); err != nil {
		t.Fatal(err)
	}
	err = Migrate(ctx, unknown)
	if !errors.Is(err, ErrUnknownMigration) {
		t.Fatalf("Migrate with an unknown version = %v, want ErrUnknownMigration", err)
	}
	// The refusal itself is plain (it is a startup condition, not a request error);
	// mapping it is what every return path that does run through MapError does.
	var p *httpx.Problem
	if mapped := MapError(err); !errors.As(mapped, &p) || p.Code != httpx.CodeIncompatible {
		t.Errorf("MapError(unknown-migration) = %v, want an INCOMPATIBLE Problem", mapped)
	}
	if _, err := Open(ctx, unknownPath); err == nil || !errors.Is(err, ErrUnknownMigration) {
		t.Errorf("Open on a newer database = %v, want ErrUnknownMigration", err)
	}
}
