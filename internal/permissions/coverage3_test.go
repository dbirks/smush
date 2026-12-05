package permissions

// Second coverage pass for internal/permissions, part 2: the read paths (List, SyncGrants,
// DeviceGrants, the Authorize failure edges) and the HTTP surface in routes.go. Grant/Revoke
// validation, storage failures and audit interaction are in coverage2_test.go.

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// TestListFailsClosedOnCorruptRows: every timestamp and the constraints blob are parsed, and a row
// the writer would never produce makes List return an error instead of a partly-decoded grant.
func TestListFailsClosedOnCorruptRows(t *testing.T) {
	cases := []struct{ name, constraints, expires, created, revoked string }{
		{"constraints not json", "{oops", "", "2026-01-01T00:00:00Z", ""},
		{"created_at unparseable", "{}", "", "yesterday", ""},
		{"expires_at unparseable", "{}", "soon", "2026-01-01T00:00:00Z", ""},
		{"revoked_at unparseable", "{}", "", "2026-01-01T00:00:00Z", "later"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db := testutil.DB(t)
			cov2Apps(t, db, "app")
			cov2RawGrant(t, db, "g1", "app", "", "launcher", "allow", tc.constraints, tc.expires, tc.created, tc.revoked)
			s := New(db, mustRegistry(t), nil, testutil.NewClock().Now)
			gs, err := s.List(context.Background(), "app")
			if gs != nil || err == nil {
				t.Fatalf("corrupt row accepted: %+v %v", gs, err)
			}
		})
	}
}

// TestListDecodesEveryColumn pins the round trip of the nullable columns, which decide() and
// SyncGrants depend on: device id, expiry and revocation must survive List unchanged.
func TestListDecodesEveryColumn(t *testing.T) {
	db := testutil.DB(t)
	cov2Apps(t, db, "app")
	cov2Devices(t, db, "device")
	cov2RawGrant(t, db, "g-live", "app", "device", "launcher", "allow", `{"maxRate":5}`, "2027-01-01T00:00:00Z", "2026-01-01T00:00:00Z", "")
	cov2RawGrant(t, db, "g-revoked", "app", "", "launcher", "deny", `null`, "", "2026-01-02T00:00:00Z", "2026-02-01T00:00:00Z")
	s := New(db, mustRegistry(t), nil, testutil.NewClock().Now)
	gs, err := s.List(context.Background(), "app")
	if err != nil || len(gs) != 2 {
		t.Fatalf("grants=%d err=%v", len(gs), err)
	}
	if gs[0].ID != "g-live" || gs[0].DeviceID == nil || *gs[0].DeviceID != "device" {
		t.Fatalf("first row: %+v", gs[0])
	}
	if gs[0].ExpiresAt == nil || !gs[0].ExpiresAt.Equal(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("expiry: %+v", gs[0].ExpiresAt)
	}
	if gs[0].Constraints["maxRate"] != float64(5) {
		t.Fatalf("constraints: %+v", gs[0].Constraints)
	}
	if gs[1].DeviceID != nil || gs[1].ExpiresAt != nil || gs[1].RevokedAt == nil {
		t.Fatalf("second row: %+v", gs[1])
	}
	// A JSON null blob (only writable straight into the table) decodes to a nil map; the service
	// itself always writes at least {}.
	if gs[1].Constraints != nil {
		t.Fatalf("null constraints decoded to %+v, want nil", gs[1].Constraints)
	}
	// An unrelated app sees nothing, and an unknown app gets an empty slice, not an error.
	if other, err := s.List(context.Background(), "nope"); err != nil || len(other) != 0 || other == nil {
		t.Fatalf("unknown app list=%+v err=%v", other, err)
	}
}

func TestListQueryFailureIsReported(t *testing.T) {
	db := testutil.DB(t)
	s := New(db, mustRegistry(t), nil, testutil.NewClock().Now)
	if _, err := db.Exec(`DROP TABLE grants`); err != nil {
		t.Fatal(err)
	}
	if gs, err := s.List(context.Background(), "app"); gs != nil || err == nil {
		t.Fatalf("dropped table swallowed: %+v %v", gs, err)
	}
	ctx := context.Background()
	if d, err := s.Authorize(ctx, "app", "device", "ios", []string{"launcher"}, "navigation.openApp", 1); d.Allowed || d.Reason != "" || err == nil {
		t.Fatalf("Authorize on a broken read path: %+v %v", d, err)
	}
	if ms, err := s.Matrix(ctx, "app", "device", "ios", nil); ms != nil || err == nil {
		t.Fatalf("Matrix on a broken read path: %+v %v", ms, err)
	}
	if gs, err := s.SyncGrants(ctx, "app", "device"); gs != nil || err == nil {
		t.Fatalf("SyncGrants on a broken read path: %+v %v", gs, err)
	}
}

