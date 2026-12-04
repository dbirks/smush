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
)

// TestPutGCRaceIdenticalBytes is the M4-008 regression: many goroutines Put the
// identical bytes while GC passes run concurrently with grace 0. The finding was that
// GC deleted a zero-reference row and then its file, and a concurrent Put of identical
// bytes could sit on top of that window and end up with a committed row (and possibly a
// snapshot reference) whose file was already gone.
//
// The current design closes the window: Put holds the per-hash mutex across
// claim+publish, and GC's deleteObject re-checks the row, deletes it and unlinks the
// file inside one IMMEDIATE transaction under the same mutex. This test hammers that
// interleaving: after every round and at the end, no row may exist without its file,
// and every surviving file must hash-match its row.
func TestPutGCRaceIdenticalBytes(t *testing.T) {
	ctx := context.Background()
	s, db, clk := newStore(t)

	body := []byte("m4-008 identical payload")
	if _, err := s.PutBytes(ctx, body, "text/plain"); err != nil {
		t.Fatal(err)
	}

	const rounds, putWorkers, gcWorkers = 25, 8, 4
	for i := 0; i < rounds; i++ {
		// Move the clock past any grace window: whatever the previous round left is
		// stale, so grace-0 passes fight over it this round. The varying increment
		// keeps the stale row's snapshot timestamp distinct across rounds.
		clk.Advance(time.Hour + time.Duration(i%7)*time.Minute)

		var (
			wg   sync.WaitGroup
			errs = make(chan error, putWorkers+gcWorkers)
		)
		for p := 0; p < putWorkers; p++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, _, err := s.Put(ctx, bytes.NewReader(body), "text/plain"); err != nil {
					errs <- fmt.Errorf("put: %w", err)
				}
			}()
		}
		for g := 0; g < gcWorkers; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := s.GC(ctx, 0, nil, false); err != nil {
					errs <- fmt.Errorf("gc: %w", err)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("round %d: %v", i, err)
		}
		// Mid-race invariant: the crash-free design never leaves a row without a file.
		if dangling := danglingRows(t, ctx, db, s); len(dangling) != 0 {
			t.Fatalf("round %d: rows without files: %v", i, dangling)
		}
	}

	// Everything is settled: every row's file exists and hash-matches.
	for _, h := range allRows(t, ctx, db) {
		if _, err := os.Stat(s.Path(h)); err != nil {
			t.Fatalf("dangling row %s: %v", h, err)
		}
		if err := s.Verify(ctx, h); err != nil {
			t.Fatalf("row %s content does not hash-match: %v", h, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(s.Dir(), DirTmp))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("temp files left behind: %v", entries)
	}
}

// danglingRows lists every objects row whose file is missing on disk.
func danglingRows(t *testing.T, ctx context.Context, db *sql.DB, s *Store) []string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT hash FROM objects`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(s.Path(h)); err != nil {
			out = append(out, h)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// allRows lists every objects row.
func allRows(t *testing.T, ctx context.Context, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(ctx, `SELECT hash FROM objects`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
