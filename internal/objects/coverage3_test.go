package objects

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// TestGCFailurePathsAndRowHygiene drives the pass-level failure and skip branches: a query against
// a vanished table, a row whose columns no longer parse, a row whose timestamp is junk, and the
// dry-run contract over all of it.
func TestGCFailurePathsAndRowHygiene(t *testing.T) {
	ctx := context.Background()

	t.Run("query failure", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		if _, err := db.Exec(`DROP TABLE objects`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GC(ctx, time.Hour, nil, false); err == nil ||
			!strings.Contains(err.Error(), "objects: gc query") {
			t.Fatalf("GC without the objects table = %v, want the query diagnosis", err)
		}
	})

	t.Run("cancelled context aborts the pass", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		for i := 0; i < 400; i++ {
			if _, err := db.Exec(`INSERT INTO objects (hash, size, media_type, refcount, created_at)
				VALUES (?, 1, 'text/plain', 0, ?)`, fmt.Sprintf("sha256:%064x", i), formatTime(time.Now())); err != nil {
				t.Fatal(err)
			}
		}
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.GC(cctx, time.Hour, nil, false); !errors.Is(err, context.Canceled) {
			t.Fatalf("GC with a cancelled context = %v, want context.Canceled", err)
		}
	})

	t.Run("undecodable row fails the pass closed", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		hash := Hash([]byte("damaged refcount"))
		if _, err := db.Exec(`INSERT INTO objects (hash, size, media_type, refcount, created_at)
			VALUES (?, 1, 'text/plain', 'not-a-number', ?)`, hash, formatTime(time.Now())); err != nil {
			t.Fatal(err)
		}
		if _, err := s.GC(ctx, time.Hour, nil, false); err == nil ||
			!strings.Contains(err.Error(), "objects: gc scan") {
			t.Fatalf("GC over a row with a non-numeric refcount = %v, want the scan diagnosis", err)
		}
	})

	t.Run("unparseable timestamp is treated as fresh", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		hash, err := s.PutBytes(ctx, []byte("junk stamp"), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE objects SET created_at = 'yesterday', last_ref_at = NULL WHERE hash = ?`,
			hash); err != nil {
			t.Fatal(err)
		}
		// Grace 0: with a parseable age the row would be collected; the unparseable stamp counts as
		// "just written", so the pass keeps it and retries on a later pass.
		rep, err := s.GC(ctx, 0, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Deleted) != 0 || rep.Kept != 1 {
			t.Fatalf("GC over an unparseable timestamp = %+v, want it kept", rep)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, hash).Scan(&n); err != nil || n != 1 {
			t.Fatalf("rows = %d err = %v, want the row untouched", n, err)
		}
	})

	t.Run("dry run reports without removing", func(t *testing.T) {
		s, db, clk := newStore(t)
		hash, err := s.PutBytes(ctx, []byte("dry run me"), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(2 * time.Hour)
		rep, err := s.GC(ctx, time.Hour, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Deleted) != 1 || rep.Deleted[0] != hash {
			t.Fatalf("dry-run report = %v, want [%s]", rep.Deleted, hash)
		}
		if err := s.Verify(ctx, hash); err != nil {
			t.Fatalf("dry run removed content: %v", err)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("rows = %d err = %v, want 1", n, err)
		}
	})
}

// TestDeleteObjectFailurePaths pins that every failure inside the delete transaction is reported
// and that the transaction is rolled back: nothing is half-collected.
func TestDeleteObjectFailurePaths(t *testing.T) {
	ctx := context.Background()

	t.Run("malformed hash is refused before any work", func(t *testing.T) {
		s, _ := cov2Store(t, nil)
		if _, err := s.deleteObject(ctx, staleRow{hash: "sha256:nope", created: "now"}); errCodeOf(err) != httpx.CodeInvalidArgument {
			t.Fatalf("deleteObject(malformed) = %v, want INVALID_ARGUMENT", err)
		}
	})

	t.Run("unusable connection", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		_, err := s.deleteObject(ctx, staleRow{hash: Hash([]byte("x")), created: "now"})
		if err == nil || !strings.Contains(err.Error(), "objects: gc conn") {
			t.Fatalf("deleteObject on a closed DB = %v, want the conn diagnosis", err)
		}
	})

	t.Run("row already gone", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		hash, err := s.PutBytes(ctx, []byte("already gone"), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		snap := staleRowFrom(t, ctx, db, hash)
		if _, err := db.Exec(`DELETE FROM objects WHERE hash = ?`, hash); err != nil {
			t.Fatal(err)
		}
		if gone, err := s.deleteObject(ctx, snap); err != nil || gone {
			t.Fatalf("deleteObject of a vanished row = (%v, %v), want (false, nil)", gone, err)
		}
	})

	t.Run("recheck cannot read the row", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		hash := Hash([]byte("damaged refcount"))
		if _, err := db.Exec(`INSERT INTO objects (hash, size, media_type, refcount, created_at)
			VALUES (?, 1, 'text/plain', 'not-a-number', ?)`, hash, formatTime(time.Now())); err != nil {
			t.Fatal(err)
		}
		snap := staleRow{hash: hash, age: time.Now().Add(-time.Hour), created: "whenever"}
		if _, err := s.deleteObject(ctx, snap); err == nil ||
			!strings.Contains(err.Error(), "objects: gc recheck") {
			t.Fatalf("deleteObject over an undecodable row = %v, want the recheck diagnosis", err)
		}
		// The failed pass left the row alone: the next operator still sees it.
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, hash).Scan(&n); err != nil || n != 1 {
			t.Fatalf("rows = %d err = %v, want 1", n, err)
		}
	})

	t.Run("row delete blocked by the database", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		hash, err := s.PutBytes(ctx, []byte("delete blocked"), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TRIGGER cov3_blk_del BEFORE DELETE ON objects
			BEGIN SELECT RAISE(ABORT, 'cov3 delete blocked'); END`); err != nil {
			t.Fatal(err)
		}
		snap := staleRowFrom(t, ctx, db, hash)
		if _, err := s.deleteObject(ctx, snap); err == nil ||
			!strings.Contains(err.Error(), "objects: gc delete row") {
			t.Fatalf("deleteObject with a blocked delete = %v, want the delete-row diagnosis", err)
		}
		if _, err := db.Exec(`DROP TRIGGER cov3_blk_del`); err != nil {
			t.Fatal(err)
		}
		// Rolled back: the row and its file are both still there.
		if err := s.Verify(ctx, hash); err != nil {
			t.Fatalf("object damaged by a failed collection: %v", err)
		}
	})

	t.Run("unlink fails", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		hash := Hash([]byte("directory in the way"))
		if _, err := db.Exec(`INSERT INTO objects (hash, size, media_type, refcount, created_at)
			VALUES (?, 1, 'text/plain', 0, ?)`, hash, formatTime(time.Now().Add(-time.Hour))); err != nil {
			t.Fatal(err)
		}
		// A non-empty directory on the object path cannot be unlinked, so the pass must fail
		// instead of committing the row deletion.
		if err := os.MkdirAll(s.Path(hash), 0o700); err != nil {
			t.Fatal(err)
		}
		cov2Unprotect(t, s.Path(hash))
		inner := filepath.Join(s.Path(hash), "inner")
		if err := os.WriteFile(inner, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		snap := staleRowFrom(t, ctx, db, hash)
		if _, err := s.deleteObject(ctx, snap); err == nil ||
			!strings.Contains(err.Error(), "objects: gc delete file") {
			t.Fatalf("deleteObject whose unlink failed = %v, want the delete-file diagnosis", err)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, hash).Scan(&n); err != nil || n != 1 {
			t.Fatalf("rows = %d err = %v, want the rolled-back row intact", n, err)
		}
	})

	t.Run("commit fails", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		hash, err := s.PutBytes(ctx, []byte("deferred fk"), "text/plain")
		if err != nil {
			t.Fatal(err)
		}
		// A deferred foreign key from a scratch child table makes the COMMIT inside deleteObject
		// fail after the unlink already happened: exactly the dangerous window M4-008 describes.
		if _, err := db.Exec(`CREATE TABLE cov3_child (x TEXT REFERENCES objects(hash)
			DEFERRABLE INITIALLY DEFERRED)`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO cov3_child VALUES (?)`, hash); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`UPDATE objects SET created_at = ? WHERE hash = ?`,
			formatTime(time.Now().Add(-time.Hour)), hash); err != nil {
			t.Fatal(err)
		}
		snap := staleRowFrom(t, ctx, db, hash)
		if _, err := s.deleteObject(ctx, snap); err == nil ||
			!strings.Contains(err.Error(), "objects: gc commit") {
			t.Fatalf("deleteObject whose COMMIT failed = %v, want the commit diagnosis", err)
		}
		// The rollback restored the row, the unlink did not roll back: a row without content,
		// which the next pass (or a re-Put) reconciles.
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, hash).Scan(&n); err != nil || n != 1 {
			t.Fatalf("rows = %d err = %v, want the row rolled back", n, err)
		}
		if _, err := os.Stat(s.Path(hash)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unlink was undone by the rollback: %v", err)
		}
		if _, err := db.Exec(`DELETE FROM cov3_child`); err != nil {
			t.Fatal(err)
		}
		rep, err := s.GC(ctx, time.Minute, nil, false)
		if err != nil {
			t.Fatalf("reconciling GC: %v", err)
		}
		if len(rep.Deleted) != 1 || rep.Deleted[0] != hash {
			t.Fatalf("deleted = %v, want the dangling row reclaimed", rep.Deleted)
		}
		if _, _, err := s.Open(ctx, hash); errCodeOf(err) != httpx.CodeNotFound {
			t.Fatalf("object still readable: %v", err)
		}
	})
}

// TestBeginImmediateWaitsOutContention pins the retry loop in front of the write transaction: a
// contended database is waited for and, once the wait budget is gone, reported as a begin failure
// that leaves every candidate untouched.
func TestBeginImmediateWaitsOutContention(t *testing.T) {
	ctx := context.Background()
	clk := testutil.NewClock()
	dbPath := filepath.Join(t.TempDir(), "control.db")
	db := cov2OpenDB(t, dbPath, 0) // fail fast on contention, do not block in SQLite for 5s
	s, err := New(filepath.Join(t.TempDir(), "objects"), db, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := s.PutBytes(ctx, []byte("contended"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Hour)

	holder, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(0)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatalf("failed to take the write lock: %v", err)
	}

	if _, err := s.GC(ctx, time.Hour, nil, false); err == nil ||
		!strings.Contains(err.Error(), "objects: gc begin") {
		t.Fatalf("GC against a locked database = %v, want the begin diagnosis", err)
	}
	// Nothing was collected: the row and its file are intact.
	if err := s.Verify(ctx, hash); err != nil {
		t.Fatalf("object damaged by a contended pass: %v", err)
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	rep, err := s.GC(ctx, time.Hour, nil, false)
	if err != nil {
		t.Fatalf("GC after the contention cleared: %v", err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != hash {
		t.Fatalf("deleted = %v want [%s]", rep.Deleted, hash)
	}

	// A cancelled context is observed before the retry sleeps.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	cn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer cn.Close()
	if err := beginImmediate(cctx, cn); !errors.Is(err, context.Canceled) {
		t.Fatalf("beginImmediate with a cancelled context = %v, want context.Canceled", err)
	}
}

func TestIsBusyRecognisesRetryableLockErrors(t *testing.T) {
	if isBusy(nil) {
		t.Fatal("isBusy(nil) = true")
	}
	for _, msg := range []string{"DATABASE is LOCKED", "database table is busy", "no such table: objects"} {
		if got := isBusy(errors.New(msg)); got != (msg != "no such table: objects") {
			t.Fatalf("isBusy(%q) = %v", msg, got)
		}
	}
}

// TestGCSweepFailurePaths pins that a sweep which cannot unlink reports the path it got stuck on
// rather than continuing and claiming success, and that missing or odd buckets are not errors.
func TestGCSweepFailurePaths(t *testing.T) {
	ctx := context.Background()

	t.Run("unreadable bucket aborts the walk", func(t *testing.T) {
		s, db := cov2Store(t, nil)
		if _, err := s.PutBytes(ctx, []byte("live"), "text/plain"); err != nil {
			t.Fatal(err)
		}
		bad := filepath.Join(s.Dir(), DirSHA256, "zz")
		if err := os.MkdirAll(bad, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(bad, "orphan"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		cov2Chmod(t, bad, 0o000)
		if _, err := s.GC(ctx, time.Hour, nil, false); err == nil ||
			!strings.Contains(err.Error(), "objects: gc walk") {
			t.Fatalf("GC over an unreadable bucket = %v, want the walk diagnosis", err)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil || n != 1 {
			t.Fatalf("rows = %d err = %v, want the live row intact", n, err)
		}
	})

	t.Run("orphan that cannot be unlinked", func(t *testing.T) {
		s, _ := cov2Store(t, nil)
		orphan := Hash([]byte("orphan behind a read-only bucket"))
		bucket := filepath.Dir(s.Path(orphan))
		if err := os.MkdirAll(bucket, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.Path(orphan), []byte("orphan behind a read-only bucket"), 0o600); err != nil {
			t.Fatal(err)
		}
		cov2Unprotect(t, bucket)
		old := time.Now().UTC().Add(-3 * time.Hour)
		if err := os.Chtimes(s.Path(orphan), old, old); err != nil {
			t.Fatal(err)
		}
		cov2Chmod(t, bucket, 0o500)
		if _, err := s.GC(ctx, time.Hour, nil, false); err == nil ||
			!strings.Contains(err.Error(), "objects: gc remove") {
			t.Fatalf("GC whose orphan cannot be unlinked = %v, want the remove diagnosis", err)
		}
		_ = os.Chmod(bucket, 0o700)
		rep, err := s.GC(ctx, time.Hour, nil, false)
		if err != nil {
			t.Fatalf("GC after the bucket became writable: %v", err)
		}
		if len(rep.Orphans) != 1 || rep.Orphans[0] != relPath(s, orphan) {
			t.Fatalf("orphans = %v, want [%s]", rep.Orphans, relPath(s, orphan))
		}
		if _, err := os.Stat(s.Path(orphan)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("orphan survived: %v", err)
		}
	})

	t.Run("stale tmp that cannot be unlinked", func(t *testing.T) {
		s, _ := cov2Store(t, nil)
		tmpDir := filepath.Join(s.Dir(), DirTmp)
		stale := filepath.Join(tmpDir, "put-stale")
		if err := os.WriteFile(stale, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		cov2Unprotect(t, tmpDir)
		old := time.Now().UTC().Add(-2 * TmpStaleAfter)
		if err := os.Chtimes(stale, old, old); err != nil {
			t.Fatal(err)
		}
		cov2Chmod(t, tmpDir, 0o500)
		if _, err := s.GC(ctx, time.Hour, nil, false); err == nil ||
			!strings.Contains(err.Error(), "objects: gc remove") {
			t.Fatalf("GC whose stale temp file cannot be unlinked = %v, want the remove diagnosis", err)
		}
	})

	t.Run("tmp listing failures", func(t *testing.T) {
		s, _ := cov2Store(t, nil)
		tmpDir := filepath.Join(s.Dir(), DirTmp)
		cov2Chmod(t, tmpDir, 0o000)
		if _, err := s.GC(ctx, time.Hour, nil, false); err == nil ||
			!strings.Contains(err.Error(), "objects: gc tmp read") {
			t.Fatalf("GC over an unreadable tmp dir = %v, want the tmp-read diagnosis", err)
		}
		_ = os.Chmod(tmpDir, 0o700)

		// Directories in tmp/ are not leftovers of a Put, and an absent tmp/ is not an error.
		sub := filepath.Join(tmpDir, "subdir")
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
		old := time.Now().UTC().Add(-2 * TmpStaleAfter)
		if err := os.Chtimes(sub, old, old); err != nil {
			t.Fatal(err)
		}
		rep, err := s.GC(ctx, time.Hour, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Orphans) != 0 {
			t.Fatalf("orphans = %v, want the tmp subdirectory skipped", rep.Orphans)
		}
		if err := os.RemoveAll(sub); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(tmpDir); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(s.Dir(), DirSHA256)); err != nil {
			t.Fatal(err)
		}
		rep, err = s.GC(ctx, time.Hour, nil, false)
		if err != nil {
			t.Fatalf("GC with no buckets at all: %v", err)
		}
		if len(rep.Orphans) != 0 {
			t.Fatalf("orphans = %v, want none", rep.Orphans)
		}
	})

	t.Run("non-regular bucket entries are left alone", func(t *testing.T) {
		s, _ := cov2Store(t, nil)
		bucket := filepath.Join(s.Dir(), DirSHA256, "ee")
		if err := os.MkdirAll(bucket, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(bucket, "sha256:"+"ee"+strings.Repeat("0", 62))
		if err := os.Symlink("/etc/passwd", link); err != nil {
			t.Fatal(err)
		}
		// Age is irrelevant here: a symlink is not an object Put could have published, so the
		// sweep must skip it before it ever looks at the modification time.
		rep, err := s.GC(ctx, time.Hour, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		if len(rep.Orphans) != 0 {
			t.Fatalf("orphans = %v, want the symlink skipped", rep.Orphans)
		}
		if _, err := os.Lstat(link); err != nil {
			t.Fatalf("GC removed a symlink: %v", err)
		}
	})
}

func relPath(s *Store, hash string) string {
	hexPart := strings.TrimPrefix(hash, "sha256:")
	return DirSHA256 + "/" + hexPart[:2] + "/" + hexPart
}

// TestConcurrentGCPassesShareTheTable pins that two passes over the same stale set never both
// collect an object: the loser of the race counts it as kept, and every pass finishes without
// leaving a row whose content is missing.
func TestConcurrentGCPassesShareTheTable(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)
	bodies := make([]string, 12)
	for i := range bodies {
		bodies[i] = fmt.Sprintf("contended object %d", i)
		if _, err := s.PutBytes(ctx, []byte(bodies[i]), "text/plain"); err != nil {
			t.Fatal(err)
		}
	}
	clk.Advance(2 * time.Hour)

	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := s.GC(ctx, time.Hour, nil, false); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent GC: %v", err)
	}

	// Every object is collected exactly once across all passes: no row survived without its file,
	// and none of the twelve is left published.
	if dangling := danglingRows(t, ctx, db, s); len(dangling) != 0 {
		t.Fatalf("rows without files: %v", dangling)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows = %d err = %v, want 0", n, err)
	}
	for _, b := range bodies {
		if _, err := os.Stat(s.Path(Hash([]byte(b)))); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("file for %q survived every pass: %v", b, err)
		}
	}
}

// TestGCProtectsOrphanFiles covers the protect list on the filesystem sweep: an object file with
// no row at all that the caller vouches for is left alone, while its unprotected neighbour goes.
func TestGCProtectsOrphanFiles(t *testing.T) {
	ctx := context.Background()
	s, _, clk := newStore(t)
	kept := Hash([]byte("protected orphan"))
	gone := Hash([]byte("unprotected orphan"))
	for _, h := range []string{kept, gone} {
		if err := writeFile(s.Path(h), []byte(h)); err != nil {
			t.Fatal(err)
		}
	}
	old := clk.Now().UTC().Add(-3 * time.Hour)
	for _, h := range []string{kept, gone} {
		if err := os.Chtimes(s.Path(h), old, old); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := s.GC(ctx, time.Hour, map[string]bool{kept: true}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Orphans) != 1 || rep.Orphans[0] != relPath(s, gone) {
		t.Fatalf("orphans = %v, want only [%s]", rep.Orphans, relPath(s, gone))
	}
	if _, err := os.Stat(s.Path(kept)); err != nil {
		t.Fatalf("protected orphan removed: %v", err)
	}
}

// TestPutSurvivesAFailingSweep keeps the publish invariant while GC passes fail on the buckets:
// a Put that returns success is always readable afterwards.
func TestPutSurvivesAFailingSweep(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)
	body := []byte("stress payload")
	if _, err := s.PutBytes(ctx, body, "text/plain"); err != nil {
		t.Fatal(err)
	}
	bucket := filepath.Dir(s.Path(Hash(body)))
	tmpDir := filepath.Join(s.Dir(), DirTmp)

	for round := 0; round < 3; round++ {
		clk.Advance(time.Hour)
		cov2Chmod(t, bucket, 0o500)
		if _, err := s.GC(ctx, 0, nil, false); err == nil && round == 0 {
			t.Log("round 0 sweep succeeded; contention path not exercised")
		}
		_ = os.Chmod(bucket, 0o700)
		if _, _, err := s.Put(ctx, bytes.NewReader(body), "text/plain"); err != nil {
			t.Fatalf("round %d: Put: %v", round, err)
		}
		if !bytes.Equal(content(t, s, Hash(body)), body) {
			t.Fatalf("round %d: published content is unreadable", round)
		}
	}
	_ = os.Chmod(tmpDir, 0o700)
	if dangling := danglingRows(t, ctx, db, s); len(dangling) != 0 {
		t.Fatalf("rows without files: %v", dangling)
	}
}

// TestBeginImmediateAndSyncDirReportUnderlyingFailures pins the two guards that keep a collection
// pass honest: a BEGIN that fails for a reason other than contention is returned immediately rather
// than retried into a loop, and a directory that cannot be opened for fsync fails the publish.
func TestBeginImmediateAndSyncDirReportUnderlyingFailures(t *testing.T) {
	ctx := context.Background()
	s, db := cov2Store(t, nil)

	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	// The same connection cannot open a second transaction: that is not contention, so the retry
	// loop must not swallow it or spin.
	err = beginImmediate(ctx, conn)
	if err == nil || isBusy(err) {
		t.Fatalf("nested beginImmediate = %v, want the immediate non-busy failure", err)
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}

	if err := syncDir(filepath.Join(s.Dir(), "no-such-directory")); err == nil ||
		!strings.Contains(err.Error(), "objects: open dir") {
		t.Fatalf("syncDir of a missing directory = %v, want the open-dir diagnosis", err)
	}
	if err := syncDir(filepath.Join(s.Dir(), DirSHA256)); err != nil {
		t.Fatalf("syncDir of a real directory: %v", err)
	}
}
