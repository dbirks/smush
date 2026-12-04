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

	// Each constraint class keeps its code and gets a generic message: the driver text names the
	// violated table and column, so it must stay out of the client message and reachable only by
	// unwrapping, where a log line can use it.
	for _, tc := range []struct {
		err  error
		code string
		msg  string
		want string // fragment the unwrapped cause must still carry
	}{
		{fkErr, httpx.CodeNotFound, "conflicting reference", "foreign key"},
		{uniqErr, httpx.CodeConflict, "record already exists", "unique"},
		{nnErr, httpx.CodeInvalidArgument, "value fails a storage constraint", "not null"},
	} {
		mapped := MapError(tc.err)
		p := wantProblem(t, mapped)
		if p.Code != tc.code || p.Message != tc.msg {
			t.Fatalf("mapped = %s %q, want %s %q (%v)", p.Code, p.Message, tc.code, tc.msg, tc.err)
		}
		lower := strings.ToLower(p.Message)
		for _, leak := range []string{
			"constraint failed", "foreign key", "unique", "not null", "sqlite", "store:",
			"servers", "signing_keys", "generations", "schema_migrations", "app_id", "key_id",
			"applied_at", "manifest_json",
		} {
			if strings.Contains(lower, leak) {
				t.Fatalf("message %q leaks driver/schema text %q", p.Message, leak)
			}
		}
		if cause := errors.Unwrap(mapped); cause == nil || !strings.Contains(strings.ToLower(cause.Error()), tc.want) {
			t.Fatalf("unwrapped cause = %v, want it to carry %q for logging", cause, tc.want)
		}
	}

	busy := wantProblem(t, MapError(errors.New("could not begin: database is locked (5)")))
	if busy.Code != httpx.CodeUnavailable || !busy.Retryable {
		t.Fatalf("busy = %+v, want retryable UNAVAILABLE", busy)
	}
	if busy.Message != "database is busy; retry" {
		t.Fatalf("busy message %q, want the generic one without driver text", busy.Message)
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
	inc := wantProblem(t, MapError(ErrUnknownMigration))
	if inc.Code != httpx.CodeIncompatible {
		t.Fatalf("unknown migration code = %s, want %s", inc.Code, httpx.CodeIncompatible)
	}
	if strings.Contains(strings.ToLower(inc.Message), "migration version") {
		t.Fatalf("unknown migration message %q repeats the driver/identifier text", inc.Message)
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
	// The client message is generic, but the driver text is still there for anyone who unwraps it.
	if strings.Contains(err.Error(), "foreign key") {
		t.Fatalf("mapped error %q carries driver text in the client message", err)
	}
	cause := errors.Unwrap(err)
	if cause == nil || !strings.Contains(strings.ToLower(cause.Error()), "foreign key") {
		t.Fatalf("unwrapped cause = %v, want the foreign key driver text", cause)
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
