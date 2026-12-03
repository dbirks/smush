package appdata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

func manager(t *testing.T) *Manager {
	t.Helper()
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

func mustUUID(t *testing.T) string {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return id.String()
}

func code(t *testing.T, err error) string {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("error %v is not a *httpx.Problem", err)
	}
	return p.Code
}

func TestSetGetDeleteList(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	id := mustUUID(t)
	db, err := m.Open(id)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if got := db.AppID(); got != id {
		t.Fatalf("AppID = %q", got)
	}

	if err := db.Set(ctx, "note/1", json.RawMessage(`{"body":"first"}`)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := db.Set(ctx, "note/2", json.RawMessage(`{"body":"second"}`)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if err := db.Set(ctx, "settings", json.RawMessage(`{"theme":"dark"}`)); err != nil {
		t.Fatalf("Set: %v", err)
	}
	value, ok, err := db.Get(ctx, "note/1")
	if err != nil || !ok || string(value) != `{"body":"first"}` {
		t.Fatalf("Get = %s %v %v", value, ok, err)
	}
	if _, ok, err := db.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("Get of a missing key = %v %v", ok, err)
	}

	deleted, err := db.Delete(ctx, "note/1")
	if err != nil || !deleted {
		t.Fatalf("Delete = %v %v", deleted, err)
	}
	if deleted, err := db.Delete(ctx, "note/1"); err != nil || deleted {
		t.Fatalf("second Delete = %v %v", deleted, err)
	}

	notes, err := db.List(ctx, "note/", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(notes) != 1 || notes[0].Key != "note/2" {
		t.Fatalf("List(note/) = %+v", notes)
	}
	if notes[0].UpdatedAt.IsZero() {
		t.Fatal("entry carries no updated_at")
	}
	all, err := db.List(ctx, "", 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].Key != "note/2" {
		t.Fatalf("List() = %+v", all)
	}
	if n, err := db.Count(ctx); err != nil || n != 2 {
		t.Fatalf("Count = %d %v", n, err)
	}

	// Keys are upserted, not duplicated, and the newer value wins.
	if err := db.Set(ctx, "note/2", json.RawMessage(`{"body":"third"}`)); err != nil {
		t.Fatal(err)
	}
	if value, _, _ := db.Get(ctx, "note/2"); string(value) != `{"body":"third"}` {
		t.Fatalf("upsert kept %s", value)
	}
	if n, _ := db.Count(ctx); n != 2 {
		t.Fatalf("upsert created a second row: %d rows", n)
	}
}

func TestQuotasOnKeysAndValues(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}

	longKey := strings.Repeat("k", MaxKeyChars+1)
	if err := db.Set(ctx, longKey, json.RawMessage(`1`)); err == nil {
		t.Fatal("a key over the length limit was accepted")
	} else if code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("long key error = %v", err)
	}
	// Exactly at the limit is fine (256 characters, not 256 bytes).
	if err := db.Set(ctx, strings.Repeat("é", MaxKeyChars), json.RawMessage(`1`)); err != nil {
		t.Fatalf("a key of exactly %d characters was refused: %v", MaxKeyChars, err)
	}
	if err := db.Set(ctx, "", json.RawMessage(`1`)); err == nil {
		t.Fatal("an empty key was accepted")
	}
	if err := db.Set(ctx, "bad\nkey", json.RawMessage(`1`)); err == nil {
		t.Fatal("a key with a control character was accepted")
	}

	if err := db.Set(ctx, "note/1", json.RawMessage(`not json`)); err == nil {
		t.Fatal("a non-JSON value was accepted")
	} else if code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("non-JSON error = %v", err)
	}
	if err := db.Set(ctx, "note/1", json.RawMessage(``)); err == nil {
		t.Fatal("an empty value was accepted")
	}

	big, err := json.Marshal(strings.Repeat("a", MaxValueBytes+1))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "note/1", big); err == nil {
		t.Fatal("a value over the size limit was accepted")
	} else if code(t, err) != httpx.CodeQuota {
		t.Fatalf("oversized value error = %v", err)
	}
	// Just under the limit is accepted.
	justUnder, err := json.Marshal(strings.Repeat("a", MaxValueBytes-16))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "note/1", justUnder); err != nil {
		t.Fatalf("a value just under the limit was refused: %v", err)
	}
}

