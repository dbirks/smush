package preview

// RR40-011: minting a driver token mints a bearer credential that redeems into an app-scoped
// console session, so the trail must carry the event — with metadata only, exactly like
// token.create (internal/auth/routes.go). The value may never be written down, and the gate row
// for the route in internal/api/audit_gate_test.go now names an action instead of exempting it.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

type auditTrailRow struct {
	action, target, outcome, actorID, context string
}

// auditRows reads every trail row, oldest first.
func auditRows(t *testing.T, db *sql.DB) []auditTrailRow {
	t.Helper()
	rows, err := db.Query(`SELECT action, COALESCE(target,''), outcome, COALESCE(actor_id,''), context
		FROM audit_events ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditTrailRow
	for rows.Next() {
		var r auditTrailRow
		if err := rows.Scan(&r.action, &r.target, &r.outcome, &r.actorID, &r.context); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// auditRowFor returns the newest trail row for action, failing if the trail holds none.
func auditRowFor(t *testing.T, db *sql.DB, action string) auditTrailRow {
	t.Helper()
	var found auditTrailRow
	for _, r := range auditRows(t, db) {
		if r.action == action {
			found = r
		}
	}
	if found.action == "" {
		t.Fatalf("the trail holds no %s event; it was:\n  %s", action, strings.Join(auditTrailLines(db), "\n  "))
	}
	return found
}

// auditTrailLines formats the trail for a failure message.
func auditTrailLines(db *sql.DB) []string {
	rows, err := db.Query(`SELECT action, COALESCE(target,''), outcome, COALESCE(actor_id,''), context
		FROM audit_events ORDER BY seq`)
	if err != nil {
		return []string{"<unreadable: " + err.Error() + ">"}
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var action, target, outcome, actorID, context string
		if err := rows.Scan(&action, &target, &outcome, &actorID, &context); err != nil {
			return []string{"<unreadable: " + err.Error() + ">"}
		}
		out = append(out, action+"|"+target+"|"+outcome+"|actor="+actorID+"|"+context)
	}
	return out
}

// auditAbsentOrFail fails if any column of any trail row carries the literal needle.
func auditAbsentOrFail(t *testing.T, db *sql.DB, needle string) {
	t.Helper()
	if needle == "" {
		t.Fatal("an empty needle would match every row")
	}
	var n int
	const q = `SELECT count(*) FROM audit_events WHERE
		action LIKE '%' || ? || '%' OR COALESCE(target,'') LIKE '%' || ? || '%'
		OR context LIKE '%' || ? || '%' OR COALESCE(actor_id,'') LIKE '%' || ? || '%'
		OR COALESCE(request_id,'') LIKE '%' || ? || '%'`
	if err := db.QueryRow(q, needle, needle, needle, needle, needle).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d audit row(s) carry the literal value %q", n, needle)
	}
}

func TestAuditDriverTokenMintJournalsEventWithoutTheToken(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))

	rec := httptest.NewRecorder()
	if err := e.svc.issueDriverToken(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("issue driver token: %v", err)
	}
	var issued struct{ Token string }
	if err := json.Unmarshal(rec.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	if issued.Token == "" {
		t.Fatal("no token was issued")
	}

	// The event exists, names the session it is bound to, and is attributed to the administrator
	// who minted it (the actor comes from the request context, not the body).
	row := auditRowFor(t, e.db, "preview.driver_token")
	if row.target != "sess-a" {
		t.Errorf("preview.driver_token target = %q, want the session id sess-a", row.target)
	}
	if row.outcome != "ok" {
		t.Errorf("preview.driver_token outcome = %q, want ok", row.outcome)
	}
	if row.actorID != e.admin {
		t.Errorf("preview.driver_token actor_id = %q, want the minting administrator %q", row.actorID, e.admin)
	}
	for _, want := range []string{`"sessionId":"sess-a"`, `"appId":"app-a"`, `"generation":1`} {
		if !strings.Contains(row.context, want) {
			t.Errorf("preview.driver_token context is missing %s: %s", want, row.context)
		}
	}

	// No column of any row carries the token value, and the session id is not the only thing the
	// context holds — a regression that dumps the request body would fail above or here.
	auditAbsentOrFail(t, e.db, issued.Token)
	if strings.Contains(row.context, issued.Token) {
		t.Fatalf("the metadata itself carries the token: %s", row.context)
	}
}

// TestAuditDriverTokenMintFailsClosedWhenTheJournalIsUnwritable pins the other half of RR40-011:
// a mint the trail cannot record is refused, like every other preview writer, and the credential
// is not left live in the in-memory table — the answer here is fail closed, not "logged nothing".
func TestAuditDriverTokenMintFailsClosedWhenTheJournalIsUnwritable(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	if _, err := e.db.Exec(`DROP TABLE audit_events`); err != nil {
		t.Fatalf("drop audit_events: %v", err)
	}

	rec := httptest.NewRecorder()
	err := e.svc.issueDriverToken(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev()))
	if err == nil {
		t.Fatal("issuing a driver token succeeded with an unwritable audit trail")
	}
	// The handler surfaced the journal failure instead of answering 201 with an unrecorded
	// credential. It is the raw audit error, not a Problem, which is what every other preview writer
	// does with a store error and what the api layer maps to a 5xx.
	var p *httpx.Problem
	if errors.As(err, &p) {
		t.Fatalf("issue returned the problem %v, want the audit error surfaced unchanged", err)
	}
	if rec.Body.Len() != 0 {
		t.Errorf("handler wrote a body (%s) although the mint was refused", rec.Body.String())
	}
	e.svc.mu.Lock()
	n := len(e.svc.tokens)
	e.svc.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d driver token(s) left live after a mint whose journal write failed", n)
	}
}
