package preview

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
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

// Shared fixture plus white-box tests for the preview relay's constructor, wait primitive, session
// lookup, origin and authorization checks. The command queue is covered in coverage3_test.go and the
// driver-token and bundle endpoints in coverage4_test.go.

// Shared fixture: control DB on a controllable clock, one bootstrapped administrator, two apps.
// Mirrors the setup in b2_003_test.go so these tests read like the existing ones.
type c2env struct {
	t     *testing.T
	db    *sql.DB
	clk   *testutil.Clock
	auth  *auth.Service
	admin string
	svc   *Service
}

func c2New(t *testing.T) *c2env {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	a := auth.New(db, clk.Now)
	bootstrap, _, err := a.Bootstrap(t.Context())
	if err != nil {
		t.Fatalf("bootstrap: %v", err)
	}
	if _, err = a.RedeemBootstrap(t.Context(), bootstrap, "test"); err != nil {
		t.Fatalf("redeem bootstrap: %v", err)
	}
	var admin string
	if err = db.QueryRow(`SELECT id FROM administrators LIMIT 1`).Scan(&admin); err != nil {
		t.Fatalf("admin id: %v", err)
	}
	for _, app := range []struct{ id, key, slug string }{
		{"app-a", "com.example.a", "app-a"},
		{"app-b", "com.example.b", "app-b"},
	} {
		if _, err = db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES(?,?,?,?,'active','now','now')`,
			app.id, app.key, app.slug, app.slug); err != nil {
			t.Fatalf("insert app %s: %v", app.id, err)
		}
	}
	s := New(db, clk.Now)
	s.SetAuth(a)
	return &c2env{t: t, db: db, clk: clk, auth: a, admin: admin, svc: s}
}

// session inserts a preview_sessions row directly (create has its own tests).
func (e *c2env) session(id, appID string, generation int, status string, expires time.Time) {
	e.t.Helper()
	now := e.clk.Now().UTC()
	if _, err := e.db.Exec(`INSERT INTO preview_sessions(id,app_id,generation,profile,status,created_at,expires_at) VALUES(?,?,?,?,?,?,?)`,
		id, appID, generation, "watch", status, now.Format(time.RFC3339Nano), expires.UTC().Format(time.RFC3339Nano)); err != nil {
		e.t.Fatalf("insert preview session %s: %v", id, err)
	}
}

func (e *c2env) generation(appID string, gen int) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO signing_keys(key_id,public_key,private_ref,status,created_at) VALUES('key-test','cHVi','keys/key-test','active','2026-01-02T03:04:05Z')
		ON CONFLICT(key_id) DO NOTHING`); err != nil {
		e.t.Fatalf("insert signing key: %v", err)
	}
	if _, err := e.db.Exec(`INSERT INTO generations (id, app_id, generation, manifest_json, manifest_hash,
			signature, key_id, bundle_object, created_by, pinned, created_at)
		VALUES(?,?,?,?, 'sha256:manifest','sig','key-test','sha256:bundle','test',0,'2026-01-02T03:04:05Z')`,
		appID+"-gen-"+strconv.Itoa(gen), appID, gen, `{"schemaVersion":1}`); err != nil {
		e.t.Fatalf("insert generation %d for %s: %v", gen, appID, err)
	}
}

// commandRow inserts a debug_commands row in a chosen state.
func (e *c2env) commandRow(id, sessionID, command, argsJSON, status string) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO debug_commands(id,session_id,command,args_json,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		id, sessionID, command, argsJSON, status, "2026-01-02T03:04:05Z", "2026-01-02T03:04:05Z"); err != nil {
		e.t.Fatalf("insert debug command %s: %v", id, err)
	}
}

func (e *c2env) rowStatusResult(id string) (status, result string, ok bool) {
	e.t.Helper()
	var res sql.NullString
	err := e.db.QueryRow(`SELECT status, result_json FROM debug_commands WHERE id=?`, id).Scan(&status, &res)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false
	}
	if err != nil {
		e.t.Fatalf("read command row %s: %v", id, err)
	}
	if res.Valid {
		result = res.String
	}
	return status, result, true
}

func (e *c2env) countRows(q string) int {
	e.t.Helper()
	var n int
	if err := e.db.QueryRow(q).Scan(&n); err != nil {
		e.t.Fatalf("count query %q: %v", q, err)
	}
	return n
}

func (e *c2env) status(id string) string {
	e.t.Helper()
	var status string
	if err := e.db.QueryRow(`SELECT status FROM preview_sessions WHERE id=?`, id).Scan(&status); err != nil {
		e.t.Fatalf("session %s status: %v", id, err)
	}
	return status
}

