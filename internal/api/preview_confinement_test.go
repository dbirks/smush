package api

// Confinement tests for preview-session credentials: the browser cookie minted by
// POST /preview/driver/redeem from a one-shot driver token. It authenticates as an admin actor whose
// only scope is "preview", so authorizeAdminScope -> isPreviewRestricted must allow exactly the
// preview driver routes bound to that one preview session (plus the GET /auth/me console-shell
// exception) and deny everything else.
//
// The scans walk the server's own route table (Server.routeGroups), so a route added later is
// covered automatically: it defaults to "must be denied", and the permit-set test fails if a route
// is ever added to the preview allow-list without review.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/httpx"
)

// pcfDriverRoutes is the reviewed allow-list: routes a preview-session credential may reach, as
// "METHOD /pattern" exactly as httpx.Route records them.
var pcfDriverRoutes = []string{
	"GET /preview/sessions/{id}",
	"GET /preview/sessions/{id}/bundle",
	"GET /preview/sessions/{id}/driver-next",
	"GET /preview/sessions/{id}/next",
	"POST /preview/sessions/{id}/results",
}

// pcfAuthMeException is the single non-driver route authorizeAdminScope deliberately permits.
const pcfAuthMeException = "GET /auth/me"

const (
	pcfAppKey = "com.example.pcf"
	pcfMarker = "pcf-js-marker"
	pcfPass   = "fake-test-passphrase-123"
)

type pcfResp struct {
	status int
	body   []byte
	code   string // problem code of an httpx error envelope, "" when the body is not one
	header http.Header
}

func (r pcfResp) rateLimited() bool {
	return r.status == http.StatusTooManyRequests || r.code == httpx.CodeQuota
}

type pcfWire struct {
	t      *testing.T
	srv    *Server
	base   string
	devTok string // CLI token holding dev+deploy: the console-side credential
	appID  string

	sessionA string // preview session the driver cookie below is bound to
	sessionB string // a second, unrelated preview session
	cookie   string // value of the smush_session cookie minted for sessionA
	csrf     string // CSRF token of that cookie
}