// TestAuthorizeAuditFailureReplacesDenialProblem: when the denial cannot be audited the caller
// learns about the audit failure (fail closed), instead of getting the ordinary DENIED problem.
func TestAuthorizeAuditFailureReplacesDenialProblem(t *testing.T) {
	ctx := context.Background()
	log := &cov2Audit{fail: "capability.denied"}
	s, _, _ := cov2Env(t, log)
	d, err := s.Authorize(ctx, "app", "device", "ios", []string{"launcher"}, "navigation.openApp", 1)
	if d.Allowed || d.Reason != "no-grant" || !errors.Is(err, errCov2Audit) {
		t.Fatalf("decision=%+v err=%v", d, err)
	}
	if len(log.events) != 1 || log.events[0].Action != "capability.denied" {
		t.Fatalf("audit events: %+v", log.events)
	}
}

// TestSyncGrantsFiltering: the device sync payload carries only live grants for this device, and
// keeps the deny rows so a device can revoke a locally cached allow.
func TestSyncGrantsFiltering(t *testing.T) {
	ctx := context.Background()
	s, _, clk := cov2Env(t, nil, "app2")
	dev := "device"
	other := "other"
	expired := clk.Now().Add(-time.Hour)
	live := clk.Now().Add(time.Hour)
	// A revoked grant disappears entirely.
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	// Another device's grant is not this device's business.
	if _, err := s.Grant(ctx, "app", &other, "voice", "allow", nil, nil, "tester"); err != nil {
		t.Fatal(err)
	}
	// Expired grants are dropped.
	if _, err := s.Grant(ctx, "app", nil, "notifications", "allow", nil, &expired, "tester"); err != nil {
		t.Fatal(err)
	}
	// This device's own grant and the app-wide deny both sync; expiry is reported.
	if _, err := s.Grant(ctx, "app", &dev, "launcher", "deny", nil, &live, "tester"); err != nil {
		t.Fatal(err)
	}
	got, err := s.SyncGrants(ctx, "app", dev)
	if err != nil || len(got) != 1 {
		t.Fatalf("sync=%+v err=%v", got, err)
	}
	if got[0]["capability"] != "launcher" || got[0]["decision"] != "deny" {
		t.Fatalf("sync payload: %+v", got[0])
	}
	exp, ok := got[0]["expiresAt"].(*time.Time)
	if !ok || exp == nil || !exp.Equal(live) {
		t.Fatalf("sync expiry: %#v", got[0]["expiresAt"])
	}
	if empty, err := s.SyncGrants(ctx, "app2", dev); err != nil || len(empty) != 0 || empty == nil {
		t.Fatalf("empty sync=%+v err=%v", empty, err)
	}
}

