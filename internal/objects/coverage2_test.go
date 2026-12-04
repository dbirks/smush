package objects

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// cov2Store builds a store over a fresh control DB with a caller-supplied clock, so tests can
// interleave filesystem or database mischief with the exact moment Put stamps a claim.
func cov2Store(t *testing.T, now func() time.Time) (*Store, *sql.DB) {
	t.Helper()
	db := testutil.DB(t)
	s, err := New(filepath.Join(t.TempDir(), "objects"), db, now)
	if err != nil {
		t.Fatal(err)
	}
	return s, db
}

// cov2Unprotect restores a directory to a usable mode before t.TempDir cleans it up.
func cov2Unprotect(t *testing.T, dirs ...string) {
	t.Helper()
	t.Cleanup(func() {
		for _, d := range dirs {
			_ = os.Chmod(d, 0o700)
		}
	})
}

func cov2Chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	cov2Unprotect(t, path)
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// cov2HookClock runs hook before every reading of the clock. Put stamps its claim through the
// store clock, so the hook fires after the temp file is fsynced and before publish runs: the
// seam tests need to simulate a file that disappears mid-publish.
type cov2HookClock struct {
	clk  *testutil.Clock
	hook func()
}

func (c *cov2HookClock) Now() time.Time {
	if c.hook != nil {
		c.hook()
	}
	return c.clk.Now()
}

// cov2OpenDB opens the control DB at path with an explicit busy timeout, so the begin-retry
// loop can be driven inside a test without waiting on the production 5s timeout.
func cov2OpenDB(t *testing.T, path string, busyMS int) *sql.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:%s?_pragma=foreign_keys(1)&_pragma=busy_timeout(%d)&_pragma=journal_mode(WAL)",
		path, busyMS)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, self, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(self), "..", "store", "migrations")
	files, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no migrations found in %s", dir)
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

func TestNewRejectsUncreatableDir(t *testing.T) {
	db := testutil.DB(t)
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A path component that is a regular file makes the store directory uncreatable, and New
	// must report it instead of returning a half-prepared store.
	for _, d := range []string{filepath.Join(blocker, "objects"), blocker} {
		s, err := New(d, db, nil)
		if err == nil {
			t.Fatalf("New(%q) succeeded", d)
		}
		if s != nil {
			t.Fatalf("New(%q) returned a store alongside the error", d)
		}
		if !strings.Contains(err.Error(), "objects: mkdir") {
			t.Fatalf("New(%q) = %v, want the mkdir diagnosis", d, err)
		}
	}
	// Whitespace-only dirs are rejected as invalid arguments, not created relative to cwd.
	if _, err := New("   ", db, nil); errCodeOf(err) != httpx.CodeInvalidArgument {
		t.Fatalf("New(whitespace) = %v, want INVALID_ARGUMENT", err)
	}
}

