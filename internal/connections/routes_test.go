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
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/permissions"
	"github.com/dbirks/smush/internal/testutil"
)

func TestRoutesAdminAndDeviceFlow(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if got := r.Header.Get("Authorization"); got != "Bearer route-token" {
			t.Errorf("upstream Authorization = %q", got)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"echo":42}`))
	}))
	defer upstream.Close()

	ctx := context.Background()
	reg := NewRegistry(testutil.DB(t), testutil.NewClock().Now)
	broker := NewBroker(reg, &fakeResolver{value: []byte("route-token")}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := reg.Upsert(ctx, grantConn(Connection{
		Alias: "up", Origin: upstream.URL, AllowPrivate: true, AllowedCIDRs: []string{"127.0.0.0/8"},
		SecretName: "up.token", Inject: Inject{Header: "Authorization", Format: "Bearer {secret}"},
	})); err != nil {
		t.Fatal(err)
	}
	routes := Routes(reg, broker, RouteDeps{
		Authorizer:  testAuthorizer(true),
		Deployments: func(context.Context, string, string) (bool, error) { return true, nil },
		Requested: func(context.Context, string) ([]string, string, error) {
			return []string{"connections.request"}, "ios", nil
		},
	})
	byKey := map[string]httpx.Route{}
	for _, r := range routes {
		byKey[r.Method+" "+r.Pattern] = r
	}
	for _, want := range []string{
		"GET /admin/connections", "POST /admin/connections", "DELETE /admin/connections/{alias}",
		"GET /apps/{id}/connections", "POST /apps/{id}/connections/{alias}/request",
	} {
		if _, ok := byKey[want]; !ok {
			t.Fatalf("missing route %s", want)
		}
	}
	if r := byKey["POST /admin/connections"]; r.Auth != httpx.AuthAdmin || r.Scope != "admin" {
		t.Fatalf("admin write route auth = %v scope %q", r.Auth, r.Scope)
	}
	if r := byKey["POST /apps/{id}/connections/{alias}/request"]; r.Auth != httpx.AuthAny || r.Scope != "dev" {
		t.Fatalf("broker route auth = %v scope %q", r.Auth, r.Scope)
	}

	// Admin POST creates the record; the response never carries a secret value.
	body := `{"alias":"created","origin":"https://Example.COM:443","pathPrefixes":["/v2"],"methods":["get"],"appIds":["app-9"],"maxBytes":4096,"timeoutMs":5000}`
	rec, req := adminRequest(http.MethodPost, "/admin/connections", body, []string{"admin"})
	if err := byKey["POST /admin/connections"].Handler(rec, req); err != nil {
		t.Fatalf("upsert handler: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var saved Connection
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Origin != "https://example.com" || saved.Alias != "created" || saved.Methods[0] != "GET" {
		t.Fatalf("saved = %+v", saved)
	}

	rec, req = adminRequest(http.MethodGet, "/admin/connections", "", []string{"admin"})
	if err := byKey["GET /admin/connections"].Handler(rec, req); err != nil {
		t.Fatal(err)
	}
	var page httpx.Page[Connection]
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 {
		t.Fatalf("list = %+v", page.Items)
	}

	// The device brokers through an alias granted to its app.
	reqBody := `{"method":"GET","path":"/api/ping"}`
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/apps/app-1/connections/up/request", strings.NewReader(reqBody))
	req.Header.Set("Idempotency-Key", "test-key")
	req.SetPathValue("id", "app-1")
	req.SetPathValue("alias", "up")
	req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1", AppIDs: []string{"app-1"}}))
	if err := byKey["POST /apps/{id}/connections/{alias}/request"].Handler(rec, req); err != nil {
		t.Fatalf("request handler: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var resp Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusOK || string(resp.Body) != `{"echo":42}` {
		t.Fatalf("resp = %+v", resp)
	}
	if strings.Contains(rec.Body.String(), "route-token") {
		t.Fatalf("response echoed the secret: %s", rec.Body.String())
	}

	first := rec.Body.String()
	replay := func(body string) (*httptest.ResponseRecorder, error) {
		req := httptest.NewRequest(http.MethodPost, "/apps/app-1/connections/up/request", strings.NewReader(body))
		req.Header.Set("Idempotency-Key", "test-key")
		req.SetPathValue("id", "app-1")
		req.SetPathValue("alias", "up")
		req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1", AppIDs: []string{"app-1"}}))
		rec := httptest.NewRecorder()
		return rec, byKey["POST /apps/{id}/connections/{alias}/request"].Handler(rec, req)
	}
	again, err := replay(reqBody)
	if err != nil || again.Body.String() != first || calls != 1 {
		t.Fatalf("replay: %v calls %d", err, calls)
	}
	_, err = replay(`{"method":"GET","path":"/api/other"}`)
	if errCode(err) != httpx.CodeConflict || calls != 1 {
		t.Fatalf("conflict: %v calls %d", err, calls)
	}

	// A device acting for another app, an admin without the dev scope, and an anonymous caller are
	// all refused before any dialing.
	for name, actor := range map[string]*httpx.Actor{
		"wrong app":      {Kind: httpx.ActorDevice, ID: "dev-1", AppIDs: []string{"app-2"}},
		"admin no scope": {Kind: httpx.ActorAdmin, ID: "a", Scopes: []string{"logs.read"}},
		"anonymous":      {Kind: httpx.ActorAnonymous},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/apps/app-1/connections/up/request", strings.NewReader(reqBody))
		req.SetPathValue("id", "app-1")
		req.SetPathValue("alias", "up")
		req = req.WithContext(httpx.WithActor(req.Context(), actor))
		err := byKey["POST /apps/{id}/connections/{alias}/request"].Handler(rec, req)
		if code := errCode(err); code != httpx.CodeForbidden && code != httpx.CodeUnauthenticated {
			t.Errorf("%s: err = %v, want FORBIDDEN/UNAUTHENTICATED", name, err)
		}
	}

	// ForApp lists the safe view, then admin DELETE removes the record.
	rec, req = adminRequest(http.MethodGet, "/apps/app-9/connections", "", []string{"dev"})
	req.SetPathValue("id", "app-9")
	if err := byKey["GET /apps/{id}/connections"].Handler(rec, req); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Body.String(), `"created"`) || strings.Contains(rec.Body.String(), "example.com") {
		t.Fatalf("safe alias view leaked origin: %s", rec.Body.String())
	}

	rec, req = adminRequest(http.MethodDelete, "/admin/connections/created", "", []string{"admin"})
	req.SetPathValue("alias", "created")
	if err := byKey["DELETE /admin/connections/{alias}"].Handler(rec, req); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Get(ctx, "created"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("still present after delete: %v", err)
	}
}

func adminRequest(method, target, body string, scopes []string) (*httptest.ResponseRecorder, *http.Request) {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: scopes}))
	return httptest.NewRecorder(), req
}

type testAuthorizer bool

func (a testAuthorizer) Authorize(_ context.Context, _, _, _ string, _ []string, method string, version int) (permissions.Decision, error) {
	return permissions.Decision{Allowed: bool(a) && method == "connections.request" && version == 1}, nil
}
func TestDeviceAuthorizationFailsClosed(t *testing.T) {
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
	req.SetPathValue("id", "app-1")
	req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorDevice, ID: "device"}))
	good := RouteDeps{Authorizer: testAuthorizer(true), Deployments: func(context.Context, string, string) (bool, error) { return true, nil }, Requested: func(context.Context, string) ([]string, string, error) {
		return []string{"connections.request"}, "ios", nil
	}}
	cases := []RouteDeps{{}, {Authorizer: testAuthorizer(false), Deployments: good.Deployments, Requested: good.Requested}, {Authorizer: good.Authorizer, Deployments: func(context.Context, string, string) (bool, error) { return false, nil }, Requested: good.Requested}, {Authorizer: good.Authorizer, Deployments: good.Deployments}}
	for _, d := range cases {
		h := &handlers{deps: d}
		if errCode(h.request(httptest.NewRecorder(), req)) != httpx.CodeDenied {
			t.Fatal("device call did not fail closed")
		}
	}
}

func TestDeviceGrantIntersection(t *testing.T) {
	for _, state := range []string{"allowed", "not requested", "denied", "expired", "revoked"} {
		t.Run(state, func(t *testing.T) {
			db := testutil.DB(t)
			clock := testutil.NewClock()
			_, err := db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at) VALUES ('app-1','fake.app','fake','Fake','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
			if err != nil {
				t.Fatal(err)
			}
			registry, err := permissions.LoadEmbedded()
			if err != nil {
				t.Fatal(err)
			}
			auth := permissions.New(db, registry, nil, clock.Now)
			decision := "allow"
			if state == "denied" {
				decision = "deny"
			}
			var expires *time.Time
			if state == "expired" {
				now := clock.Now()
				expires = &now
			}
			grant, err := auth.Grant(context.Background(), "app-1", nil, "connections", decision, nil, expires, "fake-admin")
			if err != nil {
				t.Fatal(err)
			}
			if state == "revoked" {
				if err := auth.Revoke(context.Background(), grant.ID); err != nil {
					t.Fatal(err)
				}
			}
			requested := []string{"connections"}
			if state == "not requested" {
				requested = nil
			}
			d := RouteDeps{Authorizer: auth, Deployments: func(context.Context, string, string) (bool, error) { return true, nil }, Requested: func(context.Context, string) ([]string, string, error) { return requested, "ios", nil }}
			req := httptest.NewRequest("POST", "/", strings.NewReader(`{}`))
			req.Header.Set("Idempotency-Key", "test-key")
			req.SetPathValue("id", "app-1")
			req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorDevice, ID: "device"}))
			// A successful authorization reaches the broker, which is deliberately absent in this test;
			// use a malformed body to stop before it is invoked.
			if state == "allowed" {
				req.Body = io.NopCloser(strings.NewReader("{"))
			}
			err = (&handlers{deps: d, reg: NewRegistry(db, clock.Now)}).request(httptest.NewRecorder(), req)
			if state == "allowed" {
				if errCode(err) != httpx.CodeInvalidArgument {
					t.Fatalf("allowed: %v", err)
				}
			} else if errCode(err) != httpx.CodeDenied {
				t.Fatalf("%s: %v", state, err)
			}
		})
	}
}
