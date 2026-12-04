package snapshots

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// seedConfigRestore builds an app with configuration surface, exports it, then diverges: one
// grant is revoked, another deleted, and a new grant + app config value appear after the export.
func seedConfigRestore(t *testing.T, e *env) (app, cfgID string) {
	t.Helper()
	ctx := context.Background()
	app = e.app("com.example.cfgrestore")
	e.signingKey("key-test")
	e.generation(app, 1, "", e.mustPut(ctx, []byte("bundle-bytes")))
	e.grant(app, "storage.kv", "allow", false)
	e.grant(app, "network.fetch", "allow", false)
	e.appConfigV(app, 1, `{"theme":"dark"}`)
	e.deployment(app, e.device("watch"), 1)

	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}

	now := e.clk.Now().UTC().Format(time.RFC3339)
	var storageID, fetchID string
	if err := e.db.QueryRow(`SELECT id FROM grants WHERE app_id = ? AND capability = 'storage.kv'`, app).
		Scan(&storageID); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(`SELECT id FROM grants WHERE app_id = ? AND capability = 'network.fetch'`, app).
		Scan(&fetchID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE grants SET revoked_at = ? WHERE id = ?`, now, storageID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`DELETE FROM grants WHERE id = ?`, fetchID); err != nil {
		t.Fatal(err)
	}
	e.grant(app, "ui.read", "allow", false)
	e.appConfigV(app, 2, `{"theme":"light"}`)
	return app, cfg.ID
}

func (e *env) grantCount(app, capability string, revoked bool) int {
	e.t.Helper()
	q := `SELECT count(*) FROM grants WHERE app_id = ? AND capability = ?`
	if revoked {
		q += ` AND revoked_at IS NOT NULL`
	} else {
		q += ` AND revoked_at IS NULL`
	}
	var n int
	if err := e.db.QueryRow(q, app, capability).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// TestConfigRestoreRoundTripAndRevokedGrants (M4-009): the export round-trips, a deleted grant is
// re-inserted, a grant revoked after the export stays revoked (a restore never un-revokes), rows
// created after the export are untouched, and the run is audited with its pre-restore backup.
func TestConfigRestoreRoundTripAndRevokedGrants(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app, cfgID := seedConfigRestore(t, e)

	// Dry run: reports the one row that will be inserted (network.fetch) and the rows that exist.
	plan, err := e.svc.PlanConfigRestore(ctx, cfgID)
	if err != nil {
		t.Fatalf("PlanConfigRestore: %v", err)
	}
	if plan.SnapshotID != cfgID || plan.AppID != app {
		t.Fatalf("plan identity = %+v", plan)
	}
	if plan.WouldWrite != 1 {
		t.Fatalf("plan would write %d rows, want 1 (the deleted network.fetch grant): %+v",
			plan.WouldWrite, plan.Conflicts)
	}
	if plan.PreRestoreBackup != "" {
		t.Fatalf("dry run took a pre-restore backup: %+v", plan)
	}
	if len(plan.Conflicts) != 5 {
		t.Fatalf("plan conflicts = %+v, want 5 skipped rows", plan.Conflicts)
	}
	seen := map[string]string{}
	for _, c := range plan.Conflicts {
		seen[c.Table] = c.Reason
	}
	for _, table := range []string{"apps", "generations", "grants", "appConfigs", "deployments"} {
		if seen[table] != "already exists" {
			t.Fatalf("plan conflicts %v: table %s not skipped as existing", plan.Conflicts, table)
		}
	}
	// Nothing changed by the dry run.
	if n := e.grantCount(app, "network.fetch", false); n != 0 {
		t.Fatalf("dry run re-inserted the deleted grant: %d", n)
	}

	beforeAudit, err := countAudit(ctx, e.db)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := e.svc.RestoreConfig(ctx, cfgID, true, "tester")
	if err != nil {
		t.Fatalf("RestoreConfig: %v", err)
	}
	if applied.WouldWrite != 1 || applied.PreRestoreBackup == "" || len(applied.Conflicts) != 5 {
		t.Fatalf("applied plan = %+v", applied)
	}

	// The deleted grant is back and live; the post-export revocation survived.
	if n := e.grantCount(app, "network.fetch", false); n != 1 {
		t.Fatalf("network.fetch grant was not restored live: %d", n)
	}
	var storageRevoked int
	if err := e.db.QueryRow(`SELECT count(*) FROM grants WHERE app_id = ? AND capability = 'storage.kv'
		AND revoked_at IS NOT NULL`, app).Scan(&storageRevoked); err != nil {
		t.Fatal(err)
	}
	if storageRevoked != 1 {
		t.Fatal("restore un-revoked the storage.kv grant")
	}
	// The rows created after the export are untouched.
	if n := e.grantCount(app, "ui.read", false); n != 1 {
		t.Fatalf("ui.read grant = %d, want 1", n)
	}
	var cfgRows int
	if err := e.db.QueryRow(`SELECT count(*) FROM app_configs WHERE app_id = ?`, app).Scan(&cfgRows); err != nil {
		t.Fatal(err)
	}
	if cfgRows != 2 {
		t.Fatalf("app configs = %d, want 2 (exported row restored, post-export row kept)", cfgRows)
	}

	// The pre-restore backup is a config export of the post-divergence state: it carries the new
	// grant and never the revoked or deleted ones.
	pre, err := e.svc.Get(ctx, applied.PreRestoreBackup)
	if err != nil {
		t.Fatal(err)
	}
	if pre.Kind != KindConfig {
		t.Fatalf("pre-restore backup kind = %q", pre.Kind)
	}
	export, err := e.svc.ConfigExport(ctx, pre.ID)
	if err != nil {
		t.Fatal(err)
	}
	caps := map[string]bool{}
	for _, el := range export["grants"].([]any) {
		caps[el.(map[string]any)["capability"].(string)] = true
	}
	if !caps["ui.read"] || caps["storage.kv"] || caps["network.fetch"] {
		t.Fatalf("pre-restore export grants = %v", caps)
	}

	// Audit: exactly one backup.create (the pre-restore) and one backup.restore-config.
	afterAudit, err := countAudit(ctx, e.db)
	if err != nil {
		t.Fatal(err)
	}
	if afterAudit-beforeAudit != 2 {
		t.Fatalf("audit grew by %d, want 2", afterAudit-beforeAudit)
	}
	var outcome, target string
	if err := e.db.QueryRow(`SELECT outcome, target FROM audit_events WHERE action = 'backup.restore-config'`).
		Scan(&outcome, &target); err != nil {
		t.Fatalf("no backup.restore-config audit event: %v", err)
	}
	if outcome != "ok" || target != cfgID {
		t.Fatalf("restore-config audit = %s / %s", outcome, target)
	}
}

// TestConfigRestoreValidatesAndRequiresConfirm: kind, confirmation, unknown ids, a tampered
// payload and an empty actor are all refused before anything is written.
func TestConfigRestoreValidatesAndRequiresConfirm(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfgvalid")
	e.grant(app, "storage.kv", "allow", false)
	data, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RestoreConfig(ctx, data.ID, true, "tester"); err == nil {
		t.Fatal("a data snapshot was accepted for config restore")
	} else if p := asProblem(err); p.Code != "INVALID_ARGUMENT" {
		t.Fatalf("kind error = %v", err)
	}
	if _, err := e.svc.RestoreConfig(ctx, cfg.ID, false, "tester"); err == nil {
		t.Fatal("config restore ran without confirm=true")
	} else if p := asProblem(err); p.Code != "INVALID_ARGUMENT" {
		t.Fatalf("unconfirmed error = %v", err)
	}
	if _, err := e.svc.RestoreConfig(ctx, cfg.ID, true, ""); err == nil {
		t.Fatal("config restore accepted an empty actor")
	}
	if _, err := e.svc.RestoreConfig(ctx, uuid.NewString(), true, "tester"); err == nil {
		t.Fatal("an unknown snapshot id was accepted")
	} else if p := asProblem(err); p.Code != "NOT_FOUND" {
		t.Fatalf("unknown id error = %v", err)
	}
	// A tampered export payload fails the manifest hash before anything is touched.
	path := e.objs.Path(cfg.ObjectHash)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)/2] ^= 0x40
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RestoreConfig(ctx, cfg.ID, true, "tester"); err == nil {
		t.Fatal("a tampered config export was restored")
	} else if p := asProblem(err); p.Code != "INCOMPATIBLE" {
		t.Fatalf("tamper error = %v", err)
	}
	// And the failed restore left no pre-restore backup behind.
	if list, err := e.svc.List(ctx, app); err != nil || len(list) != 2 {
		t.Fatalf("failed restore recorded snapshots: %d / %v", len(list), err)
	}
}

// TestConfigRestoreRefusesForeignPayload: a valid JSON document claiming another format is
// rejected by validation, as is a document that names a different app than its row.
func TestConfigRestoreRefusesForeignPayload(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfgforeign")
	e.grant(app, "storage.kv", "allow", false)
	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	replaceObject := func(doc string) {
		t.Helper()
		hash, err := e.objs.PutBytes(ctx, []byte(doc), "application/vnd.smush.config-export+json")
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]any{}
		for k, v := range cfg.Manifest {
			m[k] = v
		}
		m["objectHash"] = hash
		m["plainHash"] = hash
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.db.Exec(`UPDATE snapshots SET object_hash = ?, manifest_json = ? WHERE id = ?`,
			hash, string(b), cfg.ID); err != nil {
			t.Fatal(err)
		}
	}
	replaceObject(`{"format":"smush-config-export-v9","appUuid":"` + app + `","exportedAt":"2026-01-02T03:04:05Z",
		"omitted":{},"apps":[],"generations":[],"grants":[],"appConfigs":[],"deployments":[]}`)
	if _, err := e.svc.RestoreConfig(ctx, cfg.ID, true, "tester"); err == nil {
		t.Fatal("an export with a foreign format was restored")
	} else if p := asProblem(err); p.Code != "INCOMPATIBLE" || !strings.Contains(p.Message, "format") {
		t.Fatalf("foreign format error = %v", err)
	}

	// An export naming a different app than its snapshot row is refused.
	other := e.app("com.example.cfgother")
	replaceObject(`{"format":"` + configFormat + `","appUuid":"` + other + `","exportedAt":"2026-01-02T03:04:05Z",
		"omitted":{},"apps":[{"id":"` + other + `","app_key":"com.example.cfgother","slug":"cfgother",
		"display_name":"Other","is_launcher":0,"status":"active",
		"created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"}],
		"generations":[],"grants":[],"appConfigs":[],"deployments":[]}`)
	if _, err := e.svc.RestoreConfig(ctx, cfg.ID, true, "tester"); err == nil {
		t.Fatal("an export naming another app was restored")
	} else if p := asProblem(err); p.Code != "INCOMPATIBLE" || !strings.Contains(p.Message, "app") {
		t.Fatalf("wrong-app error = %v", err)
	}
}

// TestConfigRestoreSkipsMissingDeviceReferences: rows whose device is gone on this server are
// skipped with a reported reason while the rest still applies.
func TestConfigRestoreSkipsMissingDeviceReferences(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfgmissing")
	dev := e.device("gone")
	e.deployment(app, dev, 1)
	e.appConfig(app, `{"theme":"dark"}`)
	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	// After the export: the device disappears (its deployment cascades away) and the app config
	// row is deleted.
	if _, err := e.db.Exec(`DELETE FROM devices WHERE id = ?`, dev); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`DELETE FROM app_configs WHERE app_id = ?`, app); err != nil {
		t.Fatal(err)
	}

	plan, err := e.svc.PlanConfigRestore(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("PlanConfigRestore: %v", err)
	}
	if plan.WouldWrite != 1 {
		t.Fatalf("plan would write %d rows, want 1 (the deleted app config): %+v", plan.WouldWrite, plan.Conflicts)
	}
	foundDeploymentSkip := false
	for _, c := range plan.Conflicts {
		if c.Table == "deployments" && strings.Contains(c.Reason, "device") {
			foundDeploymentSkip = true
		}
	}
	if !foundDeploymentSkip {
		t.Fatalf("plan did not report the deployment's missing device: %+v", plan.Conflicts)
	}

	applied, err := e.svc.RestoreConfig(ctx, cfg.ID, true, "tester")
	if err != nil {
		t.Fatalf("RestoreConfig: %v", err)
	}
	if applied.WouldWrite != 1 {
		t.Fatalf("applied = %+v", applied)
	}
	var cfgRows, depRows int
	if err := e.db.QueryRow(`SELECT count(*) FROM app_configs WHERE app_id = ?`, app).Scan(&cfgRows); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(`SELECT count(*) FROM deployments WHERE app_id = ?`, app).Scan(&depRows); err != nil {
		t.Fatal(err)
	}
	if cfgRows != 1 || depRows != 0 {
		t.Fatalf("after restore: app_configs = %d (want 1), deployments = %d (want 0, the device is gone)", cfgRows, depRows)
	}
}
