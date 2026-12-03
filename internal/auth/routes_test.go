package auth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// apiMux mimics what internal/api wiring does: it runs AuthenticateRequest for non-public
// routes, enforces Auth/Scope and attaches the actor to the request context.
func apiMux(s *Service) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range s.Routes() {
		route := rt
		mux.Handle(route.Method+" "+route.Pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if route.Auth != httpx.AuthNone {
				actor, err := s.AuthenticateRequest(r)
				if err != nil {
					httpx.WriteError(w, r, err)
					return
				}
				if actor == nil || actor.Kind != httpx.ActorAdmin {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeUnauthenticated, "authentication required"))
					return
				}
				if route.Scope != "" && !actor.HasScope(route.Scope) {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeForbidden, "missing required scope %q", route.Scope))
					return
				}
				r = r.WithContext(httpx.WithActor(r.Context(), actor))
			}
			if err := route.Handler(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		}))
	}
	return mux
}

func do(t *testing.T, h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// loginRoute logs in over POST /auth/login from the given remote address; tlsOn fakes TLS.
func loginRoute(t *testing.T, h http.Handler, remoteAddr string, tlsOn bool) (cookie, csrf string, rec *httptest.ResponseRecorder) {
	t.Helper()
	body := strings.NewReader(`{"username":"admin","password":"` + testPW + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/auth/login", body)
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	if tlsOn {
		req.TLS = &tls.ConnectionState{Version: tls.VersionTLS13}
	}
	rec = do(t, h, req)
	if rec.Code != http.StatusOK {
		return "", "", rec
	}
	var resp struct {
		CSRFToken string    `json:"csrfToken"`
		Scopes    []string  `json:"scopes"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("login body %s: %v", rec.Body, err)
	}
	if resp.CSRFToken == "" || resp.ExpiresAt.Before(testStart.Add(SessionLifetime-time.Minute)) {
		t.Errorf("login response = %+v", resp)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == SessionCookie {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatalf("no %s cookie in Set-Cookie: %q", SessionCookie, rec.Header().Get("Set-Cookie"))
	}
	return cookie, resp.CSRFToken, rec
}

func TestLoginRouteRequiresTLSORLoopback(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, testPW)
	h := apiMux(s)

	// Public internet, no TLS: rejected before credentials are even checked.
	req := httptest.NewRequest(http.MethodPost, "/auth/login",
		strings.NewReader(`{"username":"admin","password":"`+testPW+`"}`))
	req.RemoteAddr = "203.0.113.7:55555"
	rec := do(t, h, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback plaintext login status = %d, want 403: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "remote login requires TLS") {
		t.Errorf("error body = %s", rec.Body)
	}

	// Same remote address over TLS: allowed.
	if _, _, rec := loginRoute(t, h, "203.0.113.7:55555", true); rec.Code != http.StatusOK {
		t.Errorf("TLS login = %d: %s", rec.Code, rec.Body)
	}

	// Loopback without TLS: allowed (local console).
	cookie, csrf, rec := loginRoute(t, h, "127.0.0.1:44444", false)
	if rec.Code != http.StatusOK {
		t.Fatalf("loopback login = %d: %s", rec.Code, rec.Body)
	}
	sc := rec.Header().Get("Set-Cookie")
	for _, want := range []string{"smush_session=", "HttpOnly", "SameSite=Strict", "Path=/"} {
		if !strings.Contains(sc, want) {
			t.Errorf("Set-Cookie %q missing %q", sc, want)
		}
	}
	if strings.Contains(sc, "Secure") {
		t.Errorf("plain-HTTP cookie marked Secure: %q", sc)
	}

	// The session works: GET /auth/me.
	rec = do(t, h, cookieReq(http.MethodGet, "/auth/me", cookie))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /auth/me = %d: %s", rec.Code, rec.Body)
	}
	var me struct {
		AdminID  string   `json:"adminId"`
		Username string   `json:"username"`
		Scopes   []string `json:"scopes"`
		Session  bool     `json:"session"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	if me.Username != "admin" || me.AdminID == "" || !me.Session || len(me.Scopes) != 1 || me.Scopes[0] != "admin" {
		t.Errorf("/auth/me = %+v", me)
	}

	// POST without CSRF: 403 through the middleware.
	rec = do(t, h, cookieReq(http.MethodPost, "/admin/tokens", cookie))
	if rec.Code != http.StatusForbidden {
		t.Errorf("cookie POST without CSRF = %d: %s", rec.Code, rec.Body)
	}
	// POST with CSRF works (create token below needs it).
	req = httptest.NewRequest(http.MethodPost, "/auth/logout", strings.NewReader(`{}`))
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	req.Header.Set(CSRFHeader, csrf)
	req.Header.Set("Content-Type", "application/json")
	if rec = do(t, h, req); rec.Code != http.StatusOK {
		t.Fatalf("logout = %d: %s", rec.Code, rec.Body)
	}
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/auth/me", cookie)); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("session survived route logout")
	}
}

func TestTokenRoutesLifecycle(t *testing.T) {
	s, _, db := newTestService(t)
	_, cli := setupAdmin(t, s, db, testPW)
	h := apiMux(s)

	// /auth/me with the redeemed CLI bearer token.
	rec := do(t, h, bearerReq(http.MethodGet, "/auth/me", cli))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /auth/me (bearer) = %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"session":false`) || !strings.Contains(rec.Body.String(), `"username":"admin"`) {
		t.Errorf("/auth/me bearer body = %s", rec.Body)
	}

	// Create a scoped token through the API (bearer needs no CSRF).
	req := httptest.NewRequest(http.MethodPost, "/admin/tokens",
		strings.NewReader(`{"label":"ci","scopes":["deploy","logs.read"],"appIds":["app-1"],"ttlSeconds":3600}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cli)
	rec = do(t, h, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /admin/tokens = %d: %s", rec.Code, rec.Body)
	}
	var created struct {
		ID    string `json:"id"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(created.Token, TokenPrefix) || created.ID == "" {
		t.Fatalf("created = %+v", created)
	}

	// The new token authenticates and is scoped.
	a, err := s.actorForToken(context.Background(), created.Token, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if a.HasScope("vault") {
		t.Error("scoped token has extra scope")
	}

	// Listing shows metadata only, never the secret.
	rec = do(t, h, bearerReq(http.MethodGet, "/admin/tokens", cli))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /admin/tokens = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), created.Token) || strings.Contains(rec.Body.String(), cli) {
		t.Errorf("token secret leaked in list response: %s", rec.Body)
	}
	var page struct {
		Items []Token `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 3 { // bootstrap + test-cli + ci
		t.Errorf("items = %d, want 3: %+v", len(page.Items), page.Items)
	}

	// A deploy-scoped token may not reach /admin/tokens (missing "admin" scope).
	rec = do(t, h, bearerReq(http.MethodGet, "/admin/tokens", created.Token))
	if rec.Code != http.StatusForbidden {
		t.Errorf("scoped token on /admin/tokens = %d, want 403", rec.Code)
	}

	// Revoke via the API, then the token is dead.
	req = httptest.NewRequest(http.MethodPost, "/admin/tokens/"+created.ID+"/revoke", nil)
	req.Header.Set("Authorization", "Bearer "+cli)
	if rec = do(t, h, req); rec.Code != http.StatusOK {
		t.Fatalf("revoke = %d: %s", rec.Code, rec.Body)
	}
	if _, err := s.actorForToken(context.Background(), created.Token, "127.0.0.1"); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("revoked token still authenticates")
	}

	// Bad bodies are rejected.
	req = httptest.NewRequest(http.MethodPost, "/admin/tokens", strings.NewReader(`{"label":"x","scopes":["bogus"]}`))
	req.Header.Set("Authorization", "Bearer "+cli)
	if rec = do(t, h, req); rec.Code != http.StatusBadRequest {
		t.Errorf("unknown scope via API = %d, want 400: %s", rec.Code, rec.Body)
	}

	var pw string
	if err := db.QueryRow(`SELECT password_hash FROM administrators`).Scan(&pw); err != nil || !strings.Contains(pw, "$argon2id$") {
		t.Errorf("password hash = %q err %v", pw, err)
	}
}

func TestLoginRouteRateLimitAndBadCredentials(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, testPW)
	h := apiMux(s)

	bad := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/auth/login",
			strings.NewReader(`{"username":"admin","password":"wrong-password"}`))
		req.RemoteAddr = "127.0.0.1:1"
		req.Header.Set("Content-Type", "application/json")
		return do(t, h, req)
	}
	for i := 0; i < MaxFailedLogins; i++ {
		if rec := bad(); rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad login %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if rec := bad(); rec.Code != http.StatusTooManyRequests {
		t.Errorf("rate limited login = %d, want 429: %s", rec.Code, rec.Body)
	}

	req := httptest.NewRequest(http.MethodPost, "/auth/login",
		strings.NewReader(`{"username":"nobody","password":"whatever-whatever"}`))
	req.RemoteAddr = "127.0.0.1:1" // same IP counter, already maxed: still 429
	if rec := do(t, h, req); rec.Code != http.StatusTooManyRequests {
		t.Errorf("second username same IP = %d, want 429", rec.Code)
	}
}