// TestDeviceGrantsMergeRules pins the effective-decision collapse: a live deny always wins, and for
// two rows of the same decision the one without an expiry (the longer-lived) wins.
func TestDeviceGrantsMergeRules(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	cov2Apps(t, db, "app", "denyfirst", "sameallow", "grows", "shrink")
	cov2Devices(t, db, "device", "other")
	other := "other"
	later := testutil.NewClock().T.Add(48 * time.Hour)
	sooner := testutil.NewClock().T.Add(24 * time.Hour)
	cov2RawGrant(t, db, "d1", "denyfirst", "", "launcher", "deny", "{}", "", "2026-01-01T00:00:00Z", "")
	cov2RawGrant(t, db, "d2", "denyfirst", "", "launcher", "allow", "{}", "", "2026-01-02T00:00:00Z", "")
	cov2RawGrant(t, db, "s1", "sameallow", "", "launcher", "allow", "{}", "", "2026-01-01T00:00:00Z", "")
	cov2RawGrant(t, db, "s2", "sameallow", "", "launcher", "allow", "{}", sooner.Format(time.RFC3339Nano), "2026-01-02T00:00:00Z", "")
	cov2RawGrant(t, db, "g1", "grows", "", "launcher", "allow", "{}", sooner.Format(time.RFC3339Nano), "2026-01-01T00:00:00Z", "")
	cov2RawGrant(t, db, "g2", "grows", "", "launcher", "allow", "{}", later.Format(time.RFC3339Nano), "2026-01-02T00:00:00Z", "")
	cov2RawGrant(t, db, "r1", "shrink", "", "launcher", "allow", "{}", "", "2026-01-01T00:00:00Z", "")
	cov2RawGrant(t, db, "r2", "shrink", "", "launcher", "allow", "{}", sooner.Format(time.RFC3339Nano), "2026-01-02T00:00:00Z", "")
	s := New(db, mustRegistry(t), nil, testutil.NewClock().Now)
	got, err := s.DeviceGrants(ctx, "device")
	if err != nil || len(got) != 4 {
		t.Fatalf("grants=%d err=%v", len(got), err)
	}
	byApp := map[string]Grant{}
	for _, g := range got {
		if _, dup := byApp[g.AppID]; dup {
			t.Fatalf("app %s collapsed to two rows", g.AppID)
		}
		byApp[g.AppID] = g
	}
	if byApp["denyfirst"].Decision != "deny" {
		t.Errorf("deny then allow: %+v", byApp["denyfirst"])
	}
	if byApp["sameallow"].Decision != "allow" || byApp["sameallow"].ExpiresAt != nil {
		t.Errorf("allow then expiring allow must keep the unbounded one: %+v", byApp["sameallow"])
	}
	if byApp["grows"].ExpiresAt == nil || !byApp["grows"].ExpiresAt.Equal(later) {
		t.Errorf("expiring then longer-expiring allow: %+v", byApp["grows"])
	}
	if byApp["shrink"].ExpiresAt != nil {
		t.Errorf("expiring then unbounded allow must widen: %+v", byApp["shrink"])
	}
	// Rows scoped to another device never appear.
	if _, err := s.Grant(ctx, "app", &other, "launcher", "allow", nil, nil, "tester"); err != nil {
		t.Fatal(err)
	}
	if got, err := s.DeviceGrants(ctx, "device"); err != nil || len(got) != 4 {
		t.Fatalf("other device leaked into the list: %d %v", len(got), err)
	}
}

