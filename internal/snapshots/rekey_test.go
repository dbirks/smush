package snapshots

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/vault"
)

type vaultBackupEnv struct {
	*env
	keysDir  string
	vaultSvc *vault.Vault
	keySrc   *VaultKeySource
}

func newVaultBackupEnv(t *testing.T) *vaultBackupEnv {
	t.Helper()
	e := newEnv(t)
	dir := t.TempDir()
	keysDir := filepath.Join(dir, "keys")
	key1 := make([]byte, keySize)
	for i := range key1 {
		key1[i] = byte(31 + i)
	}
	writeKeyringFile(t, keysDir, 1, key1)

	vaultSvc, err := vault.Open(e.db, dir, e.clk.Now)
	if err != nil {
		t.Fatalf("vault.Open: %v", err)
	}
	src, err := NewVaultKeySource(dir)
	if err != nil {
		t.Fatalf("NewVaultKeySource: %v", err)
	}
	svc, err := New(Options{
		DB: e.db, Objects: e.objs, Apps: e.apps, Keys: src, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID,
	})
	if err != nil {
		t.Fatalf("snapshots.New: %v", err)
	}
	e.svc = svc
	return &vaultBackupEnv{env: e, keysDir: keysDir, vaultSvc: vaultSvc, keySrc: src}
}

func readPlaintextBackupBytes(t *testing.T, svc *Service, snap *Snapshot) []byte {
	t.Helper()
	dir, path, err := svc.payloadFile(context.Background(), snap)
	if err != nil {
		t.Fatalf("payloadFile(%s): %v", snap.ID, err)
	}
	defer os.RemoveAll(dir)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read payload %s: %v", snap.ID, err)
	}
	return b
}

// insertEncryptedConfigBackup writes a synthetic encrypted config snapshot row sealed with the
// currently active key so tests cover both data and config encrypted backups.
func insertEncryptedConfigBackup(t *testing.T, ve *vaultBackupEnv, appID string, payload []byte) *Snapshot {
	t.Helper()
	ctx := context.Background()
	snapID, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	ident := envIdentity{
		V:        identityVersion,
		ServerID: ve.serverID,
		AppID:    appID,
		BackupID: snapID,
		Kind:     KindConfig,
		Format:   configFormat,
	}
	sealed, err := seal(ctx, ve.keySrc, payload, ident)
	if err != nil {
		t.Fatalf("seal config backup: %v", err)
	}
	hash, err := ve.objs.PutBytes(ctx, sealed, "application/vnd.smush.config-export+encrypted")
	if err != nil {
		t.Fatalf("PutBytes config backup: %v", err)
	}
	manifest := map[string]any{
		"kind":        KindConfig,
		"appUuid":     appID,
		"format":      configFormat,
		"serverId":    ve.serverID,
		"encrypted":   true,
		"keyId":       mustKeyID(ctx, ve.keySrc),
		"plainHash":   objects.Hash(payload),
		"plainSize":   len(payload),
		"storedSize":  len(sealed),
		"objectHash":  hash,
		"createdBy":   "tester",
		"createdAt":   ve.clk.Now().UTC().Format(time.RFC3339Nano),
		"consistency": ConsistencyTransactional,
	}
	snap := &Snapshot{
		ID: snapID, AppID: appID, Kind: KindConfig, ObjectHash: hash,
		Consistency: ConsistencyTransactional, Manifest: manifest, CreatedBy: "tester", CreatedAt: ve.clk.Now(),
	}
	if err := ve.svc.record(ctx, snap); err != nil {
		t.Fatalf("record encrypted config backup: %v", err)
	}
	return snap
}

