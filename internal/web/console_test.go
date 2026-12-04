package web

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// consoleIndex returns the bytes ConsoleHandler is expected to serve as the SPA document:
// the embedded dist/index.html when built assets are present, otherwise the built-in
// placeholder (fresh clone without `make web`). Mirrors how the handler itself decides.
func consoleIndex(t *testing.T) []byte {
	t.Helper()
	if !HasDistAssets() {
		return []byte(placeholderConsoleHTML)
	}
	data, err := fs.ReadFile(DistFS(), "index.html")
	if err != nil {
		t.Fatalf("read embedded dist/index.html: %v", err)
	}
	return data
}

func consoleDo(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

// requireIndexOrNotFound asserts a request either 404s or serves exactly the SPA document,
// and never leaks anything outside the embedded dist filesystem.
func requireIndexOrNotFound(t *testing.T, rec *httptest.ResponseRecorder, index []byte, method, target string) {
	t.Helper()
	body := rec.Body.Bytes()
	if strings.Contains(string(body), "root:") || strings.Contains(string(body), "/bin/bash") {
		t.Fatalf("%s %s leaked non-embedded content: %.200s", method, target, body)
	}
	switch {
	case rec.Code == http.StatusNotFound:
		return
	case rec.Code == http.StatusOK:
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("%s %s Content-Type = %q, want HTML fallback or 404", method, target, ct)
		}
		if !bytesEqualFoldWS(body, index) {
			t.Fatalf("%s %s served %d bytes that are not the SPA index: %.200s", method, target, len(body), body)
		}
		return
	default:
		t.Fatalf("%s %s status = %d, want 200 (index fallback) or 404", method, target, rec.Code)
	}
}

func bytesEqualFoldWS(a, b []byte) bool {
	return strings.TrimSpace(string(a)) == strings.TrimSpace(string(b))
}