func TestDeviceGrantsFailures(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	cov2Apps(t, db, "app")
	s := New(db, mustRegistry(t), nil, testutil.NewClock().Now)
	cov2RawGrant(t, db, "bad", "app", "", "launcher", "allow", "{}", "not-a-timestamp", "2026-01-01T00:00:00Z", "")
	if got, err := s.DeviceGrants(ctx, "device"); got != nil || err == nil {
		t.Fatalf("unparseable expiry accepted: %+v %v", got, err)
	}
	if _, err := db.Exec(`DELETE FROM grants`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE grants`); err != nil {
		t.Fatal(err)
	}
	if got, err := s.DeviceGrants(ctx, "device"); got != nil || err == nil {
		t.Fatalf("dropped table swallowed: %+v %v", got, err)
	}
}

func mustRegistry(t *testing.T) *Registry {
	t.Helper()
	r, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func codeOf(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		return ""
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		return ""
	}
	return p.Code
}

// cov2Call invokes one named route with an admin actor and returns the recorder plus its error.
func cov2Call(t *testing.T, routes []httpx.Route, method, pattern, target, body string, actor *httpx.Actor, path map[string]string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	for _, rt := range routes {
		if rt.Method != method || rt.Pattern != pattern {
			continue
		}
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range path {
			req.SetPathValue(k, v)
		}
		if actor != nil {
			req = req.WithContext(httpx.WithActor(req.Context(), actor))
		}
		w := httptest.NewRecorder()
		return w, rt.Handler(w, req)
	}
	t.Fatalf("route %s %s not wired", method, pattern)
	return nil, nil
}

var cov2Admin = &httpx.Actor{Kind: httpx.ActorAdmin, ID: "fake-admin", Scopes: []string{"admin"}}

// TestPermissionsMatrixRoute covers GET /apps/{id}/permissions: the app-scoped token check, the
// fail-closed behaviour without a manifest lookup, a failing lookup, the store error path and the
// response shape the console and the CLI consume.
func TestPermissionsMatrixRoute(t *testing.T) {
	ctx := context.Background()
	s, _, _ := cov2Env(t, nil)
	if _, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "fake-admin"); err != nil {
		t.Fatal(err)
	}
	scoped := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "tok", Scopes: []string{"dev"}, AppIDs: []string{"other"}}

	// No lookup wired: unavailable rather than a matrix built on an empty request list.
	_, err := cov2Call(t, Routes(s, nil), "GET", "/apps/{id}/permissions", "/apps/app/permissions", "", cov2Admin, map[string]string{"id": "app"})
	if codeOf(t, err) != httpx.CodeUnavailable {
		t.Fatalf("lookup not wired: %v", err)
	}
	// A token scoped to another app cannot read this app's matrix.
	_, err = cov2Call(t, Routes(s, func(context.Context, string) ([]string, string, error) { return nil, "ios", nil }), "GET", "/apps/{id}/permissions", "/apps/app/permissions", "", scoped, map[string]string{"id": "app"})
	if codeOf(t, err) != httpx.CodeForbidden {
		t.Fatalf("scoped token: %v", err)
	}
	// A failing manifest lookup is propagated, not treated as "requested nothing".
	boom := errors.New("manifest store offline")
	_, err = cov2Call(t, Routes(s, func(context.Context, string) ([]string, string, error) { return nil, "", boom }), "GET", "/apps/{id}/permissions", "/apps/app/permissions", "", cov2Admin, map[string]string{"id": "app"})
	if !errors.Is(err, boom) {
		t.Fatalf("lookup error: %v", err)
	}
	// Success: grants plus one matrix row per registered method, the platform coming from the lookup.
	w, err := cov2Call(t, Routes(s, func(_ context.Context, appID string) ([]string, string, error) {
		if appID != "app" {
			t.Errorf("lookup asked for %q", appID)
		}
		return []string{"launcher"}, "watchos", nil
	}), "GET", "/apps/{id}/permissions", "/apps/app/permissions?deviceId=device", "", cov2Admin, map[string]string{"id": "app"})
	if err != nil || w.Code != http.StatusOK {
		t.Fatalf("status=%d err=%v", w.Code, err)
	}
	var body struct {
		Grants []Grant    `json:"grants"`
		Matrix []Decision `json:"matrix"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &body); e != nil {
		t.Fatal(e)
	}
	if len(body.Grants) != 1 || body.Grants[0].Capability != "launcher" {
		t.Fatalf("grants: %+v", body.Grants)
	}
	if len(body.Matrix) != len(s.reg.All()) {
		t.Fatalf("matrix rows=%d, want one per method (%d)", len(body.Matrix), len(s.reg.All()))
	}
	var nav *Decision
	for i := range body.Matrix {
		if body.Matrix[i].Method == "navigation.openApp" {
			nav = &body.Matrix[i]
		}
	}
	if nav == nil || !nav.Allowed || nav.Reason != "granted" {
		t.Fatalf("navigation row: %+v", nav)
	}
	// A store failure on the grant read is reported through the same route.
	if _, err := s.db.Exec(`DROP TABLE grants`); err != nil {
		t.Fatal(err)
	}
	_, err = cov2Call(t, Routes(s, func(context.Context, string) ([]string, string, error) { return []string{"launcher"}, "ios", nil }), "GET", "/apps/{id}/permissions", "/apps/app/permissions", "", cov2Admin, map[string]string{"id": "app"})
	if err == nil {
		t.Fatal("grant read failure swallowed by the route")
	}
}

