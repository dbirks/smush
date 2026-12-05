package auth

// Tests for the rereview-40 audit fixes in this package:
//
//   - RR40-001: the anonymous login route may not grow the append-only trail at request rate. Only
//     an attempt that consumed a limiter slot is journalled, plus one admin.lockout row when the
//     limiter transitions into locked-out.
//   - RR40-010: a successful login names the authenticated administrator as the actor.
//   - RR40-004: SetPassword's UPDATE and its trail row are one transaction, so a journal failure
//     leaves the old hash in place instead of a permanent change with nothing recorded.

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// rr40Count returns how many trail rows carry the action.
func rr40Count(t *testing.T, db *sql.DB, action string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_events WHERE action = ?`, action).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// rr40PostLogins sends count login POSTs with this body from remote and returns the last status.
func rr40PostLogins(t *testing.T, h http.Handler, n int, body, remote string) int {
	t.Helper()
	status := 0
	for i := 0; i < n; i++ {
		req := httptest.NewRequest(http.MethodPost, "/auth/login", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.RemoteAddr = remote
		status = do(t, h, req).Code
	}
	return status
}

// TestAuditLoginTrailDoesNotGrowForFreeRequests is RR40-001: 30 empty-credential POSTs and 30 POSTs
// refused by an active lockout add no admin.login row, and the lockout itself adds exactly one
// admin.lockout row.
func TestAuditLoginTrailDoesNotGrowForFreeRequests(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, testPW)
	h := apiMux(s)
	const remote = "127.0.0.1:51123"

	// 30 anonymous POSTs with empty credentials: rejected before reserveAttempt.
	if code := rr40PostLogins(t, h, 30, `{"username":"","password":""}`, remote); code != http.StatusBadRequest {
		t.Fatalf("empty-credential status = %d, want 400", code)
	}
	if n := rr40Count(t, db, "admin.login"); n != 0 {
		t.Errorf("admin.login rows after 30 empty-credential POSTs = %d, want 0", n)
	}
	if n := rr40Count(t, db, "admin.lockout"); n != 0 {
		t.Errorf("admin.lockout rows without any real attempt = %d, want 0", n)
	}

	// MaxFailedLogins real attempts: each costs an Argon2id verification, so each is journalled,
	// and the last one is the transition that gets the single admin.lockout row.
	wrong := `{"username":"admin","password":"` + "wrong" + "-passphrase-x" + `"}`
	if code := rr40PostLogins(t, h, MaxFailedLogins, wrong, remote); code != http.StatusUnauthorized {
		t.Fatalf("rejected-attempt status = %d, want 401", code)
	}
	if n := rr40Count(t, db, "admin.login"); n != MaxFailedLogins {
		t.Errorf("admin.login rows after %d real attempts = %d, want %d", MaxFailedLogins, n, MaxFailedLogins)
	}
	if n := rr40Count(t, db, "admin.lockout"); n != 1 {
		t.Errorf("admin.lockout rows = %d, want exactly 1 for the transition", n)
	}
	var ctxJSON string
	if err := db.QueryRow(`SELECT context FROM audit_events WHERE action = 'admin.lockout'`).Scan(&ctxJSON); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ctxJSON, `"ip":"127.0.0.1"`) {
		t.Errorf("admin.lockout context lost the client ip: %s", ctxJSON)
	}
	if strings.Contains(ctxJSON, "passphrase") {
		t.Errorf("admin.lockout context carries credential material: %s", ctxJSON)
	}

	// 30 more POSTs from the locked-out client: refused before the verifier, journalled nowhere.
	if code := rr40PostLogins(t, h, 30, wrong, remote); code != http.StatusTooManyRequests {
		t.Fatalf("locked-out status = %d, want 429", code)
	}
	if n := rr40Count(t, db, "admin.login"); n != MaxFailedLogins {
		t.Errorf("admin.login rows after 30 locked-out POSTs = %d, want still %d", n, MaxFailedLogins)
	}
	if n := rr40Count(t, db, "admin.lockout"); n != 1 {
		t.Errorf("admin.lockout rows after 30 locked-out POSTs = %d, want still 1", n)
	}

	// A rejected attempt for a *different* username from a clean IP is still journalled: the fix
	// bounds free writes, it does not stop recording real attempts.
	other := `{"username":"no-such-admin","password":"` + "wrong" + "-passphrase-y" + `"}`
	if code := rr40PostLogins(t, h, 1, other, "127.0.0.2:51124"); code != http.StatusUnauthorized {
		t.Fatalf("unknown-user status = %d, want 401", code)
	}
	if n := rr40Count(t, db, "admin.login"); n != MaxFailedLogins+1 {
		t.Errorf("admin.login rows after one more real attempt = %d, want %d", n, MaxFailedLogins+1)
	}
}

// TestAuditLoginJournalsAuthenticatedActor is RR40-010: the row for a successful login names the
// administrator it authenticated (actor_kind admin, actor_id the resolved id), so the trail's actor
// filter can return the logins that opened an admin's activity.
func TestAuditLoginJournalsAuthenticatedActor(t *testing.T) {
	s, _, db := newTestService(t)
	adminID, _ := setupAdmin(t, s, db, testPW)
	h := apiMux(s)

	cookie, _, rec := loginRoute(t, h, "127.0.0.1:51130", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("login status = %d body %s", rec.Code, rec.Body)
	}
	if cookie == "" {
		t.Fatal("no session cookie")
	}
	rows, err := db.Query(`SELECT actor_kind, COALESCE(actor_id,''), target, outcome, context
		FROM audit_events WHERE action = 'admin.login'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var n int
	for rows.Next() {
		var kind, actorID, target, outcome, ctxJSON string
		if err := rows.Scan(&kind, &actorID, &target, &outcome, &ctxJSON); err != nil {
			t.Fatal(err)
		}
		n++
		if kind != string(httpx.ActorAdmin) || actorID != adminID {
			t.Errorf("successful admin.login actor = %s/%q, want admin/%q", kind, actorID, adminID)
		}
		if target != AdminUsername || outcome != "ok" {
			t.Errorf("successful admin.login target/outcome = %s/%s, want admin/ok", target, outcome)
		}
		for _, forbidden := range []string{testPW, cookie, "csrf"} {
			if strings.Contains(ctxJSON, forbidden) {
				t.Errorf("admin.login context carries %q: %s", forbidden, ctxJSON)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("admin.login rows = %d, want 1", n)
	}
	// A rejected attempt from the same handler stays anonymous (no actor is known yet).
	rr40PostLogins(t, h, 1, `{"username":"admin","password":"`+"wrong"+"-passphrase-z"+`"}`, "127.0.0.1:51131")
	var kind string
	var actorID sql.NullString
	if err := db.QueryRow(`SELECT actor_kind, actor_id FROM audit_events
		WHERE action = 'admin.login' AND outcome = 'error' ORDER BY seq DESC LIMIT 1`).Scan(&kind, &actorID); err != nil {
		t.Fatal(err)
	}
	if kind != "anonymous" || actorID.Valid {
		t.Errorf("rejected admin.login actor = %s/%v, want anonymous with NULL actor_id", kind, actorID)
	}
}

// TestAuditSetPasswordRollsBackWithItsEvent is RR40-004: the UPDATE administrators, the id lookup and
// the admin.password row are one transaction, so a journal write that fails leaves the previous
// hash in place and the command reports the failure.
func TestAuditSetPasswordRollsBackWithItsEvent(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)

	var before string
	if err := db.QueryRow(`SELECT password_hash FROM administrators WHERE username = ?`, AdminUsername).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before == "" {
		t.Fatal("setup did not store a hash")
	}
	if n := rr40Count(t, db, "admin.password"); n != 1 {
		t.Fatalf("setup should have journalled the first SetPassword, rows = %d", n)
	}

	// Make the trail unwritable, the way a full disk or a broken index does.
	if _, err := db.Exec(`CREATE TRIGGER rr40_no_insert BEFORE INSERT ON audit_events
		BEGIN SELECT RAISE(ABORT, 'rr40: audit_events is unwritable'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(`DROP TRIGGER rr40_no_insert`); err != nil {
			t.Errorf("drop trigger: %v", err)
		}
	}()

	err := s.SetPassword(ctx, AdminUsername, testPW+"-rotated")
	if err == nil {
		t.Fatal("SetPassword with an unwritable trail = nil, want an error")
	}
	var after string
	if err := db.QueryRow(`SELECT password_hash FROM administrators WHERE username = ?`, AdminUsername).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Error("the password changed although its audit event failed; the change and the row are not one transaction")
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("SetPassword failure reported as: %v", err)
	}
}
