package snapshots

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestBackupEnvelopeBindsIdentity (M4-002): the sealed envelope carries the versioned source
// identity — server, app, backup id, kind, format — in its AEAD associated data, and any flipped
// byte, payload or identity, fails authentication.
func TestBackupEnvelopeBindsIdentity(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.identity")
	e.kv(app, "note/1", map[string]any{"body": "identity-marker-0001"})

	snap, err := e.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}
	raw, err := e.objs.ReadAll(ctx, snap.ObjectHash, 1<<20)
	if err != nil {
		t.Fatal(err)
	}

	_, keyID, ident, err := openEnvelope(ctx, e.keys, raw, e.svc.maxObject)
	if err != nil {
		t.Fatalf("openEnvelope: %v", err)
	}
	if keyID != "v1" {
		t.Fatalf("key id = %q, want v1", keyID)
	}
	if ident.ServerID != e.serverID || ident.AppID != app || ident.BackupID != snap.ID ||
		ident.Kind != KindData || ident.Format != dataFormat {
		t.Fatalf("identity = %+v, want server %s app %s backup %s kind %s format %s",
			ident, e.serverID, app, snap.ID, KindData, dataFormat)
	}
	// The manifest mirrors the identity a recovery operator can see without decrypting.
	if got := strAny(snap.Manifest["serverId"]); got != e.serverID {
		t.Fatalf("manifest serverId = %q, want %q", got, e.serverID)
	}

	// Flip one byte inside the authenticated identity manifest: authentication must fail.
	marker := `"serverId":"`
	idx := bytes.Index(raw, []byte(marker))
	if idx < 0 {
		t.Fatalf("identity manifest not found in envelope")
	}
	bad := append([]byte(nil), raw...)
	bad[idx+len(marker)] ^= 0x01
	if _, _, _, err := openEnvelope(ctx, e.keys, bad, e.svc.maxObject); err == nil {
		t.Fatal("an envelope with a flipped identity byte was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("identity tamper error = %v", err)
	}
}

// TestCrossServerRestoreIsRejected (M4-002): a backup sealed on server A cannot be planned or
// restored on server B, even when the operator copies the app row, the object and the snapshot row
// over for disaster recovery. The row can no longer be re-pointed at another app either.
func TestCrossServerRestoreIsRejected(t *testing.T) {
	ctx := context.Background()
	ea := newEnv(t) // server A
	appA := ea.app("com.example.crossa")
	ea.kv(appA, "note/1", map[string]any{"body": "cross-marker-0002"})
	snapA, err := ea.svc.CreateData(ctx, appA, "tester", true)
	if err != nil {
		t.Fatalf("CreateData on A: %v", err)
	}

	eb := newEnv(t) // server B
	var (
		appKey, slug, display, status, created, updated string
	)
	if err := ea.db.QueryRow(`SELECT app_key, slug, display_name, status, created_at, updated_at
		FROM apps WHERE id = ?`, appA).Scan(&appKey, &slug, &display, &status, &created, &updated); err != nil {
		t.Fatal(err)
	}
	if _, err := eb.db.Exec(`INSERT INTO apps (id, app_key, slug, display_name, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, appA, appKey, slug, display, status, created, updated); err != nil {
		t.Fatal(err)
	}
	raw, err := ea.objs.ReadAll(ctx, snapA.ObjectHash, ea.svc.maxObject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eb.objs.PutBytes(ctx, raw, "application/vnd.smush.sqlite+encrypted"); err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(snapA.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eb.db.Exec(`INSERT INTO snapshots (id, app_id, kind, object_hash, consistency, manifest_json,
		pinned, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)`,
		snapA.ID, appA, snapA.Kind, snapA.ObjectHash, snapA.Consistency, string(manifest),
		snapA.CreatedBy, snapA.CreatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")); err != nil {
		t.Fatal(err)
	}

	// On B the backup's identity does not match this server: planning and restoring are both
	// refused with a clear error, and nothing is written.
	if _, err := eb.svc.PlanRestore(ctx, snapA.ID, nil); err == nil {
		t.Fatal("server B planned a restore of server A's backup")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible || !strings.Contains(p.Message, "server") {
		t.Fatalf("cross-server plan error = %v (want INCOMPATIBLE naming the server mismatch)", err)
	}
	if _, err := eb.svc.Restore(ctx, snapA.ID, nil, true, "tester"); err == nil {
		t.Fatal("server B restored server A's backup")
	}
	if got := eb.readKV(appA); len(got) != 0 {
		t.Fatalf("server B's namespace was written: %v", got)
	}

	// On A the same backup still restores fine: diverge the live state, then the plan has
	// exactly the one key to write.
	ea.kv(appA, "note/1", map[string]any{"body": "changed-live"})
	plan, err := ea.svc.PlanRestore(ctx, snapA.ID, nil)
	if err != nil {
		t.Fatalf("server A refused its own backup: %v", err)
	}
	if plan.WouldWrite != 1 || len(plan.Conflicts) != 1 {
		t.Fatalf("server A plan = %+v", plan)
	}

	// A snapshot row re-pointed at a different app on the same server is refused too.
	appB := ea.app("com.example.crossb")
	if _, err := ea.db.Exec(`UPDATE snapshots SET app_id = ? WHERE id = ?`, appB, snapA.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ea.svc.PlanRestore(ctx, snapA.ID, nil); err == nil {
		t.Fatal("a row re-pointed at another app was accepted")
	} else if p := asProblem(err); !strings.Contains(p.Message, "app") {
		t.Fatalf("re-pointed row error = %v (want the app mismatch)", err)
	}
	if _, err := ea.db.Exec(`UPDATE snapshots SET app_id = ? WHERE id = ?`, appA, snapA.ID); err != nil {
		t.Fatal(err)
	}

	// A second row re-using A's object under a different backup id fails the identity check.
	foreignID, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	foreignManifest := map[string]any{}
	for k, v := range snapA.Manifest {
		foreignManifest[k] = v
	}
	fb, _ := json.Marshal(foreignManifest)
	if _, err := ea.db.Exec(`INSERT INTO snapshots (id, app_id, kind, object_hash, consistency, manifest_json,
		pinned, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)`,
		foreignID, appA, snapA.Kind, snapA.ObjectHash, snapA.Consistency, string(fb),
		snapA.CreatedBy, snapA.CreatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")); err != nil {
		t.Fatal(err)
	}
	if _, err := ea.svc.PlanRestore(ctx, foreignID, nil); err == nil {
		t.Fatal("a row re-using the object under a different backup id was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("foreign backup id error = %v", err)
	}
}
