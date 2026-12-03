package audit

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestRouteRedactsExistingEvents(t *testing.T) {
	db := testutil.DB(t)
	_, err := db.Exec(`INSERT INTO audit_events(at,actor_kind,action,outcome,context) VALUES('2026-01-01T00:00:00Z','admin','test','ok','{"password":"fake-secret"}')`)
	if err != nil {
		t.Fatal(err)
	}
	route := Routes(&httpx.Deps{DB: db})[0]
	r := httptest.NewRequest("GET", "/admin/audit", nil)
	r = r.WithContext(httpx.WithActor(r.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"admin"}}))
	w := httptest.NewRecorder()
	if err = route.Handler(w, r); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), "fake-secret") || !strings.Contains(w.Body.String(), "[redacted]") {
		t.Fatal(w.Body.String())
	}
}

func TestAuditFiltersAndPagination(t *testing.T) {
	db := testutil.DB(t)
	for _, row := range []struct{ at, actor, action, app, context string }{
		{"2026-01-01T00:00:00Z", "alice", "deploy", "a", `{"nested":{"token":"fake-token"}}`},
		{"2026-01-02T00:00:00Z", "alice", "deploy", "a", `{"password":"fake-password"}`},
		{"2026-01-03T00:00:00Z", "alice", "deploy", "a", `{}`},
		{"2026-01-04T00:00:00Z", "bob", "delete", "b", `{}`},
	} {
		if _, err := db.Exec(`INSERT INTO audit_events(at,actor_kind,actor_id,action,target,outcome,context) VALUES(?,'admin',?,?,?,'ok',?)`, row.at, row.actor, row.action, row.app, row.context); err != nil {
			t.Fatal(err)
		}
	}
	route := Routes(&httpx.Deps{DB: db})[0]
	query := func(q string, actor *httpx.Actor) httpx.Page[Event] {
		t.Helper()
		r := httptest.NewRequest("GET", "/admin/audit?"+q, nil)
		r = r.WithContext(httpx.WithActor(r.Context(), actor))
		w := httptest.NewRecorder()
		if err := route.Handler(w, r); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(w.Body.String(), "fake-password") || strings.Contains(w.Body.String(), "fake-token") {
			t.Fatal(w.Body.String())
		}
		var p httpx.Page[Event]
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	admin := &httpx.Actor{Kind: httpx.ActorAdmin}
	p := query("actor=alice&action=deploy&app=a&since=2026-01-02T00%3A00%3A00Z&limit=1", admin)
	if len(p.Items) != 1 || p.Items[0].At.Day() != 2 || p.NextCursor == nil {
		t.Fatalf("page %+v", p)
	}
	p = query("actor=alice&action=deploy&app=a&since=2026-01-02T00%3A00%3A00Z&limit=1&cursor="+*p.NextCursor, admin)
	if len(p.Items) != 1 || p.Items[0].At.Day() != 3 || p.NextCursor != nil {
		t.Fatalf("next %+v", p)
	}
	p = query("", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"b"}})
	if len(p.Items) != 1 || p.Items[0].Target != "b" {
		t.Fatalf("restricted %+v", p)
	}
}
