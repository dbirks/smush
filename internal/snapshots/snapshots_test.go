package snapshots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/objects"
	"github.com/google/uuid"
)

func newAudit(e *env) *audit.Log { return audit.New(e.db, e.clk.Now) }

// asProblem returns the structured error behind err (zero value when it is not one).
func asProblem(err error) httpx.Problem {
	var p *httpx.Problem
	if errors.As(err, &p) && p != nil {
		return *p
	}
	return httpx.Problem{Code: "INTERNAL", Message: err.Error()}
}

// backupKV reads every entry of a backup copy.
func backupKV(t *testing.T, ctx context.Context, path string) map[string]string {
	t.Helper()
	db, err := appdata.OpenFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	entries, err := db.All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(entries))
	for _, en := range entries {
		out[en.Key] = string(en.Value)
	}
	return out
}

// TestCreateDataIsConsistentUnderAWriter is the G-03 core claim: the copy taken with VACUUM INTO
// holds exactly a committed prefix of a concurrent writer's inserts, never a torn mixture.
func TestCreateDataIsConsistentUnderAWriter(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.counter")
	for _, k := range []string{"seed/a", "seed/b", "seed/c"} {
		e.kv(app, k, map[string]any{"n": 1})
	}

	var committed atomic.Int64
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		db, err := e.apps.Open(app)
		if err != nil {
			t.Error(err)
			return
		}
		for i := int64(0); i < 3000; i++ {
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

	snap, err := e.svc.CreateData(ctx, app, "tester", false)
	close(stop)
	<-done
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}
	if snap.Kind != KindData || snap.Consistency != ConsistencyTransactional {
		t.Fatalf("snapshot = kind %q consistency %q", snap.Kind, snap.Consistency)
	}
	if snap.Encrypted() {
		t.Fatal("snapshot claims to be encrypted")
	}

	dir, path, err := e.svc.payloadFile(ctx, snap)
	if err != nil {
		t.Fatalf("payloadFile: %v", err)
	}
	defer os.RemoveAll(dir)
	got := backupKV(t, ctx, path)

	n := int64(0)
	for i := int64(0); ; i++ {
		if _, ok := got[fmt.Sprintf("w%06d", i)]; !ok {
			n = i
			break
		}
	}
	if int64(len(got)) != n+3 {
		t.Fatalf("copy holds %d rows = %d writer keys + %d seeds: not a committed prefix", len(got), n, len(got)-int(n))
	}
	if n > committed.Load() {
		t.Fatalf("copy holds %d writer rows, only %d were committed", n, committed.Load())
	}
	if rows, ok := snap.Manifest["kvRows"].(int64); !ok || rows != int64(len(got)) {
		t.Fatalf("manifest kvRows %v disagrees with the copy count %d", snap.Manifest["kvRows"], len(got))
	}

	live, err := e.apps.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	liveCount, err := live.Count(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if liveCount < int64(len(got)) {
		t.Fatalf("live rows %d < copy rows %d", liveCount, len(got))
	}
}

func TestCreateDataEncryptsAndTamperingFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.notes")
	e.kv(app, "note/1", map[string]any{"body": "marker-note-value-0006"})

	snap, err := e.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}
	if !snap.Encrypted() || snap.KeyID() != "v1" {
		t.Fatalf("snapshot manifest = %v", snap.Manifest)
	}
	raw, err := os.ReadFile(e.objs.Path(snap.ObjectHash))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "marker-note-value-0006") {
		t.Fatal("encrypted object still contains the plaintext value")
	}
	if !strings.HasPrefix(string(raw), magic) {
		t.Fatalf("object does not start with the export magic, got %q", raw[:min(len(raw), 8)])
	}
	if objects.Hash(raw) != snap.ObjectHash {
		t.Fatal("object hash disagrees with its content")
	}

	plan, err := e.svc.PlanRestore(ctx, snap.ID, nil)
	if err != nil {
		t.Fatalf("PlanRestore: %v", err)
	}
	if plan.WouldWrite != 0 || plan.WouldDelete != 0 || len(plan.Conflicts) != 0 {
		t.Fatalf("fresh backup of unchanged data plans %+v", plan)
	}

	// One flipped ciphertext byte must fail authentication rather than return garbage.
	bad := append([]byte(nil), raw...)
	bad[len(bad)-5] ^= 0x01
	if err := os.WriteFile(e.objs.Path(snap.ObjectHash), bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PlanRestore(ctx, snap.ID, nil); err == nil {
		t.Fatal("PlanRestore accepted a tampered export")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("tamper error = %v", err)
	}
	if err := e.objs.Verify(ctx, snap.ObjectHash); err == nil {
		t.Fatal("objects.Verify accepted the tampered file")
	}
}

func TestRestoreOfEncryptedBackupWithWrongKeyFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.vaulty")
	e.kv(app, "a/1", map[string]any{"v": 1})
	snap, err := e.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}
	wrong, err := NewStaticKeySource("v1", bytes32(7), nil)
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Audit: newAudit(e), Keys: wrong})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.PlanRestore(ctx, snap.ID, nil); err == nil {
		t.Fatal("PlanRestore worked with a different master key")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("wrong-key error = %v", err)
	}
}

func bytes32(b byte) []byte {
	out := make([]byte, 32)
	for i := range out {
		out[i] = b
	}
	return out
}

