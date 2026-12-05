package web

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Coverage tests for the embedded static-asset origins (S-01, W-02, SEC-04). They
// never assume that a real `make web` build is embedded: every assertion about
// built files first checks HasDistAssets / HasPreviewAssets, so the suite passes on
// a fresh clone (dist/ and preview/ hold only .keep) and in a built tree alike.

// cov2Asset returns the path of one embedded asset under dir in fsys, or "" when the
// tree holds no built assets. Dotfiles (.keep placeholders) are never served and are
// therefore not candidates.
func cov2Asset(t *testing.T, fsys fs.FS, dir string) string {
	t.Helper()
	var found string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || found != "" || d.IsDir() {
			return nil
		}
		if !strings.HasPrefix(p, dir+"/") || strings.HasPrefix(d.Name(), ".") {
			return nil
		}
		found = p
		return nil
	})
	if err != nil {
		t.Fatalf("walk embedded assets: %v", err)
	}
	return found
}

func TestCoverageHasAssetsAgreesWithEmbeddedIndex(t *testing.T) {
	for _, tc := range []struct {
		name string
		get  func() fs.FS
		have func() bool
	}{
		{"dist", DistFS, HasDistAssets},
		{"preview", PreviewFS, HasPreviewAssets},
	} {
		sub := tc.get()
		info, err := fs.Stat(sub, "index.html")
		want := err == nil && !info.IsDir()
		if got := tc.have(); got != want {
			t.Fatalf("%s: Has*Assets = %v, index.html present = %v (err %v)", tc.name, got, want, err)
		}
		// The embedded view is jailed to its own subtree: no escaping to the
		// package directory (SEC-04: preview is a separate, read-only origin).
		if _, err := fs.Stat(sub, "../embed.go"); err == nil {
			t.Fatalf("%s: fs.Sub view escapes its subtree", tc.name)
		}
	}
}

func TestCoveragePreviewHandlerHeadersAndStatusOverTLS(t *testing.T) {
	h := PreviewHandler("https://admin.example.com")
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Strict-Transport-Security"); got != "" {
		t.Fatalf("plain-HTTP preview response carried HSTS: %q", got)
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.TLS = &tls.ConnectionState{Version: tls.VersionTLS13}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if got := rec.Header().Get("Strict-Transport-Security"); got != "max-age=31536000" {
		t.Fatalf("HTTPS preview Strict-Transport-Security = %q, want max-age=31536000", got)
	}
	if got := rec.Header().Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors https://admin.example.com") {
		t.Fatalf("CSP %q does not pin the configured admin origin", got)
	}
	if got := rec.Header().Get("Set-Cookie"); got != "" {
		t.Fatalf("preview set a cookie: %q", got)
	}
}

// TestCoveragePreviewHandlerCaching pins the long immutable caching for hashed
// assets and no-cache for the host document (W-02).
func TestCoveragePreviewHandlerCaching(t *testing.T) {
	h := PreviewHandler("")
	sub := PreviewFS()

	doc := consoleDo(t, h, http.MethodGet, "/")
	if !HasPreviewAssets() {
		// Assets not built: the placeholder document is served, never the tree.
		if doc.Code != http.StatusOK {
			t.Fatalf("GET / with unbuilt assets = %d, want 200 placeholder", doc.Code)
		}
		if !strings.Contains(doc.Body.String(), "Preview assets not built") {
			t.Fatalf("placeholder document missing: %.200s", doc.Body.String())
		}
		if cc := doc.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("placeholder Cache-Control = %q, want no-store", cc)
		}
	} else {
		if cc := doc.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("preview document Cache-Control = %q, want no-cache", cc)
		}
	}

	missing := consoleDo(t, h, http.MethodGet, "/definitely-not-here.json")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("GET /definitely-not-here.json = %d, want 404", missing.Code)
	}
	// A directory is never served.
	if HasPreviewAssets() {
		dir := consoleDo(t, h, http.MethodGet, "/assets")
		if dir.Code != http.StatusNotFound {
			t.Fatalf("GET /assets = %d, want 404", dir.Code)
		}
		if asset := cov2Asset(t, sub, "assets"); asset != "" {
			rec := consoleDo(t, h, http.MethodGet, "/"+asset)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET /%s = %d, want 200", asset, rec.Code)
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
				t.Fatalf("asset Cache-Control = %q, want immutable one-year", cc)
			}
			if ct := rec.Header().Get("Content-Type"); ct == "" {
				t.Fatalf("asset %s served without Content-Type", asset)
			}
			want, err := fs.ReadFile(sub, asset)
			if err != nil {
				t.Fatal(err)
			}
			if rec.Body.Len() != len(want) {
				t.Fatalf("asset %s: served %d bytes, embedded %d", asset, rec.Body.Len(), len(want))
			}
			// HEAD: same headers, no body; Range: partial content.
			head := consoleDo(t, h, http.MethodHead, "/"+asset)
			if head.Code != http.StatusOK || head.Body.Len() != 0 {
				t.Fatalf("HEAD /%s = %d with %d body bytes", asset, head.Code, head.Body.Len())
			}
			rng := httptest.NewRequest(http.MethodGet, "/"+asset, nil)
			rng.Header.Set("Range", "bytes=0-0")
			rc := httptest.NewRecorder()
			h.ServeHTTP(rc, rng)
			if rc.Code != http.StatusPartialContent {
				t.Fatalf("ranged GET /%s = %d, want 206", asset, rc.Code)
			}
		}
	}
}

