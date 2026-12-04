package snapshots

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

func TestBackupKeyRoutes(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ve.mux = ve.routesMux("admin")
	ctx := context.Background()
	app := ve.app("com.example.routekeys")
	snap, err := ve.svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatal(err)
	}
	delete(snap.Manifest, "keyId")
	manifest, err := json.Marshal(snap.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ve.db.Exec(`UPDATE snapshots SET manifest_json = ? WHERE id = ?`, string(manifest), snap.ID); err != nil {
		t.Fatal(err)
	}
	if err = ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/admin/backups/keys", "/admin/backups/rekey"} {
		method := http.MethodGet
		var body any
		if path == "/admin/backups/rekey" {
			method = http.MethodPost
			body = map[string]any{}
		}
		if rec := ve.request(method, path, body, "none"); rec.Code != http.StatusForbidden {
			t.Fatalf("anonymous %s: %d", path, rec.Code)
		}
		actor := &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"admin"}, AppIDs: []string{app}}
		if rec := ve.requestAs(method, path, body, actor); rec.Code != http.StatusForbidden {
			t.Fatalf("restricted %s: %d", path, rec.Code)
		}
	}
	rec := ve.request(http.MethodGet, "/admin/backups/keys", nil)
	var keys struct {
		Items []struct {
			KeyID     string `json:"keyId"`
			Dependent int    `json:"dependentBackups"`
		} `json:"items"`
	}
	if rec.Code != 200 {
		t.Fatalf("keys: %d %s", rec.Code, rec.Body)
	}
	decodeJSON(t, rec, &keys)
	if len(keys.Items) != 2 || keys.Items[0].KeyID != "master" || keys.Items[0].Dependent != 1 || keys.Items[1].Dependent != 0 {
		t.Fatalf("keys: %+v", keys)
	}
	rec = ve.request(http.MethodPost, "/admin/backups/rekey", map[string]any{})
	var result struct {
		DryRun     bool `json:"dryRun"`
		WouldRekey int  `json:"wouldRekey"`
		Rekeyed    int  `json:"rekeyed"`
	}
	if rec.Code != 200 {
		t.Fatalf("dry run: %d %s", rec.Code, rec.Body)
	}
	decodeJSON(t, rec, &result)
	if !result.DryRun || result.WouldRekey != 1 || result.Rekeyed != 0 {
		t.Fatalf("dry run: %+v", result)
	}
	if n, err := ve.svc.DependentBackups(ctx, "master"); err != nil || n != 1 {
		t.Fatalf("dry run changed backup: %d %v", n, err)
	}
	rec = ve.request(http.MethodPost, "/admin/backups/rekey", map[string]any{"confirm": true})
	if rec.Code != 200 {
		t.Fatalf("confirm: %d %s", rec.Code, rec.Body)
	}
	decodeJSON(t, rec, &result)
	if result.Rekeyed != 1 {
		t.Fatalf("confirm: %+v", result)
	}
	rec = ve.request(http.MethodGet, "/admin/backups/keys", nil)
	if rec.Code != 200 {
		t.Fatalf("keys after rekey: %d %s", rec.Code, rec.Body)
	}
	decodeJSON(t, rec, &keys)
	if len(keys.Items) != 2 || keys.Items[0].KeyID != "master" || keys.Items[0].Dependent != 0 || keys.Items[1].Dependent != 1 {
		t.Fatalf("keys after rekey: %+v", keys)
	}
	if err := ve.svc.CheckKeyRetirement(ctx, "master"); err != nil {
		t.Fatal(err)
	}
}