func TestConsoleServesBuiltInIndexAndAssetContentTypes(t *testing.T) {
	if !HasDistAssets() {
		// A fresh clone runs `go test` before `make web`; TestConsolePlaceholderWithoutDist covers that mode.
		t.Skip("embedded dist not built (run `make web`)")
	}
	h := ConsoleHandler()
	index := consoleIndex(t)

	t.Run("root serves the SPA document", func(t *testing.T) {
		rec := consoleDo(t, h, http.MethodGet, "/")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET / status = %d, want 200", rec.Code)
		}
		if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
			t.Fatalf("GET / Content-Type = %q", got)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("GET / Cache-Control = %q, want no-cache", got)
		}
		if body := rec.Body.String(); !strings.Contains(body, `id="root"`) || !strings.Contains(strings.ToLower(body), "<!doctype html") {
			t.Fatalf("GET / body is not the SPA document: %.200s", body)
		}
	})

	t.Run("head root has headers but no body", func(t *testing.T) {
		rec := consoleDo(t, h, http.MethodHead, "/")
		if rec.Code != http.StatusOK {
			t.Fatalf("HEAD / status = %d, want 200", rec.Code)
		}
		if rec.Body.Len() != 0 {
			t.Fatalf("HEAD / body = %q, want empty", rec.Body.String())
		}
	})

	t.Run("explicit index.html path", func(t *testing.T) {
		rec := consoleDo(t, h, http.MethodGet, "/index.html")
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
			t.Fatalf("GET /index.html -> %d %q", rec.Code, rec.Header().Get("Content-Type"))
		}
	})

	t.Run("unknown SPA routes fall back to the index", func(t *testing.T) {
		for _, target := range []string{
			"/apps",
			"/apps/demo/settings",
			"/devices/42",
			"/login?next=%2Fapps",
			"/deep/nested/route",
		} {
			rec := consoleDo(t, h, http.MethodGet, target)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s status = %d, want 200 SPA fallback", target, rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != "text/html; charset=utf-8" {
				t.Fatalf("GET %s Content-Type = %q, want text/html; charset=utf-8", target, got)
			}
			if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
				t.Fatalf("GET %s Cache-Control = %q, want no-cache", target, got)
			}
			if !bytesEqualFoldWS(rec.Body.Bytes(), index) {
				t.Fatalf("GET %s body is not the SPA index", target)
			}
		}
	})

	t.Run("js and css assets use the right media types", func(t *testing.T) {
		if !HasDistAssets() {
			t.Skip("embedded dist assets not built (run `make web`)")
		}
		cases := []struct {
			pattern string
			wantCT  string
		}{
			{"assets/*.js", "text/javascript; charset=utf-8"},
			{"assets/*.mjs", "text/javascript; charset=utf-8"},
			{"assets/*.css", "text/css; charset=utf-8"},
			{"assets/*.json", "application/json; charset=utf-8"},
			{"assets/*.wasm", "application/wasm"},
			{"assets/*.svg", "image/svg+xml"},
			{"assets/*.png", "image/png"},
		}
		for _, tc := range cases {
			names, err := fs.Glob(DistFS(), tc.pattern)
			if err != nil {
				t.Fatalf("glob %s: %v", tc.pattern, err)
			}
			if len(names) == 0 {
				t.Logf("no %s asset embedded; nothing to assert", tc.pattern)
				continue
			}
			name := names[0]
			rec := consoleDo(t, h, http.MethodGet, "/"+name)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /%s status = %d, want 200", name, rec.Code)
			}
			if got := rec.Header().Get("Content-Type"); got != tc.wantCT {
				t.Fatalf("GET /%s Content-Type = %q, want %q", name, got, tc.wantCT)
			}
			// Hashed assets live under assets/ and must be immutable-cached, never the
			// no-cache HTML fallback.
			if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
				t.Fatalf("GET /%s Cache-Control = %q, want immutable", name, got)
			}
			if rec.Body.Len() == 0 {
				t.Fatalf("GET /%s returned an empty body", name)
			}
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(rec.Body.String())), "<!doctype") {
				t.Fatalf("GET /%s returned HTML instead of the asset", name)
			}
		}
	})

	t.Run("missing hashed asset is 404 not the SPA index", func(t *testing.T) {
		for _, target := range []string{
			"/assets/definitely-missing-000000.js",
			"/assets/definitely-missing-000000.css",
			"/assets/definitely-missing-000000.map",
			"/assets/nested/missing.js",
		} {
			rec := consoleDo(t, h, http.MethodGet, target)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s status = %d, want 404 (never serve HTML for a hashed asset)", target, rec.Code)
			}
			if strings.HasPrefix(rec.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("GET %s returned HTML: %q", target, rec.Body.String())
			}
		}
	})

	// Reported finding: path.Clean strips the trailing slash, so the bare "assets" directory
	// name misses the assets/ prefix guard and falls through to the HTML index instead of 404.
	// Harmless (no listing, no escape), so pin the current behaviour rather than change it.
	t.Run("assets directory itself falls back to the index", func(t *testing.T) {
		for _, target := range []string{"/assets", "/assets/"} {
			rec := consoleDo(t, h, http.MethodGet, target)
			requireIndexOrNotFound(t, rec, index, http.MethodGet, target)
			if rec.Code == http.StatusOK && !bytesEqualFoldWS(rec.Body.Bytes(), index) {
				t.Fatalf("GET %s served something that is not the SPA index", target)
			}
		}
	})

	// internal/web does NOT special-case /api/* itself: internal/api mounts explicit
	// /api/v1 handlers that win over the console's "/" catch-all (see TestApiPaths...).
	// At handler level the documented behaviour is the plain SPA fallback.
	t.Run("api paths reach the SPA fallback at handler level", func(t *testing.T) {
		rec := consoleDo(t, h, http.MethodGet, "/api/v1/no-such-endpoint")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/no-such-endpoint status = %d, want 200 SPA fallback", rec.Code)
		}
		if !bytesEqualFoldWS(rec.Body.Bytes(), index) {
			t.Fatalf("handler-level fallback did not serve the SPA index")
		}
	})

	t.Run("api routes are not swallowed when mounted like internal/api", func(t *testing.T) {
		mux := http.NewServeMux()
		apiMiss := func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"type":"about:blank","code":"not_found"}`)
		}
		mux.HandleFunc("/api/v1", apiMiss)
		mux.HandleFunc("/api/v1/", apiMiss)
		mux.Handle("/", h)

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/no-such-endpoint", nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("mounted GET /api/v1/no-such-endpoint status = %d, want 404 JSON", rec.Code)
		}
		if strings.Contains(rec.Body.String(), `id="root"`) {
			t.Fatalf("unknown API path was swallowed by the SPA: %.200s", rec.Body.String())
		}
	})

	t.Run("traversal never escapes the embedded filesystem", func(t *testing.T) {
		for _, target := range []string{
			"/../secret",
			"/..",
			"/%2e%2e",
			"/%2e%2e/%2e%2e/etc/passwd",
			"/../../etc/passwd",
			"/assets/../../etc/passwd",
			"/..%2f..%2fetc%2fpasswd",
			"/%2e%2e%2f%2e%2e%2fgo.mod",
			"/apps/%2e%2e/%2e%2e/secrets",
			"/./%2e%2e/go.mod",
		} {
			rec := consoleDo(t, h, http.MethodGet, target)
			requireIndexOrNotFound(t, rec, index, http.MethodGet, target)
		}
	})

	t.Run("hidden files and .keep placeholders are not served", func(t *testing.T) {
		for _, target := range []string{
			"/.keep",
			"/assets/.keep",
			"/.env",
			"/.git/config",
			"/assets/%2e%2e/.keep",
		} {
			rec := consoleDo(t, h, http.MethodGet, target)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("GET %s status = %d, want 404", target, rec.Code)
			}
		}
	})

	t.Run("non-GET methods are rejected", func(t *testing.T) {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
			rec := consoleDo(t, h, method, "/")
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s / status = %d, want 404", method, rec.Code)
			}
		}
	})

	t.Run("console sets no cookies and no CORS", func(t *testing.T) {
		// CSP / nosniff / frame-options on the admin origin are applied by internal/api
		// middleware (see internal/api/server_test.go), not by this handler; the handler
		// must stay silent so it cannot double-set or weaken them.
		rec := consoleDo(t, h, http.MethodGet, "/")
		if got := rec.Header().Get("Set-Cookie"); got != "" {
			t.Fatalf("console set Set-Cookie %q", got)
		}
		for _, hdr := range []string{"Access-Control-Allow-Origin", "Access-Control-Allow-Credentials"} {
			if got := rec.Header().Get(hdr); got != "" {
				t.Fatalf("console set %s = %q", hdr, got)
			}
		}
	})

	t.Run("assets support range requests", func(t *testing.T) {
		if !HasDistAssets() {
			t.Skip("embedded dist assets not built (run `make web`)")
		}
		names, err := fs.Glob(DistFS(), "assets/*.js")
		if err != nil || len(names) == 0 {
			t.Skip("no embedded js asset")
		}
		full := consoleDo(t, h, http.MethodGet, "/"+names[0])
		if full.Code != http.StatusOK || full.Body.Len() < 8 {
			t.Fatalf("GET /%s -> %d, len %d", names[0], full.Code, full.Body.Len())
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/"+names[0], nil)
		req.Header.Set("Range", "bytes=0-3")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusPartialContent {
			t.Fatalf("range GET /%s status = %d, want 206", names[0], rec.Code)
		}
		if rec.Body.Len() != 4 {
			t.Fatalf("range body len = %d, want 4", rec.Body.Len())
		}
		if !strings.HasPrefix(rec.Header().Get("Content-Range"), "bytes 0-3/") {
			t.Fatalf("Content-Range = %q", rec.Header().Get("Content-Range"))
		}
	})

	t.Run("contentTypeFor maps embedded extensions", func(t *testing.T) {
		for name, want := range map[string]string{
			"index.html":            "text/html; charset=utf-8",
			"INDEX.HTML":            "text/html; charset=utf-8",
			"assets/app.js":         "text/javascript; charset=utf-8",
			"assets/app.mjs":        "text/javascript; charset=utf-8",
			"assets/app.css":        "text/css; charset=utf-8",
			"openapi.json":          "application/json; charset=utf-8",
			"assets/app.js.map":     "application/json; charset=utf-8",
			"host/module.wasm":      "application/wasm",
			"img/icon.svg":          "image/svg+xml",
			"img/logo.png":          "image/png",
			"favicon.ico":           "image/x-icon",
			"nested/dir/deep.Js":    "text/javascript; charset=utf-8",
			"noextension":           "",
			"weird.unknownext99999": "",
		} {
			if got := contentTypeFor(name); got != want {
				t.Fatalf("contentTypeFor(%q) = %q, want %q", name, got, want)
			}
		}
	})
}

// TestConsolePlaceholderWithoutDist pins the fresh-clone mode: with no built dist/index.html every
// GET/HEAD path answers the built-in placeholder page, uncached, and other methods are 404.
func TestConsolePlaceholderWithoutDist(t *testing.T) {
	if HasDistAssets() {
		t.Skip("embedded dist is built; TestConsoleServesBuiltInIndexAndAssetContentTypes covers it")
	}
	h := ConsoleHandler()
	for _, target := range []string{"/", "/apps", "/assets/missing.js", "/.keep"} {
		rec := consoleDo(t, h, http.MethodGet, target)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200 placeholder", target, rec.Code)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Fatalf("GET %s Cache-Control = %q, want no-store", target, got)
		}
		if body := rec.Body.String(); body != placeholderConsoleHTML {
			t.Fatalf("GET %s body is not the placeholder: %.200s", target, body)
		}
	}
	if rec := consoleDo(t, h, http.MethodPost, "/"); rec.Code != http.StatusNotFound {
		t.Fatalf("POST / status = %d, want 404", rec.Code)
	}
}
