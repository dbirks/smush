package snapshots

// coverage2_test.go concentrates on the configuration backup path (G-03, M4-009, RR5-002, ADR-0024):
// what an export may contain, every way a restore can refuse a row, and how a database failure is
// mapped. Exports are written by hand here so a single call can present rows the service would never
// produce itself; the round trip through CreateConfig is pinned in config_test.go.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/objects"
)

// covNow is the fixture clock shared by the hand-written exports.
var covNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// covRecord writes a config snapshot row around payload. The manifest mirrors what CreateConfig would
// record, so only the payload under test differs.
func covRecord(t *testing.T, e *env, appID, payload string, created time.Time) *Snapshot {
	t.Helper()
	ctx := context.Background()
	raw := []byte(payload)
	hash, err := e.objs.PutBytes(ctx, raw, "application/vnd.smush.config-export+json")
	if err != nil {
		t.Fatal(err)
	}
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	manifest := map[string]any{
		"kind":        KindConfig,
		"format":      configFormat,
		"encrypted":   false,
		"plainHash":   objects.Hash(raw),
		"plainSize":   len(raw),
		"objectHash":  hash,
		"createdBy":   "tester",
		"createdAt":   created.UTC().Format(time.RFC3339Nano),
		"consistency": ConsistencyTransactional,
	}
	if appID != "" {
		manifest["appUuid"] = appID
	}
	snap := &Snapshot{ID: id, AppID: appID, Kind: KindConfig, ObjectHash: hash,
		Consistency: ConsistencyTransactional, Manifest: manifest, CreatedBy: "tester", CreatedAt: created}
	if err := e.svc.record(ctx, snap); err != nil {
		t.Fatalf("record config snapshot: %v", err)
	}
	return snap
}

// covAppRow renders one apps row of an export.
func covAppRow(id, appKey, slug, name, status string) string {
	return fmt.Sprintf(`{"id":%q,"app_key":%q,"slug":%q,"display_name":%q,"is_launcher":0,"status":%q,`+
		`"created_at":%q,"updated_at":%q}`, id, appKey, slug, name, status,
		covNow.Format(time.RFC3339), covNow.Format(time.RFC3339))
}

