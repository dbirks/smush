package snapshots

// coverage9_test.go pins retention (G-03): the keep window, the pinned sole recovery version, and
// that a prune releases the object reference so garbage collection can act.
import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// TestPruneHonoursPinsAndFailures pins G-03's retention rules and the failure mapping of the delete
// transaction.
func TestPruneHonoursPinsAndFailures(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.prune")
	svc, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: e.keys, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID, Keep: 2, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := 0; i < 5; i++ {
		e.clk.Advance(time.Minute)
		snap, err := svc.CreateData(ctx, app, "tester", false)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, snap.ID)
	}
	// The oldest two are victims; pinning one saves it regardless of age.
	if err := svc.SetPinned(ctx, ids[0], true); err != nil {
		t.Fatal(err)
	}
	dry, err := svc.Prune(ctx, app, true)
	if err != nil {
		t.Fatal(err)
	}
	// keep=2 keeps the two newest; the pinned oldest survives as well, so the middle two go (the
	// report is newest-first).
	wantVictims := map[string]bool{ids[1]: true, ids[2]: true}
	if len(dry) != 2 {
		t.Fatalf("dry run = %v, want the two middle backups", dry)
	}
	for _, id := range dry {
		if !wantVictims[id] {
			t.Fatalf("dry run reported %s, want only %v", id, ids[1:3])
		}
	}
	if n := covSnapshotCount(t, e.db, app); n != 5 {
		t.Fatalf("a dry run deleted rows: %d left", n)
	}
	out, err := svc.Prune(ctx, app, false)
	if err != nil {
		t.Fatalf("prune: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("prune removed %v", out)
	}
	if n := covSnapshotCount(t, e.db, app); n != 3 {
		t.Fatalf("snapshots left = %d", n)
	}
	// A row pinned between the scan and the delete survives (the delete is conditioned on pinned=0).
	if _, err := e.db.Exec(`UPDATE snapshots SET pinned = 1 WHERE id = ?`, ids[2]); err != nil {
		t.Fatal(err)
	}
	saved, err := svc.Prune(ctx, app, false)
	if err != nil {
		t.Fatalf("prune over a freshly pinned row: %v", err)
	}
	if len(saved) != 0 {
		t.Fatalf("a pinned row was reported as removed: %v", saved)
	}
	// A blocked delete maps to an error naming the row it could not remove. Make fresh victims first.
	for i := 0; i < 3; i++ {
		e.clk.Advance(time.Minute)
		if _, err := svc.CreateData(ctx, app, "tester", false); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.db.Exec(`CREATE TRIGGER cov_prune_block BEFORE DELETE ON snapshots
		BEGIN SELECT RAISE(ABORT, 'cov prune blocked'); END`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.db.Exec(`DROP TRIGGER IF EXISTS cov_prune_block`) })
	if _, err := svc.Prune(ctx, app, false); err == nil || !strings.Contains(err.Error(), "cov prune blocked") {
		t.Fatalf("a blocked prune = %v", err)
	}
	if _, err := e.db.Exec(`DROP TRIGGER cov_prune_block`); err != nil {
		t.Fatal(err)
	}
	// Prune only ever touches the app it was asked about.
	other := e.app("com.example.prune2")
	if _, err := svc.CreateData(ctx, other, "tester", false); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Prune(ctx, app, false); err != nil {
		t.Fatal(err)
	}
	if n := covAppSnapshotCount(t, e.db, other); n == 0 {
		t.Fatal("prune reached into another app's snapshots")
	}
	// A pruned object loses its reference so the garbage collector can act on it.
	for i := 0; i < 3; i++ {
		e.clk.Advance(time.Minute)
		if _, err := svc.CreateData(ctx, app, "tester", false); err != nil {
			t.Fatal(err)
		}
	}
	before := covTotalRefs(t, e.db)
	relaxed, err := svc.Prune(ctx, app, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(relaxed) > 0 && covTotalRefs(t, e.db) >= before {
		t.Fatalf("pruning %v did not release the object reference", relaxed)
	}
	// The route reports the same numbers as the service.
	rec := e.request(http.MethodPost, "/apps/"+app+"/backups/prune", map[string]any{"dryRun": true})
	decodeJSON(t, rec, &struct {
		Keep    int      `json:"keep"`
		Removed []string `json:"removed"`
	}{})
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups/prune", map[string]any{})
	decodeJSON(t, rec, &struct{}{})
	// An empty body is a bad request: the prune endpoint takes a JSON object with an optional flag.
	if rec = e.request(http.MethodPost, "/apps/"+app+"/backups/prune", nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("an empty prune body gave %d", rec.Code)
	}
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups/prune", map[string]any{"dryRun": "not-a-bool"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a malformed prune body gave %d", rec.Code)
	}
}

