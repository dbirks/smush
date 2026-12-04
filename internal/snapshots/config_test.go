package snapshots

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/objects"
	"github.com/google/uuid"
)

// forbiddenPayloadWords must never appear as a JSON key inside a config export (G-03).
var forbiddenPayloadWords = []string{
	"secret", "token", "password", "passwd", "phrase", "private", "credential", "cookie",
	"authorization", "csrf", "session", "jwk", "thumbprint", "dpop", "audit", "revok",
	"expires_at", "api_key", "apikey", "nonce", "ciphertext", "key_version",
}

// walkKeys visits every JSON object key in v.
func walkKeys(t *testing.T, v any, visit func(string)) {
	t.Helper()
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			visit(k)
			walkKeys(t, child, visit)
		}
	case []any:
		for _, el := range node {
			walkKeys(t, el, visit)
		}
	}
}

func TestCreateConfigExportsNoSecretsAuditOrRevocations(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	app := e.app("com.example.idea-inbox")

	const (
		canarySecret   = "marker-vault-value-0001"
		canaryAudit    = "marker-audit-detail-0002"
		canaryToken    = "marker-admin-row-0003"
		canaryKeyRef   = "marker-key-ref-0004"
		canaryPassword = "marker-admin-0005"
		canaryPath     = "/home/dev/marker-project-path"
	)
	now := e.clk.Now().UTC().Format(time.RFC3339)
	e.secret("api-token", canarySecret)
	e.auditEvent("device.approve", canaryAudit)
	if _, err := e.db.Exec(`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at, rotated_from)
			VALUES ('key-test', 'placeholder-public-key', ?, 'active', ?, NULL)`, canaryKeyRef, now); err != nil {
		t.Fatal(err)
	}
	e.generation(app, 1, "", e.mustPut(ctx, []byte("bundle-bytes")))
	e.grant(app, "storage.kv", "allow", false)
	e.grant(app, "network.fetch", "allow", true)
	e.appConfig(app, `{"theme":"dark"}`)
	e.deployment(app, e.device("watch"), 1)
	if _, err := e.db.Exec(`INSERT INTO admin_tokens (id, token_hash, admin_id, kind, label, scopes, app_ids,
			created_at, expires_at, used_at, revoked_at)
			VALUES (?, ?, NULL, 'cli', 'laptop', '["admin"]', '[]', ?, NULL, NULL, NULL)`,
		uuid.Must(uuid.NewV7()).String(), canaryToken, now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`INSERT INTO administrators (id, username, password_hash, created_at, updated_at)
		VALUES (?, 'admin', ?, ?, ?)`, uuid.Must(uuid.NewV7()).String(), canaryPassword, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Exec(`UPDATE apps SET project_path = ? WHERE id = ?`, canaryPath, app); err != nil {
		t.Fatal(err)
	}

	snap, err := e.svc.CreateConfig(ctx, app, "tester")
	if err != nil {
		t.Fatalf("CreateConfig: %v", err)
	}
	if snap.Kind != KindConfig || snap.Encrypted() {
		t.Fatalf("snapshot = %+v", snap)
	}
	raw, err := e.objs.ReadAll(ctx, snap.ObjectHash, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if objects.Hash(raw) != snap.ObjectHash {
		t.Fatal("export object does not match its hash")
	}
	text := string(raw)
	for _, leak := range []string{canarySecret, canaryAudit, canaryToken, canaryKeyRef, canaryPassword, canaryPath} {
		if strings.Contains(text, leak) {
			t.Fatalf("config export leaked %q", leak)
		}
	}

	var export map[string]any
	if err := json.Unmarshal(raw, &export); err != nil {
		t.Fatalf("export is not JSON: %v", err)
	}
	var bad []string
	walkKeys(t, export, func(k string) {
		lower := strings.ToLower(k)
		for _, word := range forbiddenPayloadWords {
			if strings.Contains(lower, word) {
				bad = append(bad, k)
			}
		}
	})
	if len(bad) > 0 {
		t.Fatalf("config export carries credential-shaped keys %v\n%s", dedupe(bad), text)
	}

	// The sections a recovery operator needs are present and populated.
	for _, section := range []string{"apps", "generations", "grants", "appConfigs", "deployments"} {
		rows, ok := export[section].([]any)
		if !ok || len(rows) == 0 {
			t.Fatalf("export section %q is missing or empty: %v", section, export[section])
		}
	}
	row := export["apps"].([]any)[0].(map[string]any)
	if row["app_key"] != "com.example.idea-inbox" {
		t.Fatalf("app row = %v", row)
	}
	if _, ok := row["project_path"]; ok {
		t.Fatalf("app row carries project_path: %v", row)
	}
	if _, ok := row["slug"]; !ok {
		t.Fatalf("app row lost its slug: %v", row)
	}
	// Two grants exist, one revoked: only the live one is exported, without revocation columns.
	if grants := export["grants"].([]any); len(grants) != 1 {
		t.Fatalf("exported %d grants, want the single live one: %v", len(grants), grants)
	}
	if om, ok := export["omitted"].(map[string]any); !ok || om["grantsSkipped"] != float64(1) {
		t.Fatalf("export does not record the skipped revoked grant: %v", export["omitted"])
	}
	if got := snap.Manifest["tables"].(map[string]any)["grants"]; got != 1 {
		t.Fatalf("manifest table counts = %v", snap.Manifest["tables"])
	}
	joined := strings.Join(anyStrings(snap.Manifest["notExported"]), ",")
	for _, want := range []string{"secrets", "audit_events", "signing_keys", "device_tokens", "grant_revocations", "grants.revoked_at"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("manifest does not record %q as excluded: %v", want, joined)
		}
	}

	// Read-back through the service agrees with the stored object.
	back, err := e.svc.ConfigExport(ctx, snap.ID)
	if err != nil {
		t.Fatalf("ConfigExport: %v", err)
	}
	if len(back["apps"].([]any)) != 1 {
		t.Fatalf("ConfigExport returned %v", back)
	}
}

func TestCreateConfigRejectsUnknownApp(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.CreateConfig(context.Background(), uuid.NewString(), "tester"); err == nil {
		t.Fatal("CreateConfig accepted an unknown app")
	} else if p := asProblem(err); p.Code != "NOT_FOUND" {
		t.Fatalf("error = %v", err)
	}
}

func anyStrings(v any) []string {
	items, _ := v.([]string)
	return items
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
