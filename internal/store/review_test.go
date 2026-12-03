package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// TestConcurrentOpenMigratesOnce is the M1-R-016 regression test: twelve "processes" (each with its
// own connection pool, no config.Lock) open the same fresh database at once. Every one must succeed
// and the schema must be applied exactly once.
func TestConcurrentOpenMigratesOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "smush.db")

	const openers = 12
	var wg sync.WaitGroup
	errs := make(chan error, openers)
	for i := 0; i < openers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			db, err := Open(ctx, path)
			if err != nil {
				errs <- err
				return
			}
			_ = db.Close()
			errs <- nil
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent Open: %v", err)
		}
	}

	db, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open after the race: %v", err)
	}
	defer db.Close()

	migs, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT version, count(*) FROM schema_migrations GROUP BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var v string
		var n int
		if err := rows.Scan(&v, &n); err != nil {
			t.Fatal(err)
		}
		counts[v] = n
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(counts) != len(migs) {
		t.Fatalf("recorded %d versions, want %d", len(counts), len(migs))
	}
	for _, m := range migs {
		if counts[m.Version] != 1 {
			t.Fatalf("migration %s recorded %d times, want 1", m.Version, counts[m.Version])
		}
	}
	// The schema itself is usable.
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'objects'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("objects table present=%d err=%v", n, err)
	}
}

// TestMapError covers the M1-R-016 translation table with the driver's own messages.
func TestMapError(t *testing.T) {
	db := open(t)
	ctx := context.Background()

	if _, err := db.ExecContext(ctx, `INSERT INTO servers (id, protocol_version, created_at) VALUES ('m-1', 1, ?)`,
		FormatTime(time.Now())); err != nil {
		t.Fatalf("seed server: %v", err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at)
		 VALUES ('key-fake-1', 'cHVi', 'keys/key-fake-1', 'active', ?)`, FormatTime(time.Now())); err != nil {
		t.Fatalf("seed signing key: %v", err)
	}
	_, fkErr := db.ExecContext(ctx,
		`INSERT INTO generations (id, app_id, generation, manifest_json, manifest_hash, signature,
		    key_id, bundle_object, created_by, created_at)
		 VALUES ('g-1', 'no-such-app', 1, '{}', 'sha256:x', 'sig', 'key-fake-1', 'sha256:y', 'admin', ?)`,
		FormatTime(time.Now()))
	if fkErr == nil {
		t.Fatal("want a foreign key failure")
	}
	_, uniqErr := db.ExecContext(ctx, `INSERT INTO servers (id, protocol_version, created_at) VALUES ('m-1', 1, ?)`,
		FormatTime(time.Now()))
	if uniqErr == nil {
		t.Fatal("want a unique constraint failure")
	}
	_, nnErr := db.ExecContext(ctx, `INSERT INTO schema_migrations (version, applied_at) VALUES ('009_nn', NULL)`)
	if nnErr == nil {
		t.Fatal("want a not-null constraint failure")
	}

	fkProblem := wantProblem(t, MapError(fkErr))
	if fkProblem.Code != httpx.CodeNotFound {
		t.Fatalf("foreign key code = %s, want %s (%v)", fkProblem.Code, httpx.CodeNotFound, fkErr)
	}
	if !strings.Contains(fkProblem.Message, "FOREIGN KEY") {
		t.Fatalf("foreign key message %q lost the driver detail", fkProblem.Message)
	}
	if uniq := wantProblem(t, MapError(uniqErr)); uniq.Code != httpx.CodeConflict {
		t.Fatalf("unique code = %s, want %s", uniq.Code, httpx.CodeConflict)
	}
	if nn := wantProblem(t, MapError(nnErr)); nn.Code != httpx.CodeInvalidArgument {
		t.Fatalf("not-null code = %s, want %s", nn.Code, httpx.CodeInvalidArgument)
	}

	busy := wantProblem(t, MapError(errors.New("could not begin: database is locked (5)")))
	if busy.Code != httpx.CodeUnavailable || !busy.Retryable {
		t.Fatalf("busy = %+v, want retryable UNAVAILABLE", busy)
	}

	// Unrecognised errors, including plain sql.ErrNoRows and existing Problems, pass through.
	want := []error{sql.ErrNoRows, context.Canceled, errors.New("plain failure")}
	for _, err := range want {
		if got := MapError(err); got != err {
			t.Fatalf("MapError(%v) = %v, want it unchanged", err, got)
		}
	}
	p := httpx.Errorf(httpx.CodeConflict, "already there")
	if got := MapError(p); got != error(p) {
		t.Fatalf("MapError on a Problem = %v, want it unchanged", got)
	}
	if got := MapError(nil); got != nil {
		t.Fatalf("MapError(nil) = %v", got)
	}
	if inc := wantProblem(t, MapError(ErrUnknownMigration)); inc.Code != httpx.CodeIncompatible {
		t.Fatalf("unknown migration code = %s, want %s", inc.Code, httpx.CodeIncompatible)
	}
}

// TestTxMapsForeignKey proves the mapping is applied where domain packages actually meet it: a
// transaction that fails on an unknown reference returns a Problem, not raw driver text.
func TestTxMapsForeignKey(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx,
		`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at)
		 VALUES ('key-fake-2', 'cHVi', 'keys/key-fake-2', 'active', ?)`, FormatTime(time.Now())); err != nil {
		t.Fatalf("seed signing key: %v", err)
	}

	err := Tx(ctx, db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO generations (id, app_id, generation, manifest_json, manifest_hash, signature,
			    key_id, bundle_object, created_by, created_at)
			 VALUES ('g-tx', 'no-such-app', 1, '{}', 'sha256:x', 'sig', 'key-fake-1', 'sha256:y', 'admin', ?)`,
			FormatTime(time.Now()))
		return err
	})
	p := wantProblem(t, err)
	if p.Code != httpx.CodeNotFound {
		t.Fatalf("Tx code = %s, want %s (%v)", p.Code, httpx.CodeNotFound, err)
	}
	// Callers that pattern-match the driver text (internal/jobs) must still find it.
	if !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Fatalf("mapped error %q lost the constraint text", err)
	}
}

func wantProblem(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("want an error, got nil")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *httpx.Problem, got %T %v", err, err)
	}
	return p
}
