package appdata

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

// TestRevisionStableAndTracksChanges: the kv digest is deterministic for identical content
// (including across a VACUUM INTO copy, which is what restore compares) and changes with every
// write.
func TestRevisionStableAndTracksChanges(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	id := mustUUID(t)
	db, err := m.Open(id)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r0, err := db.Revision(ctx)
	if err != nil || r0 == "" {
		t.Fatalf("empty revision = %q / %v", r0, err)
	}
	if r1, err := db.Revision(ctx); err != nil || r1 != r0 {
		t.Fatalf("same content gives different revisions: %q vs %q / %v", r0, r1, err)
	}
	if err := db.Set(ctx, "a/1", json.RawMessage(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	r2, err := db.Revision(ctx)
	if err != nil || r2 == r0 {
		t.Fatalf("revision did not change after a write: %q -> %q / %v", r0, r2, err)
	}
	// A VACUUM INTO copy of the same content has the same revision.
	copy := filepath.Join(t.TempDir(), "copy.db")
	if err := db.VacuumInto(ctx, copy); err != nil {
		t.Fatal(err)
	}
	cdb, err := OpenFile(ctx, copy)
	if err != nil {
		t.Fatal(err)
	}
	defer cdb.Close()
	rc, err := cdb.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rc != r2 {
		t.Fatalf("VACUUM INTO copy revision %q differs from live %q", rc, r2)
	}
	if _, err := db.Delete(ctx, "a/1"); err != nil {
		t.Fatal(err)
	}
	r3, err := db.Revision(ctx)
	if err != nil || r3 == r2 || r3 != r0 {
		t.Fatalf("revision after delete = %q (live %q, empty %q)", r3, r2, r0)
	}
}

// TestApplyIfRevisionAbortsOnStaleRevision: the restore guard — an apply whose expected revision
// no longer matches the table aborts with a conflict and writes nothing; a fresh revision
// applies; an empty expected revision skips the check.
func TestApplyIfRevisionAbortsOnStaleRevision(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	id := mustUUID(t)
	db, err := m.Open(id)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := db.Set(ctx, "a", json.RawMessage(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	rev, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	written, deleted, err := db.ApplyIfRevision(ctx,
		[]Entry{{Key: "a", Value: json.RawMessage(`{"v":2}`)}}, nil, rev)
	if err != nil || written != 1 || deleted != 0 {
		t.Fatalf("apply with matching revision = %d / %d / %v", written, deleted, err)
	}

	// The table changed after the revision was taken: the next apply against the stale digest
	// aborts and writes nothing — not even its deletes.
	if _, _, err := db.ApplyIfRevision(ctx,
		[]Entry{{Key: "a", Value: json.RawMessage(`{"v":3}`)}}, []string{"a"}, rev); err == nil {
		t.Fatal("apply accepted a stale revision")
	} else if c := code(t, err); c != "CONFLICT" {
		t.Fatalf("stale revision error = %v (want CONFLICT)", err)
	}
	v, ok, err := db.Get(ctx, "a")
	if err != nil || !ok || string(v) != `{"v":2}` {
		t.Fatalf("aborted apply still wrote: %s / %v / %v", v, ok, err)
	}

	// A fresh revision applies the same change.
	rev2, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	written, _, err = db.ApplyIfRevision(ctx,
		[]Entry{{Key: "a", Value: json.RawMessage(`{"v":3}`)}}, nil, rev2)
	if err != nil || written != 1 {
		t.Fatalf("apply with fresh revision = %d / %v", written, err)
	}
	// An empty expected revision skips the guard.
	if err := db.Set(ctx, "b", json.RawMessage(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	written, _, err = db.ApplyIfRevision(ctx, []Entry{{Key: "b", Value: json.RawMessage(`{"v":2}`)}}, nil, "")
	if err != nil || written != 1 {
		t.Fatalf("apply without guard = %d / %v", written, err)
	}
}
