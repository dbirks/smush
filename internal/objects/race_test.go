package objects

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// TestPutGCRaceKeepsCommittedObjects is the M1-R-007 regression test: Put and GC run
// concurrently on the same content 200 times. Every Put that returned success must leave
// an openable object with matching bytes, and the pass must leave no rows without files.
func TestPutGCRaceKeepsCommittedObjects(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)

	const rounds = 200
	type committed struct {
		hash string
		body []byte
	}
	got := make([]committed, 0, rounds)
	protect := map[string]bool{}

	for i := 0; i < rounds; i++ {
		body := []byte(fmt.Sprintf("m1-r-007 round %d payload", i))
		hash, err := s.PutBytes(ctx, body, "text/plain")
		if err != nil {
			t.Fatalf("round %d seed put: %v", i, err)
		}
		// The seed is now well past the grace window, so GC considers it stale while the
		// concurrent Put republishes exactly those bytes.
		clk.Advance(2 * time.Hour)

		var (
			wg       sync.WaitGroup
			gcErr    error
			putErr   error
			gcReport GCReport
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			// Everything committed earlier is protected (as a caller's recovery/pending
			// list would be); only this round's object is a collection candidate.
			gcReport, gcErr = s.GC(ctx, time.Hour, protect, false)
		}()
		go func() {
			defer wg.Done()
			_, _, putErr = s.Put(ctx, bytes.NewReader(body), "text/plain")
		}()
		wg.Wait()

		if gcErr != nil {
			t.Fatalf("round %d gc: %v", i, gcErr)
		}
		if putErr != nil {
			t.Fatalf("round %d put: %v", i, putErr)
		}
		if len(gcReport.Deleted) > 1 {
			t.Fatalf("round %d gc deleted %v", i, gcReport.Deleted)
		}
		protect[hash] = true
		got = append(got, committed{hash, body})
	}

	for i, c := range got {
		if !bytes.Equal(content(t, s, c.hash), c.body) {
			t.Fatalf("round %d: object %s content mismatch", i, c.hash)
		}
		if err := s.Verify(ctx, c.hash); err != nil {
			t.Fatalf("round %d: verify %s: %v", i, c.hash, err)
		}
	}

	// No dangling rows: every remaining row has content on disk.
	rows, err := db.QueryContext(ctx, `SELECT hash FROM objects`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var n int
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		n++
		if _, err := os.Stat(s.Path(h)); err != nil {
			t.Fatalf("dangling row %s: %v", h, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(filepath.Join(s.Dir(), DirTmp))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

// TestGCDeleteObjectSkipsReclaimedRow pins the M1-R-007 guard deterministically: a row that
// was re-claimed after the pass snapshot (fresh created_at) must survive deleteObject with
// its file intact.
func TestGCDeleteObjectSkipsReclaimedRow(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)

	body := []byte("reclaimed")
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	// Snapshot the row the way a GC pass would, once it is past the grace window.
	clk.Advance(2 * time.Hour)
	snap := staleRowFrom(t, ctx, db, hash)
	if clk.Now().Sub(snap.age) <= time.Hour {
		t.Fatalf("seed row is not past the grace window: age=%v", snap.age)
	}

	// A concurrent Put re-claims the row at the current clock, then deleteObject runs with
	// the stale snapshot: it must leave the row and the file alone.
	if _, err := s.PutBytes(ctx, body, "text/plain"); err != nil {
		t.Fatal(err)
	}
	if gone, err := s.deleteObject(ctx, snap); err != nil || gone {
		t.Fatalf("deleteObject on a re-claimed row = (%v, %v), want (false, nil)", gone, err)
	}
	if !bytes.Equal(content(t, s, hash), body) {
		t.Fatal("re-claimed object content is gone")
	}
	var refs int
	if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, hash).Scan(&refs); err != nil || refs != 1 {
		t.Fatalf("rows=%d err=%v want 1", refs, err)
	}

	// The same call with a fresh snapshot does collect it.
	fresh := staleRowFrom(t, ctx, db, hash)
	clk.Advance(2 * time.Hour)
	if gone, err := s.deleteObject(ctx, fresh); err != nil || !gone {
		t.Fatalf("deleteObject on a stale row = (%v, %v), want (true, nil)", gone, err)
	}
	if _, _, err := s.Open(ctx, hash); err == nil {
		t.Fatal("stale object survived deleteObject")
	} else {
		wantCode(t, err, httpx.CodeNotFound)
	}
	if err := db.QueryRow(`SELECT count(*) FROM objects WHERE hash = ?`, hash).Scan(&refs); err != nil || refs != 0 {
		t.Fatalf("rows=%d err=%v want 0", refs, err)
	}
}

// TestPutRepublishesAfterFullDelete covers the crash/GC interleaving where both the row and
// the file were removed: a Put of the same bytes must recreate both.
func TestPutRepublishesAfterFullDelete(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)

	body := []byte("deleted then restored")
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM objects WHERE hash = ?`, hash); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.Path(hash)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	if _, err := s.PutBytes(ctx, body, "text/plain"); err != nil {
		t.Fatalf("re-Put: %v", err)
	}
	if !bytes.Equal(content(t, s, hash), body) {
		t.Fatal("content mismatch after re-Put")
	}
	if err := s.Verify(ctx, hash); err != nil {
		t.Fatal(err)
	}
}

// staleRowFrom reads one row exactly as the GC pass would, for tests of deleteObject.
func staleRowFrom(t *testing.T, ctx context.Context, db *sql.DB, hash string) staleRow {
	t.Helper()
	var (
		r         staleRow
		refcount  int64
		created   string
		lastRefAt sql.NullString
	)
	err := db.QueryRowContext(ctx,
		`SELECT refcount, created_at, last_ref_at FROM objects WHERE hash = ?`, hash).
		Scan(&refcount, &created, &lastRefAt)
	if err != nil {
		t.Fatal(err)
	}
	if refcount != 0 {
		t.Fatalf("hash %s refcount=%d want 0", hash, refcount)
	}
	r.hash, r.created, r.lastRef = hash, created, lastRefAt
	if r.age, err = parseTime(created); err != nil {
		t.Fatal(err)
	}
	if lastRefAt.Valid {
		if lr, err := parseTime(lastRefAt.String); err == nil && lr.After(r.age) {
			r.age = lr
		}
	}
	return r
}

// TestPutRepublishsMissingFileUnderExistingRow is the deterministic recovery the GC race relies
// on: the row survived (or was re-inserted) while the file was unlinked, so a Put of the same
// bytes must recreate the file rather than trust the row.
func TestPutRepublishsMissingFileUnderExistingRow(t *testing.T) {
	ctx := context.Background()
	s, _, clk := newStore(t)

	body := []byte("row kept, file lost")
	hash, err := s.PutBytes(ctx, body, "text/plain")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.Path(hash)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	if _, err := s.PutBytes(ctx, body, "text/plain"); err != nil {
		t.Fatalf("Put over a row with no file: %v", err)
	}
	if !bytes.Equal(content(t, s, hash), body) {
		t.Fatal("content was not republished")
	}
	if err := s.Verify(ctx, hash); err != nil {
		t.Fatal(err)
	}
}
