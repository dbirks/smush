package snapshots

import (
	"net/http"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestRouteConfigReadEnforcesAppScope (M4-001): reading a config backup enforces the actor's app
// scope against the snapshot's app before the payload is read — a token restricted to app A
// cannot pull app B's export just because it learned B's snapshot id.
func TestRouteConfigReadEnforcesAppScope(t *testing.T) {
	e := newEnv(t)
	appA := e.app("com.example.scopea")
	appB := e.app("com.example.scopeb")
	cfg, err := e.svc.CreateConfig(e.ctx(), appB, "tester")
	if err != nil {
		t.Fatal(err)
	}
	path := "/backups/" + cfg.ID + "/config"

	// An unrestricted admin may read it.
	if rec := e.request(http.MethodGet, path, nil); rec.Code != http.StatusOK {
		t.Fatalf("unrestricted read status = %d body %s", rec.Code, rec.Body.String())
	}
	// A token restricted to app B may read it.
	rec := e.requestAs(http.MethodGet, path, nil,
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "lim-b", Scopes: []string{"admin"}, AppIDs: []string{appB}})
	if rec.Code != http.StatusOK {
		t.Fatalf("same-app scoped read status = %d body %s", rec.Code, rec.Body.String())
	}
	// A token restricted to app A may not, even knowing B's snapshot id.
	rec = e.requestAs(http.MethodGet, path, nil,
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "lim-a", Scopes: []string{"admin"}, AppIDs: []string{appA}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-app read status = %d body %s", rec.Code, rec.Body.String())
	}
	if p := decodeProblem(t, rec); p.Code != httpx.CodeForbidden {
		t.Fatalf("cross-app problem = %+v", p)
	}
	// Anonymous gets no read either.
	rec = e.request(http.MethodGet, path, nil, "none")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous read status = %d", rec.Code)
	}
}

// TestRouteDataBackupEncryptedByDefaultAndPlaintextAudited (M4-003): a data backup request with
// no flags is stored encrypted; only the explicit plaintext:true opt-out stores the raw database,
// and that opt-out is recorded in the audit log.
func TestRouteDataBackupEncryptedByDefaultAndPlaintextAudited(t *testing.T) {
	e := newEnv(t)
	app := e.app("com.example.defaultenc")
	e.kv(app, "note/1", map[string]any{"body": "defaultenc-marker-0003"})

	// No flags: encrypted by default.
	rec := e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("default create status = %d body %s", rec.Code, rec.Body.String())
	}
	var enc Snapshot
	decodeJSON(t, rec, &enc)
	if !enc.Encrypted() || enc.KeyID() != "v1" {
		t.Fatalf("default data backup is not encrypted: %v", enc.Manifest)
	}
	raw, err := e.objs.ReadAll(e.ctx(), enc.ObjectHash, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(raw), magic) {
		t.Fatal("default backup object is not a sealed envelope")
	}
	if strings.Contains(string(raw), "defaultenc-marker-0003") {
		t.Fatal("default backup object still contains the plaintext value")
	}

	// Explicit plaintext opt-out: the raw database is stored, and the audit records the choice.
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data", "plaintext": true})
	var plain Snapshot
	decodeJSON(t, rec, &plain)
	if plain.Encrypted() {
		t.Fatalf("plaintext:true was ignored: %v", plain.Manifest)
	}
	raw, err = e.objs.ReadAll(e.ctx(), plain.ObjectHash, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "defaultenc-marker-0003") {
		t.Fatal("plaintext backup does not hold the raw database")
	}

	var contexts []string
	rows, err := e.db.Query(`SELECT context FROM audit_events WHERE action = 'backup.create' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			t.Fatal(err)
		}
		contexts = append(contexts, c)
	}
	if len(contexts) != 2 {
		t.Fatalf("audit holds %d backup.create events, want 2: %v", len(contexts), contexts)
	}
	if !strings.Contains(contexts[0], `"plaintext":false`) {
		t.Fatalf("encrypted backup audit = %s", contexts[0])
	}
	if !strings.Contains(contexts[1], `"plaintext":true`) {
		t.Fatalf("plaintext opt-out was not audited: %s", contexts[1])
	}

	// Configuration exports ignore the flag: they are never encrypted.
	rec = e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "config", "plaintext": true})
	var cfg Snapshot
	decodeJSON(t, rec, &cfg)
	if cfg.Kind != KindConfig || cfg.Encrypted() {
		t.Fatalf("config create with plaintext flag = %+v", cfg.Manifest)
	}
}

// TestRouteConfigRestoreDryRunThenConfirm (M4-009): the restore-config route dry-runs, refuses an
// unconfirmed apply, applies with confirm=true, and enforces the actor's app scope.
func TestRouteConfigRestoreDryRunThenConfirm(t *testing.T) {
	e := newEnv(t)
	app := e.app("com.example.cfgroute")
	e.grant(app, "storage.kv", "allow", false)
	e.appConfig(app, `{"theme":"dark"}`)
	cfg, err := e.svc.CreateConfig(e.ctx(), app, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`DELETE FROM app_configs WHERE app_id = ?`, app); err != nil {
		t.Fatal(err)
	}
	path := "/backups/" + cfg.ID + "/restore-config"

	rec := e.request(http.MethodPost, path, map[string]any{"dryRun": true})
	var plan ConfigRestorePlan
	decodeJSON(t, rec, &plan)
	if plan.WouldWrite != 1 || plan.PreRestoreBackup != "" {
		t.Fatalf("dry-run plan = %+v", plan)
	}

	rec = e.request(http.MethodPost, path, map[string]any{})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unconfirmed restore status = %d body %s", rec.Code, rec.Body.String())
	}
	if p := decodeProblem(t, rec); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("unconfirmed problem = %+v", p)
	}

	rec = e.request(http.MethodPost, path, map[string]any{"confirm": true})
	decodeJSON(t, rec, &plan)
	if plan.PreRestoreBackup == "" || plan.WouldWrite != 1 {
		t.Fatalf("confirmed restore plan = %+v", plan)
	}
	var n int
	if err := e.db.QueryRow(`SELECT count(*) FROM app_configs WHERE app_id = ?`, app).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("app config rows after route restore = %d, want 1", n)
	}

	// A token restricted to another app may not restore this one.
	appB := e.app("com.example.cfgrouteb")
	rec = e.requestAs(http.MethodPost, path, map[string]any{"confirm": true},
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "lim", Scopes: []string{"admin"}, AppIDs: []string{appB}})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-app config restore status = %d body %s", rec.Code, rec.Body.String())
	}

	// A data snapshot on the route is refused as the wrong kind.
	data, err := e.svc.CreateData(e.ctx(), app, "tester", false)
	if err != nil {
		t.Fatal(err)
	}
	rec = e.request(http.MethodPost, "/backups/"+data.ID+"/restore-config", map[string]any{"dryRun": true})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("data snapshot on restore-config status = %d body %s", rec.Code, rec.Body.String())
	}
}