// dev builds an admin actor holding the dev scope, as a browser session.
func (e *c2env) dev(appIDs ...string) *httpx.Actor {
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: e.admin, Scopes: []string{"dev"}, AppIDs: appIDs, Session: true}
}

// req builds a handler request with an id path value and an actor.
func (e *c2env) req(method, target, id, body string, actor *httpx.Actor) *http.Request {
	e.t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
	}
	if id != "" {
		r.SetPathValue("id", id)
	}
	if actor != nil {
		r = r.WithContext(httpx.WithActor(r.Context(), actor))
	}
	return r
}

// mintCookie runs the issue+redeem dance for a preview session and returns the driver cookie/csrf pair.
func (e *c2env) mintCookie(sessionID string) (cookie, csrf string) {
	e.t.Helper()
	rec := httptest.NewRecorder()
	if err := e.svc.issueDriverToken(rec, e.req(http.MethodPost, "http://localhost/", sessionID, "", e.dev())); err != nil {
		e.t.Fatalf("issue driver token for %s: %v", sessionID, err)
	}
	var issued struct{ Token string }
	if err := json.Unmarshal(rec.Body.Bytes(), &issued); err != nil {
		e.t.Fatalf("decode issued token: %v", err)
	}
	body, _ := json.Marshal(map[string]string{"token": issued.Token})
	r := httptest.NewRequest(http.MethodPost, "http://localhost/", bytes.NewReader(body))
	r.RemoteAddr = "127.0.0.1:4242"
	rec = httptest.NewRecorder()
	if err := e.svc.redeemDriverToken(rec, r); err != nil {
		e.t.Fatalf("redeem driver token for %s: %v", sessionID, err)
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			cookie = c.Value
		}
	}
	var out struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		e.t.Fatalf("decode redeem body: %v", err)
	}
	if cookie == "" || out.CSRFToken == "" {
		e.t.Fatalf("redeem returned cookie=%q csrf=%q", cookie, out.CSRFToken)
	}
	return cookie, out.CSRFToken
}

func c2problem(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
	}
	return p
}

// c2wait retries cond until true. The ceiling is a watchdog, not a performance assertion: CI under
// -race is slow, and a miss here means the handler never woke up.
func c2wait(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached within the watchdog window")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func c2join(t *testing.T, done chan error) error {
	t.Helper()
	timer := time.NewTimer(60 * time.Second)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		t.Fatal("handler goroutine did not return within the watchdog window")
		return nil
	}
}

// ---------- constructor and wait primitives ----------

func TestNewInstallsWallClockWhenNowIsNil(t *testing.T) {
	s := New(testutil.DB(t), nil)
	if s.now == nil {
		t.Fatal("New(db, nil) left the time source nil")
	}
	if d := time.Since(s.now()); d < -time.Minute || d > time.Minute {
		t.Fatalf("New(db, nil) installed %v, want a wall clock near time.Now()", s.now())
	}
}

func TestPauseReturnsDeadlineExceededForPastDeadline(t *testing.T) {
	s := New(nil, nil)
	if err := s.pause(context.Background(), make(chan struct{}), time.Now().Add(-time.Second)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pause(past deadline) = %v, want context.DeadlineExceeded", err)
	}
	// A deadline that is already due is not "in the future": it must not block.
	if err := s.pause(context.Background(), make(chan struct{}), time.Now()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("pause(deadline == now) = %v, want context.DeadlineExceeded", err)
	}
}

func TestPauseWakesOnCancelSignalAndClampedTimer(t *testing.T) {
	s := New(nil, nil)
	ch := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(2 * time.Millisecond)
		cancel()
	}()
	if err := s.pause(ctx, ch, time.Now().Add(time.Minute)); !errors.Is(err, context.Canceled) {
		t.Fatalf("pause(cancelled ctx) = %v, want context.Canceled", err)
	}
	// A signal before the deadline unblocks the wait without an error.
	watched := s.watch("sess")
	s.signal("sess")
	if err := s.pause(context.Background(), watched, time.Now().Add(time.Minute)); err != nil {
		t.Fatalf("pause(signalled) = %v, want nil", err)
	}
	// A far deadline is clamped, so an unsignalled wait returns instead of blocking for minutes.
	if err := s.pause(context.Background(), make(chan struct{}), time.Now().Add(10*time.Minute)); err != nil {
		t.Fatalf("pause(clamped) = %v, want nil", err)
	}
}

// ---------- session lookup ----------

