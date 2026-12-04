package snapshots

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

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
