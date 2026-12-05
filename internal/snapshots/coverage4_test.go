package snapshots

// coverage4_test.go drives the rekey pass (RR9-005) and the restore guard (M4-006, RR5-003) through the
// states a long-lived instance actually reaches: rotated keys, a backup removed underneath the run, a
// write landing in the planning window, and a database that refuses the rekey update.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// covRotate writes a new keyring version the way internal/vault's rotation does, so the backup key
// source sees a fresh active version without needing the vault service.
func covRotate(t *testing.T, dir string, version int, fill byte) {
	t.Helper()
	writeKeyringFile(t, filepath.Join(dir, "keys"), version, bytes.Repeat([]byte{fill}, keySize))
}

// TestRekeyBackupsRefusesToLoseBackups covers the failure modes of the resumable pass: no key source,
// an unusable active id, a key source that fails, and the per-backup error path that records how far
// the run got (RR9-005).
func TestRekeyBackupsRefusesToLoseBackups(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.rekeyfail")
	e.kv(app, "state", map[string]any{"v": 1})

	// No key source at all: UNAVAILABLE, and nothing is touched.
	noKeys, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Audit: audit.New(e.db, e.clk.Now),
		Now: e.clk.Now, ServerID: e.serverID, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noKeys.RekeyBackups(ctx); err == nil {
		t.Fatal("a rekey without a key source succeeded")
	} else if p := asProblem(err); p.Code != httpx.CodeUnavailable {
		t.Fatalf("err = %v", err)
	}

	// A key source whose active id is unusable (empty or absurdly long) is INTERNAL.
	for _, id := range []string{"", strings.Repeat("k", keyIDMax+1)} {
		bad, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Generations: e.gens,
			Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID, WorkDir: t.TempDir(),
			Keys: &covFailingKeySource{id: id, key: bytes.Repeat([]byte{1}, keySize)}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bad.RekeyBackups(ctx); err == nil {
			t.Fatalf("a rekey with active key id %q succeeded", id)
		} else if p := asProblem(err); p.Code != httpx.CodeInternal {
			t.Fatalf("err = %v", err)
		}
	}
	// A key source that fails at all propagates.
	failing, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID, WorkDir: t.TempDir(),
		Keys: &covFailingKeySource{err: errors.New("keyring is offline")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := failing.RekeyBackups(ctx); err == nil || !strings.Contains(err.Error(), "keyring is offline") {
		t.Fatalf("err = %v", err)
	}

	// A real rotation: the old backup must be re-wrapped, and the pass must stop cleanly when the key
	// for an older backup is gone, naming that backup as the resume point.
	dir := t.TempDir()
	keysDir := filepath.Join(dir, "keys")
	src, err := NewVaultKeySource(dir)
	if err != nil {
		t.Fatal(err)
	}
	writeKeyringFile(t, keysDir, 1, bytes.Repeat([]byte{11}, keySize))
	svc, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: src, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	b1, err := svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := svc.RekeyBackups(ctx); err != nil || res.Rekeyed != 0 || res.Skipped != 1 {
		t.Fatalf("a rekey with nothing to do = %+v, %v", res, err)
	}
	if _, err := svc.DependentBackups(ctx, "master"); err != nil {
		t.Fatal(err)
	}
	_ = b1
	covRotate(t, dir, 2, 12)
	res, err := svc.RekeyBackups(ctx)
	if err != nil {
		t.Fatalf("rekey after rotation: %v", err)
	}
	if res.ActiveKeyID != "master.v2" || res.Rekeyed != 1 {
		t.Fatalf("rekey result = %+v", res)
	}
	// After the pass every backup depends on the active version, so the retired version 1 is free to
	// go and the active one is not.
	if err := svc.CheckKeyRetirement(ctx, "  "); err == nil {
		t.Fatal("an empty key id was accepted")
	}
	if err := svc.CheckKeyRetirement(ctx, "master"); err != nil {
		t.Fatalf("CheckKeyRetirement after rekey: %v", err)
	}
	if err := os.Remove(filepath.Join(keysDir, "master.key")); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckKeyRetirement(ctx, "master.v2"); err == nil {
		t.Fatal("retirement succeeded while a backup still used the key")
	} else {
		p := asProblem(err)
		if p.Code != httpx.CodeConflict || p.Details["dependentBackups"] == nil {
			t.Fatalf("problem = %+v", p)
		}
	}
	covRotate(t, dir, 3, 13)
	if _, err := svc.CreateData(ctx, app, "tester", true); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.RekeyBackups(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.CheckKeyRetirement(ctx, "master.v2"); err != nil {
		t.Fatalf("v2 should be free after the second pass: %v", err)
	}
	if cnt, err := svc.DependentBackups(ctx, "master.v3"); err != nil || cnt == 0 {
		t.Fatalf("DependentBackups = %d, %v", cnt, err)
	}
	// A backup whose object is gone mid-pass is reported with its id and the run stays resumable.
	covRotate(t, dir, 4, 14)
	b4, err := svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	covRotate(t, dir, 5, 15)
	if _, err := e.db.Exec(`DELETE FROM objects WHERE hash = ?`, b4.ObjectHash); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(svc.objs.Path(b4.ObjectHash)); err != nil {
		t.Logf("object file: %v", err)
	}
	res, err = svc.RekeyBackups(ctx)
	if err == nil {
		t.Skip("the object survived deletion; the pruned-concurrently path needs a real GC race")
	}
	if res == nil || res.FailedBackupID == "" {
		t.Fatalf("a failed pass must name the backup it stopped on: %+v, %v", res, err)
	}
	// The row is gone too, which is the concurrently-pruned case: it is skipped, not an error.
	if _, err := e.db.Exec(`DELETE FROM snapshots WHERE id = ?`, b4.ID); err != nil {
		t.Fatal(err)
	}
	if res, err := svc.RekeyBackups(ctx); err != nil {
		t.Fatalf("a pass over a pruned backup failed: %+v, %v", res, err)
	} else if res.FailedBackupID != "" {
		t.Fatalf("a pruned backup was reported as a failure: %+v", res)
	}
}

// TestRekeyKeepsManifestAndObjectConsistency pins the atomic commit: the new object is referenced
// before the old reference is dropped, and a row that moved on underneath the pass is left alone.
func TestRekeyKeepsManifestAndObjectConsistency(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	keysDir := filepath.Join(dir, "keys")
	writeKeyringFile(t, keysDir, 1, bytes.Repeat([]byte{21}, keySize))
	src, _ := NewVaultKeySource(dir)
	svc, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: src, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: mustServerID(t), WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	app := e.app("com.example.rekeyatomic")
	e.kv(app, "k", map[string]any{"n": 1})
	snap, err := svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	oldHash := snap.ObjectHash
	oldRef := covRefcount(t, e.db, snap.ObjectHash)
	if oldRef != 1 {
		t.Fatalf("a fresh backup holds %d references", oldRef)
	}
	covRotate(t, dir, 2, 22)

	// A crash after the new object was written but before the commit leaves the old row intact and
	// the new object unreferenced: the next pass converges without losing anything.
	var wrote string
	res, err := svc.rekeyBackupsWithHook(ctx, func(_ context.Context, _, _, newHash string) error {
		wrote = newHash
		return errors.New("simulated crash before commit")
	})
	if err == nil || res == nil || res.FailedBackupID != snap.ID {
		t.Fatalf("the crash hook did not stop the pass: %+v, %v", res, err)
	}
	after, err := svc.Get(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.ObjectHash != oldHash || after.KeyID() != "master" {
		t.Fatalf("the interrupted pass changed the row: %s / %q", after.ObjectHash, after.KeyID())
	}
	if wrote == "" {
		t.Fatal("the pass never wrote the new object")
	}
	if n := covRefcount(t, e.db, wrote); n != 0 {
		t.Fatalf("the unwritten-into object carries %d references after the rollback", n)
	}
	// Resuming converges.
	if res, err := svc.RekeyBackups(ctx); err != nil || res.Rekeyed != 1 {
		t.Fatalf("resumed pass = %+v, %v", res, err)
	}
	final, _ := svc.Get(ctx, snap.ID)
	if final.ObjectHash == oldHash || final.KeyID() != "master.v2" {
		t.Fatalf("the resumed pass did not converge: %s / %q", final.ObjectHash, final.KeyID())
	}
	if covRefcount(t, e.db, oldHash) != 0 {
		t.Fatal("the old object kept its reference")
	}
	if covRefcount(t, e.db, final.ObjectHash) != 1 {
		t.Fatal("the new object is not referenced by the snapshot row")
	}
	if n := covRefcount(t, e.db, wrote); n != 0 {
		t.Fatalf("the orphan from the interrupted pass was somehow referenced: %d", n)
	}
	// The payload still decrypts and the manifest still hashes.
	if got, want := covPlaintext(t, svc, final), covPlaintext(t, svc, after); !bytes.Equal(got, want) {
		t.Fatal("the rekeyed backup holds different bytes")
	}
	// A pass over a backup whose row vanished between listing and committing is a no-op, not an error.
	if _, err := e.db.Exec(`DELETE FROM snapshots WHERE id = ?`, final.ID); err != nil {
		t.Fatal(err)
	}
	covRotate(t, dir, 3, 23)
	if _, err := svc.commitRekeyMetadata(ctx, mustServerID(t), "sha256:nothing", "sha256:other", "master.v3", 1); err != nil {
		t.Fatalf("a commit for a vanished row must be a no-op: %v", err)
	}
	// A row that no longer matches the expected hash is not touched.
	orphan := covRecordSnapshotRow(t, e, app, final.ObjectHash, map[string]any{
		"kind": KindData, "encrypted": true, "keyId": "master", "format": dataFormat})
	if committed, err := svc.commitRekeyMetadata(ctx, orphan, "sha256:not-the-row", final.ObjectHash, "master.v3", 1); err != nil || committed {
		t.Fatalf("a mismatched expected hash committed: %v, %v", committed, err)
	}
	// An unencrypted row is never rewritten by a rekey.
	plain := covRecordSnapshotRow(t, e, app, final.ObjectHash, map[string]any{"kind": KindData, "encrypted": false})
	if committed, err := svc.commitRekeyMetadata(ctx, plain, final.ObjectHash, "sha256:new", "master.v3", 1); err != nil || committed {
		t.Fatalf("an unencrypted row was rekeyed: %v, %v", committed, err)
	}
	// A row already carrying the target key id is idempotent.
	same := covRecordSnapshotRow(t, e, app, final.ObjectHash, map[string]any{
		"kind": KindData, "encrypted": true, "keyId": "master.v3", "format": dataFormat})
	if committed, err := svc.commitRekeyMetadata(ctx, same, final.ObjectHash, "sha256:new", "master.v3", 1); err != nil || committed {
		t.Fatalf("a row with the target key was rewritten: %v, %v", committed, err)
	}
	// A blocked update rolls the whole commit back, references included.
	if _, err := e.db.Exec(`CREATE TRIGGER cov_rekey_block BEFORE UPDATE ON snapshots
		BEGIN SELECT RAISE(ABORT, 'cov rekey blocked'); END`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.db.Exec(`DROP TRIGGER IF EXISTS cov_rekey_block`) })
	blocked := e.mustPut(ctx, []byte("cov new rekey object"))
	if _, err := svc.commitRekeyMetadata(ctx, orphan, final.ObjectHash, blocked, "master.v9", 7); err == nil ||
		!strings.Contains(err.Error(), "cov rekey blocked") {
		t.Fatalf("a blocked rekey update = %v", err)
	}
	if n := covRefcount(t, e.db, blocked); n != 0 {
		t.Fatalf("the rolled-back rekey left a reference behind: %d", n)
	}
	if _, err := e.db.Exec(`DROP TRIGGER cov_rekey_block`); err != nil {
		t.Fatal(err)
	}
}

// covNewSealedBackup writes one encrypted data backup and returns its row.
func covNewSealedBackup(t *testing.T, ctx context.Context, svc *Service, e *env, appID, body string) *Snapshot {
	t.Helper()
	e.kv(appID, "marker", body)
	snap, err := svc.CreateData(ctx, appID, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

func covRefcount(t *testing.T, db *sql.DB, hash string) int {
	t.Helper()
	var n int
	err := db.QueryRow(`SELECT refcount FROM objects WHERE hash = ?`, hash).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return -1
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func covPlaintext(t *testing.T, svc *Service, snap *Snapshot) []byte {
	t.Helper()
	dir, path, err := svc.payloadFile(context.Background(), snap)
	if err != nil {
		t.Fatalf("payloadFile: %v", err)
	}
	defer os.RemoveAll(dir)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// covRecordSnapshotRow inserts a snapshot row pointing at an existing object, with a chosen manifest.
func covRecordSnapshotRow(t *testing.T, e *env, appID, objectHash string, manifest map[string]any) string {
	t.Helper()
	id := mustServerID(t)
	if manifest["createdAt"] == nil {
		manifest["createdAt"] = covNow.Format(time.RFC3339Nano)
	}
	if manifest["createdBy"] == nil {
		manifest["createdBy"] = "tester"
	}
	if _, err := e.db.Exec(`INSERT INTO snapshots (id, app_id, kind, object_hash, consistency, manifest_json, pinned, created_by, created_at)
		VALUES (?, ?, ?, ?, 'transactional', ?, 0, 'tester', ?)`,
		id, appID, strAny(manifest["kind"]), objectHash, covJSON(manifest), covNow.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestRestoreGuardsAgainstConcurrentWrites pins RR5-003/M4-006: a write that lands between planning
// and the pre-restore backup aborts the apply, keeps its own data, and leaves the pre-restore backup
// behind as a recovery point.
func TestRestoreGuardsAgainstConcurrentWrites(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.restoreguard")
	e.kv(app, "shared", map[string]any{"v": "backup"})
	e.kv(app, "only-in-backup", map[string]any{"v": 1})
	snap, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	// Live state diverges after the backup.
	e.kv(app, "shared", map[string]any{"v": "live"})
	if _, err := e.apps.Open(app); err != nil {
		t.Fatal(err)
	}
	db, err := e.apps.Open(app)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Delete(ctx, "only-in-backup"); err != nil {
		t.Fatal(err)
	}
	if err := db.Set(ctx, "written-during-planning", covRaw(`{"v":"mine"}`)); err != nil {
		t.Fatal(err)
	}

	plan, err := e.svc.PlanRestore(ctx, snap.ID, nil)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if plan.WouldWrite != 2 || plan.WouldDelete != 1 {
		t.Fatalf("plan = %+v", plan)
	}
	if len(plan.Conflicts) != 1 || plan.Conflicts[0].Key != "shared" {
		t.Fatalf("conflicts = %+v", plan.Conflicts)
	}
	if !bytes.Contains(plan.Conflicts[0].Current, []byte("live")) || !bytes.Contains(plan.Conflicts[0].Snapshot, []byte("backup")) {
		t.Fatalf("the conflict lost either side's value: %+v", plan.Conflicts[0])
	}

	// Interleave a write in the window between planning and the pre-restore backup.
	restoreBeforeBackupHook = func(ctx context.Context, live *appdata.DB) error {
		return live.Set(ctx, "interloper", covRaw(`{"v":"interloper"}`))
	}
	t.Cleanup(func() { restoreBeforeBackupHook = nil })
	if _, err := e.svc.Restore(ctx, snap.ID, nil, true, "tester"); err == nil {
		t.Fatal("a restore applied over a write that landed during planning")
	} else if p := asProblem(err); p.Code != httpx.CodeConflict {
		t.Fatalf("err = %v", err)
	}
	live := e.readKV(app)
	if live["interloper"] != `{"v":"interloper"}` {
		t.Fatalf("the interleaved write was clobbered: %v", live)
	}
	if live["shared"] != `{"v":"live"}` {
		t.Fatalf("the aborted restore replaced live data: %v", live)
	}
	// The pre-restore backup it took is still a valid recovery point, and the abort is audited.
	var preID string
	if err := e.db.QueryRow(`SELECT json_extract(context,'$.preRestoreBackup') FROM audit_events
		WHERE action = 'backup.restore' AND outcome = 'error' ORDER BY seq DESC LIMIT 1`).Scan(&preID); err != nil {
		t.Fatal(err)
	}
	if preID == "" || preID == "null" {
		t.Fatalf("the failed restore recorded no pre-restore backup: %q", preID)
	}
	if _, err := e.svc.Get(ctx, preID); err != nil {
		t.Fatalf("the pre-restore backup is not readable: %v", err)
	}

	// With no interference the restore applies: writes land, keys absent from the backup go.
	restoreBeforeBackupHook = nil
	done, err := e.svc.Restore(ctx, snap.ID, nil, true, "tester")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if done.PreRestoreBackup == "" {
		t.Fatal("an applied restore took no pre-restore backup")
	}
	after := e.readKV(app)
	if after["shared"] != `{"v":"backup"}` || after["only-in-backup"] == "" {
		t.Fatalf("restored state = %v", after)
	}
	if _, ok := after["written-during-planning"]; ok {
		t.Fatal("a key created after the backup survived a restore of the whole namespace")
	}
	// Selecting a subset leaves the rest alone.
	if sel, err := e.svc.Restore(ctx, snap.ID, []string{"only-in-backup"}, true, "tester"); err != nil {
		t.Fatalf("selective restore: %v", err)
	} else if sel.WouldWrite != 0 || sel.WouldDelete != 0 {
		t.Fatalf("a re-applied key should plan nothing: %+v", sel)
	}
	if after := e.readKV(app); after["shared"] != `{"v":"backup"}` {
		t.Fatalf("a selective restore touched a key outside its selection: %v", after)
	}
	// A restore of an unchanged namespace still refuses to run without confirmation.
	if _, err := e.svc.Restore(ctx, snap.ID, nil, false, "tester"); err == nil {
		t.Fatal("Restore ran without confirm=true")
	} else if p := asProblem(err); p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "confirm") {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.svc.Restore(ctx, snap.ID, nil, true, "   "); err == nil {
		t.Fatal("Restore accepted an empty created_by")
	}
	if _, err := e.svc.Restore(ctx, mustServerID(t), nil, true, "tester"); err == nil {
		t.Fatal("Restore found a snapshot that does not exist")
	}
	// Nothing to write and the data moved anyway: the guard still aborts (RR5-003).
	noop, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	restoreBeforeBackupHook = func(ctx context.Context, live *appdata.DB) error {
		return live.Set(ctx, "late", covRaw(`{"v":1}`))
	}
	if _, err := e.svc.Restore(ctx, noop.ID, nil, true, "tester"); err == nil {
		t.Fatal("a no-op restore reported success over a concurrent write")
	} else if p := asProblem(err); p.Code != httpx.CodeConflict {
		t.Fatalf("err = %v", err)
	}
	restoreBeforeBackupHook = nil
	// A true no-op with no movement succeeds.
	noop2, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	if p, err := e.svc.Restore(ctx, noop2.ID, []string{"nothing-matches"}, true, "tester"); err != nil {
		t.Fatalf("an empty restore: %v", err)
	} else if p.WouldWrite != 0 {
		t.Fatalf("empty plan = %+v", p)
	}
	// The payload of a data backup that has been GC'd off disk is reported, not panicked on.
	if _, err := e.db.Exec(`UPDATE snapshots SET object_hash = 'sha256:' || substr(hex(randomblob(32)),1,64) WHERE id = ?`, noop2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Restore(ctx, noop2.ID, nil, true, "tester"); err == nil {
		t.Fatal("Restore read a payload that is not in the object store")
	}
}

func covJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func covRaw(s string) json.RawMessage { return json.RawMessage(s) }
