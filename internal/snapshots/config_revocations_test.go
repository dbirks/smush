package snapshots

import (
	"context"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/devices"
	"github.com/dbirks/smush/internal/permissions"
)

func TestRevocationEvidenceAndConfigAge(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("org.example.revocations")
	e.grant(app, "storage.kv", "allow", false)
	var id string
	if err := e.db.QueryRow(`SELECT id FROM grants WHERE app_id=?`, app).Scan(&id); err != nil {
		t.Fatal(err)
	}
	snap, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	data, err := e.svc.CreateData(ctx, app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := permissions.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	svc := permissions.New(e.db, reg, nil, e.clk.Now)
	if err := svc.Revoke(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`DELETE FROM grants WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	plan, err := e.svc.PlanConfigRestore(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertGrantReason(t, plan, id, "grant was revoked on this server; re-grant required")
	plan, err = e.svc.RestoreConfig(ctx, snap.ID, true, "tester")
	if err != nil {
		t.Fatal(err)
	}
	assertGrantReason(t, plan, id, "grant was revoked on this server; re-grant required")
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM grant_revocations WHERE grant_id=?`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("tombstones=%d err=%v", n, err)
	}
	if _, err := e.svc.Restore(ctx, data.ID, nil, true, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := e.db.QueryRow(`SELECT count(*) FROM grant_revocations WHERE grant_id=?`, id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("tombstone after data restore=%d err=%v", n, err)
	}
	e.clk.Advance(31 * 24 * time.Hour)
	if _, err := e.svc.PlanConfigRestore(ctx, snap.ID); err == nil {
		t.Fatal("old backup accepted")
	}
	if _, err := e.svc.PlanConfigRestore(ctx, snap.ID, true); err != nil {
		t.Fatalf("explicit age override: %v", err)
	}
}

func assertGrantReason(t *testing.T, plan *ConfigRestorePlan, id, reason string) {
	t.Helper()
	for _, c := range plan.Conflicts {
		if c.Table == "grants" && c.ID == id && c.Reason == reason {
			return
		}
	}
	t.Fatalf("missing reason %q: %+v", reason, plan.Conflicts)
}

func TestConfigRestoreMissingEvidence(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("org.example.missingevidence")
	e.grant(app, "storage.kv", "allow", false)
	var id string
	if err := e.db.QueryRow(`SELECT id FROM grants WHERE app_id=?`, app).Scan(&id); err != nil {
		t.Fatal(err)
	}
	snap, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.db.Exec(`DELETE FROM grants WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	plan, err := e.svc.PlanConfigRestore(ctx, snap.ID)
	if err != nil || plan.WouldWrite != 1 {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	if _, err = e.db.Exec(`UPDATE schema_migrations SET applied_at=? WHERE version='007_grant_revocations'`, e.clk.Now().Add(time.Second).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	plan, err = e.svc.RestoreConfig(ctx, snap.ID, true, "tester")
	if err != nil {
		t.Fatal(err)
	}
	assertGrantReason(t, plan, id, "revocation evidence unavailable; re-grant required")
}

func TestDeviceRevokeLeavesTombstoneAfterCascade(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("org.example.devicegrant")
	device := e.device("watch")
	e.grant(app, "storage.kv", "allow", false)
	var id string
	if err := e.db.QueryRow(`SELECT id FROM grants WHERE app_id=?`, app).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE grants SET device_id=? WHERE id=?`, device, id); err != nil {
		t.Fatal(err)
	}
	snap, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := devices.New(e.db, e.clk.Now).Revoke(ctx, device); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`DELETE FROM devices WHERE id=?`, device); err != nil {
		t.Fatal(err)
	}
	plan, err := e.svc.PlanConfigRestore(ctx, snap.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertGrantReason(t, plan, id, "grant was revoked on this server; re-grant required")
}

func TestConfigApplyRechecksRevocation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("org.example.race")
	e.grant(app, "storage.kv", "allow", false)
	var id string
	if err := e.db.QueryRow(`SELECT id FROM grants WHERE app_id=?`, app).Scan(&id); err != nil {
		t.Fatal(err)
	}
	snap, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	// The grant is absent at planning, then restored and revoked before apply.
	if _, err = e.db.Exec(`DELETE FROM grants WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	doc, err := e.svc.loadConfigExport(ctx, snap, false)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := e.svc.planConfigRows(ctx, doc, snap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.db.Exec(`INSERT INTO grants (id,app_id,capability,decision,constraints,created_by,created_at) VALUES (?,?,'storage.kv','allow','{}','tester',?)`, id, app, e.clk.Now().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	reg, err := permissions.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if err = permissions.New(e.db, reg, nil, e.clk.Now).Revoke(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err = e.db.Exec(`DELETE FROM grants WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	n, err := e.svc.applyConfigRows(ctx, snap, doc, rows)
	if err != nil || n != 0 {
		t.Fatalf("inserted=%d err=%v", n, err)
	}
	assertGrantReason(t, &ConfigRestorePlan{Conflicts: conflictsOf(rows)}, id, "grant was revoked on this server; re-grant required")
}
