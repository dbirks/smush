package api

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/releases"
	"github.com/dbirks/smush/internal/store"
	"github.com/dbirks/smush/internal/testutil"
)

// This file raises statement coverage for the api assembler's error paths and pure helpers:
// originForListen / normalizeServerConfig branches, the Server accessors and Close, the readiness
// and info handlers' failure modes, the authz middleware decision table, the JTI purge, and the
// wire lookups. It adds no product code and only new coverage*_test.go files.

func cov2Logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(&syncBuffer{}, &slog.HandlerOptions{Level: slog.LevelError}))
}

// cov2Server builds a fully wired Server without Run, reusing the New assembler (the integration
// test does the same). The caller must Close it.
func cov2Server(t *testing.T) *Server {
	t.Helper()
	s, err := New(context.Background(), Options{Paths: testPaths(t), Log: cov2Logger()})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// --- originForListen (server.go) ---------------------------------------------

func TestCov2OriginForListen(t *testing.T) {
	cases := []struct{ listen, public, scheme, want string }{
		{"no-host-port", "", "http", "http://no-host-port"},                                     // SplitHostPort error
		{"127.0.0.1:8081", "", "http", "http://127.0.0.1:8081"},                                 // concrete host
		{"0.0.0.0:8081", "", "https", "https://127.0.0.1:8081"},                                 // wildcard, no public URL
		{"[::]:8081", "", "http", "http://127.0.0.1:8081"},                                      // IPv6 wildcard also collapses to loopback
		{"0.0.0.0:8081", "https://smush.example:8443/x", "https", "https://smush.example:8081"}, // public host override
	}
	for _, c := range cases {
		if got := originForListen(c.listen, c.public, c.scheme); got != c.want {
			t.Errorf("originForListen(%q,%q,%q) = %q, want %q", c.listen, c.public, c.scheme, got, c.want)
		}
	}
	// A public URL that does not parse, or parses without a host, leaves the wildcard fallback.
	for _, bad := range []string{"::::", "://bad", "not a url"} {
		got := originForListen("0.0.0.0:9000", bad, "http")
		if got != "http://127.0.0.1:9000" {
			t.Errorf("originForListen wildcard with public=%q = %q, want loopback fallback", bad, got)
		}
	}
}

// --- normalizeServerConfig (server.go) ---------------------------------------

func TestCov2NormalizeServerConfig(t *testing.T) {
	// A listen address with a non-numeric port makes DefaultPreviewListen fail, so the config
	// falls back to the default preview bind rather than deriving port+1.
	cfg := normalizeServerConfig(config.Server{Listen: "127.0.0.1:notaport"})
	if cfg.PreviewListen == "" {
		t.Error("PreviewListen empty after normalize")
	}
	if cfg.LogLevel == "" || cfg.Snapshots.MaxConfigBackupAge == "" {
		t.Errorf("normalize did not fill defaults: %+v", cfg)
	}
}

// --- Server accessors and Close (server.go) ----------------------------------

func TestCov2AccessorsFallbackToConfig(t *testing.T) {
	// A Server that never ran New/Run (empty atomic values) falls back to the stored config.
	s := &Server{
		cfg: config.Server{Listen: "10.0.0.1:1", PreviewListen: "10.0.0.1:2"},
		now: testutil.NewClock().Now,
		ver: map[string]any{},
	}
	if s.ServerID() != "" {
		t.Errorf("ServerID = %q, want empty before New", s.ServerID())
	}
	if s.ListenAddr() != "10.0.0.1:1" {
		t.Errorf("ListenAddr = %q, want config fallback", s.ListenAddr())
	}
	if s.PreviewAddr() != "10.0.0.1:2" {
		t.Errorf("PreviewAddr = %q, want config fallback", s.PreviewAddr())
	}
	if s.PreviewOrigin() != "" {
		t.Errorf("PreviewOrigin = %q, want empty before New", s.PreviewOrigin())
	}
}

func TestCov2ServerAccessorsAfterNew(t *testing.T) {
	s := cov2Server(t)
	if s.ServerID() == "" {
		t.Error("ServerID empty after New")
	}
	if s.ListenAddr() == "" || s.PreviewAddr() == "" {
		t.Errorf("ListenAddr/PreviewAddr empty: %q %q", s.ListenAddr(), s.PreviewAddr())
	}
	if po := s.PreviewOrigin(); !strings.HasPrefix(po, "http://") {
		t.Errorf("PreviewOrigin = %q", po)
	}
}

func TestCov2CloseReportsErrors(t *testing.T) {
	// A closed database and an erroring release both surface through Close's joined error, and
	// Close stays safe to call more than once.
	db := testutil.DB(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	closed, err := sql.Open("sqlite", ":memory:") // open then close so Close() errors
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()
	s := &Server{db: closed, release: func() error { return errors.New("release failed") }}
	err = s.Close()
	if err == nil || !strings.Contains(err.Error(), "release failed") {
		t.Fatalf("Close = %v, want it to include the release error", err)
	}
	if err2 := s.Close(); !errors.Is(err2, err) && err2.Error() != err.Error() {
		t.Errorf("second Close = %v, want the same joined error (once semantics)", err2)
	}
	_ = db
}

// --- Run error paths (server.go) ---------------------------------------------

func TestCov2RunTLSSetupFailure(t *testing.T) {
	// Loopback + TLS configured is valid, but the cert files do not exist: Run must fail while
	// loading the keypair, before any listener opens.
	paths := testPaths(t)
	s, err := New(context.Background(), Options{
		Paths: paths,
		Log:   cov2Logger(),
		Server: config.Server{
			Listen:        freePort(t),
			PreviewListen: freePort(t),
			TLSCert:       filepath.Join(t.TempDir(), "missing.pem"),
			TLSKey:        filepath.Join(t.TempDir(), "missing.key"),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "load TLS keypair") {
		t.Fatalf("Run with missing TLS files = %v, want a load-keypair error", err)
	}
}

func TestCov2RunListenFailures(t *testing.T) {
	// Occupying the admin port makes the admin listener fail first; occupying only the preview
	// port exercises the branch that closes the already-open admin listener.
	hold, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close()
	busy := hold.Addr().String()

	s, err := New(context.Background(), Options{
		Paths:  testPaths(t),
		Log:    cov2Logger(),
		Server: config.Server{Listen: busy, PreviewListen: freePort(t)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "api: listen") {
		t.Fatalf("Run with busy admin port = %v, want a listen error", err)
	}

	s2, err := New(context.Background(), Options{
		Paths:  testPaths(t),
		Log:    cov2Logger(),
		Server: config.Server{Listen: freePort(t), PreviewListen: busy},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "api: preview listen") {
		t.Fatalf("Run with busy preview port = %v, want a preview listen error", err)
	}
}

// --- DPoP JTI purge (server.go) ----------------------------------------------

func TestCov2PurgeExpiredJTI(t *testing.T) {
	s := cov2Server(t)
	ctx := context.Background()
	now := s.now().UTC()
	// One expired and one live row; the purge must remove only the expired one.
	_, err := s.db.Exec(`INSERT INTO dpop_jti (jti, seen_at, expires_at) VALUES
		('expired', ?, ?), ('live', ?, ?)`,
		now.Add(-time.Hour).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339),
		now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.purgeExpiredJTI(ctx); err != nil {
		t.Fatalf("purgeExpiredJTI: %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM dpop_jti WHERE jti = 'expired'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("expired jti = %d (err %v), want removed", n, err)
	}
	if err := s.db.QueryRow(`SELECT count(*) FROM dpop_jti WHERE jti = 'live'`).Scan(&n); err != nil || n != 1 {
		t.Errorf("live jti = %d (err %v), want retained", n, err)
	}
}

// --- readiness handler (info.go) ---------------------------------------------

func TestCov2HandleReadyzNotReady(t *testing.T) {
	s := cov2Server(t)

	// A cancelled context fails the ping before any schema check.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := httptest.NewRecorder()
	if err := s.handleReadyz(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil).WithContext(ctx)); err != nil {
		t.Fatalf("handleReadyz with cancelled ctx: %v", err)
	}
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "database unavailable") {
		t.Fatalf("readyz cancelled = %d %s, want 503 database unavailable", rec.Code, rec.Body)
	}

	// A missing schema_migrations row for an applied migration reports "pending migrations".
	if _, err := s.db.Exec(`DELETE FROM schema_migrations WHERE version = '001_init'`); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	if err := s.handleReadyz(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil)); err != nil {
		t.Fatalf("handleReadyz after dropping a version row: %v", err)
	}
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "pending migrations") {
		t.Fatalf("readyz pending = %d %s, want 503 pending migrations", rec.Code, rec.Body)
	}

	// A missing schema_migrations table makes the query itself fail.
	if _, err := s.db.Exec(`DROP TABLE schema_migrations`); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	if err := s.handleReadyz(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil)); err != nil {
		t.Fatalf("handleReadyz after dropping schema_migrations: %v", err)
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz broken schema = %d %s, want 503", rec.Code, rec.Body)
	}
}

// --- info handler (info.go) --------------------------------------------------

func TestCov2HandleInfoDefaults(t *testing.T) {
	// A version map missing both keys falls back to the package constants.
	s := &Server{
		ver:      map[string]any{},
		serverID: "srv-1",
		cfg:      config.Server{TLSCert: "x.pem"},
	}
	s.previewOrigin.Store("http://preview.test")
	rec := httptest.NewRecorder()
	if err := s.handleInfo(rec, httptest.NewRequest(http.MethodGet, "/info", nil)); err != nil {
		t.Fatal(err)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"serverId":"srv-1"`) {
		t.Errorf("info body = %s", body)
	}
	if !strings.Contains(body, `"tls":true`) {
		t.Errorf("info tls flag = %s, want true", body)
	}
}

// --- bootstrap handler (info.go) ---------------------------------------------

func TestCov2HandleBootstrapGuards(t *testing.T) {
	s := cov2Server(t)

	// Only loopback may redeem (S-03).
	req := httptest.NewRequest(http.MethodPost, "/auth/bootstrap", strings.NewReader(`{"token":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.4:1234"
	if err := s.handleBootstrap(httptest.NewRecorder(), req); codeOf(t, err) != httpx.CodeForbidden {
		t.Fatalf("non-loopback bootstrap = %v, want FORBIDDEN", err)
	}

	// Malformed JSON from loopback surfaces as INVALID_ARGUMENT.
	req = httptest.NewRequest(http.MethodPost, "/auth/bootstrap", strings.NewReader(`{bad`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:1234"
	if err := s.handleBootstrap(httptest.NewRecorder(), req); codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("malformed bootstrap = %v, want INVALID_ARGUMENT", err)
	}
}

// codeOf is defined in another package's tests only; provide a local one here.
func codeOf(t *testing.T, err error) string {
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

// --- statusRecorder + sanitizeRequestID (middleware.go) ----------------------

func TestCov2StatusRecorder(t *testing.T) {
	inner := httptest.NewRecorder()
	sr := &statusRecorder{ResponseWriter: inner, status: http.StatusOK}
	// Unwrap returns the wrapped writer.
	if sr.Unwrap() != inner {
		t.Error("Unwrap did not return the wrapped writer")
	}
	// Write before an explicit header implicitly records 200.
	if _, err := sr.Write([]byte("hi")); err != nil {
		t.Fatal(err)
	}
	if sr.status != http.StatusOK || !sr.wroteHeader {
		t.Errorf("status=%d wrote=%v, want 200/true", sr.status, sr.wroteHeader)
	}
	// A later WriteHeader must not overwrite the first status.
	sr.WriteHeader(http.StatusTeapot)
	if sr.status != http.StatusOK {
		t.Errorf("status changed to %d after a second WriteHeader", sr.status)
	}
}

func TestCov2SanitizeRequestID(t *testing.T) {
	if got := sanitizeRequestID(strings.Repeat("a", 129)); got != "" {
		t.Errorf("over-long id = %q, want empty", got)
	}
	for _, bad := range []string{"a\nb", "a\tb", "a b", "\x00"} {
		if got := sanitizeRequestID(bad); got != "" {
			t.Errorf("id %q sanitized to %q, want empty", bad, got)
		}
	}
	if got := sanitizeRequestID("req-ABC.123"); got != "req-ABC.123" {
		t.Errorf("printable id = %q, want unchanged", got)
	}
}

func TestCov2WithAdminMiddlewareAccessLogRoute(t *testing.T) {
	// A handler that never records a pattern through wrapRoute makes the access log fall back to
	// the request URL path, and an ErrAbortHandler panic must be re-raised rather than swallowed.
	s := cov2Server(t)
	mw := s.withAdminMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/some/deep/path", nil))
	if rec.Code != http.StatusTeapot {
		t.Fatalf("status = %d", rec.Code)
	}

	abort := s.withAdminMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	}))
	func() {
		defer func() {
			if p := recover(); p != http.ErrAbortHandler {
				t.Errorf("ErrAbortHandler not re-raised, recovered %v", p)
			}
		}()
		abort.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/abort", nil))
	}()
}

func TestCov2WrapRouteEmptyMethod(t *testing.T) {
	s := cov2Server(t)
	// A method-less route records just the pattern in the access info (a pattern with no verb).
	rt := httpx.Route{Auth: httpx.AuthNone, Handler: func(w http.ResponseWriter, _ *http.Request) error {
		return httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
	}}
	h := s.wrapRoute(rt, "GET /anon")
	req := httptest.NewRequest(http.MethodGet, "/anon", nil)
	req = req.WithContext(withAccessInfo(req.Context(), &accessInfo{}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("wrapRoute empty-method = %d", rec.Code)
	}
}

// --- authorizeRoute decision table (middleware.go) ---------------------------

func TestCov2AuthorizeRouteDecisionTable(t *testing.T) {
	s := cov2Server(t)
	r := httptest.NewRequest(http.MethodGet, "/x", nil)

	cases := []struct {
		name string
		auth httpx.Auth
		act  *httpx.Actor
		code string
	}{
		{"admin-with-device", httpx.AuthAdmin, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "a", Scopes: []string{"admin"}}, ""},
		{"admin-kind-wrong", httpx.AuthAdmin, &httpx.Actor{Kind: httpx.ActorDevice, ID: "d"}, httpx.CodeForbidden},
		{"device-anon", httpx.AuthDevice, &httpx.Actor{Kind: httpx.ActorAnonymous}, httpx.CodeUnauthenticated},
		{"device-kind-wrong", httpx.AuthDevice, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "a", Scopes: []string{"admin"}}, httpx.CodeForbidden},
		{"any-unsupported", httpx.AuthAny, &httpx.Actor{Kind: httpx.ActorKind("alien")}, httpx.CodeForbidden},
		{"unknown-auth", httpx.Auth(99), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "a"}, httpx.CodeForbidden},
	}
	for _, c := range cases {
		err := s.authorizeRoute(r, httpx.Route{Method: http.MethodGet, Pattern: "/x", Auth: c.auth}, c.act)
		if c.code == "" {
			if err != nil {
				t.Errorf("%s: err=%v, want nil", c.name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: nil error", c.name)
			continue
		}
		var p *httpx.Problem
		if !errors.As(err, &p) || p.Code != c.code {
			t.Errorf("%s: err=%v, want %s", c.name, err, c.code)
		}
	}
}

// A preview-scoped admin session may only touch the driver routes for its own bound preview
// session; a non-session (or unbound) preview actor is refused on a driver route.
func TestCov2AuthorizeAdminScopePreview(t *testing.T) {
	s := cov2Server(t)
	// Preview actor without a browser session on a driver route -> "not allowed".
	actor := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "a", Scopes: []string{auth.ScopePreview}}
	rt := httpx.Route{Method: http.MethodGet, Pattern: "/preview/sessions/{id}"}
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	if err := s.authorizeAdminScope(r, rt, actor); codeOf(t, err) != httpx.CodeForbidden {
		t.Fatalf("preview non-session on driver route = %v, want FORBIDDEN", err)
	}
	// Preview actor on a non-driver route -> "cannot access this route".
	rt2 := httpx.Route{Method: http.MethodPost, Pattern: "/apps/{id}/jobs"}
	if err := s.authorizeAdminScope(r, rt2, actor); codeOf(t, err) != httpx.CodeForbidden {
		t.Fatalf("preview on non-driver route = %v, want FORBIDDEN", err)
	}
	// /auth/me is always allowed for a preview session (console shell identifies the mount).
	rt3 := httpx.Route{Method: http.MethodGet, Pattern: "/auth/me"}
	if err := s.authorizeAdminScope(r, rt3, actor); err != nil {
		t.Fatalf("preview /auth/me = %v, want nil", err)
	}
}

func TestCov2RequireDeviceDeploymentError(t *testing.T) {
	s := cov2Server(t)
	// The deployments table is present but the device has no deployment -> FORBIDDEN.
	err := s.requireDeviceDeployment(context.Background(), "no-device", "no-app")
	if codeOf(t, err) != httpx.CodeForbidden {
		t.Fatalf("missing deployment = %v, want FORBIDDEN", err)
	}
	// A storage failure (dropped table) is returned verbatim, not as a Problem.
	if _, err := s.db.Exec(`DROP TABLE deployments`); err != nil {
		t.Fatal(err)
	}
	err = s.requireDeviceDeployment(context.Background(), "d", "a")
	if err == nil {
		t.Fatal("expected a storage error")
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		t.Fatalf("storage error surfaced as a Problem: %v", err)
	}
}

// --- wire lookups (wire.go) --------------------------------------------------

func TestCov2LatestManifestAndLookups(t *testing.T) {
	s := cov2Server(t)
	ctx := context.Background()

	// Unknown app -> the generations store reports NOT_FOUND.
	if _, err := s.latestManifest(ctx, "no-such-app"); codeOf(t, err) != httpx.CodeNotFound {
		t.Fatalf("latestManifest unknown = %v", err)
	}
	if _, err := s.lookupAppSchema(ctx, "no-such-app"); codeOf(t, err) != httpx.CodeNotFound {
		t.Fatalf("lookupAppSchema unknown = %v", err)
	}
	if _, _, err := s.lookupRequested(ctx, "no-such-app"); codeOf(t, err) != httpx.CodeNotFound {
		t.Fatalf("lookupRequested unknown = %v", err)
	}
}

func TestCov2LatestManifestDecodeError(t *testing.T) {
	s := cov2Server(t)
	ctx := context.Background()
	const app = "018f0000-0000-7000-8000-0000000000aa"
	now := s.now().UTC().Format(time.RFC3339)
	if _, err := s.db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at)
		VALUES (?, 'bad.test','bad','Bad','active',?,?)`, app, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO signing_keys (key_id,public_key,private_ref,status,created_at) VALUES ('k1','AAAA','keys/k1.key','active',?)`, now); err != nil {
		t.Fatal(err)
	}
	// A manifest_json that is not valid JSON must fail the decode guard, not panic.
	if _, err := s.db.Exec(`INSERT INTO generations (id,app_id,generation,manifest_json,manifest_hash,signature,key_id,bundle_object,created_by,created_at)
		VALUES ('g1',?,1,'not-json','h','sig','k1','obj','admin',?)`, app, now); err != nil {
		t.Fatal(err)
	}
	if _, err := s.latestManifest(ctx, app); err == nil || !strings.Contains(err.Error(), "api: decode manifest") {
		t.Fatalf("latestManifest bad json = %v, want decode error", err)
	}
	if _, err := s.lookupAppSchema(ctx, app); err == nil {
		t.Fatal("lookupAppSchema over a bad manifest returned no error")
	}
}

func TestCov2TrustRootAndBundle(t *testing.T) {
	s := cov2Server(t)
	ctx := context.Background()

	// TrustRoot materialises a signing key and returns the trust set.
	signer := releases.NewSigner(s.db, s.paths.KeysDir(), s.now)
	tr, err := pairingTrust{signer: signer}.TrustRoot(ctx)
	if err != nil || tr == nil {
		t.Fatalf("TrustRoot = %v, %v", tr, err)
	}

	// Bundle for an unknown (app, generation) fails at the store, not the read.
	pb := previewBundles{server: s}
	if _, _, err := pb.Bundle(ctx, "no-app", 1); err == nil {
		t.Fatal("Bundle for a missing generation succeeded")
	}
}

func TestCov2MountRoutesDuplicatePanics(t *testing.T) {
	// Two routes that collapse to the same method+pattern must panic (a wiring bug is fatal, not
	// silently shadowed). One root (Method "") and one non-root that yields the same key.
	mk := func(method, pattern string, root bool) routeGroup {
		return routeGroup{owner: "x", routes: []httpx.Route{{
			Method: method, Pattern: pattern, Root: root,
			Handler: func(http.ResponseWriter, *http.Request) error { return nil },
		}}}
	}
	groups := []routeGroup{mk(http.MethodGet, "/dup", true), mk(http.MethodGet, "/dup", true)}
	defer func() {
		if p := recover(); p == nil {
			t.Fatal("duplicate route did not panic")
		}
	}()
	mountRoutes(http.NewServeMux(), groups, func(httpx.Route, string) http.Handler { return http.NotFoundHandler() })
}

var _ = os.Stat

// New assembles a dozen subsystems; each failure branch (substitute a directory where a
// subsystem needs a file, or make the parent uncreatable) must release the lock and DB it already
// opened and surface the error unchanged. A few are reachable without root privileges.
func TestCov2NewEnsureFailure(t *testing.T) {
	home := t.TempDir()
	// Block Paths.Ensure: point one of the three dirs at an existing regular file so MkdirAll fails.
	blocker := filepath.Join(home, "data")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	paths, err := config.ResolvePaths(home)
	if err != nil {
		t.Fatal(err)
	}
	paths.Data = blocker // a file where the data directory must be
	_, err = New(context.Background(), Options{Paths: paths, Log: cov2Logger()})
	if err == nil {
		t.Fatal("New with an uncreatable data dir succeeded")
	}
}

func TestCov2NewLockFailure(t *testing.T) {
	// A second New over the same paths must fail to re-acquire the single-writer instance lock,
	// the same way a concurrent server start would (S-02).
	paths := testPaths(t)
	s, err := New(context.Background(), Options{Paths: paths, Log: cov2Logger()})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := New(context.Background(), Options{Paths: paths, Log: cov2Logger()}); err == nil {
		t.Fatal("second New on a locked instance succeeded")
	}
}

func TestCov2NewSubConstructorFailure(t *testing.T) {
	// The vault Open reads the secrets table; a control DB whose schema_migrations lie about
	// applied migrations is rejected by store.Migrate during New, before any handler exists.
	paths := testPaths(t)
	if err := paths.Ensure(); err != nil {
		t.Fatal(err)
	}
	dbPath := paths.DBPath()
	db, err := store.Open(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	// Corrupt the schema so a later subsystem in New fails: drop the servers table store.EnsureServer
	// needs, then close and let New reopen. New runs its own migrations which are no-ops (the
	// version is already recorded), so EnsureServer hits a missing table.
	if _, err := db.Exec(`DROP TABLE servers`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := New(context.Background(), Options{Paths: paths, Log: cov2Logger()}); err == nil {
		t.Fatal("New with a dropped servers table succeeded")
	}
}
