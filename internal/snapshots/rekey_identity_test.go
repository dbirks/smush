package snapshots

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// rekeyIdentBase returns a real encrypted data backup taken by this server together with the
// identity bound into its envelope, so the identity checks run on genuine sealed material instead
// of on a hand-claimed identity.
func rekeyIdentBase(t *testing.T) (*env, *Snapshot, envIdentity) {
	t.Helper()
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.rekeyidentity")
	e.kv(app, "note/1", map[string]any{"body": "identity-under-test"})
	snap, err := e.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}
	raw, err := e.objs.ReadAll(ctx, snap.ObjectHash, e.svc.maxObject)
	if err != nil {
		t.Fatal(err)
	}
	_, _, ident, err := openEnvelope(ctx, e.keys, raw, e.svc.maxObject)
	if err != nil {
		t.Fatalf("openEnvelope: %v", err)
	}
	if ident.ServerID != e.serverID || ident.AppID != app || ident.BackupID != snap.ID {
		t.Fatalf("sealed identity = %+v, want server %s app %s backup %s", ident, e.serverID, app, snap.ID)
	}
	return e, snap, ident
}

// rekeyIdentCopy returns a copy of a snapshot row with its own manifest, so a test can mutate the
// row without disturbing the original.
func rekeyIdentCopy(snap *Snapshot) *Snapshot {
	cp := *snap
	cp.Manifest = map[string]any{}
	for k, v := range snap.Manifest {
		cp.Manifest[k] = v
	}
	return &cp
}

// identWith returns the base identity with the named binding replaced; the zero-ish fields keep
// their honest values so only one thing disagrees per case.
func identWith(base envIdentity, serverID, appID, backupID, kind, format string) envIdentity {
	id := base
	if serverID != "" {
		id.ServerID = serverID
	}
	if appID != "" {
		id.AppID = appID
	}
	if backupID != "" {
		id.BackupID = backupID
	}
	if kind != "" {
		id.Kind = kind
	}
	if format != "" {
		id.Format = format
	}
	return id
}

type identityCase struct {
	name string
	snap *Snapshot
	id   envIdentity
	// wantCode is "" when the identity must be accepted.
	wantCode string
}

func runIdentityCases(t *testing.T, e *env, cases []identityCase) {
	t.Helper()
	ctx := context.Background()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := e.svc.verifyRekeyIdentity(ctx, tc.snap, tc.id)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("verifyRekeyIdentity refused a matching identity: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("verifyRekeyIdentity accepted a mismatched identity (%s)", tc.name)
			}
			if p := asProblem(err); p.Code != tc.wantCode {
				t.Fatalf("error = %v, want %s", err, tc.wantCode)
			}
		})
	}
}

// TestVerifyRekeyIdentityAppScoped covers the app-scoped branch of verifyRekeyIdentity, which
// delegates to checkIdentity: every disagreeing binding must be refused with INCOMPATIBLE, and the
// honest identity must pass so the guard does not block ordinary rekeying. The unauthenticated
// serverId hint in the manifest is NOT authoritative, so a stale hint still passes.
func TestVerifyRekeyIdentityAppScoped(t *testing.T) {
	e, snap, ident := rekeyIdentBase(t)
	otherApp := e.app("com.example.rekeyidentity-other")
	otherID := mustServerID(t)

	other := rekeyIdentCopy(snap)
	other.AppID = otherApp
	other.Manifest["appUuid"] = otherApp

	otherKind := rekeyIdentCopy(snap)
	otherKind.Kind = KindConfig
	otherKind.Manifest["kind"] = KindConfig

	staleHint := rekeyIdentCopy(snap)
	staleHint.Manifest["serverId"] = "server-b"

	runIdentityCases(t, e, []identityCase{
		{"honest identity passes", snap, ident, ""},
		{"stale manifest server hint still passes", staleHint, ident, ""},
		{"sealed on another server", snap, identWith(ident, "server-b", "", "", "", ""), httpx.CodeIncompatible},
		{"belongs to another app", snap, identWith(ident, "", otherApp, "", "", ""), httpx.CodeIncompatible},
		{"carries another backup's identity", snap, identWith(ident, "", "", otherID, "", ""), httpx.CodeIncompatible},
		{"payload kind disagrees with the row", snap, identWith(ident, "", "", "", KindConfig, ""), httpx.CodeIncompatible},
		{"payload format disagrees with the row", snap, identWith(ident, "", "", "", "", configFormat), httpx.CodeIncompatible},
		{"row re-pointed at another app", other, ident, httpx.CodeIncompatible},
		{"row re-pointed at another kind", otherKind, ident, httpx.CodeIncompatible},
	})
}