// newPCFWire boots a server, publishes one app+generation, opens two preview sessions and completes
// the driver handshake for the first, yielding a live preview-session cookie.
func newPCFWire(t *testing.T) *pcfWire {
	t.Helper()
	ctx := context.Background()
	s, err := New(ctx, Options{Paths: testPaths(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })

	boot, _, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.auth.RedeemBootstrap(ctx, boot, "pcf"); err != nil {
		t.Fatal(err)
	}
	if err = s.auth.SetPassword(ctx, auth.AdminUsername, pcfPass); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err = s.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	devTok, err := s.auth.CreateToken(ctx, adminID, "pcf-dev", []string{"dev", "deploy"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	if err = os.WriteFile(filepath.Join(dir, "smush.toml"),
		[]byte("schema = 1\nid = \""+pcfAppKey+"\"\nname = \"PCF\"\nentry = \"main.js\"\nentry_kind = \"script\"\ntargets = [\"watchos\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "main.js"),
		[]byte("export default function hello() { return '"+pcfMarker+"'; }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	project, err := build.LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	bnd, err := build.Bundle(ctx, project, build.Options{Target: "watchos"})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	w := &pcfWire{t: t, srv: s, base: ts.URL, devTok: devTok}

	var app struct {
		ID string `json:"id"`
	}
	pcfDecode(t, w.dev(http.MethodPost, "/apps", map[string]any{"appId": pcfAppKey, "name": "PCF"}, 201), &app)
	if app.ID == "" {
		t.Fatal("missing app id")
	}
	w.appID = app.ID
	pcfUpload(t, ts.URL, devTok, app.ID, bnd.Bundle)

	w.sessionA = w.createPreviewSession()
	w.sessionB = w.createPreviewSession()

	redeem := w.redeemDriverToken(w.sessionA, nil)
	if redeem.status != 200 {
		t.Fatalf("driver redeem: %d: %s", redeem.status, redeem.body)
	}
	sc := redeem.header.Values("Set-Cookie")
	if len(sc) != 1 {
		t.Fatalf("redeem set %d cookies, want exactly 1: %v", len(sc), sc)
	}
	for _, part := range strings.Split(sc[0], ";") {
		if k, v, _ := strings.Cut(strings.TrimSpace(part), "="); strings.EqualFold(k, auth.SessionCookie) {
			w.cookie = v
		}
	}
	var out struct {
		CSRFToken string `json:"csrfToken"`
	}
	pcfDecode(t, redeem.body, &out)
	if w.cookie == "" || out.CSRFToken == "" {
		t.Fatalf("redeem returned no session cookie or csrf token: %q %s", sc[0], redeem.body)
	}
	w.csrf = out.CSRFToken

	// Guard: the driver credential really is preview-restricted, or this file asserts nothing.
	var me struct {
		Scopes  []string `json:"scopes"`
		Session bool     `json:"session"`
	}
	pcfDecode(t, w.preview(http.MethodGet, "/auth/me", nil, "", 200), &me)
	if len(me.Scopes) != 1 || me.Scopes[0] != auth.ScopePreview || !me.Session {
		t.Fatalf("driver credential is not preview-restricted: %+v", me)
	}
	return w
}

func (w *pcfWire) createPreviewSession() string {
	w.t.Helper()
	var sess struct {
		ID string `json:"id"`
	}
	pcfDecode(w.t, w.dev(http.MethodPost, "/preview/sessions",
		map[string]any{"appId": w.appID, "generation": 1, "profile": "watch"}, 201), &sess)
	if sess.ID == "" {
		w.t.Fatal("preview session create returned no id")
	}
	return sess.ID
}

// redeemDriverToken issues a one-shot driver token with the dev scope and redeems it from loopback
// with no Authorization header, returning the response that carries the new session cookie.
func (w *pcfWire) redeemDriverToken(sessionID string, extra map[string]string) pcfResp {
	w.t.Helper()
	var tok struct {
		Token string `json:"token"`
	}
	pcfDecode(w.t, w.dev(http.MethodPost, "/preview/sessions/"+sessionID+"/driver-token", nil, 201), &tok)
	if tok.Token == "" {
		w.t.Fatal("empty driver token")
	}
	return w.raw(http.MethodPost, "/api/v1/preview/driver/redeem",
		[]byte(`{"token":"`+tok.Token+`"}`), extra)
}

func pcfDecode(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode %T: %v: %s", v, err, raw)
	}
}

func pcfCode(t *testing.T, raw []byte) string {
	t.Helper()
	var env struct {
		Error *httpx.Problem `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Error == nil {
		t.Fatalf("response is not an error envelope: %s", raw)
	}
	return env.Error.Code
}

// dev sends a request with the console-side CLI token; path is relative to /api/v1.
func (w *pcfWire) dev(method, path string, body any, want int) []byte {
	w.t.Helper()
	return w.expect(w.raw(method, "/api/v1"+path, pcfBody(body), map[string]string{"Authorization": "Bearer " + w.devTok}), method, path, want)
}

// preview sends a request with the preview-session cookie; a non-empty csrf argument attaches the
// CSRF header (a cross-site page cannot produce it).
func (w *pcfWire) preview(method, path string, body any, csrf string, want int) []byte {
	w.t.Helper()
	h := map[string]string{"Cookie": auth.SessionCookie + "=" + w.cookie}
	if csrf != "" {
		h[auth.CSRFHeader] = w.csrf
	}
	return w.expect(w.raw(method, "/api/v1"+path, pcfBody(body), h), method, path, want)
}

func (w *pcfWire) expect(r pcfResp, method, path string, want int) []byte {
	w.t.Helper()
	if r.status != want {
		w.t.Fatalf("%s %s: status %d, want %d: %s", method, path, r.status, want, r.body)
	}
	return r.body
}

// raw issues one request against the admin origin; path already carries the mount prefix, so
// root-mounted routes can be probed too. No cookie jar is used anywhere in this file.
func (w *pcfWire) raw(method, path string, body []byte, headers map[string]string) pcfResp {
	w.t.Helper()
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, w.base+path, rdr)
	if err != nil {
		w.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		w.t.Fatal(err)
	}
	out := pcfResp{status: resp.StatusCode, body: data, header: resp.Header}
	var env struct {
		Error *httpx.Problem `json:"error"`
	}
	if json.Unmarshal(data, &env) == nil && env.Error != nil {
		out.code = env.Error.Code
	}
	return out
}

// pcfBody marshals a request body; nil stays "no body at all".
func pcfBody(v any) []byte {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// pcfProbeBody is the smallest harmless body for a method that takes one.
func pcfProbeBody(method string) []byte {
	if method == http.MethodGet || method == http.MethodHead {
		return nil
	}
	return []byte(`{}`)
}

// pcfParamRE matches every {wildcard} segment in an httpx pattern.
var pcfParamRE = regexp.MustCompile(`\{[^{}]+\}`)

// pcfURL fills each route placeholder with a valid value: app-scoped routes get the real app id and
// preview routes the id the cookie is bound to, so probes hit the strongest case rather than a
// trivially wrong one.
func pcfURL(pattern, appID, boundSession string) string {
	p := pattern
	switch {
	case p == "/apps/{id}" || strings.HasPrefix(p, "/apps/{id}/"):
		p = strings.Replace(p, "{id}", appID, 1)
	case strings.HasPrefix(p, "/preview/sessions/{id}"):
		p = strings.Replace(p, "{id}", boundSession, 1)
	}
	return pcfParamRE.ReplaceAllStringFunc(p, func(m string) string {
		if m == "{path...}" {
			return "pcf-probe"
		}
		return "pcf-missing"
	})
}

// pcfCollisionURL fills the FIRST placeholder with the preview session id the cookie is bound to
// (other placeholders get a filler): the one value for which the middleware's binding comparison
// could accidentally succeed.
func pcfCollisionURL(full, boundSession string) string {
	first := true
	return pcfParamRE.ReplaceAllStringFunc(full, func(m string) string {
		if first {
			first = false
			return boundSession
		}
		if m == "{path...}" {
			return "pcf-probe"
		}
		return "pcf-missing"
	})
}

// pcfRoute is one route-table entry, keyed and mounted the way mountRoutes does it.
type pcfRoute struct {
	owner string
	route httpx.Route
	key   string // "METHOD /pattern" as the route table records it
	full  string // mount path: "/api/v1" + pattern, unless the route is root-mounted
}

func pcfRoutes(s *Server) []pcfRoute {
	var out []pcfRoute
	seen := map[string]bool{}
	for _, g := range s.routeGroups() {
		for _, rt := range g.routes {
			key := rt.Pattern
			if rt.Method != "" {
				key = rt.Method + " " + rt.Pattern
			}
			if seen[key] {
				panic("api: duplicate route " + key + " in preview confinement enumeration")
			}
			seen[key] = true
			full := rt.Pattern
			if !rt.Root {
				full = "/api/v1" + rt.Pattern
			}
			out = append(out, pcfRoute{owner: g.owner, route: rt, key: key, full: full})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	if len(out) < 50 {
		panic(fmt.Sprintf("api: enumeration found %d routes; refusing a vacuous scan", len(out)))
	}
	return out
}

func pcfSorted(keys []string) string {
	cp := append([]string(nil), keys...)
	sort.Strings(cp)
	return strings.Join(cp, "|")
}

// TestPreviewSessionDriverRouteSetMatchesRouter pins the permit set against the live route table, so
// an added, renamed or newly-permitted driver route fails here precisely instead of silently
// widening the credential's reach.
func TestPreviewSessionDriverRouteSetMatchesRouter(t *testing.T) {
	w := newPCFWire(t)
	routes := pcfRoutes(w.srv)
	byKey := make(map[string]pcfRoute, len(routes))
	for _, r := range routes {
		byKey[r.key] = r
	}

	var permitted []string
	for _, r := range routes {
		if isPreviewDriverRoute(r.route) {
			permitted = append(permitted, r.key)
		}
	}
	if pcfSorted(permitted) != pcfSorted(pcfDriverRoutes) {
		t.Fatalf("preview driver permit set drifted:\n got %v\nwant %v\n(update pcfDriverRoutes only if widening is intended and reviewed)", permitted, pcfDriverRoutes)
	}
	for _, key := range append(append([]string(nil), pcfDriverRoutes...), pcfAuthMeException) {
		r, ok := byKey[key]
		if !ok {
			t.Fatalf("route %q is no longer in the route table; the preview allow-list needs review", key)
		}
		if r.route.Auth != httpx.AuthAdmin {
			t.Errorf("route %q auth = %d, want AuthAdmin", key, r.route.Auth)
		}
		if r.route.Root && key != pcfAuthMeException {
			t.Errorf("preview driver route %q must not be mounted at the server root", key)
		}
	}
}

// TestPreviewSessionConfinedToDriverRoutes probes every non-driver route in the table with the
// preview-session cookie: protected routes must answer 401/403, and public routes must be unaffected
// by the cookie. A second pass repeats the id-carrying probes with the bound session id in the {id}
// slot, so the refusal must come from the preview guard itself.
func TestPreviewSessionConfinedToDriverRoutes(t *testing.T) {
	w := newPCFWire(t)

	denied, public, limited, guarded := 0, 0, 0, 0
	for _, r := range pcfRoutes(w.srv) {
		if isPreviewDriverRoute(r.route) || r.key == pcfAuthMeException {
			continue // positively covered by TestPreviewSessionDriverRoutesUsable
		}
		method := r.route.Method
		if method == "" {
			method = http.MethodGet
		}
		body := pcfProbeBody(method)
		if r.key == "POST /preview/driver/redeem" {
			body = []byte(`{"token":"pcf-not-a-token"}`) // never redeem a live token here
		}
		hdrs := map[string]string{"Cookie": auth.SessionCookie + "=" + w.cookie}
		if method != http.MethodGet && method != http.MethodHead {
			// Attach a valid CSRF token so any denial is attributable to authorization, not CSRF.
			hdrs[auth.CSRFHeader] = w.csrf
		}
		resp := w.raw(method, pcfURL(r.full, w.appID, w.sessionA), body, hdrs)

		// Guard pass: the bound preview id must not unlock a route just because it lands in that
		// route's {id} slot, and the refusal must come from the preview guard itself rather than a
		// downstream handler check that could disappear with authorizeAdminScope.
		if r.route.Auth != httpx.AuthNone && r.full != pcfURL(r.full, w.appID, w.sessionA) {
			guarded++
			g := w.raw(method, pcfCollisionURL(r.full, w.sessionA), body, hdrs)
			want := "preview session"
			if r.route.Auth == httpx.AuthDevice {
				want = "device authentication required" // refused on actor kind before route scope
			}
			if g.status != http.StatusForbidden || !strings.Contains(string(g.body), want) {
				t.Errorf("route %s probed with the bound preview session id: status %d code %q body %.160s, want 403 refused by the %q check",
					r.key, g.status, g.code, g.body, want)
			}
		}

		switch r.route.Auth {
		case httpx.AuthNone:
			public++
			anon := w.raw(method, pcfURL(r.full, w.appID, w.sessionA), body, nil)
			if resp.status == anon.status && resp.code == anon.code {
				continue
			}
			if resp.rateLimited() || anon.rateLimited() {
				limited++ // unauthenticated probes share a per-IP limiter with the cookie'd one
				continue
			}
			t.Errorf("public route %s: the preview cookie changed the response (%d/%q) vs anonymous (%d/%q)",
				r.key, resp.status, resp.code, anon.status, anon.code)
		default:
			denied++
			if resp.status != http.StatusForbidden && resp.status != http.StatusUnauthorized {
				t.Errorf("route %s [%s] was reachable with a preview session: status %d code %q body %.180s",
					r.key, r.owner, resp.status, resp.code, resp.body)
				continue
			}
			if resp.code != httpx.CodeForbidden && resp.code != httpx.CodeUnauthenticated {
				t.Errorf("route %s [%s]: denial used problem code %q, want FORBIDDEN or UNAUTHENTICATED", r.key, r.owner, resp.code)
			}
			if strings.Contains(string(resp.body), "not found") {
				t.Errorf("route %s: denial leaked route existence: %s", r.key, resp.body)
			}
		}
	}
	if denied < 60 || public < 8 || guarded < 25 {
		t.Fatalf("route enumeration looks incomplete: denied=%d public=%d guarded=%d (refusing a vacuous scan)", denied, public, guarded)
	}
	t.Logf("preview session denied on %d protected routes, %d collision probes guarded by the preview check, %d public routes probed (%d skipped on limiter noise)",
		denied, guarded, public, limited)
}

// TestPreviewSessionDriverRoutesUsable proves the cookie is not merely denied everywhere: it drives
// the full relay handshake on its own bound session.
func TestPreviewSessionDriverRoutesUsable(t *testing.T) {
	w := newPCFWire(t)

	var sess struct {
		ID      string `json:"id"`
		AppID   string `json:"appId"`
		Profile string `json:"profile"`
	}
	pcfDecode(t, w.preview(http.MethodGet, "/preview/sessions/"+w.sessionA, nil, "", 200), &sess)
	if sess.ID != w.sessionA || sess.AppID != w.appID || sess.Profile != "watch" {
		t.Fatalf("driver read the wrong session: %+v", sess)
	}

	var bundle struct {
		Bundle   string          `json:"bundle"`
		Manifest json.RawMessage `json:"manifest"`
	}
	pcfDecode(t, w.preview(http.MethodGet, "/preview/sessions/"+w.sessionA+"/bundle", nil, "", 200), &bundle)
	if !strings.Contains(bundle.Bundle, pcfMarker) || !json.Valid(bundle.Manifest) {
		t.Fatalf("bundle for the bound session is wrong: %.120s / %s", bundle.Bundle, bundle.Manifest)
	}

	for _, p := range []string{"next", "driver-next"} {
		if got := w.preview(http.MethodGet, "/preview/sessions/"+w.sessionA+"/"+p+"?wait=0", nil, "", http.StatusNoContent); len(got) != 0 {
			t.Fatalf("empty /%s returned a body: %s", p, got)
		}
	}

	// The console relays a screenshot command; the driver polls it and posts the result back.
	done := make(chan error, 1)
	go func() {
		raw := w.dev(http.MethodPost, "/preview/sessions/"+w.sessionA+"/commands", map[string]any{
			"command": "screenshot",
			"args":    map[string]any{"timeoutMs": float64(20000)},
		}, 200)
		var out struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			done <- err
		} else if out.Status != "done" {
			done <- fmt.Errorf("relay finished with status %q, want done: %s", out.Status, raw)
		} else {
			done <- nil
		}
	}()

	var cmd struct {
		ID      string `json:"id"`
		Command string `json:"command"`
	}
	pcfDecode(t, w.preview(http.MethodGet, "/preview/sessions/"+w.sessionA+"/driver-next?wait=10", nil, "", 200), &cmd)
	if cmd.ID == "" || cmd.Command != "screenshot" {
		t.Fatalf("driver-next returned %+v, want a screenshot command", cmd)
	}

	// A bogus command id must reach the handler (NOT_FOUND): the route is live for the bound
	// session rather than answered by the middleware.
	if code := pcfCode(t, w.preview(http.MethodPost, "/preview/sessions/"+w.sessionA+"/results",
		map[string]any{"commandId": "pcf-nope", "ok": true, "result": json.RawMessage(`{"x":1}`)}, w.csrf, http.StatusNotFound)); code != httpx.CodeNotFound {
		t.Fatalf("/results unknown command code = %q, want NOT_FOUND", code)
	}
	w.preview(http.MethodPost, "/preview/sessions/"+w.sessionA+"/results",
		map[string]any{"commandId": cmd.ID, "ok": true, "result": json.RawMessage(`{"png":"pcf"}`)}, w.csrf, 200)

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("screenshot relay: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("screenshot relay never settled after the driver posted its result")
	}
}

// pcfRefused probes one path with the driver cookie + CSRF token and requires a status in want,
// returning the response for further assertions.
func pcfRefused(w *pcfWire, method, path string, want ...int) pcfResp {
	w.t.Helper()
	r := w.raw(method, path, pcfProbeBody(method), map[string]string{
		"Cookie":        auth.SessionCookie + "=" + w.cookie,
		auth.CSRFHeader: w.csrf,
	})
	for _, st := range want {
		if r.status == st {
			return r
		}
	}
	w.t.Errorf("%s %s with the driver cookie: status %d code %q, want %v", method, path, r.status, r.code, want)
	return r
}

// TestPreviewSessionDriverRouteCrossSessionDenied is the other half of confinement: the cookie is
// bound to exactly one preview session, so every sibling (real or invented) is refused before its
// record is ever looked up.
func TestPreviewSessionDriverRouteCrossSessionDenied(t *testing.T) {
	w := newPCFWire(t)
	bogus := "/api/v1/preview/sessions/00000000-0000-4000-8000-000000000000"

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/preview/sessions/" + w.sessionB},
		{http.MethodGet, "/api/v1/preview/sessions/" + w.sessionB + "/bundle"},
		{http.MethodGet, "/api/v1/preview/sessions/" + w.sessionB + "/driver-next?wait=0"},
		{http.MethodGet, "/api/v1/preview/sessions/" + w.sessionB + "/next?wait=0"},
		{http.MethodPost, "/api/v1/preview/sessions/" + w.sessionB + "/results"},
		{http.MethodGet, bogus},
		{http.MethodGet, bogus + "/bundle"},
		{http.MethodPost, bogus + "/results"},
		{http.MethodPost, bogus + "/close"},
	} {
		r := pcfRefused(w, tc.method, tc.path, http.StatusForbidden)
		if r.code != httpx.CodeForbidden {
			t.Errorf("%s %s: denial code %q, want FORBIDDEN (the binding check must not leak the other session)", tc.method, tc.path, r.code)
		}
		if strings.Contains(string(r.body), w.sessionB) {
			t.Errorf("%s %s: denial echoed the other session id: %s", tc.method, tc.path, r.body)
		}
	}

	// A dev token still reaches the sibling session, so the refusals above are a property of the
	// preview-session credential rather than of that session.
	w.dev(http.MethodGet, "/preview/sessions/"+w.sessionB, nil, 200)
}

// TestPreviewSessionAdminAndDeviceRouteDenials pins status AND problem code for the high-value route
// families (apps, devices, connections, vault, snapshots, audit, backups) plus every device-only
// route in the table, where the broad scan only accepts 401/403. A preview session is an admin actor,
// so device routes must refuse it on actor kind alone.
func TestPreviewSessionAdminAndDeviceRouteDenials(t *testing.T) {
	w := newPCFWire(t)
	byKey := map[string]pcfRoute{}
	var probes []pcfRoute
	for _, r := range pcfRoutes(w.srv) {
		byKey[r.key] = r
		if r.route.Auth == httpx.AuthDevice {
			probes = append(probes, r)
		}
	}
	if len(probes) == 0 {
		t.Fatal("no AuthDevice routes found; the route table changed shape")
	}
	for _, key := range []string{
		"GET /apps", "POST /apps", "GET /apps/{id}", "POST /apps/{id}/generations",
		"GET /devices", "GET /devices/{id}", "POST /devices/{id}/revoke", "GET /device/sync",
		"POST /device/ack", "POST /device/logs", "GET /admin/connections", "POST /admin/connections",
		"DELETE /admin/connections/{alias}", "GET /admin/secrets", "POST /admin/secrets",
		"POST /admin/secrets/{name}/revoke", "GET /admin/backups/keys", "POST /admin/backups/rekey",
		"GET /apps/{id}/backups", "POST /apps/{id}/backups", "GET /admin/audit", "GET /admin/tokens",
		"POST /admin/tokens", "POST /admin/tokens/{id}/revoke", "GET /doctor", "GET /metrics",
		"POST /auth/logout", "GET /jobs/{id}", "GET /admin/enrollments", "GET /admin/pairing/qr",
		"GET /debug/sessions", "POST /debug/sessions/{id}/close", "GET /admin/logs",
	} {
		r, ok := byKey[key]
		if !ok {
			t.Fatalf("probe key %q is not in the route table", key)
		}
		probes = append(probes, r)
	}
	for _, r := range probes {
		method := r.route.Method
		resp := w.raw(method, pcfURL(r.full, w.appID, w.sessionA), pcfProbeBody(method), map[string]string{
			"Cookie":        auth.SessionCookie + "=" + w.cookie,
			auth.CSRFHeader: w.csrf,
		})
		if resp.status != http.StatusForbidden || resp.code != httpx.CodeForbidden {
			t.Errorf("%s: status %d code %q, want 403 FORBIDDEN (%.180s)", r.key, resp.status, resp.code, resp.body)
			continue
		}
		if !strings.Contains(string(resp.body), "preview session") &&
			!strings.Contains(string(resp.body), "device authentication required") {
			t.Errorf("%s: unexpected refusal %s (want a preview-session or actor-kind denial)", r.key, resp.body)
		}
	}
}

// TestPreviewSessionCookieIsCrossOriginInert checks how the credential resists cross-origin abuse.
// The server never inspects Origin/Sec-Fetch-Site: unsafe methods are protected by the CSRF token,
// the cookie is SameSite=Strict + HttpOnly, and the admin origin sends no CORS grant, so a foreign
// page cannot read /auth/me to recover that token.
func TestPreviewSessionCookieIsCrossOriginInert(t *testing.T) {
	w := newPCFWire(t)

	redeem := w.redeemDriverToken(w.sessionA, map[string]string{"Origin": "https://evil.example"})
	if redeem.status != 200 {
		t.Fatalf("cross-origin redeem: %d %s", redeem.status, redeem.body)
	}
	sc := redeem.header.Values("Set-Cookie")
	if len(sc) != 1 {
		t.Fatalf("redeem set %d cookies, want 1: %v", len(sc), sc)
	}
	low := strings.ToLower(sc[0])
	for _, want := range []string{"httponly", "samesite=strict", "path=/"} {
		if !strings.Contains(low, want) {
			t.Errorf("preview session cookie %q missing %q", sc[0], want)
		}
	}
	if got := redeem.header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("redeem granted CORS to a cross-origin caller: %q", got)
	}

	results := "/api/v1/preview/sessions/" + w.sessionA + "/results"
	noCSRF := w.raw(http.MethodPost, results, []byte(`{"commandId":"x","ok":true}`),
		map[string]string{"Cookie": auth.SessionCookie + "=" + w.cookie})
	if noCSRF.status != http.StatusForbidden || noCSRF.code != httpx.CodeForbidden {
		t.Errorf("POST /results without a CSRF token: status %d code %q, want 403 FORBIDDEN", noCSRF.status, noCSRF.code)
	}
	badCSRF := w.raw(http.MethodPost, results, []byte(`{"commandId":"x","ok":true}`),
		map[string]string{"Cookie": auth.SessionCookie + "=" + w.cookie, auth.CSRFHeader: "pcf-wrong"})
	if badCSRF.status != http.StatusForbidden || badCSRF.code != httpx.CodeForbidden {
		t.Errorf("POST /results with a wrong CSRF token: status %d code %q, want 403 FORBIDDEN", badCSRF.status, badCSRF.code)
	}
	// With the token, a hostile Origin changes nothing: there is no Origin check, so the CSRF token
	// (unreadable cross-origin, asserted next) is the actual defence.
	evil := w.raw(http.MethodPost, results, []byte(`{"commandId":"x","ok":true}`), map[string]string{
		"Cookie": auth.SessionCookie + "=" + w.cookie, auth.CSRFHeader: w.csrf, "Origin": "https://evil.example"})
	if code := pcfCode(t, evil.body); code != httpx.CodeNotFound {
		t.Errorf("CSRF-tokened POST with a hostile Origin: code %q want NOT_FOUND (handler reached, no Origin check)", code)
	}
	me := w.raw(http.MethodGet, "/api/v1/auth/me", nil, map[string]string{"Origin": "https://evil.example"})
	if got := me.header.Get("Access-Control-Allow-Origin"); got != "" {
		t.Errorf("admin origin granted CORS on /auth/me: %q (the CSRF token would be readable)", got)
	}
	if got := me.header.Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors 'none'") {
		t.Errorf("/auth/me CSP %q must keep frame-ancestors 'none'", got)
	}
	// A cookie value that is not a live session is worthless on its own.
	other := w.raw(http.MethodGet, "/api/v1/preview/sessions/"+w.sessionA, nil,
		map[string]string{"Cookie": auth.SessionCookie + "=pcf-not-a-session"})
	if other.status != http.StatusUnauthorized {
		t.Errorf("unknown session cookie: status %d code %q, want 401", other.status, other.code)
	}
}

// TestPreviewSessionCloseRevokesDriverCookie checks the credential dies with its preview session, so
// confinement does not rely on a well-behaved driver discarding it.
func TestPreviewSessionCloseRevokesDriverCookie(t *testing.T) {
	w := newPCFWire(t)
	w.preview(http.MethodGet, "/preview/sessions/"+w.sessionA, nil, "", 200)
	w.dev(http.MethodPost, "/preview/sessions/"+w.sessionA+"/close", nil, 200)

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/preview/sessions/" + w.sessionA},
		{http.MethodGet, "/api/v1/preview/sessions/" + w.sessionA + "/bundle"},
		{http.MethodGet, "/api/v1/preview/sessions/" + w.sessionA + "/driver-next?wait=0"},
		{http.MethodGet, "/api/v1/preview/sessions/" + w.sessionA + "/next?wait=0"},
		{http.MethodPost, "/api/v1/preview/sessions/" + w.sessionA + "/results"},
	} {
		pcfRefused(w, tc.method, tc.path, http.StatusUnauthorized, http.StatusForbidden)
	}
	// Closing one preview session must not disturb the other session for its own driver.
	w.dev(http.MethodGet, "/preview/sessions/"+w.sessionB, nil, 200)
}

func pcfUpload(t *testing.T, base, devTok, appID string, bundle []byte) {
	t.Helper()
	var upload bytes.Buffer
	mw := multipart.NewWriter(&upload)
	draft := `{"appId":"` + pcfAppKey + `","runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script","storageSchemaVersion":1}`
	if err := mw.WriteField("manifestDraft", draft); err != nil {
		t.Fatal(err)
	}
	part, err := mw.CreateFormFile("bundle", "entry.js")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bundle); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/api/v1/apps/"+appID+"/generations", &upload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+devTok)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 201 {
		t.Fatalf("upload generation: %d: %s", resp.StatusCode, body)
	}
}