func TestRekeyBackupsAndKeyRetirement(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ctx := context.Background()

	app1 := ve.app("com.example.rekey1")
	app2 := ve.app("com.example.rekey2")
	ve.kv(app1, "note/1", map[string]any{"body": "v1-app1-state"})
	ve.kv(app2, "note/1", map[string]any{"body": "v1-app2-state"})

	snap1, err := ve.svc.CreateData(ctx, app1, "tester", true)
	if err != nil {
		t.Fatalf("CreateData app1 v1: %v", err)
	}
	ve.clk.Advance(time.Minute)
	snap2, err := ve.svc.CreateData(ctx, app2, "tester", true)
	if err != nil {
		t.Fatalf("CreateData app2 v1: %v", err)
	}
	ve.clk.Advance(time.Minute)
	plainSnap, err := ve.svc.CreateData(ctx, app1, "tester", false)
	if err != nil {
		t.Fatalf("CreateData plaintext: %v", err)
	}
	ve.clk.Advance(time.Minute)
	cfgPlainSnap, err := ve.svc.CreateConfig(ctx, app1, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	ve.clk.Advance(time.Minute)
	encCfgPlain := []byte(`{"format":"smush-config-export-v1","appUuid":"` + app1 + `"}`)
	cfgEncSnap := insertEncryptedConfigBackup(t, ve, app1, encCfgPlain)

	wantSnap1Bytes := readPlaintextBackupBytes(t, ve.svc, snap1)
	wantSnap2Bytes := readPlaintextBackupBytes(t, ve.svc, snap2)
	wantPlainBytes := readPlaintextBackupBytes(t, ve.svc, plainSnap)

	// Retiring v1 while 3 backups (2 data + 1 encrypted config) reference it must fail with CONFLICT.
	err = ve.svc.CheckKeyRetirement(ctx, "master")
	if err == nil {
		t.Fatal("CheckKeyRetirement(master) succeeded with 3 dependent backups")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) || p.Code != httpx.CodeConflict || !strings.Contains(p.Message, "3") {
		t.Fatalf("CheckKeyRetirement(master) = %v, want CONFLICT mentioning count 3", err)
	}

	// Rotate vault key to v2 and create another encrypted backup under v2.
	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatalf("vault.Rotate: %v", err)
	}
	ve.clk.Advance(time.Hour)
	ve.kv(app1, "note/1", map[string]any{"body": "v2-app1-state"})
	ve.kv(app1, "note/2", map[string]any{"body": "added-in-v2"})
	curSnap, err := ve.svc.CreateData(ctx, app1, "tester", true)
	if err != nil {
		t.Fatalf("CreateData app1 v2: %v", err)
	}
	if curSnap.KeyID() != "master.v2" {
		t.Fatalf("post-rotation backup keyId = %q, want master.v2", curSnap.KeyID())
	}
	wantCurBytes := readPlaintextBackupBytes(t, ve.svc, curSnap)

	// v1 still has 3 dependents; v2 has 1.
	if err := ve.svc.CheckKeyRetirement(ctx, "master"); err == nil {
		t.Fatal("CheckKeyRetirement(master) succeeded before re-encryption")
	}
	if err := ve.svc.CheckKeyRetirement(ctx, "master.v2"); err == nil {
		t.Fatal("CheckKeyRetirement(master.v2) succeeded with dependent v2 backup")
	} else if !errors.As(err, &p) || p.Code != httpx.CodeConflict || !strings.Contains(p.Message, "1") {
		t.Fatalf("CheckKeyRetirement(master.v2) = %v, want CONFLICT mentioning count 1", err)
	}

	// Re-encrypt older backups under the active key (master.v2).
	res, err := ve.svc.RekeyBackups(ctx)
	if err != nil {
		t.Fatalf("RekeyBackups: %v", err)
	}
	if res.ActiveKeyID != "master.v2" || res.Checked != 6 || res.Rekeyed != 3 || res.Skipped != 3 {
		t.Fatalf("RekeyResult = %+v, want ActiveKeyID=master.v2 Checked=6 Rekeyed=3 Skipped=3", res)
	}

	// Verify metadata, object refcounts, and idempotency.
	for _, id := range []string{snap1.ID, snap2.ID, cfgEncSnap.ID} {
		updated, err := ve.svc.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		if updated.KeyID() != "master.v2" {
			t.Fatalf("snapshot %s keyId = %q, want master.v2", id, updated.KeyID())
		}
		if got := strAny(updated.Manifest["objectHash"]); got != updated.ObjectHash {
			t.Fatalf("snapshot %s manifest.objectHash = %q, row = %q", id, got, updated.ObjectHash)
		}
		rc, err := ve.objs.Refcount(ctx, updated.ObjectHash)
		if err != nil || rc != 1 {
			t.Fatalf("new object refcount(%s) = (%d, %v), want (1, nil)", updated.ObjectHash, rc, err)
		}
	}
	for _, oldHash := range []string{snap1.ObjectHash, snap2.ObjectHash, cfgEncSnap.ObjectHash} {
		rc, err := ve.objs.Refcount(ctx, oldHash)
		if err != nil || rc != 0 {
			t.Fatalf("old object refcount(%s) = (%d, %v), want (0, nil)", oldHash, rc, err)
		}
	}

	// Retirement check for v1 now passes, and a rerun is a no-op.
	if err := ve.svc.CheckKeyRetirement(ctx, "master"); err != nil {
		t.Fatalf("CheckKeyRetirement(master) after rekey: %v", err)
	}
	res2, err := ve.svc.RekeyBackups(ctx)
	if err != nil {
		t.Fatalf("RekeyBackups rerun: %v", err)
	}
	if res2.Rekeyed != 0 || res2.Skipped != 6 {
		t.Fatalf("idempotent rerun = %+v, want Rekeyed=0 Skipped=6", res2)
	}

	// Retire the v1 key file from disk and verify every backup still restores byte-identically.
	if err := os.Remove(filepath.Join(ve.keysDir, "master.key")); err != nil {
		t.Fatal(err)
	}

	snap1After, err := ve.svc.Get(ctx, snap1.ID)
	if err != nil {
		t.Fatal(err)
	}
	snap2After, err := ve.svc.Get(ctx, snap2.ID)
	if err != nil {
		t.Fatal(err)
	}
	curAfter, err := ve.svc.Get(ctx, curSnap.ID)
	if err != nil {
		t.Fatal(err)
	}
	cfgEncAfter, err := ve.svc.Get(ctx, cfgEncSnap.ID)
	if err != nil {
		t.Fatal(err)
	}

	if got := readPlaintextBackupBytes(t, ve.svc, snap1After); !bytes.Equal(got, wantSnap1Bytes) {
		t.Fatalf("snap1 payload changed after rekey+retire (%d vs %d bytes)", len(got), len(wantSnap1Bytes))
	}
	if got := readPlaintextBackupBytes(t, ve.svc, snap2After); !bytes.Equal(got, wantSnap2Bytes) {
		t.Fatalf("snap2 payload changed after rekey+retire (%d vs %d bytes)", len(got), len(wantSnap2Bytes))
	}
	if got := readPlaintextBackupBytes(t, ve.svc, curAfter); !bytes.Equal(got, wantCurBytes) {
		t.Fatalf("curSnap payload changed after retire (%d vs %d bytes)", len(got), len(wantCurBytes))
	}
	if got := readPlaintextBackupBytes(t, ve.svc, plainSnap); !bytes.Equal(got, wantPlainBytes) {
		t.Fatalf("plaintext backup changed (%d vs %d bytes)", len(got), len(wantPlainBytes))
	}

	// Mutate live app1 state, then Restore snap1 (originally created under v1) and verify exact KV state.
	ve.kv(app1, "note/1", map[string]any{"body": "mutated-before-restore"})
	ve.clk.Advance(time.Minute)
	if _, err := ve.svc.Restore(ctx, snap1.ID, nil, true, "tester"); err != nil {
		t.Fatalf("Restore(snap1) after v1 retirement: %v", err)
	}
	gotKV := ve.readKV(app1)
	if gotKV["note/1"] != `{"body":"v1-app1-state"}` || len(gotKV) != 1 {
		t.Fatalf("app1 KV after Restore(snap1) = %v, want only note/1=v1-app1-state", gotKV)
	}

	// Unencrypted config backup still opens cleanly.
	if exp, err := ve.svc.ConfigExport(ctx, cfgPlainSnap.ID); err != nil || exp["appUuid"] != app1 {
		t.Fatalf("ConfigExport after retire = (%v, %v)", exp["appUuid"], err)
	}

	// Encrypted config backup opens under master.v2 with byte-identical plaintext.
	rawEncCfg, err := ve.objs.ReadAll(ctx, cfgEncAfter.ObjectHash, ve.svc.maxObject)
	if err != nil {
		t.Fatal(err)
	}
	gotCfgPlain, gotKeyID, _, err := openEnvelope(ctx, ve.keySrc, rawEncCfg, ve.svc.maxObject)
	if err != nil {
		t.Fatalf("openEnvelope encrypted config after retire: %v", err)
	}
	if gotKeyID != "master.v2" || !bytes.Equal(gotCfgPlain, encCfgPlain) {
		t.Fatalf("encrypted config after retire: key=%q plain=%q, want master.v2 / %q", gotKeyID, gotCfgPlain, encCfgPlain)
	}
}