func TestSessionLookupFailures(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	if code := c2problem(t, e.svc.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "nope", "", e.dev()))).Code; code != httpx.CodeNotFound {
		t.Fatalf("get unknown session = %s, want NOT_FOUND", code)
	}

	// A malformed expires_at is a storage fault, not "not found": it must surface as a raw error so
	// the api layer maps it to INTERNAL instead of silently hiding a live session.
	if _, err := e.db.Exec(`INSERT INTO preview_sessions(id,app_id,generation,profile,status,created_at,expires_at)
		VALUES('sess-bad','app-a',1,'watch','active','2026-01-02T03:04:05Z','not-a-timestamp')`); err != nil {
		t.Fatal(err)
	}
	err := e.svc.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-bad", "", e.dev()))
	if err == nil {
		t.Fatal("session with an unparseable expiry was accepted")
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		t.Fatalf("unparseable expiry surfaced as %s, want a raw error", p.Code)
	}

	// A cancelled request context propagates instead of being swallowed as NOT_FOUND.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = e.svc.session(ctx, "sess-a", ""); err == nil {
		t.Fatal("session on a cancelled context returned no error")
	} else if errors.As(err, &p) {
		t.Fatalf("cancelled context surfaced as %s, want the raw context error", p.Code)
	} else if !errors.Is(err, context.Canceled) {
		t.Fatalf("session(cancelled) = %v, want context.Canceled", err)
	}
}

func TestClosedSessionLookupRevokesMintedDriverCookies(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(30*time.Minute))
	cookie, _ := e.mintCookie("sess-a")

	r := e.req(http.MethodGet, "http://localhost/", "sess-a", "", nil)
	r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: cookie})
	actor, err := e.auth.AuthenticateRequest(r)
	if err != nil {
		t.Fatalf("authenticate minted cookie: %v", err)
	}
	r = r.WithContext(httpx.WithActor(r.Context(), actor))

	// Another process (close elsewhere, expiry) moved the row out of 'active'.
	if _, err = e.db.Exec(`UPDATE preview_sessions SET status='closed' WHERE id='sess-a'`); err != nil {
		t.Fatal(err)
	}
	if code := c2problem(t, e.svc.get(httptest.NewRecorder(), r)).Code; code != httpx.CodeNotFound {
		t.Fatalf("get closed session = %s, want NOT_FOUND", code)
	}
	// The lookup must also have revoked the minted cookie, so the driver can no longer authenticate.
	req := httptest.NewRequest(http.MethodGet, "http://localhost/", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: cookie})
	if _, err = e.auth.AuthenticateRequest(req); problemCode(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("cookie after expiry-driven revoke = %v, want UNAUTHENTICATED", err)
	}
}