// TestVerifyRekeyIdentityServerLevel covers the branch a rekey takes when the snapshot row has no
// app id — the shape left behind by snapshots.app_id ON DELETE SET NULL once an app is removed.
// Server, backup id and kind stay binding, and the manifest's appUuid/format hints are refused when
// they disagree with the authenticated envelope.
func TestVerifyRekeyIdentityServerLevel(t *testing.T) {
	e, snap, ident := rekeyIdentBase(t)
	otherApp := e.app("com.example.rekeyidentity-other")

	base := rekeyIdentCopy(snap)
	base.AppID = ""

	badApp := rekeyIdentCopy(base)
	badApp.Manifest["appUuid"] = otherApp

	badFormat := rekeyIdentCopy(base)
	badFormat.Manifest["format"] = configFormat

	noHints := rekeyIdentCopy(base)
	delete(noHints.Manifest, "appUuid")
	delete(noHints.Manifest, "format")

	runIdentityCases(t, e, []identityCase{
		{"honest identity passes", base, ident, ""},
		{"sealed on another server", base, identWith(ident, "server-b", "", "", "", ""), httpx.CodeIncompatible},
		{"carries another backup's identity", base, identWith(ident, "", "", mustServerID(t), "", ""), httpx.CodeIncompatible},
		{"payload kind disagrees with the row", base, identWith(ident, "", "", "", KindConfig, ""), httpx.CodeIncompatible},
		{"manifest names another app", badApp, ident, httpx.CodeIncompatible},
		{"manifest names another format", badFormat, ident, httpx.CodeIncompatible},
		{"manifest carries no app hint", noHints, ident, ""},
	})
}

// TestVerifyRekeyIdentityMessageShape pins what an operator sees on a refusal: the message names
// the refused backup and the disagreeing value, and the code maps to a 422 rather than a 500, so a
// refused rekey is not reported as a server bug.
func TestVerifyRekeyIdentityMessageShape(t *testing.T) {
	e, snap, ident := rekeyIdentBase(t)
	ctx := context.Background()

	err := e.svc.verifyRekeyIdentity(ctx, rekeyIdentCopy(snap), identWith(ident, "server-b", "", "", "", ""))
	if err == nil {
		t.Fatal("verifyRekeyIdentity accepted a foreign-server identity")
	}
	p := asProblem(err)
	if !strings.Contains(p.Message, snap.ID) {
		t.Fatalf("message %q, want it to name the refused backup", p.Message)
	}
	if !strings.Contains(p.Message, "server-b") {
		t.Fatalf("message %q, want it to name the server the backup came from", p.Message)
	}
	if status := httpx.Status(p.Code); status != http.StatusUnprocessableEntity {
		t.Fatalf("status for %s = %d, want %d", p.Code, status, http.StatusUnprocessableEntity)
	}
	if httpx.Status(p.Code) == http.StatusInternalServerError {
		t.Fatalf("code %s maps to 500", p.Code)
	}
}