// TestAdminGrantRouteFailures covers the error edges of POST /admin/grants and its revoke sibling.
func TestAdminGrantRouteFailures(t *testing.T) {
	routes := func(s *Service) []httpx.Route { return Routes(s, nil) }
	t.Run("malformed body", func(t *testing.T) {
		s, db, _ := cov2Env(t, nil)
		if _, err := cov2Call(t, routes(s), "POST", "/admin/grants", "/admin/grants", `{"appId":`, cov2Admin, nil); codeOf(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("bad JSON: %v", err)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM grants`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("rejected body wrote %d grants", n)
		}
	})
	t.Run("app scoped token", func(t *testing.T) {
		s, _, _ := cov2Env(t, nil)
		scoped := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "tok", Scopes: []string{"admin"}, AppIDs: []string{"other"}}
		if _, err := cov2Call(t, routes(s), "POST", "/admin/grants", "/admin/grants", `{"appId":"app","capability":"launcher","decision":"allow"}`, scoped, nil); codeOf(t, err) != httpx.CodeForbidden {
			t.Fatalf("scoped token: %v", err)
		}
	})
	t.Run("service rejects", func(t *testing.T) {
		s, _, _ := cov2Env(t, nil)
		// An unknown capability reaches Grant and must surface as the service's own problem.
		if _, err := cov2Call(t, routes(s), "POST", "/admin/grants", "/admin/grants", `{"appId":"app","capability":"nope","decision":"allow"}`, cov2Admin, nil); codeOf(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("unknown capability: %v", err)
		}
		// A constraint blob the encoder refuses is likewise the service's problem.
		_, err := cov2Call(t, routes(s), "POST", "/admin/grants", "/admin/grants", `{"appId":"app","capability":"launcher","decision":"allow","constraints":"notamap"}`, cov2Admin, nil)
		if codeOf(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("constraints shape: %v", err)
		}
	})
	t.Run("revoke edges", func(t *testing.T) {
		s, _, _ := cov2Env(t, nil)
		if _, err := cov2Call(t, routes(s), "POST", "/admin/grants/{id}/revoke", "/admin/grants/nope/revoke", "", cov2Admin, map[string]string{"id": "nope"}); codeOf(t, err) != httpx.CodeNotFound {
			t.Fatalf("unknown grant: %v", err)
		}
		g, err := s.Grant(context.Background(), "app", nil, "launcher", "allow", nil, nil, "fake-admin")
		if err != nil {
			t.Fatal(err)
		}
		scoped := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "tok", Scopes: []string{"admin"}, AppIDs: []string{"other"}}
		if _, err := cov2Call(t, routes(s), "POST", "/admin/grants/{id}/revoke", "/admin/grants/"+g.ID+"/revoke", "", scoped, map[string]string{"id": g.ID}); codeOf(t, err) != httpx.CodeForbidden {
			t.Fatalf("scoped token: %v", err)
		}
		// A second revoke of a live row is the service's NOT_FOUND, propagated.
		w, err := cov2Call(t, routes(s), "POST", "/admin/grants/{id}/revoke", "/admin/grants/"+g.ID+"/revoke", "", cov2Admin, map[string]string{"id": g.ID})
		if err != nil || w.Code != http.StatusOK {
			t.Fatalf("first revoke: status=%d err=%v", w.Code, err)
		}
		_, err = cov2Call(t, routes(s), "POST", "/admin/grants/{id}/revoke", "/admin/grants/"+g.ID+"/revoke", "", cov2Admin, map[string]string{"id": g.ID})
		if codeOf(t, err) != httpx.CodeNotFound {
			t.Fatalf("second revoke: %v", err)
		}
	})
	t.Run("store failure on revoke lookup", func(t *testing.T) {
		s, db, _ := cov2Env(t, nil)
		if _, err := db.Exec(`DROP TABLE grants`); err != nil {
			t.Fatal(err)
		}
		if _, err := cov2Call(t, routes(s), "POST", "/admin/grants/{id}/revoke", "/admin/grants/x/revoke", "", cov2Admin, map[string]string{"id": "x"}); err == nil {
			t.Fatal("dropped table reported as not found")
		}
	})
}

// TestCapabilityDetailRoute pins GET /sdk/capabilities/{method}: the raw registry document for a
// known method, UNAVAILABLE for anything else, and the catalog's target filter for the list route.
func TestCapabilityDetailRoute(t *testing.T) {
	s, _, _ := cov2Env(t, nil)
	routes := Routes(s, nil)
	w, err := cov2Call(t, routes, "GET", "/sdk/capabilities/{method}", "/sdk/capabilities/navigation.openApp", "", cov2Admin, map[string]string{"method": "navigation.openApp"})
	if err != nil || w.Code != http.StatusOK {
		t.Fatalf("status=%d err=%v", w.Code, err)
	}
	var doc map[string]any
	if e := json.Unmarshal(w.Body.Bytes(), &doc); e != nil {
		t.Fatal(e)
	}
	if doc["id"] != "navigation.openApp" || doc["version"] == nil {
		t.Fatalf("document: %v", doc)
	}
	if _, err := cov2Call(t, routes, "GET", "/sdk/capabilities/{method}", "/sdk/capabilities/nope", "", cov2Admin, map[string]string{"method": "nope"}); codeOf(t, err) != httpx.CodeUnavailable {
		t.Fatalf("unknown method: %v", err)
	}
	// An empty target lists everything; an unknown target lists only methods that declare it.
	w, err = cov2Call(t, routes, "GET", "/sdk/capabilities", "/sdk/capabilities", "", cov2Admin, nil)
	if err != nil || w.Code != http.StatusOK {
		t.Fatalf("status=%d err=%v", w.Code, err)
	}
	var all []map[string]any
	if e := json.Unmarshal(w.Body.Bytes(), &all); e != nil {
		t.Fatal(e)
	}
	if len(all) != len(s.reg.All()) {
		t.Fatalf("unfiltered catalog=%d, registry=%d", len(all), len(s.reg.All()))
	}
	w, err = cov2Call(t, routes, "GET", "/sdk/capabilities", "/sdk/capabilities?target=nosuchtarget", "", cov2Admin, nil)
	if err != nil || w.Code != http.StatusOK {
		t.Fatalf("filtered status=%d err=%v", w.Code, err)
	}
	var none []map[string]any
	if e := json.Unmarshal(w.Body.Bytes(), &none); e != nil {
		t.Fatal(e)
	}
	if len(none) != 0 {
		t.Fatalf("unknown target listed %d methods", len(none))
	}
}

// TestLoadEmbeddedFailsClosedWhenCapabilitiesUnreadable: the registry is the authorization source
// of truth, so an unreadable capability directory must abort startup loading rather than yield a
// permissive empty registry.
func TestLoadEmbeddedFailsClosedWhenCapabilitiesUnreadable(t *testing.T) {
	saved := capabilityFiles
	defer func() { capabilityFiles = saved }()
	capabilityFiles = cov2EmptyFS
	r, err := LoadEmbedded()
	capabilityFiles = saved
	if r != nil || err == nil {
		t.Fatalf("expected a load failure, got %+v %v", r, err)
	}
	if _, err := LoadEmbedded(); err != nil {
		t.Fatalf("registry unreadable after the capability directory came back: %v", err)
	}
}

// cov2EmptyFS is the zero embedded FS, whose ReadDir cannot find the capability directory.
var cov2EmptyFS = embed.FS{}

// cov3Audit is the goroutine-safe Auditor the concurrency test needs; the package's shared fakeAudit
// appends without a lock and is only ever used sequentially.
type cov3Audit struct {
	mu     sync.Mutex
	events []audit.Event
}

func (a *cov3Audit) Record(_ context.Context, e audit.Event) error {
	a.mu.Lock()
	a.events = append(a.events, e)
	a.mu.Unlock()
	return nil
}

// TestServiceIsSafeToShare: one *Service backs every request handler, so concurrent grants,
// revocations and authorization decisions must not corrupt each other or the shared registry.
func TestServiceIsSafeToShare(t *testing.T) {
	ctx := context.Background()
	log := &cov3Audit{}
	s, _, _ := cov2Env(t, log)
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			caps := []string{"launcher", "voice", "notifications", "backend", "storage.files", "outbox"}
			g, err := s.Grant(ctx, "app", nil, caps[i%len(caps)], "allow", map[string]any{"worker": i}, nil, "tester")
			if err != nil {
				t.Errorf("grant %d: %v", i, err)
				return
			}
			if _, err := s.Authorize(ctx, "app", "device", "ios", caps, "navigation.openApp", 1); err != nil && codeOf(t, err) != httpx.CodeDenied {
				t.Errorf("authorize %d: %v", i, err)
			}
			if _, err := s.Matrix(ctx, "app", "device", "ios", caps); err != nil {
				t.Errorf("matrix %d: %v", i, err)
			}
			if _, err := s.DeviceGrants(ctx, "device"); err != nil {
				t.Errorf("device grants %d: %v", i, err)
			}
			if i%2 == 0 {
				if err := s.Revoke(ctx, g.ID); err != nil {
					t.Errorf("revoke %d: %v", i, err)
				}
			}
		}(i)
	}
	wg.Wait()
	gs, err := s.List(ctx, "app")
	if err != nil {
		t.Fatal(err)
	}
	if len(log.events) == 0 {
		t.Fatal("the shared auditor recorded nothing")
	}
	if len(gs) != 6 {
		t.Fatalf("grants after concurrent writes: %d rows (%+v)", len(gs), gs)
	}
	for _, g := range gs {
		if g.RevokedAt != nil && g.Decision != "allow" {
			t.Fatalf("unexpected row %+v", g)
		}
	}
}
