package snapshots

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
)

// grantWithExpiry inserts a live allow grant and returns its id; expiry nil = the grant never
// expires.
func (e *env) grantWithExpiry(appID, capability string, expiry *time.Time) string {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	var exp any
	if expiry != nil {
		exp = expiry.UTC().Format(time.RFC3339Nano)
	}
	if _, err := e.db.Exec(`INSERT INTO grants (id, app_id, device_id, capability, decision, constraints,
			expires_at, created_by, created_at, revoked_at)
			VALUES (?, ?, NULL, ?, 'allow', '{}', ?, 'tester', ?, NULL)`,
		id, appID, capability, exp, e.clk.Now().UTC().Format(time.RFC3339)); err != nil {
		e.t.Fatalf("insert grant: %v", err)
	}
	return id
}

// grantExpiresAt returns the stored expires_at of a grant.
func (e *env) grantExpiresAt(grantID string) (any, error) {
	e.t.Helper()
	var exp any
	err := e.db.QueryRow(`SELECT expires_at FROM grants WHERE id = ?`, grantID).Scan(&exp)
	return exp, err
}

// numString renders a number decoded from the export (json.Number via UseNumber, or float64).
func numString(v any) string {
	if n, ok := v.(json.Number); ok {
		return n.String()
	}
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return ""
}

// TestConfigExportRecordsExpiryAndOmitsExpired (RR5-002): the export records each live grant's
// expiry (null when the grant never expires) and omits grants that have already expired at
// export time.
func TestConfigExportRecordsExpiryAndOmitsExpired(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfgexpiry")
	now := e.clk.Now()
	past := now.Add(-time.Hour)
	future := now.Add(24 * time.Hour)
	e.grantWithExpiry(app, "net.lapsed", &past)
	e.grantWithExpiry(app, "net.window", &future)
	e.grantWithExpiry(app, "net.permanent", nil)

	snap, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	export, err := e.svc.ConfigExport(ctx, snap.ID)
	if err != nil {
		t.Fatalf("ConfigExport: %v", err)
	}
	byCap := map[string]map[string]any{}
	for _, el := range export["grants"].([]any) {
		row := el.(map[string]any)
		byCap[row["capability"].(string)] = row
	}
	if len(byCap) != 2 {
		t.Fatalf("export holds %d grants, want the two live unexpired ones: %v", len(byCap), export["grants"])
	}
	if _, ok := byCap["net.lapsed"]; ok {
		t.Fatalf("export includes the already-expired grant: %v", byCap)
	}
	want := future.UTC().Format(time.RFC3339Nano)
	if got := byCap["net.window"]["expiresAt"]; got != want {
		t.Fatalf("windowed grant expiresAt = %v, want %v", got, want)
	}
	if v, ok := byCap["net.permanent"]["expiresAt"]; ok && v != nil {
		t.Fatalf("no-expiry grant exported expiresAt = %v, want null", v)
	}
	if om := export["omitted"].(map[string]any); numString(om["expiredGrantsSkipped"]) != "1" {
		t.Fatalf("export does not record the skipped expired grant: %v", export["omitted"])
	}
}

// TestConfigRestoreKeepsGrantExpiry (RR5-002): a deleted grant comes back with its original
// expiry, and a no-expiry grant comes back with a NULL expiry — a time limit is not turned into
// a permanent grant.
func TestConfigRestoreKeepsGrantExpiry(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfgkeepexp")
	future := e.clk.Now().Add(48 * time.Hour)
	wID := e.grantWithExpiry(app, "net.window", &future)
	pID := e.grantWithExpiry(app, "net.permanent", nil)

	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	if _, err := e.db.Exec(`DELETE FROM grants WHERE id IN (?, ?)`, wID, pID); err != nil {
		t.Fatal(err)
	}
	applied, err := e.svc.RestoreConfig(ctx, cfg.ID, true, "tester")
	if err != nil {
		t.Fatalf("RestoreConfig: %v", err)
	}
	if applied.WouldWrite != 2 {
		t.Fatalf("applied plan = %+v", applied)
	}
	if exp, err := e.grantExpiresAt(wID); err != nil {
		t.Fatal(err)
	} else if want := future.UTC().Format(time.RFC3339Nano); exp != want {
		t.Fatalf("restored expiry = %v, want the original %v", exp, want)
	}
	if exp, err := e.grantExpiresAt(pID); err != nil {
		t.Fatal(err)
	} else if exp != nil {
		t.Fatalf("no-expiry grant restored with expiry %v, want NULL", exp)
	}
}