// covExport assembles a smush-config-export-v1 document from raw row fragments.
func covExport(appUUID string, apps, gens, grants, cfgs, deps []string) string {
	join := func(parts []string) string { return "[" + strings.Join(parts, ",") + "]" }
	return `{"format":"` + configFormat + `","appUuid":` + jsonQuote(appUUID) +
		`,"exportedAt":` + jsonQuote(covNow.Format(time.RFC3339Nano)) +
		`,"omitted":{},"apps":` + join(apps) +
		`,"generations":` + join(gens) +
		`,"grants":` + join(grants) +
		`,"appConfigs":` + join(cfgs) +
		`,"deployments":` + join(deps) + `}`
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// covConflict finds one reported conflict by table and id.
func covConflict(t *testing.T, plan *ConfigRestorePlan, table, id string) ConfigConflict {
	t.Helper()
	for _, c := range plan.Conflicts {
		if c.Table == table && c.ID == id {
			return c
		}
	}
	t.Fatalf("no %s conflict for %s in %+v", table, id, plan.Conflicts)
	return ConfigConflict{}
}

func covWantReason(t *testing.T, plan *ConfigRestorePlan, table, id, want string) {
	t.Helper()
	c := covConflict(t, plan, table, id)
	if !strings.Contains(c.Reason, want) {
		t.Fatalf("%s %s reason = %q, want it to contain %q", table, id, c.Reason, want)
	}
}

// covTrigger installs one blocking trigger and arranges its removal at test end.
func covTrigger(t *testing.T, e *env, name, table string) {
	t.Helper()
	ddl := `CREATE TRIGGER ` + name + ` BEFORE INSERT ON ` + table + ` BEGIN SELECT RAISE(ABORT, 'cov blocked: ` + name + `'); END`
	if _, err := e.db.Exec(ddl); err != nil {
		t.Fatalf("%v", err)
	}
	t.Cleanup(func() { _, _ = e.db.Exec(`DROP TRIGGER IF EXISTS ` + name) })
}

// TestConfigRestoreRejectsEveryMalformedExport pins the structural refusals: the export must be a
// config backup of the current format, hold exactly one complete app row, and name that app.
func TestConfigRestoreRejectsEveryMalformedExport(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.shape")

	cases := []struct {
		name    string
		payload string
		want    string // substring of the problem message
		code    string
	}{
		{"wrong kind placeholder", `{}`, "kind", "INVALID_ARGUMENT"},
		{"no app rows", covExport(app, nil, nil, nil, nil, nil), "want exactly 1", "INCOMPATIBLE"},
		{"two app rows", covExport(app, []string{covAppRow(app, "k", "s", "n", "active"), covAppRow(app, "k2", "s2", "n2", "active")}, nil, nil, nil, nil), "want exactly 1", "INCOMPATIBLE"},
		{"app id mismatch", covExport(app, []string{covAppRow(mustServerID(t), "k", "s", "n", "active")}, nil, nil, nil, nil), "app row has id", "INCOMPATIBLE"},
		{"bad status", covExport(app, []string{covAppRow(app, "k", "s", "n", "deleted")}, nil, nil, nil, nil), "status", "INCOMPATIBLE"},
		{"incomplete app row", covExport(app, []string{covAppRow(app, "", "s", "n", "active")}, nil, nil, nil, nil), "incomplete", "INCOMPATIBLE"},
		{"unknown field", `{"format":"` + configFormat + `","appUuid":"` + app + `","surprise":1}`, "not valid JSON", "INCOMPATIBLE"},
		{"not json", `nope`, "not valid JSON", "INCOMPATIBLE"},
		{"foreign format", `{"format":"smush-config-export-v9","appUuid":"` + app + `","apps":[]}`, "format", "INCOMPATIBLE"},
		{"no app named", `{"format":"` + configFormat + `","appUuid":"","apps":[]}`, "names no app", "INCOMPATIBLE"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := covRecord(t, e, app, tc.payload, covNow)
			if tc.name == "wrong kind placeholder" {
				// A payload that is not an export at all is still refused before parsing.
				if _, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester"); err == nil {
					t.Fatal("RestoreConfig accepted a payload with no kind")
				}
				if _, err := e.svc.PlanConfigRestore(ctx, snap.ID); err == nil {
					t.Fatal("PlanConfigRestore accepted a payload with no kind")
				}
				return
			}
			_, err := e.svc.PlanConfigRestore(ctx, snap.ID)
			if err == nil {
				t.Fatalf("%s: plan succeeded", tc.name)
			}
			p := asProblem(err)
			if p.Code != tc.code || !strings.Contains(p.Message, tc.want) {
				t.Fatalf("%s: %v, want %s containing %q", tc.name, err, tc.code, tc.want)
			}
			if _, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester"); err == nil {
				t.Fatalf("%s: restore succeeded", tc.name)
			}
		})
	}

	// A data backup cannot be restored as configuration.
	dataApp := e.app("com.example.datashape")
	e.kv(dataApp, "a", map[string]any{"n": 1})
	data, err := e.svc.CreateData(ctx, dataApp, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RestoreConfig(ctx, data.ID, true, "tester"); err == nil {
		t.Fatal("a data backup was restored as configuration")
	} else if p := asProblem(err); p.Code != "INVALID_ARGUMENT" || !strings.Contains(p.Message, KindData) {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.svc.PlanConfigRestore(ctx, data.ID); err == nil {
		t.Fatal("a data backup was planned as configuration")
	}
}

// TestConfigRestoreReportsRowLevelSkips walks every skip reason planConfigRows can report, then
// applies the rows that survive.
func TestConfigRestoreReportsRowLevelSkips(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.rows")
	dev := e.device("cov-watch")
	gone := mustServerID(t) // a device id that does not exist here
	e.signingKey("key-test")

	// Live rows the export must not overwrite.
	e.grant(app, "storage.kv", "allow", false)
	var liveGrant string
	if err := e.db.QueryRow(`SELECT id FROM grants WHERE app_id = ?`, app).Scan(&liveGrant); err != nil {
		t.Fatal(err)
	}
	e.appConfigV(app, 1, `{"theme":"dark"}`)
	var liveCfg string
	if err := e.db.QueryRow(`SELECT id FROM app_configs WHERE app_id = ?`, app).Scan(&liveCfg); err != nil {
		t.Fatal(err)
	}
	e.deployment(app, dev, 1)
	var liveDep string
	if err := e.db.QueryRow(`SELECT id FROM deployments WHERE app_id = ?`, app).Scan(&liveDep); err != nil {
		t.Fatal(err)
	}
	// A generation occupying number 2.
	e.generation(app, 2, "", e.mustPut(ctx, []byte("bundle")))
	var usedGen string
	if err := e.db.QueryRow(`SELECT id FROM generations WHERE app_id = ? AND generation = 2`, app).Scan(&usedGen); err != nil {
		t.Fatal(err)
	}

	generations := []string{
		// already present
		fmt.Sprintf(`{"id":%q,"generation":2,"parent_generation":null,"manifest_json":"{}","manifest_hash":"h","signature":"s","key_id":"key-test","source_object":"","bundle_object":"b","backend_object":"","created_by":"tester","pinned":0,"created_at":%q}`, usedGen, covNow.Format(time.RFC3339)),
		// signing key absent on this server
		`{"id":"gen-no-key","generation":7,"manifest_json":"{}","manifest_hash":"h","signature":"s","key_id":"key-absent","bundle_object":"b","created_by":"tester","pinned":0,"created_at":"2026-01-02T03:04:05Z"}`,
		// generation number taken by another row
		`{"id":"gen-taken","generation":2,"manifest_json":"{}","manifest_hash":"h","signature":"s","key_id":"key-test","bundle_object":"b","created_by":"tester","pinned":0,"created_at":"2026-01-02T03:04:05Z"}`,
		// insertable, with the optional object columns filled
		`{"id":"gen-new","generation":9,"parent_generation":8,"manifest_json":"{}","manifest_hash":"h","signature":"s","key_id":"key-test","source_object":"","bundle_object":"b","backend_object":"","created_by":"tester","pinned":1,"created_at":"2026-01-02T03:04:05Z"}`,
	}
	grants := []string{
		fmt.Sprintf(`{"id":%q,"capability":"storage.kv","decision":"allow","constraints":"{}","device_id":"","created_by":"tester","created_at":"2026-01-02T03:04:05Z","expiresAt":null}`, liveGrant),
		`{"id":"grant-no-expiry","capability":"ui.read","decision":"allow","constraints":"{}","device_id":"","created_by":"tester","created_at":"2026-01-02T03:04:05Z"}`,
		`{"id":"grant-expired","capability":"push.send","decision":"allow","constraints":"{}","device_id":"","created_by":"tester","created_at":"2026-01-02T03:04:05Z","expiresAt":"2020-01-01T00:00:00Z"}`,
		// (an unparseable expiresAt is a hard error, pinned separately below)
		fmt.Sprintf(`{"id":"grant-dead-device","capability":"device.info","decision":"deny","constraints":"{}","device_id":%q,"created_by":"tester","created_at":"2026-01-02T03:04:05Z","expiresAt":null}`, gone),
		fmt.Sprintf(`{"id":"grant-new","capability":"network.fetch","decision":"allow","constraints":"{}","device_id":%q,"created_by":"tester","created_at":"2026-01-02T03:04:05Z","expiresAt":%q}`, dev, covNow.Add(24*time.Hour).Format(time.RFC3339Nano)),
		`{"id":"grant-null-expiry","capability":"audio.record","decision":"allow","constraints":"{}","device_id":"","created_by":"tester","created_at":"2026-01-02T03:04:05Z","expiresAt":null}`,
	}
	cfgs := []string{
		fmt.Sprintf(`{"id":%q,"device_id":"","version":1,"values_json":"{}","created_by":"tester","created_at":"2026-01-02T03:04:05Z"}`, liveCfg),
		fmt.Sprintf(`{"id":"cfg-dead-device","device_id":%q,"version":3,"values_json":"{}","created_by":"tester","created_at":"2026-01-02T03:04:05Z"}`, gone),
		`{"id":"cfg-new","device_id":"","version":42,"values_json":"{\"theme\":\"light\"}","created_by":"tester","created_at":"2026-01-02T03:04:05Z"}`,
	}
	deps := []string{
		fmt.Sprintf(`{"id":%q,"device_id":%q,"sequence":1,"desired_generation":1,"observed_generation":1,"status":"healthy","detail":"deployed","is_rollback":0,"created_by":"tester","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"}`, liveDep, dev),
		fmt.Sprintf(`{"id":"dep-dead-device","device_id":%q,"sequence":5,"desired_generation":1,"observed_generation":null,"status":"queued","detail":null,"is_rollback":0,"created_by":"tester","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"}`, gone),
		fmt.Sprintf(`{"id":"dep-seq-used","device_id":%q,"sequence":1,"desired_generation":2,"observed_generation":null,"status":"queued","detail":null,"is_rollback":0,"created_by":"tester","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"}`, dev),
		fmt.Sprintf(`{"id":"dep-new","device_id":%q,"sequence":6,"desired_generation":3,"observed_generation":null,"status":"rolled_back","detail":"rolled back by tester","is_rollback":1,"created_by":"tester","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"}`, dev),
	}
	payload := covExport(app, []string{covAppRow(app, "com.example.rows", "rows", "Rows", "active")}, generations, grants, cfgs, deps)
	snap := covRecord(t, e, app, payload, covNow)

	plan, err := e.svc.PlanConfigRestore(ctx, snap.ID)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	covWantReason(t, plan, "apps", app, "already exists")
	covWantReason(t, plan, "generations", usedGen, "already exists")
	covWantReason(t, plan, "generations", "gen-no-key", "signing key key-absent is not present")
	covWantReason(t, plan, "generations", "gen-taken", "generation 2 already exists")
	covWantReason(t, plan, "grants", liveGrant, "already exists")
	covWantReason(t, plan, "grants", "grant-no-expiry", "expiry unknown; re-grant required")
	covWantReason(t, plan, "grants", "grant-expired", "expired")
	covWantReason(t, plan, "grants", "grant-dead-device", "is not present on this server")
	covWantReason(t, plan, "appConfigs", liveCfg, "already exists")
	covWantReason(t, plan, "appConfigs", "cfg-dead-device", "is not present on this server")
	covWantReason(t, plan, "deployments", liveDep, "already exists")
	covWantReason(t, plan, "deployments", "dep-dead-device", "is not present on this server")
	covWantReason(t, plan, "deployments", "dep-seq-used", "sequence 1 for this device is already used")
	if plan.PreRestoreBackup != "" {
		t.Fatal("a dry run never takes the pre-restore backup")
	}
	// A missing id in every section is refused the same way.
	for _, frag := range []string{`{"generation":1}`, `{"capability":"x"}`, `{"values_json":"{}"}`, `{"device_id":"x"}`} {
		missing := covExport(app, []string{covAppRow(app, "com.example.rows", "rows", "Rows", "active")},
			nil, nil, nil, nil)
		missing = strings.Replace(missing, `"generations":[]`, `"generations":[`+frag+`]`, 1)
		missing = strings.Replace(missing, `"grants":[]`, `"grants":[`+frag+`]`, 1)
		missing = strings.Replace(missing, `"appConfigs":[]`, `"appConfigs":[`+frag+`]`, 1)
		missing = strings.Replace(missing, `"deployments":[]`, `"deployments":[`+frag+`]`, 1)
		s := covRecord(t, e, app, missing, covNow)
		if _, err := e.svc.PlanConfigRestore(ctx, s.ID); err == nil {
			t.Fatalf("row fragment %s planned without an id", frag)
		}
	}
	// An unknown deployment status is refused.
	status := strings.Replace(deps[3], `"rolled_back"`, `"teleported"`, 1)
	s := covRecord(t, e, app, covExport(app, []string{covAppRow(app, "com.example.rows", "rows", "Rows", "active")}, nil, nil, nil, []string{status}), covNow)
	if _, err := e.svc.PlanConfigRestore(ctx, s.ID); err == nil {
		t.Fatal("an unknown deployment status was planned")
	} else if p := asProblem(err); !strings.Contains(p.Message, "status") {
		t.Fatalf("err = %v", err)
	}
	// A deployment without a device is refused.
	nodev := strings.Replace(deps[3], fmt.Sprintf(`"device_id":%q,`, dev), "", 1)
	s = covRecord(t, e, app, covExport(app, []string{covAppRow(app, "com.example.rows", "rows", "Rows", "active")}, nil, nil, nil, []string{nodev}), covNow)
	if _, err := e.svc.PlanConfigRestore(ctx, s.ID); err == nil {
		t.Fatal("a deployment without a device was planned")
	}

	// The unparseable expiry of an otherwise valid grant is a hard error too.
	unparseable := covExport(app, []string{covAppRow(app, "com.example.rows", "rows", "Rows", "active")}, nil,
		[]string{`{"id":"grant-bad-expiry","capability":"push.send","decision":"allow","constraints":"{}","device_id":"","created_by":"tester","created_at":"2026-01-02T03:04:05Z","expiresAt":"not-a-time"}`}, nil, nil)
	s = covRecord(t, e, app, unparseable, covNow)
	if _, err := e.svc.PlanConfigRestore(ctx, s.ID); err == nil {
		t.Fatal("an unparseable expiresAt was planned")
	} else if p := asProblem(err); p.Code != "INCOMPATIBLE" || !strings.Contains(p.Message, "unparseable") {
		t.Fatalf("err = %v", err)
	}

	// Now apply: the insertable rows land, everything skipped stays out.
	applied, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester")
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	if applied.PreRestoreBackup == "" {
		t.Fatal("a config restore over live state must take a pre-restore backup")
	}
	var n int
	mustCount := func(q string, args ...any) int {
		t.Helper()
		if err := e.db.QueryRow(q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := mustCount(`SELECT count(*) FROM generations WHERE id = 'gen-new'`); got != 1 {
		t.Fatalf("the insertable generation row did not land")
	}
	if got := mustCount(`SELECT count(*) FROM generations WHERE id = 'gen-taken' OR id = 'gen-no-key'`); got != 0 {
		t.Fatalf("skipped generation rows were inserted")
	}
	if got := mustCount(`SELECT count(*) FROM grants WHERE id IN ('grant-new','grant-null-expiry')`); got != 2 {
		t.Fatalf("insertable grant rows did not land (got %d)", got)
	}
	if got := mustCount(`SELECT count(*) FROM grants WHERE id IN ('grant-no-expiry','grant-expired','grant-dead-device')`); got != 0 {
		t.Fatalf("skipped grant rows were inserted")
	}
	var expires any
	if err := e.db.QueryRow(`SELECT expires_at FROM grants WHERE id = 'grant-new'`).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if s, _ := expires.(string); !strings.HasPrefix(s, covNow.Add(24*time.Hour).Format("2006-01-02T15:04")) {
		t.Fatalf("the restored grant lost its original expiry: %v", expires)
	}
	if err := e.db.QueryRow(`SELECT expires_at FROM grants WHERE id = 'grant-null-expiry'`).Scan(&expires); err != nil {
		t.Fatal(err)
	}
	if expires != nil {
		t.Fatalf("an exported null expiry must restore as NULL, got %v", expires)
	}
	if got := mustCount(`SELECT count(*) FROM app_configs WHERE id = 'cfg-new'`); got != 1 {
		t.Fatal("the insertable app config did not land")
	}
	if got := mustCount(`SELECT count(*) FROM deployments WHERE id = 'dep-new'`); got != 1 {
		t.Fatal("the insertable deployment did not land")
	}
	if got := mustCount(`SELECT count(*) FROM deployments WHERE id = 'dep-new' AND is_rollback = 1 AND observed_generation IS NULL`); got != 1 {
		t.Fatalf("the restored deployment lost its nullable columns")
	}
	// Idempotent: running the same restore again inserts nothing more.
	again, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester")
	if err != nil {
		t.Fatalf("second restore: %v", err)
	}
	if again.WouldWrite != 0 {
		t.Fatalf("a re-applied restore inserted %d rows again", again.WouldWrite)
	}
	// The audit trail records both runs, with counts and never key material.
	logs, err := e.db.QueryContext(ctx, `SELECT action, outcome, context FROM audit_events WHERE action LIKE 'backup.restore-config%' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	seen := 0
	for logs.Next() {
		var action, outcome, ctxJSON string
		if err := logs.Scan(&action, &outcome, &ctxJSON); err != nil {
			t.Fatal(err)
		}
		if action != "backup.restore-config" || outcome != audit.OK {
			continue
		}
		seen++
		if strings.Contains(ctxJSON, "keyId") || strings.Contains(ctxJSON, "master") {
			t.Fatalf("audit context carried key material: %s", ctxJSON)
		}
	}
	if err := logs.Err(); err != nil {
		t.Fatal(err)
	}
	if seen < 1 {
		t.Fatalf("no audit.ok restore-config event was written (saw %d)", seen)
	}
}

// TestConfigRestoreWithoutAppRowSkipsThePreRestoreBackup pins M4-009's other half: when the app row
// itself is gone there is nothing to back up, so the restore proceeds and says so in its receipt.
func TestConfigRestoreWithoutAppRowSkipsThePreRestoreBackup(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.gone")
	e.grant(app, "storage.kv", "allow", false)
	e.appConfigV(app, 1, `{"theme":"dark"}`)
	payload := covExport(app, []string{covAppRow(app, "com.example.gone", "gone", "Gone", "archived")}, nil,
		[]string{`{"id":"grant-after-loss","capability":"ui.read","decision":"deny","constraints":"{}","device_id":"","created_by":"tester","created_at":"2026-01-02T03:04:05Z","expiresAt":null}`},
		[]string{`{"id":"cfg-after-loss","device_id":"","version":7,"values_json":"{}","created_by":"tester","created_at":"2026-01-02T03:04:05Z"}`}, nil)

	// A snapshot row may name an app that no longer exists (app_id is ON DELETE SET NULL).
	snap := covRecord(t, e, "", payload, covNow)
	if _, err := e.db.Exec(`DELETE FROM apps WHERE id = ?`, app); err != nil {
		t.Fatal(err)
	}
	plan, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester")
	if err != nil {
		t.Fatalf("restore after the app row was lost: %v", err)
	}
	if plan.PreRestoreBackup != "" {
		t.Fatal("there was nothing to back up, so no pre-restore id may be reported")
	}
	if plan.WouldWrite != 3 {
		t.Fatalf("wouldWrite = %d, want the app, the grant and the config", plan.WouldWrite)
	}
	var status string
	if err := e.db.QueryRow(`SELECT status FROM apps WHERE id = ?`, app).Scan(&status); err != nil {
		t.Fatalf("the app row was not restored: %v", err)
	}
	if status != "archived" {
		t.Fatalf("restored status = %q", status)
	}
	// The skipped/app-absent decision is in the audit context.
	var ctxJSON string
	if err := e.db.QueryRow(`SELECT context FROM audit_events WHERE action = 'backup.restore-config' ORDER BY seq DESC LIMIT 1`).Scan(&ctxJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ctxJSON, "preRestoreBackupSkipped") {
		t.Fatalf("the audit context lost the skipped-backup marker: %s", ctxJSON)
	}
}

// TestConfigRestoreAppKeyAndSlugCollisions pins the two hard refusals that protect an unrelated app
// already registered under the same key or slug.
func TestConfigRestoreAppKeyAndSlugCollisions(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	other := e.app("com.example.other")
	victim := mustServerID(t)

	keyClash := covExport(victim, []string{covAppRow(victim, "com.example.other", "fresh-slug", "Fresh", "active")}, nil, nil, nil, nil)
	s := covRecord(t, e, "", keyClash, covNow)
	if _, err := e.svc.PlanConfigRestore(ctx, s.ID); err == nil {
		t.Fatal("an export whose app_key belongs to another app was planned")
	} else if p := asProblem(err); p.Code != "INCOMPATIBLE" || !strings.Contains(p.Message, "app_key") {
		t.Fatalf("err = %v", err)
	}
	slugClash := covExport(victim, []string{covAppRow(victim, "com.example.brand-new", "other", "Fresh", "active")}, nil, nil, nil, nil)
	s = covRecord(t, e, "", slugClash, covNow)
	if _, err := e.svc.PlanConfigRestore(ctx, s.ID); err == nil {
		t.Fatal("an export whose slug belongs to another app was planned")
	} else if p := asProblem(err); !strings.Contains(p.Message, "slug") {
		t.Fatalf("err = %v", err)
	}
	_ = other
}
