package objects

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/testutil"
)

// crashErr is what the gc crash hooks return to simulate a process death. deleteObject
// treats it like any other failure: its defers roll back the open transaction, which
// leaves the same on-disk state as an abrupt process exit (uncommitted writes discarded
// on next open), while the already-performed file unlink is not rolled back.
var crashErr = errors.New("simulated process death")

// crashEnv opens a store whose DB file lives at a known path, so a test can close
// the handle (process death) and reopen a fresh store on the same dir + database,
// the way a restarted server would see it. The sqlite driver is registered via the
// testutil import.
func crashEnv(t *testing.T) (s *Store, dbPath, dir string, clk *testutil.Clock) {
	t.Helper()
	base := t.TempDir()
	dbPath = filepath.Join(base, "control.db")
	db := openCrashDB(t, dbPath, true)
	clk = testutil.NewClock()
	dir = filepath.Join(base, "objects")
	var err error
	s, err = New(dir, db, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	t.Cleanup(func() { gcBeforeFileDelete, gcBeforeCommit = nil, nil })
	return s, dbPath, dir, clk
}

// runCrashedGC runs one GC pass and reports whether the simulated crash fired: the hook's
// crashErr must come back as the pass's error.
func runCrashedGC(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	if _, err := s.GC(ctx, time.Hour, nil, false); !errors.Is(err, crashErr) {
		t.Fatalf("crash hook did not fire: err=%v want %v", err, crashErr)
	}
	// The "process" is dead: clear the hooks so the recovery pass runs clean.
	gcBeforeFileDelete, gcBeforeCommit = nil, nil
}

// openCrashDB opens the control DB at path with the same pragmas the server uses;
// with migrate, it applies every migration from internal/store/migrations first.
func openCrashDB(t *testing.T, path string, migrate bool) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	if !migrate {
		return db
	}
	_, self, _, _ := runtime.Caller(0)
	mdir := filepath.Join(filepath.Dir(self), "..", "store", "migrations")
	files, err := filepath.Glob(filepath.Join(mdir, "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found in %s", mdir)
	}
	sort.Strings(files)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(string(b)); err != nil {
			t.Fatalf("migration %s: %v", filepath.Base(f), err)
		}
	}
	return db
}

// assertConsistent checks the M4-008 post-recovery invariant: every row has its file.
func assertConsistent(t *testing.T, ctx context.Context, db *sql.DB, s *Store) {
	t.Helper()
	if dangling := danglingRows(t, ctx, db, s); len(dangling) != 0 {
		t.Fatalf("rows without files after recovery: %v", dangling)
	}
}

// TestGCCrashBetweenRowAndFileDelete simulates a process death after deleteObject
// has deleted the row but before it has unlinked the file (M4-008). The open
// transaction never commits, so the row and file both survive the crash; a fresh
// store plus another GC run must collect both, sweep a pre-existing orphan past
// grace, and leave no row without a file.
func TestGCCrashBetweenRowAndFileDelete(t *testing.T) {
	ctx := context.Background()
	s, dbPath, dir, clk := crashEnv(t)

	body := []byte("crash between row and file delete")
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	// Plant an orphan file (no row) older than grace: the crashed pass dies before
	// its sweep, so only the post-crash pass may collect it.
	orphan := Hash([]byte("m4-008 orphan after crash"))
	if err := writeFile(s.Path(orphan), []byte("m4-008 orphan after crash")); err != nil {
		t.Fatal(err)
	}
	old := clk.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(s.Path(orphan), old, old); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Hour)

	gcBeforeFileDelete = func() error { return crashErr }
	runCrashedGC(t, ctx, s)

	// Process death: close the handle, reopen the same dir + DB as a fresh store.
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	db2 := openCrashDB(t, dbPath, false)
	t.Cleanup(func() { _ = db2.Close() })
	s2, err := New(dir, db2, clk.Now)
	if err != nil {
		t.Fatal(err)
	}

	// The uncommitted delete rolled back: row and file are both present again (and
	// stale), the orphan is still there.
	if _, err := os.Stat(s2.Path(hash)); err != nil {
		t.Fatalf("crash left no file: %v", err)
	}
	if _, err := os.Stat(s2.Path(orphan)); err != nil {
		t.Fatalf("orphan vanished before recovery pass: %v", err)
	}
	assertConsistent(t, ctx, db2, s2)

	rep, err := s2.GC(ctx, time.Hour, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != hash {
		t.Fatalf("deleted=%v want [%s]", rep.Deleted, hash)
	}
	if _, err := os.Stat(s2.Path(hash)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("crashed object file survived recovery: %v", err)
	}
	if _, err := os.Stat(s2.Path(orphan)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan file survived recovery: %v", err)
	}
	var n int
	if err := db2.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows=%d err=%v want 0", n, err)
	}
	assertConsistent(t, ctx, db2, s2)

	// The object can be Put again and is verified byte-for-byte.
	if again, err := s2.PutBytes(ctx, body, "text/plain"); err != nil || again != hash {
		t.Fatalf("re-put = (%s, %v) want (%s, nil)", again, err, hash)
	}
	if err := s2.Verify(ctx, hash); err != nil {
		t.Fatal(err)
	}
}

// TestGCCrashBetweenFileDeleteAndCommit simulates a process death after the unlink
// but before COMMIT (M4-008). The rollback restores the row while the unlink is
// permanent, so the crash leaves exactly the dangerous state: a row without a file.
// A fresh store plus another GC run must reconcile it: the row is reclaimed, the
// orphan sweep is clean, and a re-Put republishes the object.
func TestGCCrashBetweenFileDeleteAndCommit(t *testing.T) {
	ctx := context.Background()
	s, dbPath, dir, clk := crashEnv(t)

	body := []byte("crash between file delete and commit")
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	orphan := Hash([]byte("m4-008 second orphan after crash"))
	if err := writeFile(s.Path(orphan), []byte("m4-008 second orphan after crash")); err != nil {
		t.Fatal(err)
	}
	old := clk.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(s.Path(orphan), old, old); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Hour)

	gcBeforeCommit = func() error { return crashErr }
	runCrashedGC(t, ctx, s)

	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	db2 := openCrashDB(t, dbPath, false)
	t.Cleanup(func() { _ = db2.Close() })
	s2, err := New(dir, db2, clk.Now)
	if err != nil {
		t.Fatal(err)
	}

	// The rollback restored the row but the unlink held: a row without a file.
	if dangling := danglingRows(t, ctx, db2, s2); len(dangling) != 1 || dangling[0] != hash {
		t.Fatalf("post-crash dangling rows=%v want [%s]", dangling, hash)
	}

	rep, err := s2.GC(ctx, time.Hour, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != hash {
		t.Fatalf("deleted=%v want [%s]", rep.Deleted, hash)
	}
	if _, err := os.Stat(s2.Path(orphan)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan file survived recovery: %v", err)
	}
	var n int
	if err := db2.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows=%d err=%v want 0", n, err)
	}
	assertConsistent(t, ctx, db2, s2)

	// A fresh Put republishes both row and file.
	if again, err := s2.PutBytes(ctx, body, "text/plain"); err != nil || again != hash {
		t.Fatalf("re-put = (%s, %v) want (%s, nil)", again, err, hash)
	}
	if err := s2.Verify(ctx, hash); err != nil {
		t.Fatal(err)
	}
	assertConsistent(t, ctx, db2, s2)
}