func TestFileQuotaRefusesWritesOnceFull(t *testing.T) {
	m, err := NewManager(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	m.MaxFileBytes = MinFileBytes // 64 KiB, the floor
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	chunk, err := json.Marshal(strings.Repeat("a", 4096))
	if err != nil {
		t.Fatal(err)
	}
	quotaHit := false
	for i := 0; i < 200; i++ {
		if err := db.Set(ctx, fmt.Sprintf("k/%03d", i), chunk); err != nil {
			if code(t, err) != httpx.CodeQuota {
				t.Fatalf("unexpected error at write %d: %v", i, err)
			}
			quotaHit = true
			break
		}
	}
	if !quotaHit {
		t.Fatal("the file quota never fired")
	}
	size, err := db.Size(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if size < MinFileBytes/2 {
		t.Fatalf("quota fired at %d bytes, far below the %d byte limit", size, MinFileBytes)
	}
	// A refused write leaves the namespace usable for reads.
	all, err := db.List(ctx, "k/", 1000)
	if err != nil || len(all) == 0 {
		t.Fatalf("entries after quota = %v / %v", all, err)
	}
	// A fresh manager with the default quota keeps working on the same file.
	m2, err := NewManager(m.DataDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	db2, err := m2.Open(db.AppID())
	if err != nil {
		t.Fatal(err)
	}
	if err := db2.Set(ctx, "after/quota/raised", json.RawMessage(`1`)); err != nil {
		t.Fatalf("write with the default quota: %v", err)
	}
}

func TestVacuumIntoIsACommittedPrefixUnderLoad(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	id := mustUUID(t)
	db, err := m.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "seed", json.RawMessage(`1`)); err != nil {
		t.Fatal(err)
	}

	var committed atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := int64(0); i < 2000; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if err := db.Set(ctx, fmt.Sprintf("w%06d", i), json.RawMessage(`{"i":1}`)); err != nil {
				t.Error(err)
				return
			}
			committed.Store(i + 1)
		}
	}()
	dest := filepath.Join(t.TempDir(), "copy.db")
	vacErr := db.VacuumInto(ctx, dest)
	close(stop)
	<-done
	if vacErr != nil {
		t.Fatalf("VacuumInto: %v", vacErr)
	}
	if info, err := os.Stat(dest); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("copy mode = %v / %v", info.Mode().Perm(), err)
	}
	copyDB, err := OpenFile(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer copyDB.Close()
	entries, err := copyDB.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		seen[e.Key] = true
	}
	if !seen["seed"] {
		t.Fatal("the copy lost a row committed before the backup started")
	}
	n := int64(0)
	for i := int64(0); seen[fmt.Sprintf("w%06d", i)]; i++ {
		n = i + 1
	}
	if int64(len(entries)) != n+1 {
		t.Fatalf("copy holds %d rows but the writer keys stop at %d: not a prefix", len(entries), n)
	}
	if n > committed.Load() {
		t.Fatalf("copy holds %d writer rows, only %d were committed", n, committed.Load())
	}
	// VACUUM INTO refuses to clobber an existing destination.
	if err := db.VacuumInto(ctx, dest); code(t, err) != httpx.CodeConflict {
		t.Fatalf("existing destination error = %v", err)
	}
}

