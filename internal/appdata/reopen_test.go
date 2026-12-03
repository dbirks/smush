package appdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

// reopenUUID returns a fresh app id without touching the shared helpers in appdata_test.go.
func reopenUUID(t *testing.T) string {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return id.String()
}

// reopenCode extracts the problem code of err, failing the test when err is not a problem.
func reopenCode(t *testing.T, err error) string {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("error %v is not a *httpx.Problem", err)
	}
	return p.Code
}

// reopenProblemCode returns the problem code of err, or "" when err is not a problem.
func reopenProblemCode(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

// TestValuesSurviveManagerReopen closes the whole manager and reopens it on the same data dir
// (AC-09 "survive restart"): kv entries, the db.* rows written through Apply and the physical
// database file must come back unchanged, and app A must still not be able to read app B's rows.
func TestValuesSurviveManagerReopen(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	m1, err := NewManager(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	aID, bID := reopenUUID(t), reopenUUID(t)
	a, err := m1.Open(aID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := m1.Open(bID)
	if err != nil {
		t.Fatal(err)
	}

	// KV entries plus db.* collection rows (the shape the SDK db namespace writes) for two apps.
	kvA := []Entry{
		{Key: "settings", Value: json.RawMessage(`{"theme":"dark","sort":"mtime"}`)},
		{Key: "notes/1", Value: json.RawMessage(`{"body":"first note"}`)},
	}
	dbA := []Entry{
		{Key: "db/ideas/1", Value: json.RawMessage(`{"id":1,"text":"alpha"}`)},
		{Key: "db/ideas/2", Value: json.RawMessage(`{"id":2,"text":"beta"}`)},
		{Key: "db/counters/total", Value: json.RawMessage(`{"n":3}`)},
	}
	for _, e := range kvA {
		if err := a.Set(ctx, e.Key, e.Value); err != nil {
			t.Fatalf("app A set %s: %v", e.Key, err)
		}
	}
	if written, _, err := a.Apply(ctx, dbA, nil); err != nil || written != int64(len(dbA)) {
		t.Fatalf("app A Apply = %d / %v", written, err)
	}
	if err := b.Set(ctx, "settings", json.RawMessage(`{"theme":"light"}`)); err != nil {
		t.Fatalf("app B set: %v", err)
	}
	if _, _, err := b.Apply(ctx, []Entry{{Key: "db/ideas/1", Value: json.RawMessage(`{"id":1,"text":"SECRET-B"}`)}}, nil); err != nil {
		t.Fatalf("app B Apply: %v", err)
	}

	revA, err := a.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	revB, err := b.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	countA, err := a.Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if countA != int64(len(kvA)+len(dbA)) {
		t.Fatalf("app A rows before close = %d", countA)
	}
	aPath, bPath := a.Path(), b.Path()
	if aPath == bPath {
		t.Fatal("two apps share one database file")
	}
	fileBefore, err := os.Stat(aPath)
	if err != nil {
		t.Fatal(err)
	}
	if fileBefore.Mode().Perm() != 0o600 {
		t.Fatalf("app A data file mode = %v", fileBefore.Mode().Perm())
	}
	if fileBefore.Size() <= 0 {
		t.Fatal("app A data file is empty while rows exist")
	}

	// "Restart": close every handle, then build a new manager over the same data dir.
	if err := m1.Close(); err != nil {
		t.Fatalf("Manager.Close: %v", err)
	}
	if _, err := m1.Open(aID); reopenProblemCode(err) != httpx.CodeUnavailable {
		t.Fatalf("Open after Close = %v", err)
	}
	m2, err := NewManager(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()

	a2, err := m2.Open(aID)
	if err != nil {
		t.Fatalf("reopen app A: %v", err)
	}
	if a2.Path() != aPath {
		t.Fatalf("reopened path = %s, want %s", a2.Path(), aPath)
	}
	if a2 == a {
		t.Fatal("reopened handle is the closed one")
	}
	afterA, err := a2.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if afterA != revA {
		t.Fatalf("app A revision changed across reopen: %s -> %s", revA, afterA)
	}
	entries, err := a2.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range entries {
		got[e.Key] = string(e.Value)
	}
	want := map[string]string{}
	for _, e := range append(append([]Entry{}, kvA...), dbA...) {
		want[e.Key] = string(e.Value)
	}
	if len(got) != len(want) {
		t.Fatalf("app A rows after reopen = %v", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("app A %s after reopen = %q, want %q", k, got[k], v)
		}
	}
	// updated_at survives too (it is part of the revision digest, but check it explicitly).
	listed, err := a2.List(ctx, "notes/", 10)
	if err != nil || len(listed) != 1 {
		t.Fatalf("app A notes after reopen = %v / %v", listed, err)
	}
	if listed[0].UpdatedAt.IsZero() {
		t.Fatal("app A lost updated_at across reopen")
	}
	if n, err := a2.Count(ctx); err != nil || n != countA {
		t.Fatalf("app A row count after reopen = %d / %v, want %d", n, err, countA)
	}

	// The physical file (not just the reopened handle) is intact: a read-only open of the file
	// that a clean close left behind reads back the same rows.
	if err := m2.Close(); err != nil {
		t.Fatalf("Manager.Close #2: %v", err)
	}
	m3, err := NewManager(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m3.Close()
	ro, err := OpenFile(ctx, aPath)
	if err != nil {
		t.Fatalf("open the on-disk file after restart: %v", err)
	}
	defer ro.Close()
	roAll, err := ro.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(roAll)) != countA {
		t.Fatalf("on-disk file holds %d rows, want %d", len(roAll), countA)
	}
	if roRev, err := ro.Revision(ctx); err != nil || roRev != revA {
		t.Fatalf("on-disk revision = %q / %v, want %q", roRev, err, revA)
	}
	if fi, err := os.Stat(aPath); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("data file mode after restart = %v / %v", fi.Mode().Perm(), err)
	}
	if fi, err := os.Stat(filepath.Dir(aPath)); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("app namespace dir mode after restart = %v / %v", fi.Mode().Perm(), err)
	}

	// Isolation is re-established after restart: app A still cannot read app B's rows.
	a3, err := m3.Open(aID)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, err := a3.Get(ctx, "db/ideas/1"); err != nil || !ok {
		t.Fatalf("app A lost its own row: %v %v", ok, err)
	} else if string(v) != `{"id":1,"text":"alpha"}` {
		t.Fatalf("app A saw a foreign row: %s", v)
	}
	if _, ok, err := a3.Get(ctx, "settings"); err != nil || !ok {
		t.Fatalf("app A settings after restart: %v %v", ok, err)
	}
	if v, _, _ := a3.Get(ctx, "db/ideas/999"); len(v) != 0 {
		t.Fatalf("app A read a key it never wrote: %s", v)
	}
	b3, err := m3.Open(bID)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, err := b3.Get(ctx, "db/ideas/1"); err != nil || !ok || string(v) != `{"id":1,"text":"SECRET-B"}` {
		t.Fatalf("app B row after restart = %s %v %v", v, ok, err)
	}
	if rev, err := b3.Revision(ctx); err != nil || rev != revB {
		t.Fatalf("app B revision = %q / %v, want %q", rev, err, revB)
	}
	aKeys, err := a3.List(ctx, "db/", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(aKeys) != len(dbA) {
		t.Fatalf("app A db/* keys after restart = %v", keysOf(aKeys))
	}
	for _, e := range aKeys {
		if e.Key == "db/ideas/1" && string(e.Value) == `{"id":1,"text":"SECRET-B"}` {
			t.Fatal("app A read app B's row")
		}
	}
	if n, err := a3.Count(ctx); err != nil || n != countA {
		t.Fatalf("app A count after restart = %d / %v", n, err)
	}
	// B's database file is a separate file; reading it through A's handle is impossible because
	// A's handle is bound to A's path.
	if b3.Path() == a3.Path() {
		t.Fatal("handles share one path")
	}
	if _, err := os.Stat(bPath); err != nil {
		t.Fatalf("app B data file missing: %v", err)
	}
	// And writes after the restart still land for the next restart.
	if err := a3.Set(ctx, "after/restart", json.RawMessage(fmt.Sprintf(`{"ok":%d}`, countA))); err != nil {
		t.Fatalf("write after restart: %v", err)
	}
	if err := m3.Close(); err != nil {
		t.Fatal(err)
	}
	m4, err := NewManager(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m4.Close()
	a4, err := m4.Open(aID)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok, err := a4.Get(ctx, "after/restart"); err != nil || !ok || string(v) != fmt.Sprintf(`{"ok":%d}`, countA) {
		t.Fatalf("post-restart write did not survive a second restart: %s %v %v", v, ok, err)
	}
}

func keysOf(entries []Entry) []string {
	out := make([]string, len(entries))
	for i, e := range entries {
		out[i] = e.Key
	}
	return out
}
