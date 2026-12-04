package appdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// cov3RawExec runs a statement straight against an app database, bypassing the API so tests can
// hand the readers rows a well-behaved writer would never have produced.
func cov3RawExec(t *testing.T, db *DB, q string, args ...any) {
	t.Helper()
	if _, err := db.sql.Exec(q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func TestGetRejectsBadKeysAndDamagedRows(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "good", json.RawMessage(`{"ok":true}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Get(ctx, ""); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("Get(empty) = %v, want INVALID_ARGUMENT", err)
	}
	if _, _, err := db.Get(ctx, strings.Repeat("k", MaxKeyChars+1)); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("Get(oversized) = %v, want INVALID_ARGUMENT", err)
	}

	// A stored value that is no longer JSON is an INTERNAL failure: it must never be handed back as
	// a zero value that an SDK would read as "empty".
	cov3RawExec(t, db, `UPDATE kv SET value = 'not-json' WHERE key = 'good'`)
	_, ok, err := db.Get(ctx, "good")
	if cov2Code(err) != httpx.CodeInternal || ok {
		t.Fatalf("Get of a damaged value = (%v, %v), want INTERNAL", ok, err)
	}
	if !strings.Contains(err.Error(), "good") {
		t.Fatalf("error = %v, want it to name the key", err)
	}

	// An unreadable table is reported with its cause, not as an empty result.
	cov3RawExec(t, db, `DROP TABLE kv`)
	if _, _, err := db.Get(ctx, "good"); err == nil || cov2Code(err) != "" {
		t.Fatalf("Get without the table = %v, want the underlying failure", err)
	}

	// And a handle whose pool is gone is a retryable UNAVAILABLE, matching the closed-handle shape.
	dead, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := dead.sql.Close(); err != nil {
		t.Fatal(err)
	}
	_, _, err = dead.Get(ctx, "good")
	if cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Get on a dead pool = %v, want UNAVAILABLE", err)
	}
	if !strings.Contains(err.Error(), "closed") {
		t.Fatalf("error = %v, want the closed-database diagnosis", err)
	}
}

func TestSetEntryHonoursExplicitAndClockTimestamps(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	stamped := time.Date(2020, 3, 4, 5, 6, 7, 800000000, time.UTC)
	if err := db.SetEntry(ctx, Entry{Key: "restored", Value: json.RawMessage(`{"v":1}`), UpdatedAt: stamped}); err != nil {
		t.Fatal(err)
	}
	var at string
	if err := db.queryRow(ctx, `SELECT updated_at FROM kv WHERE key = 'restored'`).Scan(&at); err != nil {
		t.Fatal(err)
	}
	if at != stamped.Format(time.RFC3339Nano) {
		t.Fatalf("updated_at = %q, want the replayed timestamp %q", at, stamped.Format(time.RFC3339Nano))
	}

	// An entry without a timestamp is stamped from the handle's clock, never left empty.
	if err := db.SetEntry(ctx, Entry{Key: "fresh", Value: json.RawMessage(`2`)}); err != nil {
		t.Fatal(err)
	}
	entries, err := db.Entries(ctx, []string{"fresh"})
	if err != nil || len(entries) != 1 {
		t.Fatalf("Entries = %v / %v", entries, err)
	}
	if entries["fresh"].UpdatedAt.IsZero() {
		t.Fatal("SetEntry left a zero updated_at")
	}
	// Local input is normalised to UTC on the way in.
	local := time.Date(2021, 1, 1, 12, 0, 0, 0, time.FixedZone("cov3", 2*60*60))
	if err := db.SetEntry(ctx, Entry{Key: "tz", Value: json.RawMessage(`3`), UpdatedAt: local}); err != nil {
		t.Fatal(err)
	}
	again, err := db.Entries(ctx, []string{"tz"})
	if err != nil {
		t.Fatal(err)
	}
	if got := again["tz"].UpdatedAt; !got.Equal(local) || got.Location() != time.UTC {
		t.Fatalf("round-tripped timestamp = %v, want %v in UTC", got, local)
	}
	// Quota and key/value screening happen before any write.
	for _, bad := range []Entry{{Key: "", Value: json.RawMessage(`1`)}, {Key: "k", Value: json.RawMessage(`x`)}} {
		if err := db.SetEntry(ctx, bad); cov2Code(err) != httpx.CodeInvalidArgument {
			t.Fatalf("SetEntry(%+v) = %v, want INVALID_ARGUMENT", bad, err)
		}
	}
}

func TestDeleteRejectsBadKeysAndReportsFailures(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Delete(ctx, "tab\tkey"); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("Delete(control character) = %v, want INVALID_ARGUMENT", err)
	}
	if err := db.Set(ctx, "keep", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	cov3RawExec(t, db, `CREATE TRIGGER cov3_blk_del BEFORE DELETE ON kv
		BEGIN SELECT RAISE(ABORT, 'cov3 delete blocked'); END`)
	defer cov3RawExec(t, db, `DROP TRIGGER cov3_blk_del`)

	if _, err := db.Delete(ctx, "keep"); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Delete with a blocked statement = %v, want UNAVAILABLE", err)
	}
	if _, _, err := db.Apply(ctx, nil, []string{"keep"}); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Apply delete with a blocked statement = %v, want UNAVAILABLE", err)
	}
	// The row is still there: a refused delete never hides data.
	if v, ok, err := db.Get(ctx, "keep"); err != nil || !ok || string(v) != `1` {
		t.Fatalf("value after the refused delete = %s %v %v", v, ok, err)
	}
}

func TestListHonoursLimitsAndPrefixBounds(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	puts := make([]Entry, 0, 1101)
	for i := 0; i < 1100; i++ {
		puts = append(puts, Entry{Key: fmt.Sprintf("k/%04d", i), Value: json.RawMessage(`1`)})
	}
	puts = append(puts, Entry{Key: "other", Value: json.RawMessage(`1`)})
	written, _, err := db.Apply(ctx, puts, nil)
	if err != nil || written != int64(len(puts)) {
		t.Fatalf("Apply = %d / %v", written, err)
	}

	// An unset limit is the documented default of 100.
	all, err := db.List(ctx, "k/", 0)
	if err != nil || len(all) != 100 {
		t.Fatalf("List(limit 0) = %d rows / %v, want the default of 100", len(all), err)
	}
	if all[0].Key != "k/0000" {
		t.Fatalf("first key = %s, want key order", all[0].Key)
	}
	// The cap holds even when the caller asks for more.
	if all, err := db.List(ctx, "", 100_000); err != nil || len(all) != 1000 {
		t.Fatalf("List(oversized limit) = %d rows / %v, want the 1000 row cap", len(all), err)
	}
	// A prefix with no upper bound inside byte space degrades to an open-ended range.
	if all, err := db.List(ctx, "\xff\xff", 10); err != nil || len(all) != 0 {
		t.Fatalf("List(0xff prefix) = %v / %v, want no rows", all, err)
	}
	if err := db.Set(ctx, "\xff\xff/z", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	if all, err := db.List(ctx, "\xff\xff", 10); err != nil || len(all) != 1 {
		t.Fatalf("List(0xff prefix) = %v / %v, want the one key", all, err)
	}

	// A damaged row aborts the read instead of being skipped silently, and the key that broke it is
	// named for the operator.
	cov3RawExec(t, db, `UPDATE kv SET value = 'broken' WHERE key = 'other'`)
	_, err = db.List(ctx, "oth", 10)
	if cov2Code(err) != httpx.CodeInternal {
		t.Fatalf("List over a damaged row = %v, want INTERNAL", err)
	}
	if !strings.Contains(err.Error(), "other") {
		t.Fatalf("error = %v, want it to name the damaged key", err)
	}

	// A dead pool is UNAVAILABLE, like every other read path.
	if err := db.sql.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.List(ctx, "k/", 10); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("List on a dead pool = %v, want UNAVAILABLE", err)
	}
	if _, err := db.All(ctx); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("All on a dead pool = %v, want UNAVAILABLE", err)
	}
}

func TestEntriesReturnsExactlyTheRequestedRows(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	sent := time.Date(2019, 7, 8, 9, 10, 11, 0, time.UTC)
	for _, e := range []Entry{{Key: "a", Value: json.RawMessage(`{"n":1}`), UpdatedAt: sent},
		{Key: "c", Value: json.RawMessage(`[1,2,3]`), UpdatedAt: sent}} {
		if err := db.SetEntry(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.Entries(ctx, []string{"a", "missing", "c"})
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("Entries = %v, want only the two keys that exist", got)
	}
	if string(got["a"].Value) != `{"n":1}` || got["a"].Key != "a" || !got["a"].UpdatedAt.Equal(sent) {
		t.Fatalf("entry a = %+v, want the stored value and timestamp", got["a"])
	}
	if string(got["c"].Value) != `[1,2,3]` {
		t.Fatalf("entry c = %+v", got["c"])
	}
	// An empty key list is a valid no-op, not an error.
	if got, err := db.Entries(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("Entries(nil) = %v / %v, want an empty map", got, err)
	}
	// One bad key poisons the whole batch: the caller asked for a consistent snapshot.
	if _, err := db.Entries(ctx, []string{"a", ""}); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("Entries(with an empty key) = %v, want INVALID_ARGUMENT", err)
	}
	cov3RawExec(t, db, `UPDATE kv SET value = 'not json' WHERE key = 'c'`)
	if _, err := db.Entries(ctx, []string{"a", "c"}); cov2Code(err) != httpx.CodeInternal {
		t.Fatalf("Entries over a damaged row = %v, want INTERNAL", err)
	}
	if err := db.sql.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Entries(ctx, []string{"a"}); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Entries on a dead pool = %v, want UNAVAILABLE", err)
	}
}

func TestAllPagesThroughTheWholeTable(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if all, err := db.All(ctx); err != nil || len(all) != 0 {
		t.Fatalf("All on an empty namespace = %v / %v, want no rows", all, err)
	}
	const rows = 1000 + 205
	puts := make([]Entry, rows)
	for i := range puts {
		puts[i] = Entry{Key: fmt.Sprintf("page/%05d", i), Value: json.RawMessage(`1`)}
	}
	if written, _, err := db.Apply(ctx, puts, nil); err != nil || written != rows {
		t.Fatalf("Apply = %d / %v", written, err)
	}
	all, err := db.All(ctx)
	if err != nil {
		t.Fatalf("All: %v", err)
	}
	if len(all) != rows {
		t.Fatalf("All returned %d rows, want every row across the 1000-row pages", len(all))
	}
	for i, e := range all {
		if want := fmt.Sprintf("page/%05d", i); e.Key != want {
			t.Fatalf("row %d = %s, want %s (All must be in key order)", i, e.Key, want)
		}
	}
	// A read failure mid-scan aborts All rather than returning a truncated snapshot.
	cov3RawExec(t, db, `DROP TABLE kv`)
	if _, err := db.All(ctx); err == nil || cov2Code(err) != "" {
		t.Fatalf("All without the table = %v, want the underlying failure", err)
	}
}

func TestRevisionAndCountReportUnusableState(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "a", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Revision(ctx); err != nil {
		t.Fatalf("Revision: %v", err)
	}
	cov3RawExec(t, db, `DROP TABLE kv`)
	if _, err := db.Revision(ctx); err == nil || cov2Code(err) != "" {
		t.Fatalf("Revision without the table = %v, want the underlying failure", err)
	}
	if _, err := db.Count(ctx); err == nil || cov2Code(err) != "" {
		t.Fatalf("Count without the table = %v, want the underlying failure", err)
	}

	dead, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := dead.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := dead.Revision(ctx); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Revision on a closed handle = %v, want UNAVAILABLE", err)
	}
	if _, err := dead.Count(ctx); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Count on a closed handle = %v, want UNAVAILABLE", err)
	}
}

func TestApplyGuardsEveryInputBeforeWriting(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "keep", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	before, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Nothing requested is not an error, and it does not open a transaction.
	if w, d, err := db.ApplyIfRevision(ctx, nil, nil, ""); err != nil || w != 0 || d != 0 {
		t.Fatalf("Apply(nothing) = %d / %d / %v", w, d, err)
	}
	cases := []struct {
		name    string
		puts    []Entry
		deletes []string
		code    string
	}{
		{"oversized put key", []Entry{{Key: strings.Repeat("k", MaxKeyChars+1), Value: json.RawMessage(`1`)}}, nil, httpx.CodeInvalidArgument},
		{"empty delete key", nil, []string{""}, httpx.CodeInvalidArgument},
		{"non-JSON put value", []Entry{{Key: "k", Value: json.RawMessage(`nope`)}}, nil, httpx.CodeInvalidArgument},
		{"oversized put value", []Entry{{Key: "k", Value: json.RawMessage(`"` + strings.Repeat("v", MaxValueBytes+1) + `"`)}}, nil, httpx.CodeQuota},
	}
	for _, tc := range cases {
		if _, _, err := db.Apply(ctx, tc.puts, tc.deletes); cov2Code(err) != tc.code {
			t.Fatalf("Apply(%s) = %v, want %s", tc.name, err, tc.code)
		}
	}
	after, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatal("a rejected Apply changed the namespace")
	}

	// A write that fails inside the transaction aborts the whole apply.
	cov3RawExec(t, db, `CREATE TRIGGER cov3_blk_ins BEFORE INSERT ON kv
		BEGIN SELECT RAISE(ABORT, 'cov3 insert blocked'); END`)
	if _, _, err := db.Apply(ctx, []Entry{{Key: "new", Value: json.RawMessage(`1`)}}, []string{"keep"}); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Apply with a blocked insert = %v, want UNAVAILABLE", err)
	}
	cov3RawExec(t, db, `DROP TRIGGER cov3_blk_ins`)
	if v, ok, err := db.Get(ctx, "keep"); err != nil || !ok || string(v) != `1` {
		t.Fatalf("value after the aborted apply = %s %v %v", v, ok, err)
	}
	if _, ok, _ := db.Get(ctx, "new"); ok {
		t.Fatal("the aborted apply wrote a row")
	}
	if n, err := db.Count(ctx); err != nil || n != 1 {
		t.Fatalf("count after the aborted apply = %d / %v, want 1", n, err)
	}

	// A read-only handle cannot open the immediate transaction.
	dest := filepath.Join(t.TempDir(), "snapshot.db")
	if err := db.VacuumInto(ctx, dest); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenFile(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, _, err := ro.Apply(ctx, []Entry{{Key: "x", Value: json.RawMessage(`1`)}}, nil); err == nil {
		t.Fatal("a read-only handle accepted an apply")
	}
	if err := ro.Set(ctx, "x", json.RawMessage(`1`)); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Set on a read-only handle = %v, want UNAVAILABLE", err)
	}
}

// TestApplyRevisionGuardFailureReleasesTheTransaction asks that a restore guard which cannot read
// the table aborts cleanly: the write transaction it opened must not be left holding the database.
func TestApplyRevisionGuardFailureReleasesTheTransaction(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "keep", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	rev, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cov3RawExec(t, db, `DROP TABLE kv`)
	_, _, err = db.ApplyIfRevision(ctx, []Entry{{Key: "x", Value: json.RawMessage(`1`)}}, nil, rev)
	if err == nil || !strings.Contains(err.Error(), "apply revision") {
		t.Fatalf("ApplyIfRevision over an unreadable table = %v, want the revision-guard failure", err)
	}
	// The abandoned transaction must not outlive the failed apply: maintenance still works.
	if err := db.VacuumInto(ctx, filepath.Join(t.TempDir(), "copy.db")); err != nil {
		t.Fatalf("VacuumInto after the aborted revision guard: %v", err)
	}
}

func TestVacuumIntoReportsUnusableDestinations(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	if err := db.VacuumInto(ctx, "   "); cov2Code(err) != httpx.CodeInvalidArgument {
		t.Fatalf("VacuumInto(blank) = %v, want INVALID_ARGUMENT", err)
	}
	missing := filepath.Join(t.TempDir(), "no-such-dir", "copy.db")
	if err := db.VacuumInto(ctx, missing); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("VacuumInto into a missing directory = %v, want UNAVAILABLE", err)
	}
	existing := filepath.Join(t.TempDir(), "taken.db")
	if err := db.VacuumInto(ctx, existing); err != nil {
		t.Fatal(err)
	}
	if err := db.VacuumInto(ctx, existing); cov2Code(err) != httpx.CodeConflict {
		t.Fatalf("VacuumInto over an existing file = %v, want CONFLICT", err)
	}
}

func TestSizeFallsBackToFileStatAndQuotaScreening(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	live, err := db.Size(ctx)
	if err != nil || live <= 0 {
		t.Fatalf("Size = %d / %v", live, err)
	}
	// With the pool gone the size still comes from the file, and the quota screen propagates the
	// failure when even that is impossible.
	if err := db.sql.Close(); err != nil {
		t.Fatal(err)
	}
	viaFile, err := db.Size(ctx)
	if err != nil || viaFile <= 0 {
		t.Fatalf("Size via file stat = %d / %v, want the file size", viaFile, err)
	}
	db.quota = 1
	if err := db.Set(ctx, "blocked", json.RawMessage(`1`)); err == nil {
		t.Fatal("a write at the quota succeeded")
	}
	db.quota = 0
	if err := db.checkQuota(ctx); err != nil {
		t.Fatalf("checkQuota with the quota disabled: %v", err)
	}
}

func TestSmallHelpersAreTotal(t *testing.T) {
	if got := parseTime("2026-01-02T03:04:05.5Z"); got.IsZero() || got.Nanosecond() != 500000000 {
		t.Fatalf("parseTime(nano) = %v", got)
	}
	if got := parseTime("2026-01-02T03:04:05+02:00"); got.IsZero() || got.Hour() != 1 {
		t.Fatalf("parseTime(offset) = %v, want it normalised to UTC", got)
	}
	if got := parseTime("yesterday"); !got.IsZero() {
		t.Fatalf("parseTime(garbage) = %v, want the zero time", got)
	}
	if got := parseTime(""); !got.IsZero() {
		t.Fatalf("parseTime(empty) = %v, want the zero time", got)
	}

	if got := prefixUpperBound("ab"); got != "ac" {
		t.Fatalf("prefixUpperBound(ab) = %q", got)
	}
	if got := prefixUpperBound("a\xff"); got != "b" {
		t.Fatalf("prefixUpperBound(a ff) = %q, want the carry", got)
	}
	if got := prefixUpperBound("\xff\xff"); got != "" {
		t.Fatalf("prefixUpperBound(all ff) = %q, want no upper bound", got)
	}

	if err := dbErr("get", nil); err != nil {
		t.Fatalf("dbErr(nil) = %v", err)
	}
	if err := dbErr("get", errors.New("sql: database is closed")); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("dbErr(closed) = %v, want UNAVAILABLE", err)
	}
	err := dbErr("list", errors.New("boom"))
	if err == nil || !strings.Contains(err.Error(), "appdata: list") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("dbErr(boom) = %v, want the operation and the cause", err)
	}
}

// TestClosedHandleRefusesEveryEntryWayWithAProblem pins that a closed namespace never leaks a
// driver error to a caller that has to decide whether to retry.
func TestClosedHandleRefusesEveryEntryWayWithAProblem(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ops := map[string]func() error{
		"Get":      func() error { _, _, err := db.Get(ctx, "k"); return err },
		"List":     func() error { _, err := db.List(ctx, "", 10); return err },
		"All":      func() error { _, err := db.All(ctx); return err },
		"Entries":  func() error { _, err := db.Entries(ctx, []string{"k"}); return err },
		"Revision": func() error { _, err := db.Revision(ctx); return err },
		"Count":    func() error { _, err := db.Count(ctx); return err },
		"Set":      func() error { return db.Set(ctx, "k2", json.RawMessage(`1`)) },
		"Delete":   func() error { _, err := db.Delete(ctx, "k"); return err },
		"Apply": func() error {
			_, _, err := db.Apply(ctx, []Entry{{Key: "z", Value: json.RawMessage(`1`)}}, nil)
			return err
		},
	}
	for name, op := range ops {
		if err := op(); cov2Code(err) != httpx.CodeUnavailable {
			t.Fatalf("%s on a closed handle = %v, want UNAVAILABLE", name, err)
		}
	}
}

// TestApplyScreensQuotaAndUnusablePools pins that the restore path refuses to start work it cannot
// finish: over quota, or without a usable connection.
func TestApplyScreensQuotaAndUnusablePools(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	db.quota = 1
	if _, _, err := db.Apply(ctx, []Entry{{Key: "x", Value: json.RawMessage(`1`)}}, nil); cov2Code(err) != httpx.CodeQuota {
		t.Fatalf("Apply over quota = %v, want QUOTA", err)
	}
	if err := db.SetEntry(ctx, Entry{Key: "x", Value: json.RawMessage(`1`)}); cov2Code(err) != httpx.CodeQuota {
		t.Fatalf("SetEntry over quota = %v, want QUOTA", err)
	}
	db.quota = 0
	if err := db.sql.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Apply(ctx, []Entry{{Key: "x", Value: json.RawMessage(`1`)}}, nil); cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Apply on a dead pool = %v, want UNAVAILABLE", err)
	}
	// With neither the database nor its file readable, the size check itself fails and the write
	// is refused rather than attempted blind.
	if err := os.Remove(db.Path()); err != nil {
		t.Fatal(err)
	}
	db.quota = MinFileBytes
	if _, err := db.Size(ctx); err == nil || !strings.Contains(err.Error(), "appdata: size") {
		t.Fatalf("Size without a pool or a file = %v, want the size diagnosis", err)
	}
	if err := db.Set(ctx, "y", json.RawMessage(`1`)); err == nil || !strings.Contains(err.Error(), "appdata: size") {
		t.Fatalf("Set with an unreadable size = %v, want the size failure to propagate", err)
	}
}

// TestApplyCommitFailureWritesNothing asks that a restore which cannot commit leaves the namespace
// exactly as it was: no partial replay, no lost rows.
func TestApplyCommitFailureWritesNothing(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "anchor", json.RawMessage(`{"kept":true}`)); err != nil {
		t.Fatal(err)
	}
	rev, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// A deferred foreign key from a scratch table makes the COMMIT inside the apply fail, the way
	// an engine-level constraint at the transaction boundary does.
	cov3RawExec(t, db, `CREATE TABLE cov3_child (x TEXT REFERENCES kv(key) DEFERRABLE INITIALLY DEFERRED)`)
	cov3RawExec(t, db, `INSERT INTO cov3_child VALUES ('anchor')`)
	_, _, err = db.ApplyIfRevision(ctx,
		[]Entry{{Key: "added", Value: json.RawMessage(`1`)}}, []string{"anchor"}, rev)
	if cov2Code(err) != httpx.CodeUnavailable {
		t.Fatalf("Apply whose commit failed = %v, want UNAVAILABLE", err)
	}
	if !strings.Contains(err.Error(), "commit") {
		t.Fatalf("error = %v, want it to name the commit stage", err)
	}
	if v, ok, err := db.Get(ctx, "anchor"); err != nil || !ok || string(v) != `{"kept":true}` {
		t.Fatalf("the aborted apply lost a row: %s %v %v", v, ok, err)
	}
	if _, ok, _ := db.Get(ctx, "added"); ok {
		t.Fatal("the aborted apply wrote a row")
	}
	if now, err := db.Revision(ctx); err != nil || now != rev {
		t.Fatalf("revision after the aborted apply = %q / %v, want %q", now, err, rev)
	}
}

// TestReadPathsFailClosedOnUnexpectedRows drives rows that the writer never produces: an unreadable
// column shape behind the same query. Every read path must fail loudly instead of handing back a
// zero Entry that an SDK would store as truth.
func TestReadPathsFailClosedOnUnexpectedRows(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "k", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}
	rev, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Replace the table with a view of the same shape whose columns are NULL: the queries still
	// parse, but the rows cannot be decoded.
	cov3RawExec(t, db, `DROP TABLE kv`)
	cov3RawExec(t, db, `CREATE VIEW kv AS SELECT NULL AS key, '1' AS value, '2026-01-02T03:04:05Z' AS updated_at`)

	if _, err := db.List(ctx, "", 10); err == nil || cov2Code(err) != "" {
		t.Fatalf("List over an undecodable row = %v, want the underlying failure", err)
	}
	if _, err := db.All(ctx); err == nil || cov2Code(err) != "" {
		t.Fatalf("All over an undecodable row = %v, want the underlying failure", err)
	}
	if _, err := db.Revision(ctx); err == nil || !strings.Contains(err.Error(), "revision scan") {
		t.Fatalf("Revision over an undecodable row = %v, want the scan diagnosis", err)
	}
	if _, _, err := db.ApplyIfRevision(ctx, []Entry{{Key: "x", Value: json.RawMessage(`1`)}}, nil, rev); err == nil ||
		!strings.Contains(err.Error(), "apply revision scan") {
		t.Fatalf("ApplyIfRevision over an undecodable row = %v, want the scan diagnosis", err)
	}
}
