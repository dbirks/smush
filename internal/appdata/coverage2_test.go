package appdata

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// openRawForProbe writes a syntactically valid SQLite file at path whose `kv` name is taken by a
// view, the shape the app-data schema cannot be applied over.
func openRawForProbe(t *testing.T, path string) error {
	t.Helper()
	raw, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return err
	}
	defer raw.Close()
	_, err = raw.Exec(`CREATE VIEW kv AS SELECT 1 AS key, 2 AS value, 3 AS updated_at`)
	return err
}

// cov2Code is manager(t)'s companion: the problem code of err, "" when err is not a problem.
func cov2Code(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

// cov2AppDir returns a fresh app id together with the namespace directory Manager.Open would use.
func cov2AppDir(t *testing.T, m *Manager) (string, string) {
	t.Helper()
	id := mustUUID(t)
	dir := filepath.Join(m.Root(), id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return id, dir
}

func TestNewManagerRejectsUnusableDataDir(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(blocker, "data"), blocker} {
		m, err := NewManager(dir, nil)
		if err == nil {
			t.Fatalf("NewManager(%q) succeeded", dir)
		}
		if m != nil {
			t.Fatalf("NewManager(%q) returned a manager alongside the error", dir)
		}
		if !strings.Contains(err.Error(), "appdata: mkdir") {
			t.Fatalf("NewManager(%q) = %v, want the mkdir diagnosis", dir, err)
		}
	}
	// Whitespace is not a data dir, and a nil clock is allowed (wall time).
	if _, err := NewManager("\t ", nil); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("NewManager(whitespace) = %v, want INVALID_ARGUMENT", err)
	}
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Closing twice is a no-op, not an error.
	if err := m.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestPathRejectsForeignIdsAndCollisions(t *testing.T) {
	m := manager(t)
	if _, err := m.Path("not-a-uuid"); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("Path(non-UUID) = %v, want INVALID_ARGUMENT", err)
	}
	// The rejected id is echoed for the operator, bounded so a hostile caller cannot flood the log.
	long := strings.Repeat("x", 200)
	_, err := m.Path(long)
	if err == nil {
		t.Fatal("Path accepted a 200-character id")
	}
	if strings.Contains(err.Error(), strings.Repeat("x", 118)) || !strings.Contains(err.Error(), "...") {
		t.Fatalf("Path echoed an unbounded id: %v", err)
	}
	// Control characters are stripped from the echo rather than printed raw.
	if _, err := m.Path("bad\nid"); err == nil || strings.Contains(err.Error(), "\n") {
		t.Fatalf("Path leaked a newline into the error: %v", err)
	}

	// A regular file sitting where an app namespace belongs is a hard error: the manager never
	// reaches through it to create data.db.
	id := mustUUID(t)
	if err := os.WriteFile(filepath.Join(m.Root(), id), []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Path(id); err == nil || !strings.Contains(err.Error(), "mkdir app namespace") {
		t.Fatalf("Path over an occupied namespace = %v, want the mkdir diagnosis", err)
	}
	if _, err := m.Open(id); err == nil || !strings.Contains(err.Error(), "mkdir app namespace") {
		t.Fatalf("Open over an occupied namespace = %v, want the mkdir diagnosis", err)
	}
}

func TestOpenRaisesATooSmallQuotaToTheFloor(t *testing.T) {
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx := context.Background()
	for _, q := range []int64{1, 0, -1} {
		m.MaxFileBytes = q
		db, err := m.Open(mustUUID(t))
		if err != nil {
			t.Fatalf("Open with quota %d: %v", q, err)
		}
		if db.quota != MinFileBytes {
			t.Fatalf("quota %d opened as %d, want the %d byte floor", q, db.quota, MinFileBytes)
		}
		// The floor is large enough for the schema plus a value.
		if err := db.Set(ctx, "floor/ok", json.RawMessage(`{"works":true}`)); err != nil {
			t.Fatalf("write at the quota floor: %v", err)
		}
	}
	// The default quota is the documented one.
	m.MaxFileBytes = MaxFileBytes
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if db.quota != MaxFileBytes {
		t.Fatalf("quota = %d, want %d", db.quota, MaxFileBytes)
	}
}

// TestOpenReportsUnderlyingDatabaseFailures pins that every way an app database file can be unusable
// comes back as an error naming the stage, and that no half-open handle is cached.
func TestOpenReportsUnderlyingDatabaseFailures(t *testing.T) {
	m := manager(t)
	ctx := context.Background()

	t.Run("not a database file", func(t *testing.T) {
		id, dir := cov2AppDir(t, m)
		if err := os.WriteFile(filepath.Join(dir, "data.db"), []byte("this is not sqlite"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := m.Open(id)
		if err == nil || !strings.Contains(err.Error(), "connect") {
			t.Fatalf("Open on a garbage file = %v, want the connect diagnosis", err)
		}
	})

	t.Run("data.db is a directory", func(t *testing.T) {
		id, dir := cov2AppDir(t, m)
		if err := os.MkdirAll(filepath.Join(dir, "data.db"), 0o700); err != nil {
			t.Fatal(err)
		}
		_, err := m.Open(id)
		if err == nil || !strings.Contains(err.Error(), "appdata: create") {
			t.Fatalf("Open where data.db is a directory = %v, want the create diagnosis", err)
		}
	})

	t.Run("schema cannot be applied", func(t *testing.T) {
		id, dir := cov2AppDir(t, m)
		path := filepath.Join(dir, "data.db")
		// A valid SQLite file whose kv name is taken by a view: the index in the app-data schema
		// cannot be built, so open must fail instead of half-migrating the namespace.
		if err := openRawForProbe(t, path); err != nil {
			t.Fatalf("seed an incompatible schema: %v", err)
		}
		_, err := m.Open(id)
		if err == nil || !strings.Contains(err.Error(), "appdata: schema") {
			t.Fatalf("Open over an incompatible schema = %v, want the schema diagnosis", err)
		}
	})

	t.Run("failed opens leave nothing cached", func(t *testing.T) {
		id := mustUUID(t)
		if _, err := m.Open("not-an-id"); err == nil {
			t.Fatal("Open accepted a non-UUID")
		}
		db, err := m.Open(id)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		if err := db.Set(ctx, "cached", json.RawMessage(`1`)); err != nil {
			t.Fatal(err)
		}
		if again, err := m.Open(id); err != nil || again != db {
			t.Fatalf("Open after failures = (%v, %v), want the cached handle", again == db, err)
		}
	})
}

func TestOpenFileRejectsUnusablePaths(t *testing.T) {
	ctx := context.Background()
	if _, err := OpenFile(ctx, "   "); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("OpenFile(blank) = %v, want INVALID_ARGUMENT", err)
	}
	dir := t.TempDir()
	if _, err := OpenFile(ctx, filepath.Join(dir, "missing.db")); cov2Code(err) != httpx.CodeNotFound {
		t.Fatalf("OpenFile(missing) = %v, want NOT_FOUND", err)
	}

	// An unreadable parent directory is not a missing file: the failure must be reported as the
	// I/O problem it is.
	sec := filepath.Join(dir, "sec")
	if err := os.Mkdir(sec, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sec, 0o700) })
	if err := os.Chmod(sec, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(ctx, filepath.Join(sec, "x.db")); err == nil ||
		!strings.Contains(err.Error(), "appdata: stat") {
		t.Fatalf("OpenFile under an unreadable directory = %v, want the stat diagnosis", err)
	}
	_ = os.Chmod(sec, 0o700)

	// A file that is not a database, and a directory, both fail at the connect stage.
	garbage := filepath.Join(dir, "garbage.db")
	if err := os.WriteFile(garbage, []byte("definitely not sqlite"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(ctx, garbage); err == nil || !strings.Contains(err.Error(), "appdata: connect") {
		t.Fatalf("OpenFile on a garbage file = %v, want the connect diagnosis", err)
	}
	if _, err := OpenFile(ctx, dir); err == nil || !strings.Contains(err.Error(), "appdata: connect") {
		t.Fatalf("OpenFile on a directory = %v, want the connect diagnosis", err)
	}
}

// TestOddDatabaseNamesStillWork covers the DSN escaping: punctuation that is meaningful inside a
// connection string must survive percent-encoding in both directions.
func TestOddDatabaseNamesStillWork(t *testing.T) {
	if got := escapePath("a ?#&%b"); got != "a%20%3F%23%26%25b" {
		t.Fatalf("escapePath = %q", got)
	}
	if got := escapePath("plain/path.db"); got != "plain/path.db" {
		t.Fatalf("escapePath touched a plain path: %q", got)
	}
	if !strings.HasPrefix(dsn("/tmp/x y.db"), "file:/tmp/x%20y.db?_pragma=journal_mode(WAL)") {
		t.Fatalf("dsn = %s", dsn("/tmp/x y.db"))
	}

	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "odd/name", json.RawMessage(`{"escaped":true}`)); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "snap shot#1&2%3?.db")
	if err := db.VacuumInto(ctx, dest); err != nil {
		t.Fatalf("VACUUM INTO an odd destination: %v", err)
	}
	ro, err := OpenFile(ctx, dest)
	if err != nil {
		t.Fatalf("OpenFile on an odd path: %v", err)
	}
	defer ro.Close()
	all, err := ro.All(ctx)
	if err != nil || len(all) != 1 || all[0].Key != "odd/name" {
		t.Fatalf("read-back through the escaped DSN = %v / %v", all, err)
	}
}

// TestPreCreateReportsUncreatableParents drives the file-preparation step directly, including the
// parent-directory failure that Manager.Path already screens for.
func TestPreCreateReportsUncreatableParents(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := open(filepath.Join(blocker, "sub", "data.db"), "app", MinFileBytes, time.Now); err == nil ||
		!strings.Contains(err.Error(), "appdata: mkdir") {
		t.Fatalf("open under an uncreatable parent = %v, want the mkdir diagnosis", err)
	}
	// A directory sitting on the database path is a creation failure, not a database to open.
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "data.db"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := open(filepath.Join(dir, "data.db"), "app", MinFileBytes, time.Now); err == nil ||
		!strings.Contains(err.Error(), "appdata: create") {
		t.Fatalf("open where data.db is a directory = %v, want the create diagnosis", err)
	}
	db, err := open(filepath.Join(dir, "other.db"), "app", 0, time.Now)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if db.quota != 0 {
		t.Fatalf("quota = %d, want the caller's 0 (quota disabled)", db.quota)
	}
	if err := db.Set(context.Background(), "k", json.RawMessage(`1`)); err != nil {
		t.Fatalf("write with the quota disabled: %v", err)
	}
	var at string
	if err := db.queryRow(context.Background(), `SELECT updated_at FROM kv WHERE key='k'`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, at); err != nil {
		t.Fatalf("updated_at %q was not stamped from wall time: %v", at, err)
	}
	// A quota of 0 disables the size check entirely.
	if err := db.checkQuota(context.Background()); err != nil {
		t.Fatalf("checkQuota with the quota disabled: %v", err)
	}
}

// TestBeginRefusesWorkOnAClosedHandle covers the transaction seam every write path shares.
func TestBeginRefusesWorkOnAClosedHandle(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.begin(ctx)
	if err != nil {
		t.Fatalf("begin on an open handle: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO kv (key, value, updated_at) VALUES ('in-tx','1','x')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n, err := db.Count(ctx); err != nil || n != 0 {
		t.Fatalf("rolled back write landed: %d / %v", n, err)
	}

	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.begin(ctx); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("begin on a closed handle = %v, want UNAVAILABLE", err)
	}
	if err := db.checkOpen(); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("checkOpen on a closed handle = %v, want UNAVAILABLE", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("closing an already-closed handle: %v", err)
	}
}
