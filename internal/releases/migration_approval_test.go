package releases

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

func TestMigrationApprovalRoute(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.migration")
	for _, version := range []int{1, 2, 2} {
		m := testManifest(app, 0)
		m.Targets = []string{"watchos"}
		m.StorageSchemaVersion = version
		m.EntryObject = s.putObject("migration bundle")
		m.EntryBytes = int64(len("migration bundle"))
		for i := range m.Assets {
			m.Assets[i].Hash = s.putObject("asset")
			m.Assets[i].Bytes = 5
		}
		m.SourceObject = ""
		if _, err := s.store.Create(s.ctx, app, m, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	h := routeMux(DeployRoutes(s.dep, s.store, s.objs), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"deploy"}})
	post := func(body string) *httpx.Problem {
		t.Helper()
		rec := call(t, h, http.MethodPost, "/api/v1/apps/com.example.migration/deployments", jsonBody(body), "application/json")
		if rec.Code == http.StatusCreated {
			return nil
		}
		if rec.Code != http.StatusConflict {
			t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
		var response struct {
			Error httpx.Problem `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return &response.Error
	}
	if p := post(`{"deviceId":"` + devWatch + `","generation":3}`); p != nil {
		t.Fatal(p)
	}
	if p := post(`{"deviceId":"` + devWatch + `","generation":2,"rollback":true,"confirm":true}`); p != nil {
		t.Fatal(p)
	}
	body := `{"deviceId":"` + devWatch + `","generation":1,"rollback":true,"confirm":true}`
	p := post(body)
	if p == nil || p.Code != httpx.CodeConflict || p.Details["reason"] != "migration_approval_required" ||
		p.Details["from"] != float64(2) || p.Details["to"] != float64(1) || p.Details["migrations"] == nil {
		t.Fatalf("problem = %#v", p)
	}
	// RR37-001: the refusal names the device the downgrade was refused for.
	if p.Details["device"] != devWatch {
		t.Errorf("409 details device = %v, want %s", p.Details["device"], devWatch)
	}
	if p := post(`{"deviceId":"` + devWatch + `","generation":1,"rollback":true,"confirm":true,"approveMigration":true}`); p != nil {
		t.Fatal(p)
	}
	var actor, action, auditContext string
	if err := s.db.QueryRow(`SELECT actor_id, action, context FROM audit_events WHERE action = 'deployment.migration_approved'`).Scan(&actor, &action, &auditContext); err != nil || actor != "admin-1" {
		t.Fatalf("audit actor=%q action=%q err=%v", actor, action, err)
	}
	// The approval is per (device, app, generation), so the audit row must say which
	// device it was approved for (RR37-001) — Target alone is the app UUID.
	var ctx map[string]any
	if err := json.Unmarshal([]byte(auditContext), &ctx); err != nil {
		t.Fatalf("audit context %s: %v", auditContext, err)
	}
	if ctx["device"] != devWatch {
		t.Errorf("audit context device = %v, want %s (context %s)", ctx["device"], devWatch, auditContext)
	}
	for _, key := range []string{"from", "to", "reason", "migrations"} {
		if ctx[key] == nil {
			t.Errorf("audit context lost %q: %s", key, auditContext)
		}
	}
	// A stale device acknowledgment cannot advance a superseded deployment.
	if err := s.ackSeq(devWatch, app, 1, DeployDownloading, nil, ""); problemCode(err) != httpx.CodeStaleRevision {
		t.Fatalf("stale ack: %v", err)
	}
}