// TestRekeyBackupsServerLevelRowPassesAndRefuses drives verifyRekeyIdentity's no-app-id branch
// through a real RekeyBackups pass: a backup whose app was deleted (row app_id set to NULL by the
// schema) still re-keys under the active version, while the same shape with a manifest naming a
// different app is refused and left byte-identical.
func TestRekeyBackupsServerLevelRowPassesAndRefuses(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ctx := context.Background()

	app := ve.app("com.example.rekeyidentity.appdeleted")
	ve.kv(app, "note/1", map[string]any{"body": "survives-app-deletion"})
	snap, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}
	ve.clk.Advance(time.Minute)
	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatalf("vault.Rotate: %v", err)
	}

	// Remove the app row: the schema sets snapshots.app_id to NULL, which is the shape the
	// server-level branch of verifyRekeyIdentity exists to handle.
	if _, err := ve.db.Exec(`DELETE FROM apps WHERE id = ?`, app); err != nil {
		t.Fatalf("delete app row: %v", err)
	}
	var nullApp any
	if err := ve.db.QueryRow(`SELECT app_id FROM snapshots WHERE id = ?`, snap.ID).Scan(&nullApp); err != nil {
		t.Fatal(err)
	}
	if nullApp != nil {
		t.Fatalf("snapshots.app_id = %v, want NULL after the app row was deleted", nullApp)
	}

	res, err := ve.svc.RekeyBackups(ctx)
	if err != nil {
		t.Fatalf("RekeyBackups refused a backup whose app row was deleted: %v", err)
	}
	if res.Rekeyed != 1 || res.Skipped != 0 {
		t.Fatalf("RekeyResult = %+v, want Rekeyed=1 Skipped=0", res)
	}
	after, err := ve.svc.Get(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.KeyID() != "master.v2" || after.AppID != "" {
		t.Fatalf("re-keyed row = app %q keyId %q, want app \"\" keyId master.v2", after.AppID, after.KeyID())
	}
	if strAny(after.Manifest["appUuid"]) != app {
		t.Fatalf("manifest appUuid = %q, want the original app %s", strAny(after.Manifest["appUuid"]), app)
	}
	if rc, err := ve.objs.Refcount(ctx, snap.ObjectHash); err != nil || rc != 0 {
		t.Fatalf("old object refcount(%s) = (%d, %v), want (0, nil)", snap.ObjectHash, rc, err)
	}

	// The same row with a manifest that names a different app is refused: the payload is genuine,
	// but the row no longer says where it belongs.
	fresh := mustServerID(t)
	repointed, err := ve.svc.Get(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	repointed.Manifest["appUuid"] = fresh
	manifestBytes, err := json.Marshal(repointed.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ve.db.Exec(`UPDATE snapshots SET manifest_json = ? WHERE id = ?`,
		string(manifestBytes), snap.ID); err != nil {
		t.Fatalf("re-point manifest appUuid: %v", err)
	}
	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatalf("vault.Rotate: %v", err)
	}
	res, err = ve.svc.RekeyBackups(ctx)
	if err == nil {
		t.Fatal("RekeyBackups re-keyed a server-level row whose manifest names another app")
	}
	if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("RekeyBackups error = %v, want INCOMPATIBLE", err)
	}
	if res.FailedBackupID != snap.ID {
		t.Fatalf("FailedBackupID = %q, want %s", res.FailedBackupID, snap.ID)
	}
	if res.Rekeyed != 0 {
		t.Fatalf("Rekeyed = %d after a refused pass, want 0", res.Rekeyed)
	}
	stopped, err := ve.svc.Get(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stopped.KeyID() != "master.v2" || stopped.ObjectHash != after.ObjectHash {
		t.Fatalf("refused row changed: keyId=%q hash=%s, want master.v2 / %s",
			stopped.KeyID(), stopped.ObjectHash, after.ObjectHash)
	}
}

// TestRekeyBackupsRefusesCopiedIdentity drives the refusal through a real RekeyBackups pass: a
// backup sealed by another server is refused with INCOMPATIBLE, the pass reports how far it got,
// the refused row keeps the key and object it arrived with, and the old key cannot be retired while
// the refused backup still depends on it.
func TestRekeyBackupsRefusesCopiedIdentity(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ctx := context.Background()

	app := ve.app("com.example.rekeyidentity.e2e")
	ve.kv(app, "note/1", map[string]any{"body": "rekeyed-under-v2"})
	own, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}

	// A service that believes it is a different server takes a backup of the same app under the
	// same (still active) key version: only the envelope identity tells the two apart.
	foreignSvc, err := New(Options{
		DB: ve.db, Objects: ve.objs, Apps: ve.apps, Keys: ve.keySrc, Generations: ve.gens,
		Audit: audit.New(ve.db, ve.clk.Now), Now: ve.clk.Now, ServerID: mustServerID(t),
	})
	if err != nil {
		t.Fatalf("New(foreign service): %v", err)
	}
	ve.clk.Advance(time.Minute)
	copied, err := foreignSvc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData on the foreign service: %v", err)
	}

	ve.clk.Advance(time.Minute)
	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatalf("vault.Rotate: %v", err)
	}

	res, err := ve.svc.RekeyBackups(ctx)
	if err == nil {
		t.Fatal("RekeyBackups re-keyed a backup sealed with another server's identity")
	}
	if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("RekeyBackups error = %v, want INCOMPATIBLE", err)
	}
	if res == nil {
		t.Fatal("RekeyBackups returned no partial progress")
	}
	if res.Rekeyed != 1 || res.FailedBackupID != copied.ID {
		t.Fatalf("partial progress = %+v, want Rekeyed=1 FailedBackupID=%s", res, copied.ID)
	}

	copiedAfter, err := ve.svc.Get(ctx, copied.ID)
	if err != nil {
		t.Fatal(err)
	}
	if copiedAfter.KeyID() != "master" || copiedAfter.ObjectHash != copied.ObjectHash {
		t.Fatalf("refused backup changed: keyId=%q hash=%s, want master / %s",
			copiedAfter.KeyID(), copiedAfter.ObjectHash, copied.ObjectHash)
	}
	ownAfter, err := ve.svc.Get(ctx, own.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ownAfter.KeyID() != "master.v2" {
		t.Fatalf("honest backup keyId = %q, want master.v2", ownAfter.KeyID())
	}

	// The refused envelope is untouched: it still decrypts and still names the other server.
	raw, err := ve.objs.ReadAll(ctx, copied.ObjectHash, ve.svc.maxObject)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, id, err := openEnvelope(ctx, ve.keySrc, raw, ve.svc.maxObject); err != nil {
		t.Fatalf("openEnvelope after the refused rekey: %v", err)
	} else if id.ServerID == ve.serverID {
		t.Fatalf("identity = %+v, want a server id other than this server", id)
	}

	// Retirement stays blocked while the refused backup depends on the old key.
	if err := ve.svc.CheckKeyRetirement(ctx, "master"); err == nil {
		t.Fatal("CheckKeyRetirement passed while a refused backup still depends on the old key")
	}

	// The guard is not rekey-only: restoring the refused backup on this server is refused too.
	if _, err := ve.svc.Restore(ctx, copied.ID, nil, true, "tester"); err == nil {
		t.Fatal("Restore applied a backup sealed with another server's identity")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("Restore error = %v, want INCOMPATIBLE", err)
	}
}

