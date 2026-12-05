package connections

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// HTTP-surface coverage for the connection endpoints (SEC-01 app scoping, SEC-02 brokered requests):
// who may manage the registry, who may broker a call for which app, and how failures are reported.

// TestCov3RouteErrorPaths pins the HTTP surface: every handler turns its registry/broker failure
// into the problem the caller should see instead of a half-written 200.
func TestCov3RouteErrorPaths(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, testutil.NewClock().Now)
	broker := NewBroker(reg, &fakeResolver{value: []byte("route-token")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	routes := map[string]httpx.Route{}
	for _, r := range Routes(reg, broker) {
		routes[r.Method+" "+r.Pattern] = r
	}
	if _, err := reg.Upsert(context.Background(), cov3Conn("upserted")); err != nil {
		t.Fatal(err)
	}

	call := func(key string, rec *httptest.ResponseRecorder, req *http.Request) error {
		return routes[key].Handler(rec, req)
	}

	// DELETE of an unknown alias is NOT_FOUND, not a silent success.
	rec, req := adminRequest(http.MethodDelete, "/admin/connections/nope", "", []string{"admin"})
	req.SetPathValue("alias", "nope")
	if err := call("DELETE /admin/connections/{alias}", rec, req); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("delete(unknown) = %v, want NOT_FOUND", err)
	}

	// POST bodies are validated before the registry is touched.
	for _, tc := range []struct{ name, body, want string }{
		{"malformed json", `{`, "JSON"},
		{"bad alias", `{"alias":"Bad","origin":"https://x.example"}`, "alias"},
		{"bad origin", `{"alias":"ok","origin":"ftp://x.example"}`, "scheme"},
		{"unknown field", `{"alias":"ok","origin":"https://x.example","unknown":1}`, "unknown"},
		{"no prefixes", `{"alias":"ok","origin":"https://x.example"}`, "pathPrefix"},
	} {
		rec, req := adminRequest(http.MethodPost, "/admin/connections", tc.body, []string{"admin"})
		if err := call("POST /admin/connections", rec, req); errCode(err) != httpx.CodeInvalidArgument {
			t.Fatalf("%s: = %v, want INVALID_ARGUMENT", tc.name, err)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}

	// A working list reports the page shape an admin console consumes.
	rec, req = adminRequest(http.MethodGet, "/admin/connections", "", []string{"admin"})
	if err := call("GET /admin/connections", rec, req); err != nil {
		t.Fatalf("list: %v", err)
	}
	var page httpx.Page[Connection]
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Alias != "upserted" {
		t.Fatalf("page = %+v", page)
	}

	// The app-facing list requires an actor bound to that app: anonymous and cross-app callers are
	// refused before the registry is read, so a token cannot enumerate another app's grants.
	for _, actor := range []*httpx.Actor{
		nil,
		{Kind: httpx.ActorDevice, ID: "dev-1", AppIDs: []string{"app-2"}},
		{Kind: httpx.ActorAdmin, ID: "adm", Scopes: []string{"devices"}},
		{Kind: httpx.ActorAdmin, ID: "adm", Scopes: []string{"dev"}, AppIDs: []string{"app-2"}},
	} {
		req := httptest.NewRequest(http.MethodGet, "/apps/app-1/connections", nil)
		req.SetPathValue("id", "app-1")
		if actor != nil {
			req = req.WithContext(httpx.WithActor(req.Context(), actor))
		}
		want := httpx.CodeUnauthenticated
		if actor != nil {
			want = httpx.CodeForbidden
		}
		if err := call("GET /apps/{id}/connections", httptest.NewRecorder(), req); errCode(err) != want {
			t.Fatalf("forApp(%v) = %v, want %s", actor, err, want)
		}
	}
	// A broken database surfaces as a failure on every endpoint, admin and app-facing alike, even
	// for a device whose binding to the app is checked by the deployment seams instead.
	if _, err := db.Exec(`DROP TABLE connections`); err != nil {
		t.Fatal(err)
	}
	rec, req = adminRequest(http.MethodGet, "/admin/connections", "", []string{"admin"})
	if err := call("GET /admin/connections", rec, req); errCode(err) != httpx.CodeInternal {
		t.Fatalf("list(broken db) = %v, want INTERNAL", err)
	}
	rec, req = adminRequest(http.MethodDelete, "/admin/connections/upserted", "", []string{"admin"})
	req.SetPathValue("alias", "upserted")
	if err := call("DELETE /admin/connections/{alias}", rec, req); renderedCode(t, err) != httpx.CodeInternal {
		t.Fatalf("delete(broken db) = %v, want INTERNAL", err)
	}
	rec, req = adminRequest(http.MethodGet, "/apps/app-1/connections", "", []string{"dev"})
	req.SetPathValue("id", "app-1")
	if err := call("GET /apps/{id}/connections", rec, req); errCode(err) != httpx.CodeInternal {
		t.Fatalf("forApp(broken db) = %v, want INTERNAL", err)
	}
}

// TestCov3RouteActorScoping pins who may broker a request for which app (SEC-01 app-scoped grants).
func TestCov3RouteActorScoping(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, testutil.NewClock().Now)
	broker := NewBroker(reg, &fakeResolver{value: []byte("x")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	routes := map[string]httpx.Route{}
	for _, r := range Routes(reg, broker, RouteDeps{
		Authorizer:  testAuthorizer(true),
		Deployments: func(context.Context, string, string) (bool, error) { return true, nil },
		Requested: func(context.Context, string) ([]string, string, error) {
			return []string{"connections.request"}, "ios", nil
		},
	}) {
		routes[r.Method+" "+r.Pattern] = r
	}
	request := routes["POST /apps/{id}/connections/{alias}/request"].Handler

	brokerCall := func(actor *httpx.Actor, appID, key string) error {
		req := httptest.NewRequest(http.MethodPost, "/apps/"+appID+"/connections/up/request", strings.NewReader(`{"path":"/api/ping"}`))
		req.Header.Set("Idempotency-Key", key)
		req.SetPathValue("id", appID)
		req.SetPathValue("alias", "up")
		if actor != nil {
			req = req.WithContext(httpx.WithActor(req.Context(), actor))
		}
		return request(httptest.NewRecorder(), req)
	}

	// No actor at all (middleware mis-wiring) fails closed as unauthenticated.
	if errCode(brokerCall(nil, "app-1", "cov3-anon")) != httpx.CodeUnauthenticated {
		t.Fatal("an anonymous broker request was not refused")
	}
	// A device bound to another app cannot broker for app-1.
	err := brokerCall(&httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1", AppIDs: []string{"app-2"}}, "app-1", "cov3-cross")
	if errCode(err) != httpx.CodeForbidden {
		t.Fatalf("cross-app device = %v, want FORBIDDEN", err)
	}
	// A token with some scope other than dev (or the "admin" superscope, which implies it) is refused.
	err = brokerCall(&httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm", Scopes: []string{"devices"}}, "app-1", "cov3-scope")
	if errCode(err) != httpx.CodeForbidden || !strings.Contains(err.Error(), "dev scope") {
		t.Fatalf("token without dev = %v, want the dev-scope FORBIDDEN", err)
	}
	// ... and an app-restricted token may not reach outside its app list.
	err = brokerCall(&httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm", Scopes: []string{"dev"}, AppIDs: []string{"app-2"}}, "app-1", "cov3-app-list")
	if errCode(err) != httpx.CodeForbidden {
		t.Fatalf("token outside its app = %v, want FORBIDDEN", err)
	}
	if !strings.Contains(err.Error(), "app-1") {
		t.Fatalf("error = %v, want it to name the app", err)
	}
	// A device with no app list is bound by the deployment/authorization seams instead.
	for _, tc := range []struct {
		name string
		deps RouteDeps
		want string
	}{
		{"no seams at all", RouteDeps{}, httpx.CodeDenied},
		{"no authorizer", RouteDeps{
			Deployments: func(context.Context, string, string) (bool, error) { return true, nil },
			Requested:   func(context.Context, string) ([]string, string, error) { return nil, "ios", nil },
		}, httpx.CodeDenied},
		{"deployment lookup error", RouteDeps{
			Authorizer: testAuthorizer(true),
			Deployments: func(context.Context, string, string) (bool, error) {
				return false, httpx.Errorf(httpx.CodeUnavailable, "deployments down")
			},
			Requested: func(context.Context, string) ([]string, string, error) { return nil, "ios", nil },
		}, httpx.CodeUnavailable},
		{"no deployment", RouteDeps{
			Authorizer:  testAuthorizer(true),
			Deployments: func(context.Context, string, string) (bool, error) { return false, nil },
			Requested:   func(context.Context, string) ([]string, string, error) { return nil, "ios", nil },
		}, httpx.CodeDenied},
		{"requested lookup error", RouteDeps{
			Authorizer:  testAuthorizer(true),
			Deployments: func(context.Context, string, string) (bool, error) { return true, nil },
			Requested: func(context.Context, string) ([]string, string, error) {
				return nil, "", httpx.Errorf(httpx.CodeInternal, "manifest gone")
			},
		}, httpx.CodeInternal},
		{"no platform", RouteDeps{
			Authorizer:  testAuthorizer(true),
			Deployments: func(context.Context, string, string) (bool, error) { return true, nil },
			Requested:   func(context.Context, string) ([]string, string, error) { return nil, "", nil },
		}, httpx.CodeDenied},
		{"denied by policy", RouteDeps{
			Authorizer:  testAuthorizer(false),
			Deployments: func(context.Context, string, string) (bool, error) { return true, nil },
			Requested: func(context.Context, string) ([]string, string, error) {
				return []string{"connections.request"}, "ios", nil
			},
		}, httpx.CodeDenied},
	} {
		h := &handlers{reg: reg, broker: broker, deps: tc.deps}
		req := httptest.NewRequest(http.MethodPost, "/apps/app-1/connections/up/request", strings.NewReader(`{"path":"/api/ping"}`))
		req.Header.Set("Idempotency-Key", "cov3-deps-"+tc.name)
		req.SetPathValue("id", "app-1")
		req.SetPathValue("alias", "up")
		req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1", AppIDs: []string{"app-1"}}))
		if err := h.request(httptest.NewRecorder(), req); errCode(err) != tc.want {
			t.Fatalf("%s: request = %v, want %s", tc.name, err, tc.want)
		}
	}
}

// TestCov3BrokerRouteUsesThePathAlias pins that body fields cannot retarget a brokered call: the
// path's app and alias win, so an app cannot name an alias it was not granted.
func TestCov3BrokerRouteUsesThePathAlias(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, testutil.NewClock().Now)
	broker := NewBroker(reg, &fakeResolver{value: []byte("x")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	h := &handlers{reg: reg, broker: broker}
	call := func(body, appID, alias, key string) error {
		req := httptest.NewRequest(http.MethodPost, "/apps/"+appID+"/connections/"+alias+"/request", strings.NewReader(body))
		req.Header.Set("Idempotency-Key", key)
		req.SetPathValue("id", appID)
		req.SetPathValue("alias", alias)
		req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm", Scopes: []string{"dev"}}))
		return h.request(httptest.NewRecorder(), req)
	}

	// The request body has no alias field at all: an app cannot name one behind the path.
	if err := call(`{"path":"/api/ping","alias":"upserted"}`, "app-1", "unknown", "cov3-body-alias"); errCode(err) != httpx.CodeInvalidArgument {
		t.Fatalf("request(body with alias) = %v, want the body field rejected", err)
	}
	// Without that field the path's alias is used, and here it is unknown: NOT_FOUND.
	if err := call(`{"path":"/api/ping"}`, "app-1", "unknown", "cov3-unknown"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("request(unknown alias) = %v, want NOT_FOUND", err)
	}
	// An alias that exists but is not granted to the path's app is DENIED, not borrowed.
	if _, err := reg.Upsert(context.Background(), cov3Conn("granted-elsewhere")); err != nil {
		t.Fatal(err)
	}
	if err := call(`{"path":"/api/ping"}`, "app-1", "granted-elsewhere", "cov3-not-granted"); errCode(err) != httpx.CodeDenied {
		t.Fatalf("request(ungranted alias) = %v, want DENIED", err)
	}
	// A malformed body inside the idempotent dispatch is the app's fault, not a brokered call.
	if err := call(`{`, "app-2", "granted-elsewhere", "cov3-badbody"); errCode(err) != httpx.CodeInvalidArgument {
		t.Fatalf("request(malformed body) = %v, want INVALID_ARGUMENT", err)
	}
}

func cov3Conn(alias string) Connection {
	return Connection{
		Alias:        alias,
		Origin:       "https://api.example.com",
		PathPrefixes: []string{"/v1"},
		Methods:      []string{"GET"},
		AppIDs:       []string{"app-2"},
	}
}

// TestCov3RoutesDeclareTheirPolicy pins the auth/scope/body-cap table the endpoints ship with.
func TestCov3RoutesDeclareTheirPolicy(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, testutil.NewClock().Now)
	broker := NewBroker(reg, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	routes := Routes(reg, broker)
	if len(routes) != 5 {
		t.Fatalf("Routes() = %d routes, want the documented five", len(routes))
	}
	seen := map[string]bool{}
	for _, r := range routes {
		key := r.Method + " " + r.Pattern
		seen[key] = true
		switch key {
		case "GET /admin/connections", "POST /admin/connections", "DELETE /admin/connections/{alias}":
			if r.Auth != httpx.AuthAdmin || r.Scope != "admin" {
				t.Fatalf("%s: auth=%v scope=%q, want admin/admin", key, r.Auth, r.Scope)
			}
		case "GET /apps/{id}/connections", "POST /apps/{id}/connections/{alias}/request":
			if r.Auth != httpx.AuthAny || r.Scope != "dev" {
				t.Fatalf("%s: auth=%v scope=%q, want any/dev", key, r.Auth, r.Scope)
			}
		default:
			t.Fatalf("unexpected route %s", key)
		}
	}
	for _, want := range []string{
		"GET /admin/connections", "POST /admin/connections", "DELETE /admin/connections/{alias}",
		"GET /apps/{id}/connections", "POST /apps/{id}/connections/{alias}/request",
	} {
		if !seen[want] {
			t.Fatalf("missing route %s", want)
		}
	}
	// The admin write cap bounds a policy payload; the broker cap bounds the app body.
	byKey := map[string]httpx.Route{}
	for _, r := range routes {
		byKey[r.Method+" "+r.Pattern] = r
	}
	if got := byKey["POST /admin/connections"].MaxBody; got != 64<<10 {
		t.Fatalf("admin upsert MaxBody = %d, want 64 KiB", got)
	}
	if got := byKey["POST /apps/{id}/connections/{alias}/request"].MaxBody; got != 1<<20 {
		t.Fatalf("broker route MaxBody = %d, want the 1 MiB app body cap", got)
	}
}