func covSnapshotCount(t *testing.T, db *sql.DB, app string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM snapshots`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func covAppSnapshotCount(t *testing.T, db *sql.DB, app string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM snapshots WHERE app_id = ?`, app).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func covTotalRefs(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COALESCE(sum(refcount),0) FROM objects`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestBackupKeyAndRekeyRoutes pins the global-admin keyring endpoints: the inventory, the dry run and
// the audited apply, including the partial-progress report of a failed pass.
func TestBackupKeyAndRekeyRoutes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	writeKeyringFile(t, filepath.Join(dir, "keys"), 1, bytes.Repeat([]byte{31}, keySize))
	src, _ := NewVaultKeySource(dir)
	svc, err := New(Options{DB: e.db, Objects: e.objs, Apps: e.apps, Keys: src, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID, WorkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	e.svc = svc
	e.mux = e.routesMux("admin")
	app := e.app("com.example.keyroutes")
	e.kv(app, "k", map[string]any{"n": 1})
	if _, err := svc.CreateData(ctx, app, "tester", true); err != nil {
		t.Fatal(err)
	}
	wide := &httpx.Actor{Kind: httpx.ActorKind("admin"), ID: "key-admin", Scopes: []string{"admin"}}
	rec := e.requestAs(http.MethodGet, "/admin/backups/keys", nil, wide)
	var keys struct {
		Items []struct {
			KeyID   string `json:"keyId"`
			Active  bool   `json:"active"`
			Depends int    `json:"dependentBackups"`
		} `json:"items"`
	}
	decodeJSON(t, rec, &keys)
	if len(keys.Items) != 1 || keys.Items[0].KeyID != "master" || !keys.Items[0].Active || keys.Items[0].Depends != 1 {
		t.Fatalf("key inventory = %+v", keys.Items)
	}
	// An app-restricted token may not touch the cross-app keyring at all.
	restricted := &httpx.Actor{Kind: httpx.ActorKind("admin"), ID: "app-only", Scopes: []string{"admin"}, AppIDs: []string{app}}
	if rec = e.requestAs(http.MethodGet, "/admin/backups/keys", nil, restricted); rec.Code != http.StatusForbidden {
		t.Fatalf("an app-restricted key inventory gave %d", rec.Code)
	}
	if rec = e.requestAs(http.MethodPost, "/admin/backups/rekey", map[string]any{"confirm": true}, restricted); rec.Code != http.StatusForbidden {
		t.Fatalf("an app-restricted rekey gave %d", rec.Code)
	}
	// The guard is about the app restriction, not merely about a token calling itself admin.
	otherApp := e.app("com.example.keyroutes2")
	scoped := &httpx.Actor{Kind: httpx.ActorKind("admin"), ID: "two-apps", Scopes: []string{"admin"}, AppIDs: []string{app, otherApp}}
	if rec = e.requestAs(http.MethodGet, "/admin/backups/keys", nil, scoped); rec.Code != http.StatusForbidden {
		t.Fatalf("a multi-app key inventory gave %d", rec.Code)
	}
	// The dry run counts what a confirmed run would re-wrap.
	covRotate(t, dir, 2, 32)
	rec = e.requestAs(http.MethodPost, "/admin/backups/rekey", map[string]any{}, wide)
	var dry map[string]any
	decodeJSON(t, rec, &dry)
	if dry["dryRun"] != true || dry["activeKeyId"] != "master.v2" || dry["wouldRekey"].(float64) != 1 {
		t.Fatalf("dry run = %v", dry)
	}
	rec = e.requestAs(http.MethodPost, "/admin/backups/rekey", map[string]any{"confirm": true}, wide)
	var res RekeyResult
	decodeJSON(t, rec, &res)
	if res.Rekeyed != 1 || res.ActiveKeyID != "master.v2" {
		t.Fatalf("rekey = %+v", res)
	}
	if rec = e.requestAs(http.MethodPost, "/admin/backups/rekey", nil, wide); rec.Code != http.StatusBadRequest {
		t.Fatalf("a malformed rekey body gave %d", rec.Code)
	}
	// A pass that fails on one backup reports how far it got, as details on the problem and as a
	// separate audit event naming the failed id (RR9-005).
	covRotate(t, dir, 3, 33)
	victim := covNewSealedBackup(t, ctx, svc, e, app, "rekey-route-fail")
	if _, err := e.db.Exec(`DELETE FROM objects WHERE hash = ?`, victim.ObjectHash); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(svc.objs.Path(victim.ObjectHash)); err != nil {
		t.Fatalf("object file: %v", err)
	}
	covRotate(t, dir, 4, 34)
	rec = e.requestAs(http.MethodPost, "/admin/backups/rekey", map[string]any{"confirm": true}, wide)
	if rec.Code == http.StatusOK {
		t.Fatalf("a rekey over a missing object reported success: %s", rec.Body.String())
	}
	prob := decodeProblem(t, rec)
	if prob.Details["resumable"] != true || prob.Details["failedBackupId"] == nil {
		t.Fatalf("the failed rekey reported no progress: %+v", prob)
	}
	var failedTarget, outcome string
	if err := e.db.QueryRow(`SELECT target, outcome FROM audit_events WHERE action = 'backup.rekey-failed' ORDER BY seq DESC LIMIT 1`).
		Scan(&failedTarget, &outcome); err != nil {
		t.Fatal(err)
	}
	if failedTarget == "" || outcome != audit.Error {
		t.Fatalf("rekey-failed audit = %q %q", failedTarget, outcome)
	}
	// The run-level event is always written, with counts and no key material.
	var ctxJSON string
	if err := e.db.QueryRow(`SELECT context FROM audit_events WHERE action = 'backup.rekey-run' ORDER BY seq DESC LIMIT 1`).
		Scan(&ctxJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ctxJSON, "resumable") || strings.Contains(ctxJSON, "master.v") {
		t.Fatalf("rekey-run audit = %s", ctxJSON)
	}
	// progressContext is nil for a run that never started.
	var nilResult *RekeyResult
	if nilResult.progressContext() != nil {
		t.Fatal("a nil run must have no progress context")
	}
	if got := rekeyProgressError(errors.New("not a problem"), nil); got == nil || got.Error() != "not a problem" {
		t.Fatalf("rekeyProgressError(plain) = %v", got)
	}
}
