package snapshots

// RR40-002: handlePin must fail closed. The pin decided what GC may delete, and until rereview-40
// its journal write went through auditEvent, which drops the error into os.Stderr and returns
// nothing — so an unwritable trail answered 200 with the pin applied and no row, a gap that bypassed
// both the logger and the console Logs page. handlePin now uses audit.Admin and returns its error.

import (
	"net/http"
	"strings"
	"testing"
)

func TestPinJournalsAndFailsClosed(t *testing.T) {
	e := newEnv(t)
	app := e.app("com.example.pin")
	e.kv(app, "note/1", map[string]any{"body": "hi"})

	rec := e.request(http.MethodPost, "/apps/"+app+"/backups", map[string]any{"kind": "data", "encrypt": true})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d body %s", rec.Code, rec.Body.String())
	}
	var created Snapshot
	decodeJSON(t, rec, &created)

	countPin := func() int {
		var n int
		if err := e.db.QueryRow(`SELECT count(*) FROM audit_events WHERE action = 'backup.pin'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	latestContext := func() string {
		var s string
		if err := e.db.QueryRow(`SELECT context FROM audit_events WHERE action = 'backup.pin'
			ORDER BY seq DESC LIMIT 1`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}

	// 1. Happy path: the pin is journalled with the metadata a reader needs.
	rec = e.request(http.MethodPost, "/backups/"+created.ID+"/pin", map[string]any{"pinned": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("pin status = %d body %s", rec.Code, rec.Body.String())
	}
	if n := countPin(); n != 1 {
		t.Fatalf("backup.pin rows = %d, want 1", n)
	}
	ctxJSON := latestContext()
	for _, want := range []string{`"pinned":true`, `"appId":"` + app + `"`} {
		if !strings.Contains(ctxJSON, want) {
			t.Errorf("backup.pin context lost %s: %s", want, ctxJSON)
		}
	}
	var target string
	if err := e.db.QueryRow(`SELECT target FROM audit_events WHERE action = 'backup.pin'`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target != created.ID {
		t.Errorf("backup.pin target = %q, want the backup id %q", target, created.ID)
	}

	// 2. Fail closed: with the trail unwritable the request must not answer 200, and no row may be
	// claimed. (What the request does leave behind — the pin itself, applied before the journal write
	// — is the documented residual of a non-transactional writer, not a silent gap.)
	if _, err := e.db.Exec(`CREATE TRIGGER rr40_no_insert BEFORE INSERT ON audit_events
		BEGIN SELECT RAISE(ABORT, 'rr40: audit_events is unwritable'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := e.db.Exec(`DROP TRIGGER rr40_no_insert`); err != nil {
			t.Errorf("drop trigger: %v", err)
		}
	}()
	rec = e.request(http.MethodPost, "/backups/"+created.ID+"/pin", map[string]any{"pinned": false})
	if rec.Code == http.StatusOK {
		t.Fatal("pin answered 200 although its audit event could not be written")
	}
	if rec.Code < http.StatusInternalServerError {
		t.Errorf("pin status = %d, want a 5xx that tells the operator the trail failed", rec.Code)
	}
	if n := countPin(); n != 1 {
		t.Errorf("backup.pin rows = %d, want still the single successful row", n)
	}
}