func TestOriginUsesHTTPSSchemeForTLSServedRequests(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	r := e.req(http.MethodGet, "https://admin.example/preview/sessions/sess-a", "sess-a", "", e.dev())
	r.TLS = &tls.ConnectionState{}
	rec := httptest.NewRecorder()
	if err := e.svc.get(rec, r); err != nil {
		t.Fatalf("get over TLS: %v", err)
	}
	var v Session
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.ConsoleURL != "https://admin.example/#/preview/sess-a" {
		t.Fatalf("consoleUrl over TLS = %q, want the https scheme", v.ConsoleURL)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("preview session response Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
	// The same session served over plain http reports http, proving the branch keys on r.TLS.
	rec = httptest.NewRecorder()
	if err := e.svc.get(rec, e.req(http.MethodGet, "http://admin.example/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("get over http: %v", err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.ConsoleURL != "http://admin.example/#/preview/sess-a" {
		t.Fatalf("consoleUrl over http = %q", v.ConsoleURL)
	}
}

// ---------- authorization ----------

func TestScopedDevActorCannotSeeForeignAppSessions(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	cases := map[string]func(actor *httpx.Actor) error{
		"get": func(a *httpx.Actor) error {
			return e.svc.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", a))
		},
		"bundle": func(a *httpx.Actor) error {
			return e.svc.bundle(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", a))
		},
		"next": func(a *httpx.Actor) error {
			return e.svc.next(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", a))
		},
		"driverNext": func(a *httpx.Actor) error {
			return e.svc.driverNext(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", a))
		},
		"result": func(a *httpx.Actor) error {
			return e.svc.result(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", `{"commandId":"x","ok":true}`, a))
		},
		"close": func(a *httpx.Actor) error {
			return e.svc.close(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", "", a))
		},
		"command": func(a *httpx.Actor) error {
			return e.svc.command(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", `{"command":"snapshot"}`, a))
		},
		"issueDriverToken": func(a *httpx.Actor) error {
			return e.svc.issueDriverToken(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", "", a))
		},
	}
	for name, call := range cases {
		// A dev token restricted to another app answers 404, never 403, so the session's existence
		// stays hidden.
		if code := c2problem(t, call(e.dev("app-b"))).Code; code != httpx.CodeNotFound {
			t.Fatalf("%s with app-b scope = %s, want NOT_FOUND", name, code)
		}
	}
	// Nothing happened: no close, no queued command, no token.
	if status := e.status("sess-a"); status != "active" {
		t.Fatalf("session status after denied calls = %q, want active", status)
	}
	if n := e.countRows(`SELECT count(*) FROM debug_commands`); n != 0 {
		t.Fatalf("denied command wrote %d debug_commands rows, want 0", n)
	}
	if len(e.svc.tokens) != 0 {
		t.Fatalf("denied issueDriverToken stored %d tokens, want 0", len(e.svc.tokens))
	}
}

func TestPreviewScopeWithoutSessionOrAuthIsRejected(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))

	// A CLI-style actor carrying "preview" but not backed by a browser session.
	noSession := &httpx.Actor{Kind: httpx.ActorAdmin, ID: e.admin, Scopes: []string{auth.ScopePreview}, AppIDs: []string{"app-a"}}
	for name, call := range map[string]func(a *httpx.Actor) error{
		"get": func(a *httpx.Actor) error {
			return e.svc.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", a))
		},
		"bundle": func(a *httpx.Actor) error {
			return e.svc.bundle(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", a))
		},
		"next": func(a *httpx.Actor) error {
			return e.svc.next(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", a))
		},
		"result": func(a *httpx.Actor) error {
			return e.svc.result(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", `{"commandId":"x","ok":true}`, a))
		},
	} {
		if code := c2problem(t, call(noSession)).Code; code != httpx.CodeForbidden {
			t.Fatalf("%s with sessionless preview actor = %s, want FORBIDDEN", name, code)
		}
	}

	// Same scopes with the session flag, on a service that cannot resolve bindings (auth unset):
	// the check must fail closed rather than trust a self-declared scope.
	noAuth := New(e.db, e.clk.Now)
	sessionActor := &httpx.Actor{Kind: httpx.ActorAdmin, ID: e.admin, Scopes: []string{auth.ScopePreview}, AppIDs: []string{"app-a"}, Session: true}
	if code := c2problem(t, noAuth.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", sessionActor))).Code; code != httpx.CodeForbidden {
		t.Fatalf("get with an auth-less service = %s, want FORBIDDEN", code)
	}
	// With auth present but no binding for this request, it is still forbidden.
	withAuth := New(e.db, e.clk.Now)
	withAuth.SetAuth(e.auth)
	if code := c2problem(t, withAuth.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", sessionActor))).Code; code != httpx.CodeForbidden {
		t.Fatalf("get with an unbound preview actor = %s, want FORBIDDEN", code)
	}
	// Actors with neither dev nor preview hit the "missing required scope" branch.
	none := &httpx.Actor{Kind: httpx.ActorAdmin, ID: e.admin, Scopes: []string{"read"}, Session: true}
	if code := c2problem(t, e.svc.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", none))).Code; code != httpx.CodeForbidden {
		t.Fatalf("get with an unrelated scope = %s, want FORBIDDEN", code)
	}
	if code := c2problem(t, e.svc.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", "sess-a", "", nil))).Code; code != httpx.CodeForbidden {
		t.Fatalf("get anonymously = %s, want FORBIDDEN", code)
	}
}

// ---------- create ----------

func TestCreateRejectsMalformedAndUnauthorisedRequests(t *testing.T) {
	e := c2New(t)
	e.generation("app-a", 4)
	post := func(body string, actor *httpx.Actor) error {
		return e.svc.create(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "", body, actor))
	}
	if code := c2problem(t, post(`{"appId":"app-a","profile":"watch"}`, &httpx.Actor{Kind: httpx.ActorAdmin, ID: e.admin, Scopes: []string{"read"}})).Code; code != httpx.CodeForbidden {
		t.Fatalf("create without dev = %s, want FORBIDDEN", code)
	}
	for name, body := range map[string]string{
		"empty body":      "",
		"not json":        "{",
		"unknown field":   `{"appId":"app-a","profile":"watch","sudo":true}`,
		"trailing data":   `{"appId":"app-a","profile":"watch"} {"appId":"app-a"}`,
		"missing profile": `{"appId":"app-a"}`,
		"bad profile":     `{"appId":"app-a","profile":"ipad"}`,
		"profile null":    `{"appId":"app-a","profile":null}`,
		"missing app":     `{"profile":"watch"}`,
		"empty app":       `{"appId":"","profile":"watch"}`,
		"negative gen":    `{"appId":"app-a","profile":"watch","generation":-1}`,
		"gen wrong type":  `{"appId":"app-a","profile":"watch","generation":"four"}`,
		"array body":      `[1,2]`,
		"scalar body":     `7`,
	} {
		if code := c2problem(t, post(body, e.dev())).Code; code != httpx.CodeInvalidArgument {
			t.Fatalf("create %s = %s, want INVALID_ARGUMENT", name, code)
		}
	}
	// A dev token scoped to another app cannot preview app-a, and the answer is 404, not 403.
	if code := c2problem(t, post(`{"appId":"app-a","profile":"watch"}`, e.dev("app-b"))).Code; code != httpx.CodeNotFound {
		t.Fatalf("create for a foreign app = %s, want NOT_FOUND", code)
	}
	// An allowed-but-nonexistent app has no generations at all.
	if code := c2problem(t, post(`{"appId":"app-missing","profile":"watch"}`, e.dev())).Code; code != httpx.CodeNotFound {
		t.Fatalf("create for an unknown app = %s, want NOT_FOUND", code)
	}
	// A published app whose requested generation does not exist.
	if code := c2problem(t, post(`{"appId":"app-a","profile":"watch","generation":9}`, e.dev())).Code; code != httpx.CodeNotFound {
		t.Fatalf("create for an unpublished generation = %s, want NOT_FOUND", code)
	}
	if n := e.countRows(`SELECT count(*) FROM preview_sessions`); n != 0 {
		t.Fatalf("rejected creates persisted %d preview sessions, want 0", n)
	}
}

func TestCreateResolvesGenerationAndPersists(t *testing.T) {
	e := c2New(t)
	e.generation("app-a", 4)
	e.generation("app-a", 11)
	rec := httptest.NewRecorder()
	if err := e.svc.create(rec, e.req(http.MethodPost, "http://localhost/api/v1/preview/sessions", "", `{"appId":"app-a","profile":"watch"}`, e.dev())); err != nil {
		t.Fatalf("create: %v", err)
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201 (body %s)", rec.Code, rec.Body.String())
	}
	var v Session
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Generation != 11 {
		t.Fatalf("omitted generation resolved to %d, want the highest published generation (11)", v.Generation)
	}
	if v.AppID != "app-a" || v.Profile != "watch" || v.ID == "" {
		t.Fatalf("created session echo = %+v", v)
	}
	if v.ConsoleURL != "http://localhost/#/preview/"+v.ID {
		t.Fatalf("consoleUrl = %q", v.ConsoleURL)
	}
	wantExp := e.clk.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339Nano)
	if v.ExpiresAt != wantExp {
		t.Fatalf("expiresAt = %q, want clock+2h %q", v.ExpiresAt, wantExp)
	}
	var appID, profile, status, created, expires string
	var gen int
	if err := e.db.QueryRow(`SELECT app_id, generation, profile, status, created_at, expires_at FROM preview_sessions WHERE id=?`, v.ID).
		Scan(&appID, &gen, &profile, &status, &created, &expires); err != nil {
		t.Fatalf("created session was not persisted: %v", err)
	}
	if appID != "app-a" || gen != 11 || profile != "watch" || status != "active" {
		t.Fatalf("persisted row = %s/%d/%s/%s", appID, gen, profile, status)
	}
	if created != e.clk.Now().UTC().Format(time.RFC3339Nano) || expires != wantExp {
		t.Fatalf("persisted timestamps created=%q expires=%q", created, expires)
	}

	// An explicit published generation wins over the newest one.
	rec = httptest.NewRecorder()
	if err := e.svc.create(rec, e.req(http.MethodPost, "http://localhost/", "", `{"appId":"app-a","profile":"android","generation":4}`, e.dev())); err != nil {
		t.Fatalf("create with an explicit generation: %v", err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Generation != 4 || v.Profile != "android" {
		t.Fatalf("explicit create = %+v, want generation 4 / profile android", v)
	}
	if n := e.countRows(`SELECT count(*) FROM preview_sessions`); n != 2 {
		t.Fatalf("preview session count = %d, want 2", n)
	}
	// The id handed back is the one callers poll on.
	if err := e.svc.get(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/", v.ID, "", e.dev())); err != nil {
		t.Fatalf("get on the created session: %v", err)
	}
}
