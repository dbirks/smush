package api

// Behavioural half of the audit-coverage requirement (SMUSH_IMPLEMENTATION_SPEC.md:181).
//
// audit_gate_test.go proves the route table is covered on paper. This file drives representative
// routes over HTTP against the wired server and reads audit_events back, because a route can be
// listed in a table and still journal nothing. The shapes the orchestrator's e2e run found
// missing are exactly the ones exercised here — login, app registration, release publish, token
// issuance — plus the vault write, where the second assertion matters: an audit trail that stores
// the secret it describes is worse than no trail, so every case here also checks that the value it
// sent appears nowhere in the table.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type auditHarnessT struct {
	s       *Server
	client  *http.Client
	base    string
	token   string // bearer token, "admin" superscope
	adminID string // the administrator that token belongs to
}

// auditHarness wires the real server (assembled by New, served by httptest rather than Run) and
// bootstraps it the way `smush serve` + first login would.
func auditHarness(t *testing.T) auditHarnessT {
	t.Helper()
	ctx := context.Background()
	s, err := New(ctx, Options{Paths: testPaths(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	boot, _, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.auth.RedeemBootstrap(ctx, boot, "audit-harness"); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err := s.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	token, err := s.auth.CreateToken(ctx, adminID, "audit-harness", []string{"admin"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return auditHarnessT{s: s, client: ts.Client(), base: ts.URL, token: token, adminID: adminID}
}

// call sends one admin-authenticated request and fails unless the status matches. An empty token
// sends the request unauthenticated, which is what /auth/login needs.
func (h auditHarnessT) call(t *testing.T, method, path, token string, body []byte, contentType string, want int) []byte {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = strings.NewReader(string(body))
	}
	req, err := http.NewRequest(method, h.base+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s: status %d want %d: %s", method, path, resp.StatusCode, want, out)
	}
	return out
}

type auditRow struct {
	Action, Target, Outcome, ActorID, Context string
}

// events returns every trail row, oldest first.
func (h auditHarnessT) events(t *testing.T) []auditRow {
	t.Helper()
	rows, err := h.s.db.Query(`SELECT action, COALESCE(target,''), outcome, COALESCE(actor_id,''), context
		FROM audit_events ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.Action, &r.Target, &r.Outcome, &r.ActorID, &r.Context); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// want fails unless the trail holds a row for action with this target and outcome.
func wantAudit(t *testing.T, events []auditRow, action, target, outcome string) auditRow {
	t.Helper()
	for _, e := range events {
		if e.Action == action && e.Target == target && (outcome == "" || e.Outcome == outcome) {
			return e
		}
	}
	t.Fatalf("no audit event %s target=%s outcome=%s; trail was:\n  %s", action, target, outcome, formatAuditRows(events))
	return auditRow{}
}

// wantNo fails if the trail holds any row for action at all.
func wantNoAudit(t *testing.T, events []auditRow, action string) {
	t.Helper()
	for _, e := range events {
		if e.Action == action {
			t.Errorf("trail holds %s although this request changed nothing: %+v", action, e)
		}
	}
}

func formatAuditRows(events []auditRow) string {
	parts := make([]string, 0, len(events))
	for _, e := range events {
		parts = append(parts, e.Action+"|"+e.Target+"|"+e.Outcome+"|actor="+e.ActorID+"|"+e.Context)
	}
	return strings.Join(parts, "\n  ")
}

// assertAbsent fails if any part of any trail row contains the literal string.
func (h auditHarnessT) assertAbsent(t *testing.T, secret string) {
	t.Helper()
	if secret == "" {
		t.Fatal("an empty needle would match every row")
	}
	var n int
	const q = `SELECT count(*) FROM audit_events WHERE
		action LIKE '%' || ? || '%' OR COALESCE(target,'') LIKE '%' || ? || '%'
		OR context LIKE '%' || ? || '%' OR COALESCE(actor_id,'') LIKE '%' || ? || '%'
		OR COALESCE(request_id,'') LIKE '%' || ? || '%'`
	if err := h.s.db.QueryRow(q, secret, secret, secret, secret, secret).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d audit row(s) carry the literal value %q", n, secret)
	}
}

// jsonBody marshals v or fails.
func jsonBody(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestAuditWiredAdminChangesWritesEvents walks the console's own story: log in, register an app,
// publish a release, issue and revoke a token, store a secret — the sequence
// scripts/e2e-preview.sh runs and that left the Overview "Recent activity" empty at 9e768a4 — and
// then reads the trail back through GET /admin/audit like the console does.
func TestAuditWiredAdminChangesWritesEvents(t *testing.T) {
	h := auditHarness(t)
	const passphrase = "fake-test-passphrase-for-audit-gate"

	// 0. First-run setup itself is journalled (S-03): the harness redeemed its token through
	// auth.Service, which is where that event is written.
	wantAudit(t, h.events(t), "admin.bootstrap", h.adminID, "ok")

	// 1. Login, failure then success. The password and the session cookie stay out of the trail.
	if err := h.s.auth.SetPassword(context.Background(), "admin", passphrase); err != nil {
		t.Fatal(err)
	}
	// A rejected attempt names no username: it may be a password typed into the wrong field.
	misTyped := "typed-into-" + "username-field-0"
	wrongPass := "wrong" + "-passphrase-0"
	h.call(t, http.MethodPost, "/api/v1/auth/login", "", jsonBody(t, map[string]string{
		"username": misTyped, "password": wrongPass}), "application/json", http.StatusUnauthorized)
	wantAudit(t, h.events(t), "admin.login", "", "error")
	h.assertAbsent(t, misTyped)
	// RR40-013: and the passphrase that was actually wrong, so a regression that echoed the
	// submitted body into the login context fails here instead of staying green on the needle below
	// (which comes from the successful login and is a different string).
	h.assertAbsent(t, wrongPass)
	h.call(t, http.MethodPost, "/api/v1/auth/login", "", jsonBody(t, map[string]string{
		"username": "admin", "password": passphrase}), "application/json", http.StatusOK)
	// RR40-010: a successful login names the administrator it authenticated, so
	// GET /admin/audit?actor=… can return the logins that opened an admin's activity.
	loginRow := wantAudit(t, h.events(t), "admin.login", "admin", "ok")
	if loginRow.ActorID != h.adminID {
		t.Errorf("admin.login(ok) actor_id = %q, want the authenticated administrator %q", loginRow.ActorID, h.adminID)
	}
	h.assertAbsent(t, passphrase)

	// 2. App registration, by the administrator that did it.
	created := h.call(t, http.MethodPost, "/api/v1/apps", h.token, jsonBody(t, map[string]string{
		"appId": "audit.example", "name": "Audit Probe"}), "application/json", http.StatusCreated)
	var app struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(created, &app); err != nil {
		t.Fatal(err)
	}
	row := wantAudit(t, h.events(t), "app.create", app.ID, "ok")
	if row.ActorID != h.adminID {
		t.Errorf("app.create actor_id = %q, want the acting administrator %q", row.ActorID, h.adminID)
	}
	if !strings.Contains(row.Context, "audit.example") {
		t.Errorf("app.create lost the reverse-DNS id it registered: %s", row.Context)
	}

	// 3. Release publish: the multipart generation upload, journalled inside the same transaction
	// that inserted the generation row.
	uploadJobsGeneration(t, h.client, h.base, h.token, app.ID, "audit.example", "test",
		[]byte(`globalThis.__smushBackend = {jobs:{test: () => null}};`))
	pub := wantAudit(t, h.events(t), "release.publish", app.ID, "ok")
	for _, forbidden := range []string{"__smushBackend", `"manifest":`, `"assets":`, `"configSchema":`} {
		if strings.Contains(pub.Context, forbidden) {
			t.Errorf("release.publish context carries payload-shaped text %q: %s", forbidden, pub.Context)
		}
	}
	if !strings.Contains(pub.Context, `"generation":1`) {
		t.Errorf("release.publish lost the generation number: %s", pub.Context)
	}

	// 4. Token issuance: the row names the token id and its metadata, never the secret.
	issued := h.call(t, http.MethodPost, "/api/v1/admin/tokens", h.token, jsonBody(t, map[string]any{
		"label": "audit-probe", "scopes": []string{"logs.read"}, "ttlSeconds": 3600}), "application/json", http.StatusCreated)
	var tok struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(issued, &tok); err != nil {
		t.Fatal(err)
	}
	wantAudit(t, h.events(t), "token.create", tok.ID, "ok")
	h.assertAbsent(t, tok.Token)
	h.call(t, http.MethodPost, "/api/v1/admin/tokens/"+tok.ID+"/revoke", h.token, []byte(`{}`), "application/json", http.StatusOK)
	wantAudit(t, h.events(t), "token.revoke", tok.ID, "ok")

	// 5. Vault write: the metadata is journalled, the value is not.
	const secretValue = "fake" + "-probe-value-" + "deadbeef"
	h.call(t, http.MethodPost, "/api/v1/admin/secrets", h.token, jsonBody(t, map[string]string{
		"name": "audit.probe", "value": secretValue, "encoding": "text"}), "application/json", http.StatusCreated)
	secretRow := wantAudit(t, h.events(t), "secret.set", "audit.probe", "ok")
	h.assertAbsent(t, secretValue)
	if !strings.Contains(secretRow.Context, `"name":"audit.probe"`) {
		t.Errorf("secret.set lost the secret NAME, which is metadata and must survive: %s", secretRow.Context)
	}
	h.call(t, http.MethodPost, "/api/v1/admin/secrets/audit.probe/revoke", h.token, []byte(`{}`), "application/json", http.StatusOK)
	wantAudit(t, h.events(t), "secret.revoke", "audit.probe", "ok")

	// 6. Archive the app (the catalogue's only lifecycle transition) and read the trail back
	// through the console's own endpoint.
	h.call(t, http.MethodPost, "/api/v1/apps/"+app.ID+"/archive", h.token, []byte(`{}`), "application/json", http.StatusOK)
	wantAudit(t, h.events(t), "app.archive", app.ID, "ok")

	page := h.call(t, http.MethodGet, "/api/v1/admin/audit?limit=100", h.token, nil, "", http.StatusOK)
	var view struct {
		Items []struct {
			Action string `json:"action"`
		} `json:"items"`
	}
	if err := json.Unmarshal(page, &view); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, it := range view.Items {
		seen[it.Action] = true
	}
	for _, action := range []string{"admin.login", "app.create", "release.publish", "token.create", "token.revoke", "secret.set", "app.archive"} {
		if !seen[action] {
			t.Errorf("GET /admin/audit did not carry %s; body %s", action, page)
		}
	}
}

// TestAuditFailedChangeWritesNoEvent pins the other half of the writer convention the existing
// writers set (internal/appconfig, internal/releases/deploy.go, internal/permissions): a change
// that never happened writes no event, so the trail is a record of state transitions and not of
// attempts at them. Authentication is the exception the spec names, and case 1 above covers it.
func TestAuditFailedChangeWritesNoEvent(t *testing.T) {
	h := auditHarness(t)

	// A grant for an unknown app is refused by the registry lookup, so nothing was granted and
	// grant.create must not appear.
	h.call(t, http.MethodPost, "/api/v1/admin/grants", h.token, jsonBody(t, map[string]any{
		"appId": "00000000-0000-7000-8000-000000000000", "capability": "ai.chat",
		"decision": "allow", "confirm": true}), "application/json", http.StatusNotFound)
	wantNoAudit(t, h.events(t), "grant.create")

	// A token for an unknown administrator is refused before any row exists.
	// A token request with a scope the vocabulary does not know is refused by ValidateScopes,
	// before any row exists. (The administrator it would be issued to is the caller's own, so the
	// body cannot aim the mint at somebody else.)
	h.call(t, http.MethodPost, "/api/v1/admin/tokens", h.token, jsonBody(t, map[string]any{
		"label": "nope", "scopes": []string{"not-a-real-scope"}}), "application/json", http.StatusBadRequest)
	wantNoAudit(t, h.events(t), "token.create")

	// Revoking a secret that was never stored is a NOT_FOUND, not an event.
	h.call(t, http.MethodPost, "/api/v1/admin/secrets/audit.absent/revoke", h.token, []byte(`{}`), "application/json", http.StatusNotFound)
	wantNoAudit(t, h.events(t), "secret.revoke")
}