// RR9-005: a rekey pass that stops part-way reports how far it got, in the error response and in
// the audit trail, without exposing key material.
func TestBackupRekeyRouteReportsPartialProgress(t *testing.T) {
	ve := newVaultBackupEnv(t)
	ve.mux = ve.routesMux("admin")
	ctx := context.Background()
	app := ve.app("com.example.partialrekey")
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
	if err := ve.vaultSvc.Rotate(ctx); err != nil {
		t.Fatal(err)
	}

	// Force the pass to stop on the second backup: its manifest now claims a payload hash the
	// stored envelope cannot produce.
	b2.Manifest["plainHash"] = "sha256:" + strings.Repeat("0", 64)
	m, err := json.Marshal(b2.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ve.db.Exec(`UPDATE snapshots SET manifest_json = ? WHERE id = ?`, string(m), b2.ID); err != nil {
		t.Fatal(err)
	}

	rec := ve.request(http.MethodPost, "/admin/backups/rekey", map[string]any{"confirm": true})
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("partial rekey status = %d, want 422: %s", rec.Code, rec.Body)
	}
	prob := decodeProblem(t, rec)
	if prob.Code != httpx.CodeIncompatible {
		t.Fatalf("partial rekey code = %s, want INCOMPATIBLE", prob.Code)
	}
	if got := prob.Details["rekeyed"]; got != float64(1) {
		t.Fatalf("details[rekeyed] = %v, want 1", got)
	}
	if got := prob.Details["failedBackupId"]; got != b2.ID {
		t.Fatalf("details[failedBackupId] = %v, want %s", got, b2.ID)
	}
	if got := prob.Details["checked"]; got != float64(2) {
		t.Fatalf("details[checked] = %v, want 2", got)
	}
	if got := prob.Details["resumable"]; got != true {
		t.Fatalf("details[resumable] = %v, want true", got)
	}
	if got := prob.Details["activeKeyId"]; got != "master.v2" {
		t.Fatalf("details[activeKeyId] = %v, want master.v2", got)
	}

	log := audit.New(ve.db, ve.clk.Now)
	events, _, err := log.List(ctx, audit.Query{Action: "backup.rekey-run", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Outcome != audit.Error {
		t.Fatalf("rekey-run events: %+v", events)
	}
	if ctxJSON, err := json.Marshal(events[0].Context); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(ctxJSON), `"reencrypted":1`) || !strings.Contains(string(ctxJSON), `"checked":2`) {
		t.Fatalf("rekey-run context lost the progress: %s", ctxJSON)
	}
	failed, _, err := log.List(ctx, audit.Query{Action: "backup.rekey-failed", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(failed) != 1 || failed[0].Target != b2.ID || failed[0].Outcome != audit.Error {
		t.Fatalf("rekey-failed events: %+v", failed)
	}

	// The committed half of the run survived, so a retry starts from there: the first backup is
	// already on the active key and only the broken one fails again, now with zero progress.
	if k := mustKey(t, ve, b1.ID); k != "master.v2" {
		t.Fatalf("b1 key after partial run = %s, want master.v2", k)
	}
	if k := mustKey(t, ve, b2.ID); k != "master" {
		t.Fatalf("b1 key after partial run = %s, want master", k)
	}
	rec = ve.request(http.MethodPost, "/admin/backups/rekey", map[string]any{"confirm": true})
	prob = decodeProblem(t, rec)
	if got := prob.Details["rekeyed"]; got != float64(0) {
		t.Fatalf("retry details[rekeyed] = %v, want 0", got)
	}
	if got := prob.Details["failedBackupId"]; got != b2.ID {
		t.Fatalf("retry details[failedBackupId] = %v, want %s", got, b2.ID)
	}
	if got := prob.Details["skipped"]; got != float64(1) {
		t.Fatalf("retry details[skipped] = %v, want 1", got)
	}
}

func mustKey(t *testing.T, ve *vaultBackupEnv, snapID string) string {
	t.Helper()
	var manifest string
	if err := ve.db.QueryRow(`SELECT manifest_json FROM snapshots WHERE id = ?`, snapID).Scan(&manifest); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(manifest), &m); err != nil {
		t.Fatal(err)
	}
	k, _ := m["keyId"].(string)
	return k
}