// TestRekeyBackupsRefusesBorrowedIdentityRow covers a row that re-uses a genuine object under a
// different backup id: the payload authenticates, but it names another backup, so the pass stops
// before it writes anything for that row.
func TestRekeyBackupsRefusesBorrowedIdentityRow(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ctx := context.Background()

	app := ve.app("com.example.rekeyidentity.row")
	ve.kv(app, "note/1", map[string]any{"body": "row-under-test"})
	own, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData: %v", err)
	}

	// Insert the borrowed row first in the rekey order so it is the first candidate the pass sees.
	borrowedID := mustServerID(t)
	manifest := rekeyIdentCopy(own)
	manifest.ID = borrowedID
	manifest.CreatedAt = own.CreatedAt.Add(-time.Minute)
	if err := ve.svc.record(ctx, manifest); err != nil {
		t.Fatalf("record borrowed row: %v", err)
	}

	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatalf("vault.Rotate: %v", err)
	}
	res, err := ve.svc.RekeyBackups(ctx)
	if err == nil {
		t.Fatal("RekeyBackups re-keyed a row re-using another backup's identity")
	}
	if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("RekeyBackups error = %v, want INCOMPATIBLE", err)
	}
	if res.FailedBackupID != borrowedID {
		t.Fatalf("FailedBackupID = %q, want the borrowed row %s", res.FailedBackupID, borrowedID)
	}
	if res.Rekeyed != 0 {
		t.Fatalf("Rekeyed = %d, want the pass to stop at the borrowed row", res.Rekeyed)
	}

	borrowed, err := ve.svc.Get(ctx, borrowedID)
	if err != nil {
		t.Fatal(err)
	}
	if borrowed.ObjectHash != own.ObjectHash || borrowed.KeyID() != "master" {
		t.Fatalf("borrowed row changed on a refused rekey: hash=%s keyId=%s", borrowed.ObjectHash, borrowed.KeyID())
	}
	// The pass stopped at the borrowed row, so the honest backup is untouched as well.
	ownAfter, err := ve.svc.Get(ctx, own.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ownAfter.KeyID() != "master" {
		t.Fatalf("honest backup keyId = %q, want it untouched at master", ownAfter.KeyID())
	}
}
