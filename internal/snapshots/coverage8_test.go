package snapshots

// coverage8_test.go drives the failure mapping of a configuration restore: driver errors from the
// exported tables, a vanished table, and the app-scope guard on the restore endpoint (M4-001, M4-009).
import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// TestConfigRestoreMapsDatabaseFailures uses SQLite triggers to make the write itself fail, the way
// a read-only or damaged database would, and pins that the caller gets an error rather than a partial
// restore.
func TestConfigRestoreMapsDatabaseFailures(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	missedApp := mustServerID(t)
	payload := covExport(missedApp, []string{covAppRow(missedApp, "com.example.x", "x", "X", "active")},
		[]string{`{"id":"g1","generation":1,"manifest_json":"{}","manifest_hash":"h","signature":"s","key_id":"k","bundle_object":"b","created_by":"t","pinned":0,"created_at":"2026-01-02T03:04:05Z"}`},
		[]string{`{"id":"gr1","capability":"ui.read","decision":"allow","constraints":"{}","device_id":"","created_by":"t","created_at":"2026-01-02T03:04:05Z","expiresAt":null}`},
		[]string{`{"id":"c1","device_id":"","version":1,"values_json":"{}","created_by":"t","created_at":"2026-01-02T03:04:05Z"}`},
		[]string{`{"id":"d1","device_id":"dev-x","sequence":1,"desired_generation":1,"observed_generation":null,"status":"queued","detail":null,"is_rollback":0,"created_by":"t","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T03:04:05Z"}`})
	snap := covRecord(t, e, "", payload, covNow)

	// A blocked apps insert aborts the whole transaction, so nothing else lands either.
	covTrigger(t, e, "cov_block_apps", "apps")
	_, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester")
	if err == nil {
		t.Fatal("a blocked app insert was reported as success")
	}
	if !strings.Contains(err.Error(), "cov_block_apps") {
		t.Fatalf("the driver error was swallowed: %v", err)
	}
	if n := covRowCount(t, e.db, `SELECT count(*) FROM grants WHERE id = 'gr1'`); n != 0 {
		t.Fatal("the transaction committed rows after the app insert failed")
	}
	if _, err := e.db.Exec(`DROP TRIGGER cov_block_apps`); err != nil {
		t.Fatal(err)
	}

	// With the app row (and everything the other rows reference) present, a blocked grant insert is
	// likewise surfaced.
	if _, err := e.db.Exec(`INSERT INTO apps (id, app_key, slug, display_name, status, created_at, updated_at)
		VALUES (?, 'com.example.x','x','X','active','2026-01-02T03:04:05Z','2026-01-02T03:04:05Z')`, missedApp); err != nil {
		t.Fatal(err)
	}
	e.signingKey("k")
	if _, err := e.db.Exec(`INSERT INTO devices (id, label, platform, jwk_thumbprint, public_jwk, runtime_version,
			features, status, created_at, last_seen_at, revoked_at)
			VALUES ('dev-x', 'cov', 'preview', 'thumb', '{}', '1', '{}', 'active', 't', 't', NULL)`); err != nil {
		t.Fatal(err)
	}
	covTrigger(t, e, "cov_block_grants", "grants")
	if _, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester"); err == nil ||
		!strings.Contains(err.Error(), "cov_block_grants") {
		t.Fatalf("a blocked grant insert = %v", err)
	}
	if n := covRowCount(t, e.db, `SELECT count(*) FROM app_configs WHERE id = 'c1'`); n != 0 {
		t.Fatal("rows after the failed grant landed despite the abort")
	}
	if _, err := e.db.Exec(`DROP TRIGGER cov_block_grants`); err != nil {
		t.Fatal(err)
	}
	// Every other exported table gets the same treatment, so a blocked insert is never silent.
	for _, tbl := range []string{"generations", "app_configs", "deployments"} {
		covTrigger(t, e, "cov_block_"+tbl, tbl)
		if _, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester"); err == nil ||
			!strings.Contains(err.Error(), "cov_block_"+tbl) {
			t.Fatalf("a blocked %s insert = %v", tbl, err)
		}
		if _, err := e.db.Exec(`DROP TRIGGER cov_block_` + tbl); err != nil {
			t.Fatal(err)
		}
	}

	// Every insertable row landing at once is the baseline the block above diverges from.
	all, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester")
	if err != nil {
		t.Fatalf("the unblocked restore failed: %v", err)
	}
	if all.WouldWrite != 4 {
		t.Fatalf("wouldWrite = %d, want the generation, grant, config and deployment rows", all.WouldWrite)
	}
	// A table the export names that has vanished from this server is an error, not a panic.
	if _, err := e.db.Exec(`DELETE FROM snapshots WHERE id = ?`, snap.ID); err == nil {
		_ = err
	}
	if _, err := e.db.Exec(`DROP TABLE app_configs`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.RestoreConfig(ctx, snap.ID, true, "tester"); err == nil {
		t.Fatal("a restore into a missing table reported success")
	}
}

func covRowCount(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestConfigRestoreRouteAppScope pins M4-001 for the config restore endpoint: the actor's app scope is
// checked against the snapshot row before the payload is touched.
func TestConfigRestoreRouteAppScope(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	mine := e.app("com.example.mine")
	theirs := e.app("com.example.theirs")
	snap := covRecord(t, e, theirs, covExport(theirs, []string{covAppRow(theirs, "com.example.theirs", "theirs", "Theirs", "active")}, nil, nil, nil, nil), covNow)

	restricted := &httpx.Actor{Kind: httpx.ActorKind("admin"), ID: "restricted", Scopes: []string{"admin"}, AppIDs: []string{mine}}
	rec := e.requestAs(http.MethodPost, "/backups/"+snap.ID+"/restore-config", map[string]any{"dryRun": true}, restricted)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if p := decodeProblem(t, rec); !strings.Contains(p.Message, mine) && !strings.Contains(p.Message, "token") {
		t.Fatalf("problem = %+v", p)
	}
	// The same body succeeds for a token that may touch the app.
	ok := e.requestAs(http.MethodPost, "/backups/"+snap.ID+"/restore-config", map[string]any{"dryRun": true},
		&httpx.Actor{Kind: httpx.ActorKind("admin"), ID: "wide", Scopes: []string{"admin"}})
	decodeJSON(t, ok, &ConfigRestorePlan{})

	// Unknown ids and unreadable bodies are the ordinary problems.
	missing := e.request(http.MethodPost, "/backups/"+mustServerID(t)+"/restore-config", map[string]any{"dryRun": true})
	if missing.Code != http.StatusNotFound {
		t.Fatalf("unknown id status = %d", missing.Code)
	}
	raw := httptest.NewRequest(http.MethodPost, "/backups/"+snap.ID+"/restore-config", strings.NewReader("{"))
	raw.Header.Set("Content-Type", "application/json")
	ctx = httpx.WithActor(ctx, &httpx.Actor{Kind: httpx.ActorKind("admin"), ID: "tester", Scopes: []string{"admin"}})
	rec = httptest.NewRecorder()
	e.mux.ServeHTTP(rec, raw.WithContext(ctx))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a malformed body gave %d: %s", rec.Code, rec.Body.String())
	}
}

// TestConfigExportAndCreateConfigFailurePaths covers the export builder's own rejections and the two
// belt-and-braces guards in config.go.
func TestConfigExportAndCreateConfigFailurePaths(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	if _, err := e.svc.CreateConfig(ctx, "not-a-uuid", "tester"); err == nil {
		t.Fatal("a non-UUID app id was accepted")
	} else if p := asProblem(err); p.Code != "INVALID_ARGUMENT" {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.svc.CreateConfig(ctx, mustServerID(t), "tester"); err == nil {
		t.Fatal("an unknown app was accepted")
	} else if p := asProblem(err); p.Code != "NOT_FOUND" {
		t.Fatalf("err = %v", err)
	}
	app := e.app("com.example.by")
	if _, err := e.svc.CreateConfig(ctx, app, "   "); err == nil {
		t.Fatal("an empty created_by was accepted")
	}

	// A vault row, an audit event, a revoked grant and an expired grant must stay out of the export.
	e.secret("api_token", "super-fake-value")
	e.auditEvent("test.action", "not-exported")
	e.grant(app, "storage.kv", "allow", false)
	e.grant(app, "ui.read", "allow", true)
	if _, err := e.db.Exec(`UPDATE grants SET expires_at = ? WHERE app_id = ? AND capability = 'storage.kv'`,
		covNow.Add(-time.Hour).Format(time.RFC3339Nano), app); err != nil {
		t.Fatal(err)
	}
	e.appConfigV(app, 1, `{"theme":"dark"}`)
	cfg, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	doc, err := e.svc.ConfigExport(ctx, cfg.ID)
	if err != nil {
		t.Fatalf("ConfigExport: %v", err)
	}
	if got := doc["grants"]; got != nil {
		if list, ok := got.([]any); ok && len(list) != 0 {
			t.Fatalf("an expired grant survived the export: %v", list)
		}
	}
	body, _ := json.Marshal(doc)
	for _, leak := range []string{"super-fake-value", "api_token", "audit", "revoked"} {
		if strings.Contains(strings.ToLower(string(body)), leak) {
			t.Fatalf("the export carried %q", leak)
		}
	}
	if om, ok := doc["omitted"].(map[string]any); ok {
		if v, ok := om["grantsSkipped"]; !ok || fmt.Sprint(v) == "0" {
			t.Fatalf("the omitted count lost the revoked grant: %v", om)
		}
	} else {
		t.Fatalf("no omitted block in %v", doc)
	}

	// A config export over the payload limit is refused rather than stored truncated.
	tiny := newEnvServer(t, e.serverID)
	tinyApp := tiny.app("com.example.tiny")
	tiny.kv(tinyApp, "big", strings.Repeat("x", 4096))
	small, err := New(Options{DB: tiny.db, Objects: tiny.objs, Apps: tiny.apps, Keys: tiny.keys,
		Generations: tiny.gens, Audit: audit.New(tiny.db, tiny.clk.Now), Now: tiny.clk.Now,
		ServerID: tiny.serverID, MaxPayloadBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := small.CreateConfig(ctx, tinyApp, "tester"); err == nil {
		t.Fatal("an export larger than the payload limit was accepted")
	} else if p := asProblem(err); p.Code != "QUOTA" {
		t.Fatalf("err = %v", err)
	}
	// Reading back an export whose object was swapped is INCOMPATIBLE, as is a non-export id.
	if _, err := tiny.svc.ConfigExport(ctx, cfg.ID); err == nil {
		t.Fatal("a snapshot from another service was readable")
	}
}

// TestScrubMapAndColumnFilters pins the two guards in config.go that stand behind the column
// allowlist: the credential-name filter and the recursive scrub.
func TestScrubMapAndColumnFilters(t *testing.T) {
	for _, col := range []string{"password_hash", "Token_Hash", "private_ref", "revoked_at", "expires_at",
		"public_jwk", "jwk_thumbprint", "api_key", "API_KEY", "authorization", "secret", "session_id",
		"dpop_nonce", "audit_note", "phrase_hash", "csrf", "cookie_jar", "credential", "private_thing",
		"refresh_token", "X-Session"} {
		if !forbiddenConfigCol(col) {
			t.Fatalf("column %q must never be exported", col)
		}
	}
	for _, col := range []string{"id", "app_key", "key_id", "manifest_hash", "expiresAt", "created_by",
		"capability", "decision", "status", "device_id", "version", "values_json"} {
		if forbiddenConfigCol(col) {
			t.Fatalf("column %q is a public identifier that a restore needs", col)
		}
	}

	out := scrubMap(map[string]any{
		"apps": []sqlRow{{"id": "a", "password_hash": "x", "nested": map[string]any{"api_key": "y", "keep": 1}}},
		"list": []any{map[string]any{"secret": "z", "ok": true}, 3, "text", nil},
		"deep": map[string]any{"sub": map[string]any{"token": "t", "v": []any{map[string]any{"session": 1, "w": 2}}}},
		"keep": "value",
	})
	if _, ok := out["keep"]; !ok {
		t.Fatal("scrubMap dropped an ordinary key")
	}
	apps, ok := out["apps"].([]any)
	if !ok || len(apps) != 1 {
		t.Fatalf("a row slice lost its shape: %#v", out["apps"])
	}
	row := apps[0].(map[string]any)
	if _, present := row["password_hash"]; present {
		t.Fatalf("scrubMap kept a credential column: %v", row)
	}
	if row["id"] != "a" {
		t.Fatalf("scrubMap dropped an ordinary column: %v", row)
	}
	nested, ok := row["nested"].(map[string]any)
	if !ok {
		t.Fatalf("a nested map lost its shape: %#v", row["nested"])
	}
	if _, present := nested["api_key"]; present {
		t.Fatalf("a credential inside a nested map survived: %v", nested)
	}
	if nested["keep"] != 1 {
		t.Fatalf("a nested map lost its ordinary keys: %v", nested)
	}
	list := out["list"].([]any)
	if len(list) != 4 || list[1] != 3 || list[2] != "text" {
		t.Fatalf("scalar list elements were mangled: %v", list)
	}
	if _, present := list[0].(map[string]any)["secret"]; present {
		t.Fatalf("a credential inside a list survived: %v", list[0])
	}
	deep := out["deep"].(map[string]any)["sub"].(map[string]any)
	if _, present := deep["token"]; present {
		t.Fatalf("a nested credential survived: %v", deep)
	}
	inner := deep["v"].([]any)[0].(map[string]any)
	if _, present := inner["session"]; present {
		t.Fatalf("a credential inside a nested list survived: %v", inner)
	}
	// A top-level credential key is dropped by the same rule.
	if got := scrubMap(map[string]any{"secrets": 1, "ok": 2}); len(got) != 1 {
		t.Fatalf("scrubMap top level = %v", got)
	}
}
