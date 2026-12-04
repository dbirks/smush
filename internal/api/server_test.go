package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
	"github.com/dbirks/smush/internal/web"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func testPaths(t *testing.T) config.Paths {
	t.Helper()
	p, err := config.ResolvePaths(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func startTestServer(t *testing.T, paths config.Paths, logBuf *syncBuffer) (*Server, string, string, func()) {
	t.Helper()
	var out io.Writer = io.Discard
	if logBuf != nil {
		out = logBuf
	}
	logger := slog.New(slog.NewJSONHandler(out, &slog.HandlerOptions{Level: slog.LevelInfo}))
	listen := freePort(t)
	preview := freePort(t)

	ctx, cancel := context.WithCancel(context.Background())
	srv, err := New(ctx, Options{
		Paths: paths,
		Server: config.Server{
			Listen:        listen,
			PreviewListen: preview,
			LogLevel:      "info",
		},
		Log: logger,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Run(ctx)
	}()

	adminURL := "http://" + listen
	previewURL := "http://" + preview
	waitHealthy(t, adminURL+"/healthz")

	stop := func() {
		cancel()
		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("server Run returned error on shutdown: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("server Run did not shut down in time")
		}
	}
	return srv, adminURL, previewURL, stop
}

func waitHealthy(t *testing.T, url string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("server did not become healthy at %s", url)
}

func decodeProblem(t *testing.T, resp *http.Response) (code string, reqID string) {
	t.Helper()
	var env struct {
		Error     *httpx.Problem `json:"error"`
		RequestID string         `json:"requestId"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode problem: %v", err)
	}
	if env.Error == nil {
		t.Fatal("expected error object in response")
	}
	return env.Error.Code, env.RequestID
}

func TestServerLifecycleInfoAndRestartPreservesID(t *testing.T) {
	paths := testPaths(t)
	logBuf := &syncBuffer{}
	srv, adminURL, previewURL, stop := startTestServer(t, paths, logBuf)

	// Healthz
	resp, err := http.Get(adminURL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Readyz
	resp, err = http.Get(adminURL + "/readyz")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("readyz status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Info
	resp, err = http.Get(adminURL + "/api/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("info status = %d", resp.StatusCode)
	}
	var info1 struct {
		ServerID        string `json:"serverId"`
		ProtocolVersion int    `json:"protocolVersion"`
		Version         string `json:"version"`
		TLS             bool   `json:"tls"`
		PreviewOrigin   string `json:"previewOrigin"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info1); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if info1.ServerID == "" {
		t.Fatal("expected non-empty serverId")
	}
	if info1.ProtocolVersion != store.ProtocolVersion {
		t.Fatalf("protocolVersion = %d, want %d", info1.ProtocolVersion, store.ProtocolVersion)
	}
	if info1.TLS {
		t.Fatal("expected tls=false")
	}
	if info1.PreviewOrigin != previewURL {
		t.Fatalf("previewOrigin = %q, want %q", info1.PreviewOrigin, previewURL)
	}

	// Second server on same data dir -> ErrLocked
	if _, err := New(context.Background(), Options{Paths: paths}); !errors.Is(err, config.ErrLocked) {
		t.Fatalf("expected config.ErrLocked, got %v", err)
	}

	// Security headers on admin origin & no CORS
	req, _ := http.NewRequest(http.MethodGet, adminURL+"/api/v1/info", nil)
	req.Header.Set("X-Request-Id", "req-custom-123")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("X-Request-Id"); got != "req-custom-123" {
		t.Fatalf("X-Request-Id = %q, want req-custom-123", got)
	}
	if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", got)
	}
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", got)
	}
	if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
		t.Fatalf("X-Frame-Options = %q", got)
	}
	if got := resp.Header.Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("unexpected HSTS header on HTTP: %q", got)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unexpected CORS header on admin origin: %q", got)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "frame-src " + previewURL, "frame-ancestors 'none'", "base-uri 'none'", "form-action 'self'"} {
		if !strings.Contains(csp, want) {
			t.Fatalf("admin CSP %q missing %q", csp, want)
		}
	}

	// Preview origin checks
	resp, err = http.Get(previewURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("preview / status = %d", resp.StatusCode)
	}
	if got := resp.Header.Get("Set-Cookie"); got != "" {
		t.Fatalf("preview origin must not set cookies, got %q", got)
	}
	pcsp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(pcsp, "default-src 'none'") || !strings.Contains(pcsp, "connect-src 'self'") || !strings.Contains(pcsp, "frame-ancestors "+adminURL) {
		t.Fatalf("unexpected preview CSP: %q", pcsp)
	}
	if got := resp.Header.Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("preview Access-Control-Allow-Origin = %q, want *", got)
	}

	// /api/v1/info on preview origin -> 404
	resp, err = http.Get(previewURL + "/api/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("preview /api/v1/info status = %d, want 404", resp.StatusCode)
	}

	// .keep on preview origin -> 404
	resp, err = http.Get(previewURL + "/.keep")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("preview /.keep status = %d, want 404", resp.StatusCode)
	}

	// Console SPA fallback: an unknown non-API GET must serve the console shell, not a JSON 404.
	// Whether the shell is the built console or the "assets not built" placeholder depends on the
	// gitignored internal/web/dist content that go:embed picked up, so branch on the same predicate
	// the handler uses (web.HasDistAssets) and assert the right class in both states.
	resp, err = http.Get(adminURL + "/apps/some-id")
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("console fallback status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("console fallback content-type = %q, want text/html", ct)
	}
	consoleBody := string(bodyBytes)
	if !strings.Contains(consoleBody, `<div id="root">`) {
		t.Fatalf("console fallback must serve the SPA shell mount point, got (%d):\n%s", resp.StatusCode, consoleBody)
	}
	if web.HasDistAssets() {
		if !strings.Contains(consoleBody, "/assets/") {
			t.Fatalf("console fallback with built assets must serve the built shell referencing /assets/, got:\n%s", consoleBody)
		}
		if strings.Contains(consoleBody, "Console assets not built") {
			t.Fatalf("console fallback served the placeholder although built assets are embedded:\n%s", consoleBody)
		}
	} else if !strings.Contains(consoleBody, "Console assets not built") {
		t.Fatalf("console fallback must serve the not-built placeholder when no assets are embedded, got:\n%s", consoleBody)
	}

	// Unknown /api/v1 path -> 404 NOT_FOUND JSON
	resp, err = http.Get(adminURL + "/api/v1/does-not-exist")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown /api/v1 status = %d, want 404", resp.StatusCode)
	}
	if code, _ := decodeProblem(t, resp); code != httpx.CodeNotFound {
		t.Fatalf("unknown /api/v1 code = %q, want NOT_FOUND", code)
	}
	resp.Body.Close()

	// Graceful shutdown + lock release
	stop()
	_ = srv

	// Restart preserves serverId (AC-01)
	_, adminURL2, _, stop2 := startTestServer(t, paths, nil)
	defer stop2()

	resp, err = http.Get(adminURL2 + "/api/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	var info2 struct {
		ServerID string `json:"serverId"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info2); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if info2.ServerID != info1.ServerID {
		t.Fatalf("serverId changed across restart: %q -> %q", info1.ServerID, info2.ServerID)
	}

	// Verify slog access log recorded entries without headers
	logs := logBuf.String()
	if !strings.Contains(logs, `"route":"GET /api/v1/info"`) || !strings.Contains(logs, `"actorKind":"anonymous"`) {
		t.Fatalf("expected structured access log fields, got:\n%s", logs)
	}
}

func TestAuthScopeCSRFBootstrapAndLogsRedaction(t *testing.T) {
	paths := testPaths(t)
	logBuf := &syncBuffer{}
	srv, adminURL, _, stop := startTestServer(t, paths, logBuf)
	defer stop()

	// Unauthenticated admin route -> 401 UNAUTHENTICATED JSON
	resp, err := http.Get(adminURL + "/api/v1/doctor")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth /doctor status = %d, want 401", resp.StatusCode)
	}
	if code, reqID := decodeProblem(t, resp); code != httpx.CodeUnauthenticated || reqID == "" {
		t.Fatalf("unauth /doctor code=%q reqID=%q", code, reqID)
	}
	resp.Body.Close()

	// Bootstrap token creation
	bootTok, created, err := srv.Bootstrap(context.Background())
	if err != nil || !created {
		t.Fatalf("Bootstrap: created=%v err=%v", created, err)
	}

	// Bootstrap redeem from non-loopback -> FORBIDDEN (simulate RemoteAddr)
	nonLoopReq := httptest.NewRequest(http.MethodPost, "/api/v1/auth/bootstrap",
		strings.NewReader(`{"token":"`+bootTok+`","label":"remote"}`))
	nonLoopReq.RemoteAddr = "192.0.2.50:4444"
	nonLoopReq.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, nonLoopReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback bootstrap status = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}
	if code, _ := decodeProblem(t, rec.Result()); code != httpx.CodeForbidden {
		t.Fatalf("non-loopback bootstrap code = %q, want FORBIDDEN", code)
	}

	// Bootstrap redeem from loopback -> 200 {token}
	resp, err = http.Post(adminURL+"/api/v1/auth/bootstrap", "application/json",
		strings.NewReader(`{"token":"`+bootTok+`","label":"cli"}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("loopback bootstrap status = %d", resp.StatusCode)
	}
	var bootOut struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&bootOut); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(bootOut.Token, auth.TokenPrefix) {
		t.Fatalf("unexpected redeemed token: %q", bootOut.Token)
	}

	// Admin doctor with redeemed token -> 200
	req, _ := http.NewRequest(http.MethodGet, adminURL+"/api/v1/doctor", nil)
	req.Header.Set("Authorization", "Bearer "+bootOut.Token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin /doctor status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Wrong scope -> 403 FORBIDDEN
	var adminID string
	if err := srv.db.QueryRow(`SELECT id FROM administrators WHERE username = 'admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	devToken, err := srv.auth.CreateToken(context.Background(), adminID, "dev-only", []string{"dev"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	req, _ = http.NewRequest(http.MethodGet, adminURL+"/api/v1/admin/secrets", nil)
	req.Header.Set("Authorization", "Bearer "+devToken)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong scope status = %d, want 403", resp.StatusCode)
	}
	if code, _ := decodeProblem(t, resp); code != httpx.CodeForbidden {
		t.Fatalf("wrong scope code = %q, want FORBIDDEN", code)
	}
	resp.Body.Close()

	// Set password and test cookie session + CSRF enforcement
	const pw = "very-strong-passphrase-123"
	if err := srv.auth.SetPassword(context.Background(), auth.AdminUsername, pw); err != nil {
		t.Fatal(err)
	}
	resp, err = http.Post(adminURL+"/api/v1/auth/login", "application/json",
		strings.NewReader(`{"username":"admin","password":"`+pw+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login status = %d", resp.StatusCode)
	}
	var loginRes struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&loginRes); err != nil {
		t.Fatal(err)
	}
	var sessionCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == auth.SessionCookie {
			sessionCookie = c
		}
	}
	resp.Body.Close()
	if sessionCookie == nil || loginRes.CSRFToken == "" {
		t.Fatalf("expected session cookie and csrfToken, got cookie=%v csrf=%q", sessionCookie, loginRes.CSRFToken)
	}

	// Cookie session POST without X-CSRF-Token -> 403 FORBIDDEN
	req, _ = http.NewRequest(http.MethodPost, adminURL+"/api/v1/admin/secrets",
		strings.NewReader(`{"name":"demo","value":"secret-val"}`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(sessionCookie)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("CSRF missing status = %d, want 403", resp.StatusCode)
	}
	if code, _ := decodeProblem(t, resp); code != httpx.CodeForbidden {
		t.Fatalf("CSRF missing code = %q, want FORBIDDEN", code)
	}
	resp.Body.Close()

	// Cookie session POST with X-CSRF-Token -> 201 Created
	req, _ = http.NewRequest(http.MethodPost, adminURL+"/api/v1/admin/secrets",
		strings.NewReader(`{"name":"demo","value":"secret-val"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(auth.CSRFHeader, loginRes.CSRFToken)
	req.AddCookie(sessionCookie)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("CSRF valid POST status = %d, want 201", resp.StatusCode)
	}
	resp.Body.Close()

	// Access logs must NEVER contain credentials or request bodies
	logs := logBuf.String()
	for _, secret := range []string{bootTok, bootOut.Token, devToken, pw, "secret-val", sessionCookie.Value} {
		if strings.Contains(logs, secret) {
			t.Fatalf("access log leaked secret %q", secret)
		}
	}
}

func TestDeviceRoutesAndIDORScoping(t *testing.T) {
	paths := testPaths(t)
	srv, err := New(context.Background(), Options{Paths: paths})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()

	// Seed an app and device row for foreign keys.
	now := store.FormatTime(time.Now().UTC())
	_, err = srv.db.Exec(`INSERT INTO apps (id, app_key, slug, display_name, status, created_at, updated_at)
		VALUES ('app-allowed', 'com.example.allowed', 'allowed', 'Allowed', 'active', ?, ?),
		       ('app-other', 'com.example.other', 'other', 'Other', 'active', ?, ?)`, now, now, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = srv.db.Exec(`INSERT INTO devices (id, label, platform, jwk_thumbprint, public_jwk, runtime_version, status, created_at)
		VALUES ('dev-1', 'Watch', 'watchos', 'thumb-1', '{}', '1.0.0', 'active', ?)`, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = srv.db.Exec(`INSERT INTO deployments (id, device_id, app_id, sequence, desired_generation, status, created_by, created_at, updated_at)
		VALUES ('dep-1', 'dev-1', 'app-allowed', 1, 1, 'healthy', 'admin', ?, ?)`, now, now)
	if err != nil {
		t.Fatal(err)
	}

	// Anonymous request to device/any route -> 401 UNAUTHENTICATED
	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/app-allowed/connections", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anon to /apps/{id}/connections status = %d, want 401", rec.Code)
	}

	// Install stub device authenticator
	srv.deviceAuth = func(r *http.Request) (*httpx.Actor, error) {
		if r.Header.Get("X-Test-Device") == "dev-1" {
			return &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}, nil
		}
		return nil, nil
	}

	// Device accessing app WITHOUT deployment -> 403 FORBIDDEN (IDOR denied)
	req = httptest.NewRequest(http.MethodGet, "/api/v1/apps/app-other/connections", nil)
	req.Header.Set("X-Test-Device", "dev-1")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("device IDOR status = %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// Device accessing app WITH deployment -> 200 OK
	req = httptest.NewRequest(http.MethodGet, "/api/v1/apps/app-allowed/connections", nil)
	req.Header.Set("X-Test-Device", "dev-1")
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("device deployed app status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}

	// Admin actor on AuthDevice-only route -> 403 FORBIDDEN
	bootTok, _, err := srv.Bootstrap(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	admTok, err := srv.auth.RedeemBootstrap(context.Background(), bootTok, "cli")
	if err != nil {
		t.Fatal(err)
	}
	devOnly := srv.wrapRoute(httpx.Route{
		Method:  http.MethodGet,
		Pattern: "/device/sync",
		Auth:    httpx.AuthDevice,
		Handler: func(w http.ResponseWriter, _ *http.Request) error {
			return httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
		},
	}, "/api/v1/device/sync")
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/device/sync", devOnly)
	h := srv.withAdminMiddleware(mux)

	req = httptest.NewRequest(http.MethodGet, "/api/v1/device/sync", nil)
	req.Header.Set("Authorization", "Bearer "+admTok)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("admin on AuthDevice route status = %d, want 403", rec.Code)
	}
}

func TestDuplicateRoutePanicsWithBothOwners(t *testing.T) {
	mux := http.NewServeMux()
	groups := []routeGroup{
		{owner: "alpha", routes: []httpx.Route{{Method: http.MethodGet, Pattern: "/dup"}}},
		{owner: "beta", routes: []httpx.Route{{Method: http.MethodGet, Pattern: "/dup"}}},
	}

	defer func() {
		p := recover()
		if p == nil {
			t.Fatal("expected panic on duplicate route")
		}
		msg, _ := p.(string)
		if !strings.Contains(msg, "alpha") || !strings.Contains(msg, "beta") {
			t.Fatalf("panic message %q must name both owners", msg)
		}
	}()

	mountRoutes(mux, groups, func(rt httpx.Route, _ string) http.Handler {
		return http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	})
}

func TestPanicRecoveryBodyLimitAndReadyz503(t *testing.T) {
	paths := testPaths(t)
	logBuf := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logBuf, nil))
	srv, err := New(context.Background(), Options{Paths: paths, Log: logger})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = srv.Close() }()

	mux := http.NewServeMux()
	mountRoutes(mux, []routeGroup{{
		owner: "test",
		routes: []httpx.Route{
			{
				Method:  http.MethodGet,
				Pattern: "/boom",
				Auth:    httpx.AuthNone,
				Handler: func(http.ResponseWriter, *http.Request) error {
					panic("kaboom")
				},
			},
			{
				Method:  http.MethodPost,
				Pattern: "/tiny",
				Auth:    httpx.AuthNone,
				MaxBody: 16,
				Handler: func(w http.ResponseWriter, r *http.Request) error {
					var v map[string]any
					if err := httpx.DecodeJSON(r, &v); err != nil {
						return err
					}
					return httpx.WriteJSON(w, http.StatusOK, v)
				},
			},
		},
	}}, srv.wrapRoute)
	h := srv.withAdminMiddleware(mux)

	// Panic recovery -> 500 INTERNAL with X-Request-Id
	req := httptest.NewRequest(http.MethodGet, "/api/v1/boom", nil)
	req.Header.Set("X-Request-Id", "panic-req-1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic status = %d, want 500", rec.Code)
	}
	code, reqID := decodeProblem(t, rec.Result())
	if code != httpx.CodeInternal || reqID != "panic-req-1" {
		t.Fatalf("panic code=%q reqID=%q", code, reqID)
	}
	if !strings.Contains(logBuf.String(), "panic-req-1") {
		t.Fatalf("expected panic logged with requestId, got:\n%s", logBuf.String())
	}

	// Body limit -> 429 QUOTA
	req = httptest.NewRequest(http.MethodPost, "/api/v1/tiny", strings.NewReader(`{"data":"`+strings.Repeat("x", 100)+`"}`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("oversized body status = %d, want 429", rec.Code)
	}
	if code, _ := decodeProblem(t, rec.Result()); code != httpx.CodeQuota {
		t.Fatalf("oversized body code = %q, want QUOTA", code)
	}

	// Readyz 503 when DB is closed or migration missing
	dbPath := filepath.Join(paths.Data, "other.db")
	db2, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	srv.db.Close()
	srv.db = db2
	req = httptest.NewRequest(http.MethodGet, "/readyz", nil)
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz without migrations status = %d, want 503", rec.Code)
	}
}