func errCodeOf(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

func TestPutNilReaderAndDefaultMax(t *testing.T) {
	ctx := context.Background()
	s, _ := cov2Store(t, nil)

	if _, _, err := s.Put(ctx, nil, "text/plain"); errCodeOf(err) != httpx.CodeInvalidArgument {
		t.Fatalf("Put(nil) = %v, want INVALID_ARGUMENT", err)
	}
	// A non-positive limit resets to the default rather than disabling Put.
	s.MaxObjectBytes = 0
	body := bytes.Repeat([]byte("z"), 1<<20)
	hash, size, err := s.Put(ctx, bytes.NewReader(body), "")
	if err != nil || size != int64(len(body)) {
		t.Fatalf("Put with MaxObjectBytes=0 = (%d, %v)", size, err)
	}
	if hash != Hash(body) {
		t.Fatalf("hash = %s want %s", hash, Hash(body))
	}
	var media string
	if err := s.db.QueryRow(`SELECT media_type FROM objects WHERE hash = ?`, hash).Scan(&media); err != nil {
		t.Fatal(err)
	}
	if media != "application/octet-stream" {
		t.Fatalf("media_type = %q, want the default", media)
	}
	s.MaxObjectBytes = -1
	if _, err := s.PutBytes(ctx, []byte("negative limit"), "text/plain"); err != nil {
		t.Fatalf("Put with a negative limit: %v", err)
	}
}

// cov2ErrReader yields one chunk and then fails, standing in for a truncated upload stream. When
// onCancel is set it is invoked after that first chunk, so the next loop iteration observes the
// cancellation at the top of the loop rather than in the driver.
type cov2ErrReader struct {
	body     []byte
	err      error
	seen     bool
	onCancel func()
}

func (r *cov2ErrReader) Read(p []byte) (int, error) {
	if r.seen {
		return 0, r.err
	}
	r.seen = true
	n := copy(p, r.body)
	if r.onCancel != nil {
		r.onCancel()
		r.onCancel = nil
	}
	return n, nil
}

func TestPutCancelAndStreamErrors(t *testing.T) {
	// A stream that fails mid-upload: the error is reported, nothing is claimed and the temp
	// file is cleaned up.
	ctx := context.Background()
	s, db := cov2Store(t, nil)
	want := &cov2ErrReader{body: []byte("partial"), err: errors.New("cov2 network went away")}
	if _, _, err := s.Put(ctx, want, "text/plain"); err == nil || !strings.Contains(err.Error(), "cov2 network went away") {
		t.Fatalf("Put over a failing stream = %v, want the reader's error", err)
	}
	if n := cov2RowCount(t, db); n != 0 {
		t.Fatalf("rows after a failed Put = %d, want 0", n)
	}
	cov2NoTmp(t, s)

	// Cancellation is observed at the top of every read iteration: the caller's context error
	// comes back unwrapped, with no row and no temp file.
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hang := &cov2ErrReader{body: []byte("chunk"), err: io.EOF, onCancel: cancel}
	_, _, err2 := s.Put(cctx, hang, "text/plain")
	if !errors.Is(err2, context.Canceled) {
		t.Fatalf("cancelled Put = %v, want context.Canceled", err2)
	}
	if strings.Contains(err2.Error(), "insert row") {
		t.Fatalf("the cancelled Put reached the database: %v", err2)
	}
	if n := cov2RowCount(t, db); n != 0 {
		t.Fatalf("rows after a cancelled Put = %d, want 0", n)
	}
	cov2NoTmp(t, s)
}

func cov2RowCount(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func cov2NoTmp(t *testing.T, s *Store) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(s.Dir(), DirTmp))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

func TestPutTempFileAndBucketFailures(t *testing.T) {
	ctx := context.Background()
	s, db := cov2Store(t, nil)

	// tmp/ unreadable: CreateTemp fails before anything else happens.
	cov2Chmod(t, filepath.Join(s.Dir(), DirTmp), 0o000)
	if _, _, err := s.Put(ctx, bytes.NewReader([]byte("x")), "text/plain"); err == nil ||
		!strings.Contains(err.Error(), "objects: temp file") {
		t.Fatalf("Put with an unreadable tmp dir = %v, want the temp-file diagnosis", err)
	}
	cov2Unprotect(t, filepath.Join(s.Dir(), DirTmp))
	_ = os.Chmod(filepath.Join(s.Dir(), DirTmp), 0o700)
	if n := cov2RowCount(t, db); n != 0 {
		t.Fatalf("rows = %d, want 0", n)
	}

	// The bucket path is occupied by a regular file, so the bucket cannot be created.
	body := []byte("bucket collision")
	bucket := filepath.Dir(s.Path(Hash(body)))
	if err := os.WriteFile(bucket, []byte("occupied"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Put(ctx, bytes.NewReader(body), "text/plain"); err == nil ||
		!strings.Contains(err.Error(), "objects: mkdir bucket") {
		t.Fatalf("Put over a non-directory bucket = %v, want the mkdir-bucket diagnosis", err)
	}
	if n := cov2RowCount(t, db); n != 0 {
		t.Fatalf("rows after an unpublishable Put = %d, want 0", n)
	}
	cov2NoTmp(t, s)
}

func TestClaimMapsDatabaseFailures(t *testing.T) {
	ctx := context.Background()
	s, db := cov2Store(t, nil)

	// INSERT blocked: Put reports the claim failure and leaves nothing behind.
	if _, err := db.Exec(`CREATE TRIGGER cov2_blk_ins BEFORE INSERT ON objects
		BEGIN SELECT RAISE(ABORT, 'cov2 insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Put(ctx, bytes.NewReader([]byte("first")), "text/plain"); err == nil ||
		!strings.Contains(err.Error(), "objects: insert row") {
		t.Fatalf("Put with a blocked insert = %v, want the insert diagnosis", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov2_blk_ins`); err != nil {
		t.Fatal(err)
	}

	body := []byte("refresh me")
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	createdBefore := cov2RowString(t, db, hash, "created_at")

	// UPDATE blocked: refreshing the grace window of an existing object fails the same way.
	if _, err := db.Exec(`CREATE TRIGGER cov2_blk_upd BEFORE UPDATE ON objects
		BEGIN SELECT RAISE(ABORT, 'cov2 update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Put(ctx, bytes.NewReader(body), "text/plain"); err == nil ||
		!strings.Contains(err.Error(), "objects: refresh row") {
		t.Fatalf("re-Put with a blocked update = %v, want the refresh diagnosis", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov2_blk_upd`); err != nil {
		t.Fatal(err)
	}
	if got := cov2RowString(t, db, hash, "created_at"); got != createdBefore {
		t.Fatalf("a failed refresh moved created_at from %q to %q", createdBefore, got)
	}

	// A row that keeps vanishing between the INSERT and the UPDATE (simulated by a trigger that
	// silently ignores every UPDATE: the INSERT conflicts, the UPDATE matches nothing): claim
	// retries a bounded number of times and then gives up rather than publishing blind.
	if _, err := db.Exec(`CREATE TRIGGER cov2_ign_upd BEFORE UPDATE ON objects
		BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Put(ctx, bytes.NewReader(body), "text/plain"); err == nil ||
		!strings.Contains(err.Error(), "lost it to GC repeatedly") {
		t.Fatalf("Put against a vanishing row = %v, want the exhausted-claim error", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov2_ign_upd`); err != nil {
		t.Fatal(err)
	}
	if got := cov2RowString(t, db, hash, "created_at"); got != createdBefore {
		t.Fatalf("an exhausted claim rewrote the row (%q -> %q)", createdBefore, got)
	}
	cov2NoTmp(t, s)
}

func cov2RowString(t *testing.T, db *sql.DB, hash, column string) string {
	t.Helper()
	var v string
	if err := db.QueryRow(`SELECT created_at FROM objects WHERE hash = ?`, hash).Scan(&v); err != nil {
		t.Fatalf("read %s for %s: %v", column, hash, err)
	}
	if v == "" {
		t.Fatalf("read %s for %s: empty", column, hash)
	}
	return v
}

// TestPutPublishFailureDropsFreshClaim pins the rollback half of M1-R-007: when the rename fails
// after claim inserted the row, Put must remove the row it just inserted again, so GC never sees
// a row whose content was never published.
func TestPutPublishFailureDropsFreshClaim(t *testing.T) {
	ctx := context.Background()
	clk := testutil.NewClock()
	hc := &cov2HookClock{clk: clk}
	s, db := cov2Store(t, hc.Now)

	// The first clock reading happens inside claim; make it also throw away the temp file, the
	// state a GC pass or a crashed writer leaves behind.
	hc.hook = func() {
		if hc.hook == nil {
			return
		}
		matches, err := filepath.Glob(filepath.Join(s.Dir(), DirTmp, "put-*"))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range matches {
			if err := os.Remove(m); err != nil {
				t.Fatal(err)
			}
		}
		hc.hook = nil
	}

	body := []byte("collected while publishing")
	_, _, err := s.Put(ctx, bytes.NewReader(body), "text/plain")
	if code := errCodeOf(err); code != httpx.CodeUnavailable {
		t.Fatalf("Put whose temp file vanished = %v, want an UNAVAILABLE problem", err)
	}
	if !strings.Contains(err.Error(), "retry") {
		t.Fatalf("error = %v, want it to tell the caller to retry", err)
	}
	// The claim was rolled back, so the objects table mirrors the disk again.
	if n := cov2RowCount(t, db); n != 0 {
		t.Fatalf("rows = %d, want 0 (the fresh claim was dropped)", n)
	}
	// A later Put of the same content succeeds and publishes.
	hc.hook = nil
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil || hash != Hash(body) {
		t.Fatalf("retry after the failed publish = (%s, %v)", hash, err)
	}
	if err := s.Verify(ctx, hash); err != nil {
		t.Fatalf("verify after retry: %v", err)
	}
}

// TestPutPublishFilesystemFailures drives publish's two hard failure shapes: the final path is not
// inspectable, and the rename itself is refused. Both must fail the Put and drop the fresh claim.
func TestPutPublishFilesystemFailures(t *testing.T) {
	ctx := context.Background()
	s, db := cov2Store(t, nil)

	body := []byte("unreadable bucket")
	bucket := filepath.Dir(s.Path(Hash(body)))
	if err := os.MkdirAll(bucket, 0o700); err != nil {
		t.Fatal(err)
	}
	cov2Chmod(t, bucket, 0o000)
	_, _, err := s.Put(ctx, bytes.NewReader(body), "text/plain")
	if err == nil || !strings.Contains(err.Error(), "objects: stat") {
		t.Fatalf("Put under an unreadable bucket = %v, want the stat diagnosis", err)
	}
	if n := cov2RowCount(t, db); n != 0 {
		t.Fatalf("rows = %d, want 0 (the claim of an unpublished object was dropped)", n)
	}
	_ = os.Chmod(bucket, 0o700)
	if again, err := s.PutBytes(ctx, body, "text/plain"); err != nil || again != Hash(body) {
		t.Fatalf("Put after the bucket became usable = (%s, %v)", again, err)
	}

	body2 := []byte("rename refused")
	bucket2 := filepath.Dir(s.Path(Hash(body2)))
	if err := os.MkdirAll(bucket2, 0o700); err != nil {
		t.Fatal(err)
	}
	cov2Chmod(t, bucket2, 0o500)
	_, _, err = s.Put(ctx, bytes.NewReader(body2), "text/plain")
	if err == nil || !strings.Contains(err.Error(), "objects: rename") {
		t.Fatalf("Put into a read-only bucket = %v, want the rename diagnosis", err)
	}
	if n := cov2RowCount(t, db); n != 1 {
		t.Fatalf("rows = %d, want the single object published above", n)
	}
	cov2NoTmp(t, s)
	_ = os.Chmod(bucket2, 0o700)
	if _, err := s.PutBytes(ctx, body2, "text/plain"); err != nil {
		t.Fatalf("Put after the bucket became writable: %v", err)
	}
}

func TestOpenAndVerifyPermissionFailures(t *testing.T) {
	ctx := context.Background()
	s, _ := cov2Store(t, nil)
	hash, err := s.PutBytes(ctx, []byte("hidden behind a locked bucket"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	bucket := filepath.Dir(s.Path(hash))
	cov2Chmod(t, bucket, 0o000)

	// Permission problems are not NOT_FOUND: they are neither a missing object nor a lie about
	// the store being empty, so they surface as the underlying failure.
	if _, _, err := s.Open(ctx, hash); err == nil || !strings.Contains(err.Error(), "objects: open") {
		t.Fatalf("Open under an unreadable bucket = %v, want the open diagnosis", err)
	}
	if err := s.Verify(ctx, hash); err == nil {
		t.Fatal("Verify under an unreadable bucket succeeded")
	} else if code := errCodeOf(err); code != "" {
		t.Fatalf("Verify under an unreadable bucket = %v, want a raw failure, not problem %s", err, code)
	} else if !strings.Contains(err.Error(), "objects: open") {
		t.Fatalf("Verify under an unreadable bucket = %v, want the open diagnosis", err)
	}
	_ = os.Chmod(bucket, 0o700)

	// A directory sitting on the object path is reported as missing content, not opened.
	other := Hash([]byte("directory in the way"))
	if err := os.MkdirAll(s.Path(other), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Open(ctx, other); errCodeOf(err) != httpx.CodeNotFound {
		t.Fatalf("Open of a directory = %v, want NOT_FOUND", err)
	}
}

// TestOpenReportsFileSizeWithoutRow pins that a published file is still readable when its row is
// gone: the size comes from the filesystem, so a lost row never hides content from a reader that
// already knows the hash.
func TestOpenReportsFileSizeWithoutRow(t *testing.T) {
	ctx := context.Background()
	s, db := cov2Store(t, nil)
	body := []byte("row deleted, file kept")
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM objects WHERE hash = ?`, hash); err != nil {
		t.Fatal(err)
	}
	rc, size, err := s.Open(ctx, hash)
	if err != nil {
		t.Fatalf("Open of a file whose row is gone: %v", err)
	}
	defer rc.Close()
	if size != int64(len(body)) {
		t.Fatalf("size = %d, want the file size %d", size, len(body))
	}
	b, err := io.ReadAll(rc)
	if err != nil || !bytes.Equal(b, body) {
		t.Fatalf("content = %q / %v", b, err)
	}
	if _, err := s.ReadAll(ctx, hash, 0); err != nil {
		t.Fatalf("ReadAll with no explicit limit: %v", err)
	}
}

func TestReadAllLimitEdges(t *testing.T) {
	ctx := context.Background()
	s, db := cov2Store(t, nil)
	body := bytes.Repeat([]byte("ab"), 64)
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	// max <= 0 means "use the default limit", not "read nothing".
	got, err := s.ReadAll(ctx, hash, -5)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("ReadAll(-5) = %q / %v", got, err)
	}

	// A row that understates the content must still be caught before the bytes are handed to a
	// caller that asked for a small read.
	if _, err := db.Exec(`UPDATE objects SET size = 4 WHERE hash = ?`, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadAll(ctx, hash, 16); errCodeOf(err) != httpx.CodeQuota {
		t.Fatalf("ReadAll of content larger than the limit = %v, want QUOTA", err)
	}
}

func TestRefUnrefAndRefcountFailures(t *testing.T) {
	ctx := context.Background()
	s, db := cov2Store(t, nil)
	hash, err := s.PutBytes(ctx, []byte("counted"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`CREATE TRIGGER cov2_blk_upd BEFORE UPDATE ON objects
		BEGIN SELECT RAISE(ABORT, 'cov2 update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.Ref(ctx, nil, hash); err == nil || !strings.Contains(err.Error(), "objects: ref:") {
		t.Fatalf("Ref with a blocked update = %v, want the ref diagnosis", err)
	}
	if err := s.Unref(ctx, nil, hash); err == nil || !strings.Contains(err.Error(), "objects: unref:") {
		t.Fatalf("Unref with a blocked update = %v, want the unref diagnosis", err)
	}
	// The same failure inside a caller's transaction is reported without replacing the caller's tx.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Ref(ctx, tx, hash); err == nil {
		t.Fatal("Ref in a transaction succeeded against a blocked update")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov2_blk_upd`); err != nil {
		t.Fatal(err)
	}

	// Refcount: a valid hash with no row is NOT_FOUND, an unusable table is a raw failure.
	missing := Hash([]byte("never stored"))
	if _, err := s.Refcount(ctx, missing); errCodeOf(err) != httpx.CodeNotFound {
		t.Fatalf("Refcount of a stored-hash with no row = %v, want NOT_FOUND", err)
	}
	if _, err := s.Refcount(ctx, "sha256:short"); errCodeOf(err) != httpx.CodeInvalidArgument {
		t.Fatalf("Refcount of a malformed hash = %v, want INVALID_ARGUMENT", err)
	}
	if _, err := db.Exec(`DROP TABLE objects`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Refcount(ctx, hash); err == nil || errCodeOf(err) != "" {
		t.Fatalf("Refcount without the table = %v, want a raw failure", err)
	}
}

func TestHashAndRelRejectForeignPaths(t *testing.T) {
	s, _ := cov2Store(t, nil)
	good := Hash([]byte("inverted by path"))
	if got := s.hashOfPath(s.Path(good)); got != good {
		t.Fatalf("hashOfPath(Path(h)) = %q want %q", got, good)
	}
	cases := map[string]string{
		"outside the store":         filepath.Join(filepath.Dir(s.Dir()), "sha256", "ab", good[len("sha256:"):]),
		"wrong bucket name":         filepath.Join(s.Dir(), "tmp", good[len("sha256:"):]),
		"bucket not two hex chars":  filepath.Join(s.Dir(), DirSHA256, "abc", good[len("sha256:"):]),
		"file not under a bucket":   filepath.Join(s.Dir(), DirSHA256, good[len("sha256:"):]),
		"hex does not match bucket": filepath.Join(s.Dir(), DirSHA256, "00", good[len("sha256:"):]),
		"not an object hash":        filepath.Join(s.Dir(), DirSHA256, "ab", "deadbeef"),
	}
	for name, path := range cases {
		if got := s.hashOfPath(path); got != "" {
			t.Fatalf("hashOfPath(%s=%q) = %q, want the empty string", name, path, got)
		}
	}
	// rel keeps a path it cannot express relative to the store dir intact rather than lying about
	// where the file came from.
	if got := s.rel("relative/path"); got != "relative/path" {
		t.Fatalf("rel of a relative path = %q, want it unchanged", got)
	}
	if got := s.rel(filepath.Join(s.Dir(), "tmp", "put-x")); got != "tmp/put-x" {
		t.Fatalf("rel = %q, want tmp/put-x", got)
	}
}
