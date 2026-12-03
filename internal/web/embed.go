// Package web embeds the compiled admin console (dist/) and sandboxed preview host (preview/)
// static assets and provides HTTP handlers for both origins (S-01, W-02, SEC-04).
package web

import (
	"bytes"
	"embed"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

//go:embed all:dist
var distFS embed.FS

//go:embed all:preview
var previewFS embed.FS

const placeholderConsoleHTML = `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Smush</title></head>
<body>
<div id="root"></div>
<main><p>Console assets not built — run <code>make web</code></p></main>
</body>
</html>
`

const placeholderPreviewHTML = `<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Smush Preview</title></head>
<body>
<div id="smush-preview-root"></div>
<p>Preview assets not built — run <code>make web</code></p>
</body>
</html>
`

// DistFS returns the embedded admin console filesystem (dist/).
func DistFS() fs.FS {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return distFS
	}
	return sub
}

// PreviewFS returns the embedded preview origin filesystem (preview/).
func PreviewFS() fs.FS {
	sub, err := fs.Sub(previewFS, "preview")
	if err != nil {
		return previewFS
	}
	return sub
}

// HasDistAssets reports whether built console assets (dist/index.html) are embedded.
func HasDistAssets() bool {
	return hasIndex(DistFS())
}

// HasPreviewAssets reports whether built preview assets (preview/index.html) are embedded.
func HasPreviewAssets() bool {
	return hasIndex(PreviewFS())
}

func hasIndex(fsys fs.FS) bool {
	info, err := fs.Stat(fsys, "index.html")
	return err == nil && !info.IsDir()
}

// ConsoleHandler serves the embedded admin console SPA (dist/), falling back to index.html for
// unknown non-API GETs and serving a minimal placeholder when dist/ is empty.
func ConsoleHandler() http.Handler {
	sub := DistFS()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		if !hasIndex(sub) {
			serveBuiltInHTML(w, r, placeholderConsoleHTML)
			return
		}
		rel, ok := cleanRelPath(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if rel == "" || rel == "index.html" {
			serveEmbeddedFile(w, r, sub, "index.html", "no-cache")
			return
		}
		if info, err := fs.Stat(sub, rel); err == nil && !info.IsDir() {
			cacheControl := "public, max-age=3600"
			if strings.HasPrefix(rel, "assets/") {
				cacheControl = "public, max-age=31536000, immutable"
			}
			serveEmbeddedFile(w, r, sub, rel, cacheControl)
			return
		}
		// Never return HTML for missing hashed asset requests.
		if strings.HasPrefix(rel, "assets/") {
			http.NotFound(w, r)
			return
		}
		serveEmbeddedFile(w, r, sub, "index.html", "no-cache")
	})
}

// PreviewHandler serves only the embedded static preview host files (preview/) with strict CSP,
// public static CORS (Access-Control-Allow-Origin: * for opaque-origin iframe .wasm/.js/worker loads),
// frame-ancestors restricted to adminOrigin, and no cookies or API surface.
func PreviewHandler(adminOrigin string) http.Handler {
	sub := PreviewFS()
	csp := previewCSP(adminOrigin)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Access-Control-Allow-Origin", "*")
		if r.TLS != nil {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.NotFound(w, r)
			return
		}
		rel, ok := cleanRelPath(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		if rel == "" {
			rel = "index.html"
		}
		if !hasIndex(sub) {
			if rel == "index.html" {
				serveBuiltInHTML(w, r, placeholderPreviewHTML)
				return
			}
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(sub, rel)
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		cacheControl := "no-cache"
		if strings.HasPrefix(rel, "assets/") {
			cacheControl = "public, max-age=31536000, immutable"
		}
		serveEmbeddedFile(w, r, sub, rel, cacheControl)
	})
}

func sanitizeOrigin(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, ";,\r\n\t ") {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// previewCSP returns the strict Content-Security-Policy for the isolated preview origin.
// Verified in Chromium inside <iframe sandbox="allow-scripts"> (opaque "null" origin):
//   - script-src 'self' 'wasm-unsafe-eval': allows preview module scripts and QuickJS-NG WASM instantiation.
//   - worker-src 'self' blob:: allows instantiating the classic QuickJS Worker via a Blob URL in opaque sandboxes.
//   - connect-src 'self': required in Chromium for fetch() of same-preview-origin .wasm and worker script text
//     (connect-src 'none' blocks fetch(new URL(..., location.href)) inside the preview frame).
//   - frame-ancestors <adminOrigin>: restricts embedding to the configured admin origin ('none' if empty/invalid).
func previewCSP(adminOrigin string) string {
	frameAncestors := "'none'"
	if origin := sanitizeOrigin(adminOrigin); origin != "" {
		frameAncestors = origin
	}
	return "default-src 'none'; " +
		"script-src 'self' 'wasm-unsafe-eval'; " +
		"worker-src 'self' blob:; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: blob:; " +
		"connect-src 'self'; " +
		"base-uri 'none'; " +
		"form-action 'none'; " +
		"frame-ancestors " + frameAncestors
}

func cleanRelPath(urlPath string) (string, bool) {
	cleaned := path.Clean("/" + urlPath)
	rel := strings.TrimPrefix(cleaned, "/")
	if rel == ".keep" || strings.HasSuffix(rel, "/.keep") {
		return "", false
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." || strings.HasPrefix(seg, ".") && seg != "" {
			return "", false
		}
	}
	return rel, true
}

func serveBuiltInHTML(w http.ResponseWriter, r *http.Request, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, body)
	}
}

func serveEmbeddedFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name, cacheControl string) {
	f, err := fsys.Open(name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	rs, ok := f.(io.ReadSeeker)
	if !ok {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		rs = bytes.NewReader(data)
	}
	var modTime time.Time
	if info, err := f.Stat(); err == nil && !errors.Is(err, fs.ErrInvalid) {
		modTime = info.ModTime()
	}
	if ct := contentTypeFor(name); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", cacheControl)
	http.ServeContent(w, r, name, modTime, rs)
}

func contentTypeFor(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".html":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json", ".map":
		return "application/json; charset=utf-8"
	case ".wasm":
		return "application/wasm"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	default:
		return mime.TypeByExtension(path.Ext(name))
	}
}