func TestRekeyBackupsCrashRecovery(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ctx := context.Background()

	app := ve.app("com.example.crashrekey")
	ve.kv(app, "k/1", map[string]any{"v": 1})
	b1, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	ve.clk.Advance(time.Minute)
	ve.kv(app, "k/2", map[string]any{"v": 2})
	b2, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	wantB1 := readPlaintextBackupBytes(t, ve.svc, b1)
	wantB2 := readPlaintextBackupBytes(t, ve.svc, b2)

	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate a crash right after writing/fsyncing/renaming the new object file for b1,
	// before the SQLite metadata transaction runs.
	crashErr := errors.New("simulated crash between file rename and metadata update")
	var stagedHash string
	hookCalled := 0
	_, err = ve.svc.rekeyBackupsWithHook(ctx, func(_ context.Context, snapID, oldHash, newHash string) error {
		hookCalled++
		if snapID != b1.ID || oldHash != b1.ObjectHash {
			t.Fatalf("unexpected hook args: snapID=%s oldHash=%s", snapID, oldHash)
		}
		if _, serr := os.Stat(ve.objs.Path(newHash)); serr != nil {
			t.Fatalf("new object file %s missing before metadata hook: %v", newHash, serr)
		}
		stagedHash = newHash
		return crashErr
	})
	if !errors.Is(err, crashErr) {
		t.Fatalf("rekeyBackupsWithHook err = %v, want %v", err, crashErr)
	}
	if hookCalled != 1 || stagedHash == "" {
		t.Fatalf("hookCalled=%d stagedHash=%q", hookCalled, stagedHash)
	}

	// Snapshot row must still point to oldHash and keyId=master, and remain readable/restorable.
	b1AfterCrash, err := ve.svc.Get(ctx, b1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if b1AfterCrash.ObjectHash != b1.ObjectHash || b1AfterCrash.KeyID() != "master" {
		t.Fatalf("crash corrupted metadata: hash=%s key=%s", b1AfterCrash.ObjectHash, b1AfterCrash.KeyID())
	}
	if got := readPlaintextBackupBytes(t, ve.svc, b1AfterCrash); !bytes.Equal(got, wantB1) {
		t.Fatal("backup b1 unreadable or altered after crash")
	}
	if _, err := ve.svc.PlanRestore(ctx, b1.ID, nil); err != nil {
		t.Fatalf("PlanRestore(b1) after crash: %v", err)
	}

	// Rerun completes re-encryption cleanly for both backups.
	res, err := ve.svc.RekeyBackups(ctx)
	if err != nil {
		t.Fatalf("RekeyBackups recovery rerun: %v", err)
	}
	if res.Rekeyed != 2 || res.Checked != 2 || res.Skipped != 0 {
		t.Fatalf("recovery RekeyResult = %+v, want Rekeyed=2 Checked=2 Skipped=0", res)
	}
	if err := ve.svc.CheckKeyRetirement(ctx, "master"); err != nil {
		t.Fatalf("CheckKeyRetirement(master) after recovery: %v", err)
	}
	if err := os.Remove(filepath.Join(ve.keysDir, "master.key")); err != nil {
		t.Fatal(err)
	}

	b1Final, err := ve.svc.Get(ctx, b1.ID)
	if err != nil {
		t.Fatal(err)
	}
	b2Final, err := ve.svc.Get(ctx, b2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := readPlaintextBackupBytes(t, ve.svc, b1Final); !bytes.Equal(got, wantB1) {
		t.Fatal("b1 payload mismatch after recovery")
	}
	if got := readPlaintextBackupBytes(t, ve.svc, b2Final); !bytes.Equal(got, wantB2) {
		t.Fatal("b2 payload mismatch after recovery")
	}
	if _, err := ve.svc.Restore(ctx, b1.ID, nil, true, "tester"); err != nil {
		t.Fatalf("Restore(b1) after recovery+retire: %v", err)
	}
	if gotKV := ve.readKV(app); gotKV["k/1"] != `{"v":1}` || len(gotKV) != 1 {
		t.Fatalf("KV after Restore(b1) = %v", gotKV)
	}

	// Rerun again: completely idempotent (the two rekeyed backups plus the pre-restore backup).
	res2, err := ve.svc.RekeyBackups(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res2.Rekeyed != 0 || res2.Skipped != 3 || res2.Checked != 3 {
		t.Fatalf("idempotent rerun = %+v, want Rekeyed=0 Skipped=3 Checked=3", res2)
	}
}

func TestRekeyBackupsMultiRotation(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ctx := context.Background()

	app := ve.app("com.example.multirotate")
	ve.kv(app, "step", "one")
	b1, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	want1 := readPlaintextBackupBytes(t, ve.svc, b1)

	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	ve.clk.Advance(time.Minute)
	ve.kv(app, "step", "two")
	b2, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	want2 := readPlaintextBackupBytes(t, ve.svc, b2)

	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	ve.clk.Advance(time.Minute)
	ve.kv(app, "step", "three")
	b3, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	want3 := readPlaintextBackupBytes(t, ve.svc, b3)

	res, err := ve.svc.RekeyBackups(ctx)
	if err != nil {
		t.Fatalf("RekeyBackups: %v", err)
	}
	if res.ActiveKeyID != "master.v3" || res.Rekeyed != 2 || res.Skipped != 1 {
		t.Fatalf("RekeyResult = %+v, want master.v3 Rekeyed=2 Skipped=1", res)
	}
	for _, oldKey := range []string{"master", "master.v2"} {
		if err := ve.svc.CheckKeyRetirement(ctx, oldKey); err != nil {
			t.Fatalf("CheckKeyRetirement(%s): %v", oldKey, err)
		}
	}
	for _, fname := range []string{"master.key", "master.v2.key"} {
		if err := os.Remove(filepath.Join(ve.keysDir, fname)); err != nil {
			t.Fatal(err)
		}
	}
	for i, tc := range []struct {
		id   string
		want []byte
	}{{b1.ID, want1}, {b2.ID, want2}, {b3.ID, want3}} {
		snap, err := ve.svc.Get(ctx, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		if got := readPlaintextBackupBytes(t, ve.svc, snap); !bytes.Equal(got, tc.want) {
			t.Fatalf("backup %d payload mismatch after retiring v1 and v2", i+1)
		}
	}
}

// TestCheckKeyRetirementStatusIsNotInternalError renders the retirement-blocking error the way the
// API middleware would do, passing the error to httpx.WriteError, to pin that dependents still on
// the key surface as a mapped 409 CONFLICT. The code used to be the string "FAILED_PRECONDITION",
// which httpx.Status does not know and therefore rendered as a 500 with an "internal error" body.
func TestCheckKeyRetirementStatusIsNotInternalError(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ctx := context.Background()

	app := ve.app("com.example.retire.status")
	ve.kv(app, "note/1", map[string]any{"body": "depends on v1"})
	if _, err := ve.svc.CreateData(ctx, app, "tester", true); err != nil {
		t.Fatal(err)
	}
	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatal(err)
	}

	err := ve.svc.CheckKeyRetirement(ctx, "master")
	p := asProblem(err)
	if p.Code != httpx.CodeConflict {
		t.Fatalf("CheckKeyRetirement(master) code = %q, want %q", p.Code, httpx.CodeConflict)
	}
	if status := httpx.Status(p.Code); status != http.StatusConflict {
		t.Fatalf("httpx.Status(%s) = %d, want %d", p.Code, status, http.StatusConflict)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/backups/keys/master", nil)
	req = req.WithContext(httpx.WithRequestID(req.Context(), "req-fake-1"))
	httpx.WriteError(rec, req, err)

	if rec.Code == http.StatusInternalServerError {
		t.Fatalf("status = 500, want a mapped status; body %s", rec.Body.String())
	}
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "CONFLICT") || !strings.Contains(body, "1 stored backup") {
		t.Fatalf("body = %s, want CONFLICT problem naming the dependent count", body)
	}
}

func TestRekeyBackupsMissingOldKeyFailsCleanly(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ctx := context.Background()

	app := ve.app("com.example.missingold")
	ve.kv(app, "k", "v")
	b1, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(ve.keysDir, "master.key")); err != nil {
		t.Fatal(err)
	}

	if err := ve.svc.CheckKeyRetirement(ctx, "master"); err == nil {
		t.Fatal("CheckKeyRetirement succeeded while backup still references master")
	}
	if _, err := ve.svc.RekeyBackups(ctx); err == nil {
		t.Fatal("RekeyBackups succeeded with missing master.key")
	} else if p := asProblem(err); p.Code != httpx.CodeUnavailable {
		t.Fatalf("RekeyBackups err = %v, want UNAVAILABLE", err)
	}

	after, err := ve.svc.Get(ctx, b1.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ObjectHash != b1.ObjectHash || after.KeyID() != "master" {
		t.Fatalf("metadata changed on failed rekey: hash=%s key=%s", after.ObjectHash, after.KeyID())
	}
}
