package preview

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func problemCode(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
	}
	return p.Code
}

func TestDriverTokenRestrictedSessionCrossAppNonPreviewAndClose(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	a := auth.New(db, clk.Now)
	bootstrap, _, err := a.Bootstrap(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.RedeemBootstrap(t.Context(), bootstrap, "test"); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err = db.QueryRow(`SELECT id FROM administrators LIMIT 1`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	for _, app := range []struct{ id, key, slug string }{
		{"app-a", "com.example.a", "app-a"},
		{"app-b", "com.example.b", "app-b"},
	} {
		if _, err = db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES(?,?,?,?,'active','now','now')`,
			app.id, app.key, app.slug, app.slug); err != nil {
			t.Fatal(err)
		}
	}
	now := clk.Now()
	if _, err = db.Exec(`INSERT INTO preview_sessions(id,app_id,generation,profile,status,created_at,expires_at) VALUES('sess-a','app-a',1,'watch','active',?,?)`,
		now.Format(time.RFC3339Nano), now.Add(30*time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO preview_sessions(id,app_id,generation,profile,status,created_at,expires_at) VALUES('sess-b','app-b',1,'watch','active',?,?)`,
		now.Format(time.RFC3339Nano), now.Add(4*time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	s := New(db, clk.Now)
	s.SetAuth(a)
	s.SetBundleSource(&fakeBundle{})

	// Issue a driver token for app A's preview session.
	issueReq := httptest.NewRequest(http.MethodPost, "http://localhost/", nil)
	issueReq.SetPathValue("id", "sess-a")
	issueReq = issueReq.WithContext(httpx.WithActor(issueReq.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: adminID, Scopes: []string{"dev"}}))
	issueRec := httptest.NewRecorder()
	if err = s.issueDriverToken(issueRec, issueReq); err != nil {
		t.Fatal(err)
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(issueRec.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}

	// Redeem the driver token on loopback.
	body, _ := json.Marshal(map[string]string{"token": issued.Token})
	redeemReq := httptest.NewRequest(http.MethodPost, "http://localhost/api/v1/preview/driver/redeem", bytes.NewReader(body))
	redeemReq.RemoteAddr = "127.0.0.1:4242"
	redeemRec := httptest.NewRecorder()
	if err = s.redeemDriverToken(redeemRec, redeemReq); err != nil {
		t.Fatal(err)
	}
	var redeemed struct {
		CSRFToken  string `json:"csrfToken"`
		ConsoleURL string `json:"consoleUrl"`
	}
	if err = json.Unmarshal(redeemRec.Body.Bytes(), &redeemed); err != nil {
		t.Fatal(err)
	}
	var sessionCookie string
	for _, c := range redeemRec.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			sessionCookie = c.Value
			// TTL must be min(2h, preview session expiry) = 30m.
			if c.MaxAge != int((30 * time.Minute).Seconds()) {
				t.Fatalf("cookie MaxAge = %d, want %d", c.MaxAge, int((30 * time.Minute).Seconds()))
			}
		}
	}
	if sessionCookie == "" {
		t.Fatal("missing minted session cookie")
	}

	cookieReq := func(method, target, sessionID, rawBody string) *http.Request {
		var r *http.Request
		if rawBody != "" {
			r = httptest.NewRequest(method, target, bytes.NewBufferString(rawBody))
		} else {
			r = httptest.NewRequest(method, target, nil)
		}
		if sessionID != "" {
			r.SetPathValue("id", sessionID)
		}
		r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: sessionCookie})
		if method == http.MethodPost {
			r.Header.Set(auth.CSRFHeader, redeemed.CSRFToken)
		}
		actor, authErr := a.AuthenticateRequest(r)
		if authErr == nil && actor != nil {
			r = r.WithContext(httpx.WithActor(r.Context(), actor))
		}
		return r
	}

	// Minted actor is restricted to ["preview"] and ["app-a"], NOT "dev" or "admin".
	checkReq := cookieReq(http.MethodGet, "http://localhost/", "sess-a", "")
	actor := httpx.ActorFrom(checkReq.Context())
	if !actor.HasScope(auth.ScopePreview) || actor.HasScope("dev") || actor.HasScope("admin") {
		t.Fatalf("unexpected minted actor scopes: %+v", actor.Scopes)
	}
	if !actor.AllowsApp("app-a") || actor.AllowsApp("app-b") {
		t.Fatalf("unexpected minted actor AppIDs: %+v", actor.AppIDs)
	}

	// Allowed driver routes on sess-a work.
	if err = s.get(httptest.NewRecorder(), cookieReq(http.MethodGet, "http://localhost/", "sess-a", "")); err != nil {
		t.Fatalf("get sess-a: %v", err)
	}
	if err = s.bundle(httptest.NewRecorder(), cookieReq(http.MethodGet, "http://localhost/", "sess-a", "")); err != nil {
		t.Fatalf("bundle sess-a: %v", err)
	}
	nextRec := httptest.NewRecorder()
	if err = s.driverNext(nextRec, cookieReq(http.MethodGet, "http://localhost/?wait=0", "sess-a", "")); err != nil || nextRec.Code != http.StatusNoContent {
		t.Fatalf("driverNext sess-a: err=%v code=%d", err, nextRec.Code)
	}
	nextRec = httptest.NewRecorder()
	if err = s.next(nextRec, cookieReq(http.MethodGet, "http://localhost/?wait=0", "sess-a", "")); err != nil || nextRec.Code != http.StatusNoContent {
		t.Fatalf("next sess-a: err=%v code=%d", err, nextRec.Code)
	}
	if _, err = db.Exec(`INSERT INTO debug_commands(id,session_id,command,args_json,status,created_at,updated_at) VALUES('cmd-1','sess-a','screenshot','{}','delivered','now','now')`); err != nil {
		t.Fatal(err)
	}
	if err = s.result(httptest.NewRecorder(), cookieReq(http.MethodPost, "http://localhost/", "sess-a", `{"commandId":"cmd-1","ok":true,"result":{}}`)); err != nil {
		t.Fatalf("result sess-a: %v", err)
	}

	// Cross-app / cross-session access to app B's session is rejected.
	for name, call := range map[string]func() error{
		"get": func() error {
			return s.get(httptest.NewRecorder(), cookieReq(http.MethodGet, "http://localhost/", "sess-b", ""))
		},
		"bundle": func() error {
			return s.bundle(httptest.NewRecorder(), cookieReq(http.MethodGet, "http://localhost/", "sess-b", ""))
		},
		"driverNext": func() error {
			return s.driverNext(httptest.NewRecorder(), cookieReq(http.MethodGet, "http://localhost/?wait=0", "sess-b", ""))
		},
		"next": func() error {
			return s.next(httptest.NewRecorder(), cookieReq(http.MethodGet, "http://localhost/?wait=0", "sess-b", ""))
		},
		"result": func() error {
			return s.result(httptest.NewRecorder(), cookieReq(http.MethodPost, "http://localhost/", "sess-b", `{"commandId":"cmd-1","ok":true}`))
		},
	} {
		if code := problemCode(t, call()); code != httpx.CodeForbidden {
			t.Fatalf("cross-app %s = %s, want FORBIDDEN", name, code)
		}
	}

	// Non-driver preview routes reject the restricted session with FORBIDDEN.
	if code := problemCode(t, s.create(httptest.NewRecorder(), cookieReq(http.MethodPost, "http://localhost/", "", `{"appId":"app-a","profile":"watch"}`))); code != httpx.CodeForbidden {
		t.Fatalf("create with preview cookie = %s, want FORBIDDEN", code)
	}
	if code := problemCode(t, s.close(httptest.NewRecorder(), cookieReq(http.MethodPost, "http://localhost/", "sess-a", ""))); code != httpx.CodeForbidden {
		t.Fatalf("close with preview cookie = %s, want FORBIDDEN", code)
	}
	if code := problemCode(t, s.command(httptest.NewRecorder(), cookieReq(http.MethodPost, "http://localhost/", "sess-a", `{"command":"snapshot"}`))); code != httpx.CodeForbidden {
		t.Fatalf("command with preview cookie = %s, want FORBIDDEN", code)
	}
	if code := problemCode(t, s.issueDriverToken(httptest.NewRecorder(), cookieReq(http.MethodPost, "http://localhost/", "sess-a", ""))); code != httpx.CodeForbidden {
		t.Fatalf("issueDriverToken with preview cookie = %s, want FORBIDDEN", code)
	}

	// Closing the preview session revokes the minted cookie -> UNAUTHENTICATED.
	closeReq := httptest.NewRequest(http.MethodPost, "http://localhost/", nil)
	closeReq.SetPathValue("id", "sess-a")
	closeReq = closeReq.WithContext(httpx.WithActor(closeReq.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: adminID, Scopes: []string{"dev"}}))
	if err = s.close(httptest.NewRecorder(), closeReq); err != nil {
		t.Fatalf("close sess-a: %v", err)
	}
	if _, err = a.AuthenticateRequest(cookieReq(http.MethodGet, "http://localhost/", "sess-a", "")); problemCode(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("post-close AuthenticateRequest = %v, want UNAUTHENTICATED", err)
	}

	// Also verify TTL cap at 2h for a 4h preview session and revocation upon expiry.
	issueReqB := httptest.NewRequest(http.MethodPost, "http://localhost/", nil)
	issueReqB.SetPathValue("id", "sess-b")
	issueReqB = issueReqB.WithContext(httpx.WithActor(issueReqB.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: adminID, Scopes: []string{"dev"}}))
	issueRecB := httptest.NewRecorder()
	if err = s.issueDriverToken(issueRecB, issueReqB); err != nil {
		t.Fatal(err)
	}
	var issuedB struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(issueRecB.Body.Bytes(), &issuedB)
	bodyB, _ := json.Marshal(map[string]string{"token": issuedB.Token})
	redeemReqB := httptest.NewRequest(http.MethodPost, "http://localhost/", bytes.NewReader(bodyB))
	redeemReqB.RemoteAddr = "127.0.0.1:4242"
	redeemRecB := httptest.NewRecorder()
	if err = s.redeemDriverToken(redeemRecB, redeemReqB); err != nil {
		t.Fatal(err)
	}
	var cookieB string
	for _, c := range redeemRecB.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			cookieB = c.Value
			if c.MaxAge != int((2 * time.Hour).Seconds()) {
				t.Fatalf("4h session cookie MaxAge = %d, want %d", c.MaxAge, int((2 * time.Hour).Seconds()))
			}
		}
	}
	clk.Advance(2 * time.Hour)
	reqB := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	reqB.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: cookieB})
	if _, err = a.AuthenticateRequest(reqB); problemCode(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("expired 2h preview cookie = %v, want UNAUTHENTICATED", err)
	}
}
