package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPreviewHandlerCSPAndHeaders(t *testing.T) {
	adminOrigin := "http://127.0.0.1:8080"
	h := PreviewHandler(adminOrigin)

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Set-Cookie"); got != "" {
		t.Fatalf("preview must not set cookies, got %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q, want no-referrer", got)
	}

	csp := rec.Header().Get("Content-Security-Policy")
	for _, want := range []string{
		"default-src 'none'",
		"script-src 'self' 'wasm-unsafe-eval'",
		"worker-src 'self' blob:",
		"style-src 'self' 'unsafe-inline'",
		"img-src 'self' data: blob:",
		"connect-src 'self'",
		"base-uri 'none'",
		"form-action 'none'",
		"frame-ancestors " + adminOrigin,
	} {
		if !strings.Contains(csp, want) {
			t.Fatalf("preview CSP %q missing %q", csp, want)
		}
	}
}

func TestPreviewHandlerRejectsUnsafeAdminOriginsAndPaths(t *testing.T) {
	for _, badOrigin := range []string{
		"",
		"null",
		"*",
		"javascript:alert(1)",
		"http://127.0.0.1:8080; script-src 'unsafe-inline'",
		"http://127.0.0.1:8080/some/path",
		"http://user:pass@127.0.0.1:8080",
	} {
		h := PreviewHandler(badOrigin)
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Fatalf("origin %q produced CSP %q without frame-ancestors 'none'", badOrigin, csp)
		}
		if strings.Contains(csp, "'unsafe-inline'") && !strings.Contains(csp, "style-src 'self' 'unsafe-inline'") {
			t.Fatalf("origin %q injected unsafe directive into CSP %q", badOrigin, csp)
		}
	}

	h := PreviewHandler("https://admin.example.com:8443")
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/"},
		{http.MethodGet, "/.keep"},
		{http.MethodGet, "/../secret"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s status = %d, want 404", tc.method, tc.path, rec.Code)
		}
	}
}
