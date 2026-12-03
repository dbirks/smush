package objects

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

func TestGCHonoursGraceRefcountProtectAndDryRun(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)

	free, err := s.PutBytes(ctx, []byte("free"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	held, err := s.PutBytes(ctx, []byte("held"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	guarded, err := s.PutBytes(ctx, []byte("guarded"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	touched, err := s.PutBytes(ctx, []byte("touched"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}

	// free: never referenced. held: one live reference. guarded: protected by the caller.
	if err := s.Ref(ctx, nil, held); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Hour)
	if err := s.Ref(ctx, nil, touched); err != nil { // last_ref_at inside the window
		t.Fatal(err)
	}
	if err := s.Unref(ctx, nil, touched); err != nil { // back to zero refs, but recently touched
		t.Fatal(err)
	}

	grace := time.Hour
	protect := map[string]bool{guarded: true}

	rep, err := s.GC(ctx, grace, protect, true)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.DryRun {
		t.Fatal("DryRun not reported")
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != free {
		t.Fatalf("dry-run deleted=%v want [%s]", rep.Deleted, free)
	}
	if rep.Kept != 3 {
		t.Fatalf("dry-run kept=%d want 3", rep.Kept)
	}
	for _, h := range []string{free, held, guarded, touched} {
		if _, _, err := s.Open(ctx, h); err != nil {
			t.Fatalf("dry run deleted %s: %v", h, err)
		}
	}

	rep, err = s.GC(ctx, grace, protect, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != free {
		t.Fatalf("deleted=%v want [%s]", rep.Deleted, free)
	}
	if rep.Kept != 3 {
		t.Fatalf("kept=%d want 3 (held, guarded, touched)", rep.Kept)
	}
	if _, _, err := s.Open(ctx, free); err != nil {
		wantCode(t, err, httpx.CodeNotFound)
	}
	if _, err := os.Stat(s.Path(free)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("file survived: %v", err)
	}
	var n int
	for _, h := range []string{held, guarded, touched} {
		if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, h).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s rows=%d err=%v", h, n, err)
		}
	}

	// once the grace window passes for `touched` it goes too, protected objects do not
	clk.Advance(2 * time.Hour)
	rep, err = s.GC(ctx, grace, protect, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != touched || rep.Kept != 2 {
		t.Fatalf("deleted=%v kept=%d want [touched]/2", rep.Deleted, rep.Kept)
	}
	if _, err := os.Stat(s.Path(guarded)); err != nil {
		t.Fatalf("protected object deleted: %v", err)
	}

	// releasing `held` frees it on the next pass
	if err := s.Unref(ctx, nil, held); err != nil {
		t.Fatal(err)
	}
	rep, err = s.GC(ctx, grace, protect, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != held {
		t.Fatalf("released object not collected: %v", rep.Deleted)
	}
	if err := db.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("remaining rows=%d err=%v want 1", n, err)
	}
}

func TestGCSweepsOrphansAndStaleTmp(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)

	live, err := s.PutBytes(ctx, []byte("still here"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}

	// an object file whose row never committed (crash between rename and insert)
	crash := Hash([]byte("crashed write"))
	if err := writeFile(s.Path(crash), []byte("crashed write")); err != nil {
		t.Fatal(err)
	}
	// a fresh orphan inside the grace window must survive
	fresh := Hash([]byte("fresh orphan"))
	if err := writeFile(s.Path(fresh), []byte("fresh orphan")); err != nil {
		t.Fatal(err)
	}
	// an unrelated file in the bucket is left alone
	weird := filepath.Join(s.Dir(), "sha256", "zz", "README")
	if err := writeFile(weird, []byte("?")); err != nil {
		t.Fatal(err)
	}
	old := clk.Now().UTC().Add(-3 * time.Hour)
	for _, p := range []string{s.Path(crash), weird} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	// tmp leftovers: one stale, one recent
	staleTmp := filepath.Join(s.Dir(), "tmp", "put-stale")
	freshTmp := filepath.Join(s.Dir(), "tmp", "put-fresh")
	for _, p := range []string{staleTmp, freshTmp} {
		if err := writeFile(p, []byte("partial")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(staleTmp, old, old); err != nil {
		t.Fatal(err)
	}
	// pin the "fresh" files to the test clock: filesystem mtimes are wall-clock
	for _, p := range []string{s.Path(fresh), freshTmp} {
		if err := os.Chtimes(p, clk.Now(), clk.Now()); err != nil {
			t.Fatal(err)
		}
	}

	rep, err := s.GC(ctx, time.Hour, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Path(crash)); err != nil {
		t.Fatalf("dry run removed an orphan: %v", err)
	}
	if len(rep.Orphans) != 2 || len(rep.Deleted) != 0 {
		t.Fatalf("dry-run orphans=%v deleted=%v", rep.Orphans, rep.Deleted)
	}

	rep, err = s.GC(ctx, time.Hour, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(rep.Orphans, ",")
	if !strings.Contains(joined, "sha256/") || !strings.Contains(joined, "tmp/put-stale") {
		t.Fatalf("orphans=%v", rep.Orphans)
	}
	if _, err := os.Stat(s.Path(crash)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("orphan survived: %v", err)
	}
	if _, err := os.Stat(staleTmp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale tmp survived: %v", err)
	}
	for _, p := range []string{s.Path(fresh), freshTmp, weird} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("recent/unknown file removed: %s: %v", p, err)
		}
	}
	if _, _, err := s.Open(ctx, live); err != nil {
		t.Fatalf("live object removed: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM objects`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows=%d err=%v want 1", n, err)
	}
}

func TestGCBadArgs(t *testing.T) {
	ctx := context.Background()
	s, _, clk := newStore(t)
	if _, err := s.GC(ctx, -time.Second, nil, false); err == nil {
		t.Fatal("want INVALID_ARGUMENT for negative grace")
	} else {
		wantCode(t, err, httpx.CodeInvalidArgument)
	}
	// a zero grace is legal and collects everything unreferenced and strictly older
	hash, err := s.PutBytes(ctx, []byte("drop me"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	rep, err := s.GC(ctx, 0, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != hash {
		t.Fatalf("deleted=%v want [%s]", rep.Deleted, hash)
	}
}

func TestGCReinsertsMissingRowForExistingFile(t *testing.T) {
	// A file written before its row committed (or whose row was lost) is re-adopted by
	// a subsequent Put rather than being swallowed by GC.
	ctx := context.Background()
	s, db, clk := newStore(t)
	body := []byte("adopt me")
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM objects WHERE hash = ?`, hash); err != nil {
		t.Fatal(err)
	}
	again, err := s.PutBytes(ctx, body, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	if again != hash {
		t.Fatalf("hash=%s want %s", again, hash)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, hash).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows=%d err=%v want 1", n, err)
	}
	clk.Advance(time.Second)
	rep, err := s.GC(ctx, 0, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != hash {
		t.Fatalf("re-adopted object not collected: %v", rep.Deleted)
	}
}

// TestGCRowHygiene covers rows that no longer describe a usable object: a missing
// file is still reclaimed, and a row whose hash is not an object hash is left alone
// instead of aborting the pass.
func TestGCRowHygiene(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)

	gone, err := s.PutBytes(ctx, []byte("file already lost"), "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.Path(gone)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO objects (hash, size, media_type, refcount, created_at)
		VALUES ('not-an-object-hash', 1, 'text/plain', 0, ?)`, formatTime(clk.Now())); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)

	rep, err := s.GC(ctx, time.Minute, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Deleted) != 1 || rep.Deleted[0] != gone {
		t.Fatalf("deleted=%v want [%s]", rep.Deleted, gone)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = 'not-an-object-hash'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("malformed row removed: rows=%d err=%v", n, err)
	}
}

// writeFile creates parents so a test can plant a file in an arbitrary bucket.
func writeFile(path string, body []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, body, 0o600)
}
