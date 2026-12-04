package preview

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// Tests for the driver-token issue/redeem pair, the bundle endpoint and the route table. Uses the
// fixture in coverage2_test.go.

// ---------- driver tokens ----------

func TestDriverTokenIsStoredHashedAndSweptWhenExpired(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))

	// A dev token with no administrator identity must not mint a driver session: the cookie would
	// inherit an unattributable admin.
	noID := &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"dev"}, Session: true}
	if code := c2problem(t, e.svc.issueDriverToken(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", "", noID))).Code; code != httpx.CodeForbidden {
		t.Fatalf("issue with an anonymous dev actor = %s, want FORBIDDEN", code)
	}
	// A device actor that lists "dev" is not an admin.
	device := &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1", Scopes: []string{"dev"}, Session: true}
	if code := c2problem(t, e.svc.issueDriverToken(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", "", device))).Code; code != httpx.CodeForbidden {
		t.Fatalf("issue as a device actor = %s, want FORBIDDEN", code)
	}
	// Unknown session.
	if code := c2problem(t, e.svc.issueDriverToken(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "gone", "", e.dev()))).Code; code != httpx.CodeNotFound {
		t.Fatalf("issue for an unknown session = %s, want NOT_FOUND", code)
	}
	if len(e.svc.tokens) != 0 {
		t.Fatalf("rejected issues stored %d tokens, want 0", len(e.svc.tokens))
	}

	rec := httptest.NewRecorder()
	if err := e.svc.issueDriverToken(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("issue: %v", err)
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("issue status = %d, want 201", rec.Code)
	}
	var fields map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 1 || fields["token"] == "" {
		t.Fatalf("issue response = %s, want a single token field", rec.Body.String())
	}
	token := fields["token"]
	if len(token) != 43 { // 32 random bytes, base64url, unpadded
		t.Fatalf("token length = %d, want 43", len(token))
	}
	// Only the digest is kept at rest, and it carries the session/admin binding plus the 5m TTL.
	e.svc.mu.Lock()
	stored, hashed := e.svc.tokens[sha256.Sum256([]byte(token))]
	e.svc.mu.Unlock()
	if !hashed {
		t.Fatalf("token is not indexed by its sha256 digest (map holds %d entries)", len(e.svc.tokens))
	}
	if stored.session != "sess-a" || stored.admin != e.admin {
		t.Fatalf("stored binding = %+v, want sess-a / admin %s", stored, e.admin)
	}
	if want := e.clk.Now().Add(5 * time.Minute); !stored.expires.Equal(want) {
		t.Fatalf("token expiry = %v, want clock+5m %v", stored.expires, want)
	}

	// Issuing again after the TTL sweeps the stale entry rather than accumulating tokens.
	e.clk.Advance(6 * time.Minute)
	if err := e.svc.issueDriverToken(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("second issue: %v", err)
	}
	e.svc.mu.Lock()
	n := len(e.svc.tokens)
	e.svc.mu.Unlock()
	if n != 1 {
		t.Fatalf("token map holds %d entries after the sweep, want 1", n)
	}
	body, _ := json.Marshal(map[string]string{"token": token})
	r := httptest.NewRequest(http.MethodPost, "http://localhost/", bytes.NewReader(body))
	r.RemoteAddr = "[::1]:4242"
	if code := c2problem(t, e.svc.redeemDriverToken(httptest.NewRecorder(), r)).Code; code != httpx.CodeUnauthenticated {
		t.Fatalf("redeeming the swept token = %s, want UNAUTHENTICATED", code)
	}
}