func TestApplyIsOneTransaction(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"a", "b", "c"} {
		if err := db.Set(ctx, k, json.RawMessage(fmt.Sprintf(`{"was":%q}`, k))); err != nil {
			t.Fatal(err)
		}
	}

	written, deleted, err := db.Apply(ctx,
		[]Entry{{Key: "a", Value: json.RawMessage(`{"restored":1}`)}, {Key: "new", Value: json.RawMessage(`2`)}},
		[]string{"b"})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if written != 2 || deleted != 1 {
		t.Fatalf("Apply wrote %d rows and deleted %d", written, deleted)
	}
	all, err := db.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range all {
		got[e.Key] = string(e.Value)
	}
	want := map[string]string{"a": `{"restored":1}`, "c": `{"was":"c"}`, "new": `2`}
	if len(got) != len(want) {
		t.Fatalf("after Apply = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("after Apply %s = %q, want %q", k, got[k], v)
		}
	}

	// A bad key inside the batch aborts the whole thing: no partial application.
	before, err := db.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.Apply(ctx, []Entry{
		{Key: "a", Value: json.RawMessage(`{"changed":1}`)},
		{Key: strings.Repeat("x", MaxKeyChars+1), Value: json.RawMessage(`1`)},
	}, []string{"c"}); err == nil {
		t.Fatal("Apply accepted an oversized key")
	}
	after, err := db.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != len(after) || after[0].Value.String() != `{"restored":1}` {
		t.Fatalf("a failed Apply changed the namespace: %v -> %v", before, after)
	}
	if _, _, err := db.Apply(ctx, nil, []string{"missing"}); err != nil {
		t.Fatalf("deleting a missing key failed: %v", err)
	}
}

func TestManagerCachesHandlesAndGuardsPaths(t *testing.T) {
	m := manager(t)
	id := mustUUID(t)
	first, err := m.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.Open(id)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("Open returned two handles for one app")
	}
	if _, err := m.Open("not-a-uuid"); code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("non-UUID id error = %v", err)
	}
	if _, err := m.Open("../escape"); code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("path traversal id error = %v", err)
	}
	if _, err := m.Open(""); err == nil {
		t.Fatal("an empty app id was accepted")
	}
	// Namespace directories are 0700 and the file is 0600.
	info, err := os.Stat(m.Root())
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("apps root mode = %v / %v", info.Mode().Perm(), err)
	}
	if _, err := os.Stat(first.Path()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(first.Path()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("data file mode = %v / %v", info.Mode().Perm(), err)
	}
	if want := filepath.Join("apps", id, "data.db"); !strings.HasSuffix(filepath.ToSlash(first.Path()), want) {
		t.Fatalf("path = %s, want suffix %s", first.Path(), want)
	}

	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := m.Open(id)
	if err != nil {
		t.Fatalf("Open after Close: %v", err)
	}
	if third == first {
		t.Fatal("a closed handle was reused")
	}
	if err := m.Close(); err != nil {
		t.Fatalf("Manager.Close: %v", err)
	}
	if _, err := m.Open(id); code(t, err) != httpx.CodeUnavailable {
		t.Fatalf("Open after Manager.Close = %v", err)
	}
}

func TestOpenFileIsReadOnlyAndRejectsMissing(t *testing.T) {
	m := manager(t)
	ctx := context.Background()
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "k", json.RawMessage(`{"v":1}`)); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "snapshot.db")
	if err := db.VacuumInto(ctx, dest); err != nil {
		t.Fatal(err)
	}
	readonly, err := OpenFile(ctx, dest)
	if err != nil {
		t.Fatal(err)
	}
	defer readonly.Close()
	if readonly.AppID() != "" {
		t.Fatal("a read-only copy reports an app id")
	}
	all, err := readonly.All(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("read-only All = %v / %v", all, err)
	}
	if err := readonly.Set(ctx, "k", json.RawMessage(`2`)); err == nil {
		t.Fatal("a read-only handle accepted a write")
	}
	if _, err := OpenFile(ctx, filepath.Join(t.TempDir(), "nope.db")); code(t, err) != httpx.CodeNotFound {
		t.Fatalf("missing copy error = %v", err)
	}
	if _, err := OpenFile(ctx, ""); err == nil {
		t.Fatal("OpenFile accepted an empty path")
	}
}

func TestClosedHandleRefusesWork(t *testing.T) {
	m := manager(t)
	db, err := m.Open(mustUUID(t))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "k", json.RawMessage(`1`)); code(t, err) != httpx.CodeUnavailable {
		t.Fatalf("Set on a closed handle = %v", err)
	}
	if _, _, err := db.Get(ctx, "k"); code(t, err) != httpx.CodeUnavailable {
		t.Fatalf("Get on a closed handle = %v", err)
	}
}

func TestNewManagerRequiresDataDir(t *testing.T) {
	if _, err := NewManager("  ", nil); err == nil {
		t.Fatal("NewManager accepted an empty data dir")
	}
}
