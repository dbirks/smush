package appdata

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// RR33-013: every error path of ApplyIfRevision reports 0, 0 — the IMMEDIATE transaction it failed
// inside is rolled back, so no count may read as "these keys did land".

func rr33Exec(t *testing.T, db *DB, q string) {
	t.Helper()
	if _, err := db.sql.Exec(q); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

// rr33Block installs a BEFORE trigger that aborts the statement touching one key: the cheapest way
// to fail an apply mid-loop, after earlier statements already reported rows affected.
func rr33Block(t *testing.T, db *DB, event, key string) {
	t.Helper()
	col := "NEW"
	if event == "DELETE" {
		col = "OLD"
	}
	rr33Exec(t, db, `DROP TRIGGER IF EXISTS rr33_block`)
	rr33Exec(t, db, `CREATE TRIGGER rr33_block BEFORE `+event+` ON kv WHEN `+col+`.key='`+key+
		`' BEGIN SELECT RAISE(ABORT,'rr33 blocked'); END`)
	t.Cleanup(func() { rr33Exec(t, db, `DROP TRIGGER IF EXISTS rr33_block`) })
}

func TestRR33ApplyIfRevisionReportsNoCountsOnError(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "anchor", json.RawMessage(`{"kept":true}`)); err != nil {
		t.Fatal(err)
	}

	// A healthy apply still reports its real counts: the zeroing is an error-path contract only.
	rev, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	written, deleted, err := db.ApplyIfRevision(ctx,
		[]Entry{{Key: "ok", Value: json.RawMessage(`1`)}}, nil, rev)
	if err != nil || written != 1 || deleted != 0 {
		t.Fatalf("healthy apply = %d / %d / %v, want 1 / 0 / nil", written, deleted, err)
	}
	if _, ok, err := db.Get(ctx, "ok"); err != nil || !ok {
		t.Fatalf("the applied put did not land: %v %v", ok, err)
	}

	// A failing put on the second statement, after the first reported one row affected.
	rev, err = db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rr33Block(t, db, "INSERT", "boom")
	written, deleted, err = db.ApplyIfRevision(ctx,
		[]Entry{{Key: "ok2", Value: json.RawMessage(`2`)}, {Key: "boom", Value: json.RawMessage(`3`)}},
		[]string{"anchor"}, rev)
	if err == nil {
		t.Fatal("the blocked apply succeeded")
	}
	if code(t, err) != httpx.CodeUnavailable {
		t.Fatalf("blocked apply code = %s, want UNAVAILABLE", code(t, err))
	}
	if written != 0 || deleted != 0 {
		t.Fatalf("failed apply counted %d written / %d deleted, want 0 / 0", written, deleted)
	}
	if _, ok, err := db.Get(ctx, "ok2"); err != nil || ok {
		t.Fatalf("the rolled-back put survived: %v %v", ok, err)
	}
	if _, ok, err := db.Get(ctx, "anchor"); err != nil || !ok {
		t.Fatalf("the rolled-back delete took the row anyway: %v %v", ok, err)
	}
	if now, err := db.Revision(ctx); err != nil || now != rev {
		t.Fatalf("revision after the failed apply = %q / %v, want %q", now, err, rev)
	}

	// A failing delete after a successful put: the same contract.
	rr33Block(t, db, "DELETE", "anchor")
	written, deleted, err = db.ApplyIfRevision(ctx,
		[]Entry{{Key: "ok3", Value: json.RawMessage(`4`)}}, []string{"anchor"}, rev)
	if err == nil {
		t.Fatal("the blocked delete apply succeeded")
	}
	if written != 0 || deleted != 0 {
		t.Fatalf("failed apply counted %d written / %d deleted, want 0 / 0", written, deleted)
	}
	if _, ok, err := db.Get(ctx, "ok3"); err != nil || ok {
		t.Fatalf("the rolled-back put survived: %v %v", ok, err)
	}

	// The revision-guard abort also reports zeros.
	if written, deleted, err := db.ApplyIfRevision(ctx,
		[]Entry{{Key: "x", Value: json.RawMessage(`1`)}}, nil, strings.Repeat("0", len(rev))); err == nil ||
		code(t, err) != httpx.CodeConflict || written != 0 || deleted != 0 {
		t.Fatalf("stale apply = %d / %d / %v, want 0 / 0 / CONFLICT", written, deleted, err)
	}
}