func TestCloseInvalidatesOutstandingDriverTokens(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	e.session("sess-b", "app-b", 1, "active", e.clk.Now().Add(time.Hour))
	rec := httptest.NewRecorder()
	if err := e.svc.issueDriverToken(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("issue: %v", err)
	}
	var issued struct{ Token string }
	_ = json.Unmarshal(rec.Body.Bytes(), &issued)
	if err := e.svc.close(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("close: %v", err)
	}
	e.svc.mu.Lock()
	n := len(e.svc.tokens)
	e.svc.mu.Unlock()
	if n != 0 {
		t.Fatalf("close left %d driver tokens outstanding, want 0", n)
	}
	body, _ := json.Marshal(map[string]string{"token": issued.Token})
	r := httptest.NewRequest(http.MethodPost, "http://localhost/", bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:9"
	if code := c2problem(t, e.svc.redeemDriverToken(httptest.NewRecorder(), r)).Code; code != httpx.CodeUnauthenticated {
		t.Fatalf("redeeming a token for a closed session = %s, want UNAUTHENTICATED", code)
	}
	// Closing one session must not invalidate another app's token.
	rec = httptest.NewRecorder()
	if err := e.svc.issueDriverToken(rec, e.req(http.MethodPost, "http://localhost/", "sess-b", "", e.dev())); err != nil {
		t.Fatalf("issue for sess-b: %v", err)
	}
	e.svc.mu.Lock()
	n = len(e.svc.tokens)
	e.svc.mu.Unlock()
	if n != 1 {
		t.Fatalf("token map holds %d entries, want the unrelated sess-b token", n)
	}
}

func TestRedeemDriverTokenRejectionPaths(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	e.session("sess-b", "app-b", 1, "active", e.clk.Now().Add(time.Hour))
	token := func(session string) string {
		rec := httptest.NewRecorder()
		if err := e.svc.issueDriverToken(rec, e.req(http.MethodPost, "http://localhost/", session, "", e.dev())); err != nil {
			t.Fatalf("issue for %s: %v", session, err)
		}
		var issued struct{ Token string }
		_ = json.Unmarshal(rec.Body.Bytes(), &issued)
		return issued.Token
	}
	redeemOn := func(s *Service, addr, body string) (*httptest.ResponseRecorder, error) {
		r := httptest.NewRequest(http.MethodPost, "http://localhost/", strings.NewReader(body))
		r.RemoteAddr = addr
		rec := httptest.NewRecorder()
		return rec, s.redeemDriverToken(rec, r)
	}
	redeem := func(addr, body string) (*httptest.ResponseRecorder, error) {
		return redeemOn(e.svc, addr, body)
	}

	for name, addr := range map[string]string{
		"no port":        "127.0.0.1",
		"hostname":       "driver.example.com:4242",
		"public v4":      "203.0.113.7:4242",
		"v6 unbracketed": "2001:db8::1:4242",
		"v4-mcast":       "224.0.0.1:4242",
		"empty":          "",
	} {
		if _, err := redeem(addr, `{"token":"`+token("sess-a")+`"}`); c2problem(t, err).Code != httpx.CodeForbidden {
			t.Fatalf("redeem from %s (%q) = %v, want FORBIDDEN", name, addr, err)
		}
	}
	// An unknown token is unauthenticated, and burns nothing.
	if _, err := redeem("127.0.0.1:4242", `{"token":"burned"}`); c2problem(t, err).Code != httpx.CodeUnauthenticated {
		t.Fatalf("redeem with an unknown token = %v, want UNAUTHENTICATED", err)
	}
	// Malformed bodies never reach the token table.
	for name, body := range map[string]string{
		"empty":       "",
		"not json":    `{`,
		"array":       `[]`,
		"unknown key": `{"token":"x","admin":true}`,
		"token type":  `{"token":5}`,
		"trailing":    `{"token":"x"} {}`,
	} {
		if _, err := redeem("127.0.0.1:4242", body); c2problem(t, err).Code != httpx.CodeInvalidArgument {
			t.Fatalf("redeem with %s body = %v, want INVALID_ARGUMENT", name, err)
		}
	}

	// A token whose preview session was closed in the meantime mints nothing, and is consumed by the
	// attempt (single use even on failure).
	tok := token("sess-b")
	if _, err := e.db.Exec(`UPDATE preview_sessions SET status='closed' WHERE id='sess-b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := redeem("127.0.0.1:4242", `{"token":"`+tok+`"}`); c2problem(t, err).Code != httpx.CodeNotFound {
		t.Fatalf("redeem for a closed session = %v, want NOT_FOUND", err)
	}
	if _, err := redeem("127.0.0.1:4242", `{"token":"`+tok+`"}`); c2problem(t, err).Code != httpx.CodeUnauthenticated {
		t.Fatalf("replaying the consumed token = %v, want UNAUTHENTICATED", err)
	}

	// A token bound to an administrator that no longer exists must fail closed: the mint is rejected
	// by the sessions foreign key, so no cookie may be written.
	hashed := sha256.Sum256([]byte("ghost-admin-token"))
	e.svc.mu.Lock()
	e.svc.tokens[hashed] = driverToken{session: "sess-a", admin: "ghost-admin", expires: e.clk.Now().Add(time.Minute)}
	e.svc.mu.Unlock()
	rec, err := redeem("127.0.0.1:4242", `{"token":"ghost-admin-token"}`)
	if err == nil {
		t.Fatal("redeem minted a session for a deleted administrator")
	}
	if len(rec.Header().Values("Set-Cookie")) != 0 {
		t.Fatalf("a failed mint still wrote cookies: %v", rec.Header().Values("Set-Cookie"))
	}

	// Without an auth service the driver can never be handed a session.
	noAuth := New(e.db, e.clk.Now)
	noAuthRec := httptest.NewRecorder()
	if err := noAuth.issueDriverToken(noAuthRec, e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("issue on a service without auth: %v", err)
	}
	var noAuthTok struct{ Token string }
	_ = json.Unmarshal(noAuthRec.Body.Bytes(), &noAuthTok)
	rec, err = redeemOn(noAuth, "127.0.0.1:4242", `{"token":"`+noAuthTok.Token+`"}`)
	if code := c2problem(t, err).Code; code != httpx.CodeUnavailable {
		t.Fatalf("redeem without an auth service = %s, want UNAVAILABLE", code)
	}
	if len(rec.Header().Values("Set-Cookie")) != 0 {
		t.Fatalf("UNAVAILABLE redeem still wrote cookies: %v", rec.Header().Values("Set-Cookie"))
	}
}

func TestRedeemSetsSecureCookieBehindTLS(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(90*time.Minute))
	rec := httptest.NewRecorder()
	if err := e.svc.issueDriverToken(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("issue: %v", err)
	}
	var issued struct{ Token string }
	_ = json.Unmarshal(rec.Body.Bytes(), &issued)
	body, _ := json.Marshal(map[string]string{"token": issued.Token})
	r := httptest.NewRequest(http.MethodPost, "https://admin.example/", bytes.NewReader(body))
	r.RemoteAddr = "[::1]:4242" // IPv6 loopback is loopback
	r.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	if err := e.svc.redeemDriverToken(rec, r); err != nil {
		t.Fatalf("redeem over TLS: %v", err)
	}
	var cookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("no session cookie in %v", rec.Header().Values("Set-Cookie"))
	}
	if !cookie.Secure {
		t.Fatalf("TLS redemption cookie = %+v, want Secure", cookie)
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("cookie attributes = %+v", cookie)
	}
	// The TTL is min(2h, remaining preview lifetime); 90 minutes is below the cap.
	if cookie.MaxAge != int((90 * time.Minute).Seconds()) {
		t.Fatalf("cookie MaxAge = %d, want 5400 (the preview session's remaining life)", cookie.MaxAge)
	}
}

// ---------- bundle source ----------

type c2bundle struct {
	calls int
	err   error
	body  string
}

func (b *c2bundle) Bundle(_ context.Context, appID string, generation int) (string, json.RawMessage, error) {
	b.calls++
	if b.err != nil {
		return "", nil, b.err
	}
	return b.body, json.RawMessage(`{"appId":"` + appID + `","generation":` + strconv.Itoa(generation) + `}`), nil
}

func TestBundleFailurePaths(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 7, "active", e.clk.Now().Add(time.Hour))

	// No bundle source wired: UNAVAILABLE (retryable), not a panic and not an empty 200.
	p := c2problem(t, e.svc.bundle(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", e.dev())))
	if p.Code != httpx.CodeUnavailable || !p.Retryable {
		t.Fatalf("bundle without a source = %+v, want retryable UNAVAILABLE", p)
	}
	src := &c2bundle{body: "bundle"}
	e.svc.SetBundleSource(src)
	// An unknown session id short-circuits before consulting the source.
	if code := c2problem(t, e.svc.bundle(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "nope", "", e.dev()))).Code; code != httpx.CodeNotFound {
		t.Fatalf("bundle on an unknown session = %s, want NOT_FOUND", code)
	}
	if src.calls != 0 {
		t.Fatalf("the source was consulted %d times for an unknown session, want 0", src.calls)
	}
	// Source problems propagate unchanged, keeping their code and retryability.
	src.err = httpx.Errorf(httpx.CodeUnavailable, "bundle was garbage collected")
	if err := e.svc.bundle(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", e.dev())); c2problem(t, err).Code != httpx.CodeUnavailable {
		t.Fatalf("bundle source problem = %v, want UNAVAILABLE", err)
	}
	// A plain error is surfaced too (the api layer maps it to INTERNAL).
	src.err = errors.New("disk on fire")
	if err := e.svc.bundle(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", e.dev())); err == nil {
		t.Fatal("bundle swallowed a source error")
	} else if errors.As(err, new(*httpx.Problem)) {
		t.Fatalf("bundle replaced the source error with a problem: %v", err)
	}
	src.err = nil
	rec := httptest.NewRecorder()
	if err := e.svc.bundle(rec, e.req(http.MethodGet, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("bundle: %v", err)
	}
	// The generation stored on the session (not the newest one) is what gets fetched.
	var out struct {
		Bundle   string         `json:"bundle"`
		Manifest map[string]any `json:"manifest"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Bundle != "bundle" || out.Manifest["generation"] != float64(7) || out.Manifest["appId"] != "app-a" {
		t.Fatalf("bundle response = %+v", out)
	}
	if src.calls != 3 {
		t.Fatalf("source calls = %d, want 3", src.calls)
	}
}

// ---------- route table ----------

func TestRoutesTablePinsAuthzScopeAndBodyLimit(t *testing.T) {
	e := c2New(t)
	routes := e.svc.Routes()
	want := []struct {
		method, pattern string
		auth            httpx.Auth
		scope           string
		maxBody         int64
	}{
		{"POST", "/preview/sessions", httpx.AuthAdmin, "dev", 0},
		{"GET", "/preview/sessions/{id}/bundle", httpx.AuthAdmin, "dev", 0},
		{"GET", "/preview/sessions/{id}", httpx.AuthAdmin, "dev", 0},
		{"POST", "/preview/sessions/{id}/close", httpx.AuthAdmin, "dev", 0},
		{"POST", "/preview/sessions/{id}/commands", httpx.AuthAdmin, "dev", 0},
		{"POST", "/preview/sessions/{id}/driver-token", httpx.AuthAdmin, "dev", 0},
		{"POST", "/preview/driver/redeem", httpx.AuthNone, "", 0},
		{"GET", "/preview/sessions/{id}/driver-next", httpx.AuthAdmin, "dev", 0},
		{"GET", "/preview/sessions/{id}/next", httpx.AuthAdmin, "dev", 0},
		{"POST", "/preview/sessions/{id}/results", httpx.AuthAdmin, "dev", 2 << 20},
	}
	if len(routes) != len(want) {
		t.Fatalf("route count = %d, want %d", len(routes), len(want))
	}
	byKey := map[string]httpx.Route{}
	for _, rt := range routes {
		key := rt.Method + " " + rt.Pattern
		if _, dup := byKey[key]; dup {
			t.Fatalf("duplicate route %s", key)
		}
		if rt.Handler == nil {
			t.Fatalf("route %s has no handler", key)
		}
		byKey[key] = rt
	}
	for _, w := range want {
		rt, ok := byKey[w.method+" "+w.pattern]
		if !ok {
			t.Fatalf("missing route %s %s", w.method, w.pattern)
		}
		if rt.Auth != w.auth || rt.Scope != w.scope || rt.MaxBody != w.maxBody {
			t.Fatalf("%s %s: auth=%d scope=%q maxBody=%d, want auth=%d scope=%q maxBody=%d",
				w.method, w.pattern, rt.Auth, rt.Scope, rt.MaxBody, w.auth, w.scope, w.maxBody)
		}
	}
	// Nothing is public except the loopback-only redeem endpoint. Every other route is admin+dev at
	// the router; the driver-facing ones additionally accept preview-bound session cookies, but only
	// because the api middleware carves that out - the handlers themselves still re-check (see the
	// preview-scope tests), so the table must not be loosened by mistake.
	for _, rt := range routes {
		key := rt.Method + " " + rt.Pattern
		if rt.Auth == httpx.AuthNone {
			if key != "POST /preview/driver/redeem" {
				t.Fatalf("unauthenticated route %s is not the loopback redeem endpoint", key)
			}
			continue
		}
		if rt.Auth != httpx.AuthAdmin || rt.Scope != "dev" {
			t.Fatalf("%s: auth=%d scope=%q, want admin + dev", key, rt.Auth, rt.Scope)
		}
	}
	// The public redeem endpoint must still refuse non-loopback callers on its own.
	r := httptest.NewRequest(http.MethodPost, "http://10.0.0.1/preview/driver/redeem", strings.NewReader(`{"token":"x"}`))
	r.RemoteAddr = "10.0.0.1:5555"
	err := byKey["POST /preview/driver/redeem"].Handler(httptest.NewRecorder(), r)
	if c2problem(t, err).Code != httpx.CodeForbidden {
		t.Fatalf("public redeem from a remote address = %v, want FORBIDDEN", err)
	}
	// The results route is the only one with a raised body limit (screenshots come back through it).
	if byKey["POST /preview/sessions/{id}/results"].MaxBody != 2<<20 {
		t.Fatal("the results route must cap its body at 2 MiB")
	}
}

func TestPackageRoutesUsesRegisteredServiceThenFallsBack(t *testing.T) {
	db := testutil.DB(t)
	if _, err := db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('app','fake.app','fake','Fake','active','now','now')`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := db.Exec(`INSERT INTO preview_sessions(id,app_id,generation,profile,status,created_at,expires_at) VALUES('s','app',1,'watch','active',?,?)`,
		now.Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	src := &c2bundle{body: "wired"}
	registered := New(db, nil)
	registered.SetBundleSource(src)

	lookup := func(method, pattern string, routes []httpx.Route) httpx.Route {
		t.Helper()
		for _, rt := range routes {
			if rt.Method == method && rt.Pattern == pattern {
				return rt
			}
		}
		t.Fatalf("no %s %s route", method, pattern)
		return httpx.Route{}
	}
	actor := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin", Scopes: []string{"dev"}, Session: true}
	request := func() *http.Request {
		r := httptest.NewRequest(http.MethodGet, "http://localhost/preview/sessions/s/bundle", nil)
		r.SetPathValue("id", "s")
		return r.WithContext(httpx.WithActor(r.Context(), actor))
	}

	// The registered service wins: the bundle source injected into it is the one that answers.
	routes := Routes(&httpx.Deps{DB: db, Services: map[string]any{"preview": registered}})
	if len(routes) != 10 {
		t.Fatalf("Routes returned %d routes, want 10", len(routes))
	}
	if err := lookup("GET", "/preview/sessions/{id}/bundle", routes).Handler(httptest.NewRecorder(), request()); err != nil {
		t.Fatalf("bundle on the registered service: %v", err)
	}
	if src.calls != 1 {
		t.Fatalf("registered bundle source calls = %d, want 1", src.calls)
	}

	// A registry holding another type, another name, or nothing at all falls back to a service built
	// from Deps, which has no bundle source and reports UNAVAILABLE.
	for name, services := range map[string]map[string]any{
		"wrong type": {"preview": "not-a-service"},
		"other name": {"releases": registered},
	} {
		routes := Routes(&httpx.Deps{DB: db, Services: services})
		err := lookup("GET", "/preview/sessions/{id}/bundle", routes).Handler(httptest.NewRecorder(), request())
		if c2problem(t, err).Code != httpx.CodeUnavailable {
			t.Fatalf("bundle with a %s registry = %v, want UNAVAILABLE", name, err)
		}
	}
	routes = Routes(&httpx.Deps{DB: db})
	if err := lookup("GET", "/preview/sessions/{id}/bundle", routes).Handler(httptest.NewRecorder(), request()); c2problem(t, err).Code != httpx.CodeUnavailable {
		t.Fatalf("bundle with no registry = %v, want UNAVAILABLE", err)
	}
	if src.calls != 1 {
		t.Fatalf("the fallback path used the registered source (calls %d)", src.calls)
	}
	// The fallback service still reads sessions through Deps.DB with a wall clock.
	if err := lookup("GET", "/preview/sessions/{id}", Routes(&httpx.Deps{DB: db})).Handler(httptest.NewRecorder(), request()); err != nil {
		t.Fatalf("the fallback service's get() failed: %v", err)
	}
}

// ---------- abandoned requests and corrupt stored state ----------

func TestCreateAndCloseOnAbandonedRequestsPersistNothing(t *testing.T) {
	e := c2New(t)
	e.generation("app-a", 3)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// A client that hangs up while the generation lookup runs must not leave a preview session behind.
	rec := httptest.NewRecorder()
	err := e.svc.create(rec, e.req(http.MethodPost, "http://localhost/", "", `{"appId":"app-a","profile":"watch"}`, nil).WithContext(httpx.WithActor(ctx, e.dev())))
	if err == nil {
		t.Fatal("create on an abandoned request succeeded")
	}
	if n := e.countRows(`SELECT count(*) FROM preview_sessions WHERE id <> 'sess-a'`); n != 0 {
		t.Fatalf("abandoned create persisted %d sessions, want 0", n)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("a failed create wrote a body: %q", rec.Body.String())
	}
	// A dead request context is not a missing generation: create returns the raw context error.
	if errors.As(err, new(*httpx.Problem)) {
		t.Fatalf("abandoned create surfaced as a problem (%v), want the raw context error", err)
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned create = %v, want context.Canceled", err)
	}

	// The same holds for close: the session must stay active rather than being half-closed.
	rec = httptest.NewRecorder()
	err = e.svc.close(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", "", nil).WithContext(httpx.WithActor(ctx, e.dev())))
	if err == nil {
		t.Fatal("close on an abandoned request succeeded")
	} else if errors.As(err, new(*httpx.Problem)) {
		t.Fatalf("abandoned close surfaced as a problem, want the raw context error")
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("abandoned close = %v, want context.Canceled", err)
	}
	if status := e.status("sess-a"); status != "active" {
		t.Fatalf("session status after an abandoned close = %q, want active", status)
	}
}

func TestCreateReportsRawErrorWhenTheGenerationLookupFails(t *testing.T) {
	e := c2New(t)
	e.generation("app-a", 3)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := e.svc.create(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "", `{"appId":"app-a","profile":"watch"}`, nil).WithContext(httpx.WithActor(ctx, e.dev())))
	if err == nil || errors.As(err, new(*httpx.Problem)) {
		t.Fatalf("create = %v, want the raw lookup error to reach the api layer", err)
	}
}

func TestCommandFailsOnCorruptStoredResult(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	done := make(chan error, 1)
	rec := httptest.NewRecorder()
	go func() {
		done <- e.svc.command(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", `{"command":"inspect","args":{"ref":"e1","timeoutMs":30000}}`, e.dev()))
	}()
	claimed := e.claim("sess-a", false)
	id, _ := claimed["id"].(string)
	// Something wrote a status the relay treats as terminal but with an unparseable payload.
	if _, err := e.db.Exec(`UPDATE debug_commands SET status='done', result_json='{oops' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	e.svc.signal("sess-a")
	err := c2join(t, done)
	if err == nil {
		t.Fatal("the relay returned success for a corrupt stored result")
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		t.Fatalf("corrupt stored result surfaced as %s, want the raw decode error", p.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("a corrupt result still produced a response body: %q", rec.Body.String())
	}
}