func TestCoverageConsoleHandlerCachingAndPlaceholder(t *testing.T) {
	h := ConsoleHandler()
	sub := DistFS()
	rec := consoleDo(t, h, http.MethodGet, "/")
	index := consoleIndex(t)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / = %d, want 200", rec.Code)
	}
	if !bytesEqualFoldWS(rec.Body.Bytes(), index) {
		t.Fatalf("GET / did not serve the SPA document")
	}
	// A real bundle document is revalidated every time; the unbuilt placeholder is
	// never stored at all, so a browser that saw it picks the bundle up at once.
	wantCC := "no-cache"
	if !HasDistAssets() {
		wantCC = "no-store"
		if !strings.Contains(rec.Body.String(), "Console assets not built") {
			t.Fatalf("unbuilt console served %.200s", rec.Body.String())
		}
	}
	if cc := rec.Header().Get("Cache-Control"); cc != wantCC {
		t.Fatalf("console document Cache-Control = %q, want %s", cc, wantCC)
	}

	if HasDistAssets() {
		if asset := cov2Asset(t, sub, "assets"); asset != "" {
			arec := consoleDo(t, h, http.MethodGet, "/"+asset)
			if arec.Code != http.StatusOK {
				t.Fatalf("GET /%s = %d, want 200", asset, arec.Code)
			}
			if cc := arec.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
				t.Fatalf("hashed asset Cache-Control = %q, want immutable one-year", cc)
			}
		}
		// SPA fallback: a client-side route serves the document, a missing hashed
		// asset never does (so a stale index.html cannot mask a 404 as HTML).
		fallback := consoleDo(t, h, http.MethodGet, "/apps/notes")
		requireIndexOrNotFound(t, fallback, index, http.MethodGet, "/apps/notes")
		gone := consoleDo(t, h, http.MethodGet, "/assets/does-not-exist-DEADBEEF.js")
		if gone.Code != http.StatusNotFound {
			t.Fatalf("missing hashed asset = %d, want 404 (never the SPA document)", gone.Code)
		}
	}
	if got := consoleDo(t, h, http.MethodPost, "/"); got.Code != http.StatusNotFound {
		t.Fatalf("POST / = %d, want 404", got.Code)
	}
}

func TestCoverageServeBuiltInHTML(t *testing.T) {
	body := "<!doctype html><p>cov2</p>"
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		rec := httptest.NewRecorder()
		serveBuiltInHTML(rec, httptest.NewRequest(method, "/", nil), body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", method, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("%s Content-Type = %q", method, ct)
		}
		// Placeholder documents must never be cached: they are replaced by the
		// real bundle as soon as `make web` has run.
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s Cache-Control = %q, want no-store", method, cc)
		}
		if got := rec.Body.String(); method == http.MethodGet && got != body {
			t.Fatalf("GET body = %q, want %q", got, body)
		} else if method == http.MethodHead && got != "" {
			t.Fatalf("HEAD body = %q, want empty", got)
		}
	}
}

// cov2File is an fs.File whose Opened handle is deliberately NOT an io.ReadSeeker,
// which forces serveEmbeddedFile down its fs.ReadFile fallback.
type cov2File struct {
	data    []byte
	readErr error
	statErr error
	name    string
	off     int
}

func (f *cov2File) Stat() (fs.FileInfo, error) {
	if f.statErr != nil {
		return nil, f.statErr
	}
	return cov2Info{name: f.name, size: int64(len(f.data))}, nil
}

func (f *cov2File) Read(p []byte) (int, error) {
	if f.readErr != nil {
		return 0, f.readErr
	}
	if f.off >= len(f.data) {
		return 0, io.EOF
	}
	n := copy(p, f.data[f.off:])
	f.off += n
	return n, nil
}

func (f *cov2File) Close() error { return nil }