func TestCreateDataRejectsUnknownAppAndMissingKeySource(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if _, err := e.svc.CreateData(ctx, uuid.Must(uuid.NewV7()).String(), "tester", false); err == nil {
		t.Fatal("CreateData accepted an unknown app")
	} else if p := asProblem(err); p.Code != httpx.CodeNotFound {
		t.Fatalf("unknown app error = %v", err)
	}
	if _, err := e.svc.CreateData(ctx, "not-a-uuid", "tester", false); err == nil {
		t.Fatal("CreateData accepted a non-UUID app id")
	}
	if _, err := e.svc.CreateData(ctx, e.app("com.example.noby"), "", false); err == nil {
		t.Fatal("CreateData accepted an empty created_by")
	}

	noKeys, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Audit: newAudit(e)})
	if err != nil {
		t.Fatal(err)
	}
	app := e.app("com.example.nokeys")
	if _, err := noKeys.CreateData(ctx, app, "tester", true); err == nil {
		t.Fatal("encryption was requested without a key source")
	} else if p := asProblem(err); p.Code != httpx.CodeUnavailable {
		t.Fatalf("missing key source error = %v", err)
	}
	if _, err := noKeys.CreateData(ctx, app, "tester", false); err != nil {
		t.Fatalf("unencrypted CreateData without a key source: %v", err)
	}
}

func TestListAndGetAndPin(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.list")
	other := e.app("com.example.other")
	e.kv(app, "a", map[string]any{"v": 1})
	first, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(time.Minute)
	if _, err := e.svc.CreateConfig(ctx, app, "tester"); err != nil {
		t.Fatal(err)
	}
	e.kv(other, "b", map[string]any{"v": 2})
	third, err := e.svc.CreateData(ctx, other, "tester", true)
	if err != nil {
		t.Fatal(err)
	}

	appOne, err := e.svc.List(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(appOne) != 2 {
		t.Fatalf("app list = %d snapshots, want 2", len(appOne))
	}
	if appOne[0].Kind != KindConfig {
		t.Fatalf("list is not newest first: %v", appOne[0].Kind)
	}
	all, err := e.svc.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("global list = %d snapshots, want 3", len(all))
	}
	got, err := e.svc.Get(ctx, third.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AppID != other || !got.Encrypted() {
		t.Fatalf("Get returned %+v", got)
	}
	if err := e.svc.SetPinned(ctx, first.ID, true); err != nil {
		t.Fatal(err)
	}
	refreshed, err := e.svc.Get(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !refreshed.Pinned {
		t.Fatal("snapshot did not become pinned")
	}
	if err := e.svc.SetPinned(ctx, uuid.NewString(), true); err == nil {
		t.Fatal("SetPinned accepted an unknown snapshot")
	}
}

func TestScratchCopiesAreRemovedAndObjectsReferenced(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.refcount")
	snap, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	n, err := e.objs.Refcount(ctx, snap.ObjectHash)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("refcount = %d, want 1", n)
	}
	entries, err := os.ReadDir(e.svc.workDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("scratch left behind in %s: %v", e.svc.workDir, entries)
	}
}

// TestEncryptedBackupRestoresRoundTrip closes the loop: an encrypted export is the only copy left
// after the live namespace diverges, and restoring it returns the original content.
func TestEncryptedBackupRestoresRoundTrip(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.roundtrip")
	e.kv(app, "note/1", map[string]any{"body": "original"})
	e.kv(app, "note/2", map[string]any{"body": "second"})
	snap, err := e.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	e.kv(app, "note/1", map[string]any{"body": "clobbered"})
	live, err := e.apps.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := live.Delete(ctx, "note/2"); err != nil {
		t.Fatal(err)
	}

	plan, err := e.svc.Restore(ctx, snap.ID, nil, true, "tester")
	if err != nil {
		t.Fatalf("Restore from an encrypted backup: %v", err)
	}
	if plan.WouldWrite != 2 || plan.WouldDelete != 0 {
		t.Fatalf("plan = %+v", plan)
	}
	if got := e.readKV(app); got["note/1"] != `{"body":"original"}` || got["note/2"] != `{"body":"second"}` {
		t.Fatalf("live namespace after restoring an encrypted backup = %v", got)
	}
	// The pre-restore snapshot inherits the encryption of the snapshot being restored.
	pre, err := e.svc.Get(ctx, plan.PreRestoreBackup)
	if err != nil {
		t.Fatal(err)
	}
	if !pre.Encrypted() {
		t.Fatalf("pre-restore snapshot is not encrypted: %+v", pre.Manifest)
	}
	// Restoring the pre-restore snapshot gets the clobbered state back.
	if _, err := e.svc.Restore(ctx, pre.ID, nil, true, "tester"); err != nil {
		t.Fatalf("Restore from the pre-restore backup: %v", err)
	}
	if got := e.readKV(app); got["note/1"] != `{"body":"clobbered"}` {
		t.Fatalf("rolling back the restore gave %v", got)
	}
}

// TestTamperedUnencryptedPayloadIsRefused: the manifest pins the payload hash, so a modified object
// fails even when the export is not encrypted.
func TestTamperedUnencryptedPayloadIsRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.tamper")
	e.kv(app, "note/1", map[string]any{"body": "intact"})
	snap, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	path := e.objs.Path(snap.ObjectHash)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	bad := append([]byte(nil), raw...)
	bad[len(bad)/2] ^= 0x40
	if err := os.WriteFile(path, bad, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.PlanRestore(ctx, snap.ID, nil); err == nil {
		t.Fatal("PlanRestore accepted a modified payload")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("tamper error = %v", err)
	}
	if err := e.objs.Verify(ctx, snap.ObjectHash); err == nil {
		t.Fatal("objects.Verify accepted the modified file")
	}
	// Restore is refused too, and it left no pre-restore snapshot behind.
	if _, err := e.svc.Restore(ctx, snap.ID, nil, true, "tester"); err == nil {
		t.Fatal("Restore accepted a modified payload")
	}
	list, err := e.svc.List(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Fatalf("a failed restore recorded %d snapshots", len(list))
	}
}