// TestConfigRestoreSkipsGrantExpiredAfterExport (RR5-002): a grant that lapses after the export
// but before the restore is not re-granted, and the plan reports its skip.
func TestConfigRestoreSkipsGrantExpiredAfterExport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfglapsed")
	future := e.clk.Now().Add(time.Hour)
	gID := e.grantWithExpiry(app, "net.window", &future)

	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	// The grant lapses after the export, and its row is then lost.
	e.clk.Advance(2 * time.Hour)
	if _, err := e.db.Exec(`DELETE FROM grants WHERE id = ?`, gID); err != nil {
		t.Fatal(err)
	}

	plan, err := e.svc.PlanConfigRestore(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("PlanConfigRestore: %v", err)
	}
	if plan.WouldWrite != 0 {
		t.Fatalf("plan would write %d rows, want 0: %+v", plan.WouldWrite, plan.Conflicts)
	}
	found := false
	for _, c := range plan.Conflicts {
		if c.Table == "grants" && c.ID == gID && c.Reason == "expired" {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan does not report the grant as expired: %+v", plan.Conflicts)
	}

	applied, err := e.svc.RestoreConfig(ctx, cfg.ID, true, "tester")
	if err != nil {
		t.Fatalf("RestoreConfig: %v", err)
	}
	if applied.WouldWrite != 0 {
		t.Fatalf("applied = %+v", applied)
	}
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM grants WHERE id = ?`, gID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("expired grant was re-granted")
	}
}

// TestConfigRestoreRefusesGrantWithoutExpiryInformation (RR5-002): an export whose grant rows
// carry no expiresAt field at all (the shape of an export produced before the change) is never
// re-granted; the plan reports the skip and a fresh grant is required.
func TestConfigRestoreRefusesGrantWithoutExpiryInformation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfglegacy")
	gID := e.grantWithExpiry(app, "storage.kv", nil)

	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	// Rewrite the stored export with the expiresAt field stripped from the grant rows, exactly
	// the shape an export produced before the change has.
	doc, err := e.svc.ConfigExport(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("ConfigExport: %v", err)
	}
	for _, el := range doc["grants"].([]any) {
		delete(el.(map[string]any), "expiresAt")
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := e.objs.PutBytes(ctx, b, "application/vnd.smush.config-export+json")
	if err != nil {
		t.Fatal(err)
	}
	m := map[string]any{}
	for k, v := range cfg.Manifest {
		m[k] = v
	}
	m["objectHash"] = hash
	m["plainHash"] = hash
	mb, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE snapshots SET object_hash = ?, manifest_json = ? WHERE id = ?`,
		hash, string(mb), cfg.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`DELETE FROM grants WHERE id = ?`, gID); err != nil {
		t.Fatal(err)
	}

	plan, err := e.svc.PlanConfigRestore(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("PlanConfigRestore: %v", err)
	}
	if plan.WouldWrite != 0 {
		t.Fatalf("plan would write %d rows, want 0: %+v", plan.WouldWrite, plan.Conflicts)
	}
	found := false
	for _, c := range plan.Conflicts {
		if c.Table == "grants" && c.ID == gID && c.Reason == "expiry unknown; re-grant required" {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan does not report the grant as needing a fresh grant: %+v", plan.Conflicts)
	}

	if _, err := e.svc.RestoreConfig(ctx, cfg.ID, true, "tester"); err != nil {
		t.Fatalf("RestoreConfig: %v", err)
	}
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM grants WHERE id = ?`, gID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("grant without expiry information was re-granted")
	}
}

// TestConfigRestoreKeepsPostExportRevocation (RR5-002): a grant that was revoked after the
// export — even though its expiry is still in the future — is not restored; the existing
// revocation handling is preserved.
func TestConfigRestoreKeepsPostExportRevocation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.cfgrevoke")
	future := e.clk.Now().Add(24 * time.Hour)
	gID := e.grantWithExpiry(app, "storage.kv", &future)

	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	if _, err := e.db.Exec(`UPDATE grants SET revoked_at = ? WHERE id = ?`,
		e.clk.Now().UTC().Format(time.RFC3339), gID); err != nil {
		t.Fatal(err)
	}
	plan, err := e.svc.PlanConfigRestore(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("PlanConfigRestore: %v", err)
	}
	if plan.WouldWrite != 0 {
		t.Fatalf("plan would write %d rows, want 0: %+v", plan.WouldWrite, plan.Conflicts)
	}
	found := false
	for _, c := range plan.Conflicts {
		if c.Table == "grants" && c.ID == gID && c.Reason == "already exists" {
			found = true
		}
	}
	if !found {
		t.Fatalf("plan does not report the revoked grant as an existing row: %+v", plan.Conflicts)
	}
	if _, err := e.svc.RestoreConfig(ctx, cfg.ID, true, "tester"); err != nil {
		t.Fatalf("RestoreConfig: %v", err)
	}
	var revoked int
	if err := e.db.QueryRow(`SELECT count(*) FROM grants WHERE id = ? AND revoked_at IS NOT NULL`, gID).Scan(&revoked); err != nil {
		t.Fatal(err)
	}
	if revoked != 1 {
		t.Fatal("restore un-revoked the grant")
	}
}