type cov2Info struct {
	name string
	size int64
}

func (i cov2Info) Name() string       { return i.name }
func (i cov2Info) Size() int64        { return i.size }
func (i cov2Info) Mode() fs.FileMode  { return 0o444 }
func (i cov2Info) ModTime() time.Time { return time.Time{} }
func (i cov2Info) IsDir() bool        { return false }
func (i cov2Info) Sys() any           { return nil }

// cov2FS is a tiny fs.FS: files are served without seek support and failures can be
// injected per name.
type cov2FS struct {
	files   map[string]*cov2File
	openErr map[string]error
}

func (m cov2FS) Open(name string) (fs.File, error) {
	if err, ok := m.openErr[name]; ok {
		return nil, err
	}
	f, ok := m.files[name]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return f, nil
}

func TestCoverageServeEmbeddedFileFallbacks(t *testing.T) {
	const body = "<!doctype html><p>cov2 fallback body</p>"

	t.Run("open failure is a 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		serveEmbeddedFile(rec, httptest.NewRequest(http.MethodGet, "/x.html", nil),
			cov2FS{openErr: map[string]error{"x.html": errors.New("cov2: cannot open")}}, "x.html", "no-cache")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("unreadable file is a 404", func(t *testing.T) {
		rec := httptest.NewRecorder()
		serveEmbeddedFile(rec, httptest.NewRequest(http.MethodGet, "/x.html", nil),
			cov2FS{files: map[string]*cov2File{"x.html": {readErr: errors.New("cov2: read boom")}}}, "x.html", "no-cache")
		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want 404", rec.Code)
		}
	})

	t.Run("non-seekable file is served from its full bytes", func(t *testing.T) {
		rec := httptest.NewRecorder()
		serveEmbeddedFile(rec, httptest.NewRequest(http.MethodGet, "/app.html", nil),
			cov2FS{files: map[string]*cov2File{"app.html": {data: []byte(body), name: "app.html"}}}, "app.html", "no-cache")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		if rec.Body.String() != body {
			t.Fatalf("body = %q, want the embedded bytes", rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "text/html; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want the mapped type for .html", ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
			t.Fatalf("Cache-Control = %q, want no-cache", cc)
		}
	})

	t.Run("broken Stat does not stop the response", func(t *testing.T) {
		rec := httptest.NewRecorder()
		serveEmbeddedFile(rec, httptest.NewRequest(http.MethodGet, "/worker.js", nil),
			cov2FS{files: map[string]*cov2File{"worker.js": {data: []byte("importScripts('x')"), name: "worker.js", statErr: errors.New("cov2: stat failed")}}},
			"worker.js", "public, max-age=31536000, immutable")
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", rec.Code)
		}
		// The extension mapping still applies when Stat fails; only Last-Modified
		// is lost, so a broken stat must never turn into a 404 for a real file.
		if got := rec.Header().Get("Content-Type"); got != "text/javascript; charset=utf-8" {
			t.Fatalf("Content-Type = %q, want the mapped type for .js", got)
		}
		if got := rec.Header().Get("Last-Modified"); got != "" {
			t.Fatalf("Last-Modified = %q, want none for a file with no stat", got)
		}
		if !bytes.Equal(rec.Body.Bytes(), []byte("importScripts('x')")) {
			t.Fatalf("body = %q", rec.Body.Bytes())
		}
	})
}

// TestCoverageContentTypeForWiredTypes pins the media types the preview origin must
// report for QuickJS WASM, modules and workers (W-02: those loads are what the strict
// CSP allows through, and a wrong type makes Chromium refuse them).
func TestCoverageContentTypeForWiredTypes(t *testing.T) {
	for name, want := range map[string]string{
		"index.html":    "text/html; charset=utf-8",
		"INDEX.HTML":    "text/html; charset=utf-8",
		"worker.js":     "text/javascript; charset=utf-8",
		"module.mjs":    "text/javascript; charset=utf-8",
		"app.css":       "text/css; charset=utf-8",
		"manifest.json": "application/json; charset=utf-8",
		"bundle.js.map": "application/json; charset=utf-8",
		"quickjs.wasm":  "application/wasm",
		"logo.svg":      "image/svg+xml",
		"icon.png":      "image/png",
		"favicon.ico":   "image/x-icon",
	} {
		if got := contentTypeFor(name); got != want {
			t.Fatalf("contentTypeFor(%q) = %q, want %q", name, got, want)
		}
	}
	if got := contentTypeFor("notes.unknownextensiontype"); got != "" {
		t.Fatalf("contentTypeFor(unknown) = %q, want empty so the caller can sniff", got)
	}
}
