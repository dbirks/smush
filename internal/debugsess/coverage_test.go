package debugsess

// coverage_test.go pins the security-relevant paths of the device debug-session relay that
// debug_test.go leaves unexercised (W-03: debug cannot cross device/app, cannot persist after
// expiry, no arbitrary eval): session authorization and confinement, message and queue bounds,
// cleanup on revoke/expiry/disconnect, and command-ref validation for tap/input-style commands.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// fx is a seeded control DB with a frozen, optionally self-advancing clock. app1/app2 are two
// apps; dev-a is deployed for both, dev-b for app1 only, dev-c for neither.
type fx struct {
	db *sql.DB
	sv *Service

	mu   sync.Mutex
	t0   time.Time
	tick time.Duration // when non-zero every Now() call advances the clock by tick
}

func newFixture(t *testing.T) *fx {
	t.Helper()
	db := testutil.DB(t)
	for _, q := range []string{
		`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES
			('app1','com.example.one','one','One','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
			('app2','com.example.two','two','Two','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES
			('dev-a','A','watch','thumb-a','{}','1','active','2026-01-01T00:00:00Z'),
			('dev-b','B','watch','thumb-b','{}','1','active','2026-01-01T00:00:00Z'),
			('dev-c','C','watch','thumb-c','{}','1','active','2026-01-01T00:00:00Z')`,
		`INSERT INTO deployments(id,device_id,app_id,sequence,desired_generation,status,created_by,created_at,updated_at) VALUES
			('d1','dev-a','app1',1,1,'healthy','test','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
			('d2','dev-a','app2',1,1,'healthy','test','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
			('d3','dev-b','app1',1,1,'healthy','test','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	f := &fx{db: db, t0: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)}
	f.sv = &Service{db: db, now: f.Now}
	return f
}

func (f *fx) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.t0
	if f.tick != 0 {
		f.t0 = f.t0.Add(f.tick)
	}
	return now
}

func (f *fx) advance(d time.Duration) {
	f.mu.Lock()
	f.t0 = f.t0.Add(d)
	f.mu.Unlock()
}

func (f *fx) stamp() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t0.UTC().Format(time.RFC3339Nano)
}

// session seeds a session row directly (bypassing create) so tests can place it in any state, with
// the expiry window read from the fixture clock.
func (f *fx) session(t *testing.T, id, appID, deviceID, status string, ttl time.Duration) {
	t.Helper()
	f.sessionExpiring(t, id, appID, deviceID, status, f.at().Add(ttl))
}

// sessionExpiring seeds a session with an absolute expiry, for the cases that must be judged
// against real wall time rather than the fixture clock.
func (f *fx) sessionExpiring(t *testing.T, id, appID, deviceID, status string, expires time.Time) {
	t.Helper()
	created := f.at()
	if _, err := f.db.Exec(`INSERT INTO debug_sessions(id,device_id,app_id,status,approved_by,created_at,expires_at) VALUES(?,?,?,?,?,?,?)`,
		id, deviceID, appID, status, "admin-1",
		created.UTC().Format(time.RFC3339Nano), expires.UTC().Truncate(time.Second).Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("seed session %s: %v", id, err)
	}
}

func (f *fx) at() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.t0
}

// queue seeds a command row directly, at a caller-chosen created_at so delivery order is
// deterministic.
func (f *fx) queue(t *testing.T, id, sessionID, kind, args, status, createdAt string) {
	t.Helper()
	if _, err := f.db.Exec(`INSERT INTO debug_commands(id,session_id,command,args_json,status,created_at,updated_at) VALUES(?,?,?,?,?,?,?)`,
		id, sessionID, kind, args, status, createdAt, createdAt); err != nil {
		t.Fatalf("seed command %s: %v", id, err)
	}
}

type cmdRow struct {
	SessionID, Kind, Args, Status, Result sql.NullString
}

func (f *fx) command(t *testing.T, id string) (cmdRow, bool) {
	t.Helper()
	var r cmdRow
	err := f.db.QueryRow(`SELECT session_id,command,args_json,status,result_json FROM debug_commands WHERE id=?`, id).
		Scan(&r.SessionID, &r.Kind, &r.Args, &r.Status, &r.Result)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false
	}
	if err != nil {
		t.Fatalf("read command %s: %v", id, err)
	}
	return r, true
}

func (f *fx) sessionStatus(t *testing.T, id string) string {
	t.Helper()
	var status string
	err := f.db.QueryRow(`SELECT status FROM debug_sessions WHERE id=?`, id).Scan(&status)
	if errors.Is(err, sql.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read session %s: %v", id, err)
	}
	return status
}

func (f *fx) count(t *testing.T, query string) int {
	t.Helper()
	var n int
	if err := f.db.QueryRow(query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// req is one handler invocation, with the path values and actor the api middleware would set.
type req struct {
	body    string
	actor   *httpx.Actor
	ctx     context.Context
	sid     string // {id} path value
	cid     string // {cmd} path value
	maxBody int64  // when > 0 wrap the body the way Route.MaxBody does
}

func do(t *testing.T, h httpx.HandlerFunc, method, target string, c req) (*httptest.ResponseRecorder, error) {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(c.body))
	if c.maxBody > 0 {
		r.Body = http.MaxBytesReader(nil, r.Body, c.maxBody)
	}
	actor := c.actor
	if actor == nil {
		actor = &httpx.Actor{Kind: httpx.ActorAnonymous}
	}
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	r = r.WithContext(httpx.WithActor(ctx, actor))
	r.SetPathValue("id", c.sid)
	r.SetPathValue("cmd", c.cid)
	w := httptest.NewRecorder()
	return w, h(w, r)
}

func adminAll() *httpx.Actor {
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"dev"}}
}

// adminApps is a scoped CLI/token actor restricted to the named apps.
func adminApps(ids ...string) *httpx.Actor {
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: "cli-1", Scopes: []string{"dev"}, AppIDs: ids}
}

func device(id string) *httpx.Actor { return &httpx.Actor{Kind: httpx.ActorDevice, ID: id} }

func body(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode body %q: %v", w.Body.String(), err)
	}
	return m
}

func stringOf(v any) string {
	s, _ := v.(string)
	return s
}

func addSeconds(rfc string, n int) string {
	t, err := time.Parse(time.RFC3339Nano, rfc)
	if err != nil {
		panic(err)
	}
	return t.Add(time.Duration(n) * time.Second).UTC().Format(time.RFC3339Nano)
}

// ---------- route table: who may reach which handler, and with how much body ----------

func TestRoutesTablePinsAuthzAndBodyBounds(t *testing.T) {
	f := newFixture(t)
	// Deps.Now is nil here: Routes must install a wall clock, not a nil or a zero one.
	routes := Routes(&httpx.Deps{DB: f.db})
	want := []struct {
		method, pattern string
		auth            httpx.Auth
		scope           string
		maxBody         int64
	}{
		{"POST", "/debug/sessions", httpx.AuthAdmin, "dev", 0},
		{"GET", "/debug/sessions", httpx.AuthAdmin, "dev", 0},
		{"POST", "/debug/sessions/{id}/close", httpx.AuthAdmin, "dev", 0},
		{"POST", "/debug/sessions/{id}/commands", httpx.AuthAdmin, "dev", 0},
		{"GET", "/debug/sessions/{id}/commands/{cmd}", httpx.AuthAdmin, "dev", 0},
		{"GET", "/device/debug/next", httpx.AuthDevice, "", 0},
		{"POST", "/debug/sessions/{id}/results", httpx.AuthDevice, "", (2 << 20) + (64 << 10)},
	}
	if len(routes) != len(want) {
		t.Fatalf("route count = %d, want %d", len(routes), len(want))
	}
	byPattern := map[string]httpx.Route{}
	for _, rt := range routes {
		key := rt.Method + " " + rt.Pattern
		if _, dup := byPattern[key]; dup {
			t.Fatalf("duplicate route %s", key)
		}
		if rt.Auth == httpx.AuthNone || rt.Auth == httpx.AuthAny {
			t.Fatalf("debug route %s is not authenticated (auth=%d)", key, rt.Auth)
		}
		if rt.Handler == nil {
			t.Fatalf("route %s has no handler", key)
		}
		byPattern[key] = rt
	}
	for _, w := range want {
		rt, ok := byPattern[w.method+" "+w.pattern]
		if !ok {
			t.Fatalf("missing route %s %s", w.method, w.pattern)
		}
		if rt.Auth != w.auth || rt.Scope != w.scope {
			t.Fatalf("%s: auth=%d scope=%q, want auth=%d scope=%q", w.pattern, rt.Auth, rt.Scope, w.auth, w.scope)
		}
		if rt.MaxBody != w.maxBody {
			t.Fatalf("%s: maxBody=%d, want %d", w.pattern, rt.MaxBody, w.maxBody)
		}
		// Every admin-facing debug route needs the dev scope; device routes carry no admin scope
		// (a device holds none, so a scope there is either dead or a bypass).
		if w.auth == httpx.AuthAdmin && rt.Scope != "dev" {
			t.Fatalf("%s: admin route without dev scope", w.pattern)
		}
	}

	// The handlers built above carry a live clock. A session that expired a minute ago in wall
	// time still looks live to a zero clock ("..." > "0001-01-01..."), so the 404 below proves the
	// default is a real clock and expiry is enforced by the wired service, not only by the test's.
	f.sessionExpiring(t, "s-wall", "app1", "dev-a", "active", time.Now().UTC().Add(-time.Minute))
	_, err := do(t, byPattern["POST /debug/sessions/{id}/commands"].Handler, "POST", "/",
		req{actor: adminAll(), sid: "s-wall", body: `{"kind":"snapshot"}`})
	assertCode(t, err, httpx.CodeNotFound)

	// ...and a session live for another 10 wall minutes must be usable: the clock is not stuck.
	f.sessionExpiring(t, "s-live", "app1", "dev-a", "active", time.Now().UTC().Add(10*time.Minute))
	if _, err = do(t, byPattern["POST /debug/sessions/{id}/commands"].Handler, "POST", "/",
		req{actor: adminAll(), sid: "s-live", body: `{"kind":"snapshot"}`}); err != nil {
		t.Fatalf("wired service rejected a live session: %v", err)
	}
}

// ---------- create: bounds, order of the checks, approval provenance ----------

func TestCreateBoundsScopeAndApproval(t *testing.T) {
	f := newFixture(t)
	cases := []struct {
		name, body string
		actor      *httpx.Actor
		code       string // "" = accepted
	}{
		{"missing app", `{"deviceId":"dev-a"}`, adminAll(), httpx.CodeInvalidArgument},
		{"missing device", `{"appId":"app1"}`, adminAll(), httpx.CodeInvalidArgument},
		{"empty ids", `{"appId":"","deviceId":""}`, adminAll(), httpx.CodeInvalidArgument},
		{"ttl zero means default", `{"appId":"app1","deviceId":"dev-a","ttlSeconds":0}`, adminAll(), ""},
		{"ttl negative", `{"appId":"app1","deviceId":"dev-a","ttlSeconds":-1}`, adminAll(), httpx.CodeInvalidArgument},
		{"ttl above range", `{"appId":"app1","deviceId":"dev-a","ttlSeconds":3601}`, adminAll(), httpx.CodeInvalidArgument},
		{"ttl max", `{"appId":"app1","deviceId":"dev-a","ttlSeconds":3600}`, adminAll(), ""},
		{"ttl min", `{"appId":"app1","deviceId":"dev-a","ttlSeconds":1}`, adminAll(), ""},
		{"unknown field", `{"appId":"app1","deviceId":"dev-a","nonsense":1}`, adminAll(), httpx.CodeInvalidArgument},
		{"not an object", `[{"appId":"app1"}]`, adminAll(), httpx.CodeInvalidArgument},
		{"empty body", ``, adminAll(), httpx.CodeInvalidArgument},
		{"trailing data", `{"appId":"app1","deviceId":"dev-a"}{}`, adminAll(), httpx.CodeInvalidArgument},
		{"no deployment", `{"appId":"app1","deviceId":"dev-c"}`, adminAll(), httpx.CodeNotFound},
		{"app not deployed to device", `{"appId":"app2","deviceId":"dev-b"}`, adminAll(), httpx.CodeNotFound},
		// The app-scope check runs before the deployment lookup, so a scoped token learns nothing
		// about which devices another app is deployed to.
		{"foreign app wins over not-found", `{"appId":"app1","deviceId":"dev-c"}`, adminApps("app2"), httpx.CodeForbidden},
		{"foreign app", `{"appId":"app1","deviceId":"dev-a"}`, adminApps("app2"), httpx.CodeForbidden},
		{"own app", `{"appId":"app2","deviceId":"dev-a"}`, adminApps("app2"), ""},
	}
	accepted := 0
	for _, tc := range cases {
		w, err := do(t, f.sv.create, "POST", "/", req{actor: tc.actor, body: tc.body})
		if tc.code != "" {
			assertCode(t, err, tc.code)
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if strings.Contains(tc.body, `"ttlSeconds":0`) {
			continue // accepted, but this case is about the default, checked below
		}
		accepted++
		if w.Code != 201 {
			t.Fatalf("%s: status %d, want 201", tc.name, w.Code)
		}
	}
	if accepted != 3 {
		t.Fatalf("accepted creates = %d, want 3", accepted)
	}
	// Rejected requests leave nothing behind: no session, and no debug.start approval trail that a
	// later read of the audit log would show as a granted session.
	if n := f.count(t, `SELECT count(*) FROM debug_sessions`); n != 4 {
		t.Fatalf("sessions after the table = %d, want 4", n)
	}
	if n := f.count(t, `SELECT count(*) FROM audit_events WHERE action='debug.start'`); n != 4 {
		t.Fatalf("debug.start events after the table = %d, want 4", n)
	}

	// Default TTL is 900 s, measured against the service clock, and the response echoes the row.
	created := f.at()
	w, err := do(t, f.sv.create, "POST", "/", req{actor: adminAll(), body: `{"appId":"app1","deviceId":"dev-a"}`})
	if err != nil {
		t.Fatal(err)
	}
	var got Session
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "active" || got.AppID != "app1" || got.DeviceID != "dev-a" {
		t.Fatalf("create response = %+v", got)
	}
	exp, err := time.Parse(time.RFC3339Nano, got.ExpiresAt)
	if err != nil {
		t.Fatalf("expiresAt %q: %v", got.ExpiresAt, err)
	}
	if !exp.Equal(created.Add(900 * time.Second)) {
		t.Fatalf("default ttl: expires %s, created %s", exp, created)
	}
	if got.CreatedAt != created.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("createdAt = %s, want %s", got.CreatedAt, created)
	}

	// Approval provenance: who opened the session, and an audit event naming session and device.
	var approvedBy, action, target, contextJSON string
	if err := f.db.QueryRow(`SELECT approved_by FROM debug_sessions WHERE id=?`, got.ID).Scan(&approvedBy); err != nil {
		t.Fatal(err)
	}
	if approvedBy != "admin-1" {
		t.Fatalf("approved_by = %q", approvedBy)
	}
	if err = f.db.QueryRow(`SELECT action, target, context FROM audit_events WHERE action='debug.start' ORDER BY seq DESC LIMIT 1`).
		Scan(&action, &target, &contextJSON); err != nil {
		t.Fatal(err)
	}
	if action != "debug.start" || target != "app1" {
		t.Fatalf("audit event = %s/%s", action, target)
	}
	var ctxMap map[string]any
	if err := json.Unmarshal([]byte(contextJSON), &ctxMap); err != nil {
		t.Fatalf("audit context %q: %v", contextJSON, err)
	}
	// The trail names the app and the device. Whether the session id itself survives the redactor is
	// internal/audit's policy and pinned by that package's tests, so this suite only requires the
	// approval trail to be about this session: the id verbatim, or blanked, never something else.
	if ctxMap["deviceId"] != "dev-a" {
		t.Fatalf("audit context = %v", ctxMap)
	}
	if s, _ := ctxMap["sessionId"].(string); s != audit.RedactedValue && s != got.ID {
		t.Fatalf("audit sessionId = %v, want %q or the session id %q", ctxMap["sessionId"], audit.RedactedValue, got.ID)
	}
	// The audit record is written in the session's own transaction: the approved_by query above
	// proves the session committed, and the refusals above prove a create that never happened adds
	// no approval trail.

	// Every session gets a fresh id.
	w2, err := do(t, f.sv.create, "POST", "/", req{actor: adminAll(), body: `{"appId":"app1","deviceId":"dev-a"}`})
	if err != nil {
		t.Fatal(err)
	}
	var again Session
	if err := json.Unmarshal(w2.Body.Bytes(), &again); err != nil {
		t.Fatal(err)
	}
	if again.ID == got.ID {
		t.Fatal("session ids are not unique")
	}
}

// ---------- list: app scoping of the session inventory ----------

func TestListNeverLeaksAcrossAppScope(t *testing.T) {
	f := newFixture(t)
	f.session(t, "l-app1-old", "app1", "dev-a", "active", time.Hour)
	f.advance(time.Minute)
	f.session(t, "l-app1-new", "app1", "dev-a", "revoked", time.Hour)
	f.advance(time.Minute)
	f.session(t, "l-app2", "app2", "dev-a", "active", time.Hour)
	f.advance(time.Minute)
	f.session(t, "l-app1-expired", "app1", "dev-b", "expired", -time.Minute)

	ids := func(w *httptest.ResponseRecorder) []string {
		items, _ := body(t, w)["items"].([]any)
		out := make([]string, 0, len(items))
		for _, it := range items {
			m, _ := it.(map[string]any)
			out = append(out, stringOf(m["id"]))
		}
		return out
	}

	w, err := do(t, f.sv.list, "GET", "/", req{actor: adminAll()})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"l-app1-expired", "l-app2", "l-app1-new", "l-app1-old"} // created_at DESC, any status
	if got := ids(w); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("unscoped list = %v, want %v", got, want)
	}

	// A scoped token sees only its own app's rows, even though the SQL is not app-filtered: the
	// filter must run on every row the query returns.
	w, err = do(t, f.sv.list, "GET", "/", req{actor: adminApps("app1")})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(w); strings.Join(got, ",") != "l-app1-expired,l-app1-new,l-app1-old" {
		t.Fatalf("scoped list = %v", got)
	}

	// ?app= narrows the query; asking for a foreign app is refused, not silently emptied.
	w, err = do(t, f.sv.list, "GET", "/?app=app1", req{actor: adminApps("app1")})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids(w)) != 3 {
		t.Fatalf("filtered scoped list = %v", ids(w))
	}
	_, err = do(t, f.sv.list, "GET", "/?app=app2", req{actor: adminApps("app1")})
	assertCode(t, err, httpx.CodeForbidden)

	// An app with no sessions returns an empty array, never null.
	w, err = do(t, f.sv.list, "GET", "/?app=app2", req{actor: adminAll()})
	if err != nil {
		t.Fatal(err)
	}
	if len(ids(w)) != 1 {
		t.Fatalf("app2 list = %v", ids(w))
	}
	w, err = do(t, f.sv.list, "GET", "/?app=app1", req{actor: adminApps("app1", "app2")})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), `"items":null`) {
		t.Fatal("items serialized as null")
	}
}

// ---------- command submission: kind allowlist, session confinement, expiry race ----------

func TestCommandAllowlistAndConfinement(t *testing.T) {
	f := newFixture(t)
	f.session(t, "s1", "app1", "dev-a", "active", time.Hour)

	// The allowlist is exactly the eight W-03 semantic commands; eval is never offered.
	for _, kind := range []string{"snapshot", "tap", "input", "scroll", "wait", "screenshot", "inspect", "logs"} {
		w, err := do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s1", body: `{"kind":"` + kind + `"}`})
		if err != nil {
			t.Fatalf("kind %s: %v", kind, err)
		}
		if w.Code != 201 {
			t.Fatalf("kind %s: status %d", kind, w.Code)
		}
	}
	for _, kind := range []string{"eval", "EVAL", "", "snapshot ", "Snapshot", "tap;rm", "runtime eval", "eval\n"} {
		_, err := do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s1", body: `{"kind":"` + kind + `"}`})
		assertCode(t, err, httpx.CodeInvalidArgument)
	}
	_, err := do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s1", body: `{"kind":"snapshot","args":{"x":1}}`})
	if err != nil {
		t.Fatal(err)
	}
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s1", body: `{"nope":"tap"}`})
	assertCode(t, err, httpx.CodeInvalidArgument)
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s1", body: ``})
	assertCode(t, err, httpx.CodeInvalidArgument)

	// Args are stored verbatim for tap/input: the server forwards the ref the snapshot produced.
	w, err := do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s1",
		body: `{"kind":"tap","args":{"ref":"e42","x":7}}`})
	if err != nil {
		t.Fatal(err)
	}
	id := stringOf(body(t, w)["id"])
	row, ok := f.command(t, id)
	if !ok {
		t.Fatal("queued command missing")
	}
	if row.Args.String != `{"ref":"e42","x":7}` || row.Kind.String != "tap" {
		t.Fatalf("stored command = %+v", row)
	}
	if row.Status.String != "pending" {
		t.Fatalf("new command status = %q", row.Status.String)
	}
	// The row is bound to the session from the path, never to one named in the body.
	if row.SessionID.String != "s1" {
		t.Fatalf("command bound to session %q", row.SessionID.String)
	}
	// Omitted args become an empty object, not an empty string the host would have to guess at.
	w, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s1", body: `{"kind":"scroll"}`})
	if err != nil {
		t.Fatal(err)
	}
	if row, _ = f.command(t, stringOf(body(t, w)["id"])); row.Args.String != "{}" {
		t.Fatalf("default args = %q", row.Args.String)
	}

	// Confinement: a scoped admin cannot queue work into another app's session, and the queue is
	// not writable at all once the session is closed or its window has passed.
	f.session(t, "s2", "app2", "dev-a", "active", time.Hour)
	f.session(t, "s-closed", "app1", "dev-a", "revoked", time.Hour)
	f.session(t, "s-expired", "app1", "dev-a", "active", -time.Second)
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminApps("app2"), sid: "s1", body: `{"kind":"logs"}`})
	assertCode(t, err, httpx.CodeForbidden)
	if _, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s2", body: `{"kind":"logs"}`}); err != nil {
		t.Fatalf("own-app session refused to an unrestricted admin: %v", err)
	}
	for _, sid := range []string{"s-closed", "s-expired", "does-not-exist", ""} {
		_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: sid, body: `{"kind":"logs"}`})
		assertCode(t, err, httpx.CodeNotFound)
	}

	// Expiry racing the insert: the row is written with INSERT..SELECT guarded by the session
	// window, so a session that lapses between the read and the write queues nothing and answers
	// 404 rather than leaving a command no device will ever be allowed to drain.
	f.tick = time.Second
	f.session(t, "s-race", "app1", "dev-a", "active", time.Second)
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "s-race", body: `{"kind":"tap","args":{"ref":"e1"}}`})
	assertCode(t, err, httpx.CodeNotFound)
	f.tick = 0
	if n := f.count(t, `SELECT count(*) FROM debug_commands WHERE session_id='s-race'`); n != 0 {
		t.Fatalf("expired session queued %d commands", n)
	}
}

// TestQueueIsDrainedOneCommandAtATime bounds the relay from the device side: a device can never
// observe or consume more than one pending command per poll, and never one that is not its own. How
// many commands a session may hold at all is the queue bound in bounds_test.go.
func TestQueueIsDrainedOneCommandAtATime(t *testing.T) {
	f := newFixture(t)
	f.session(t, "s-q", "app1", "dev-a", "active", time.Hour)
	stamp := f.stamp()
	for i, id := range []string{"c1", "c2", "c3"} {
		f.queue(t, id, "s-q", "snapshot", "{}", "pending", addSeconds(stamp, i))
	}
	for i, want := range []string{"c1", "c2", "c3"} {
		w, err := do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")})
		if err != nil {
			t.Fatalf("poll %d: %v", i, err)
		}
		if got := stringOf(body(t, w)["id"]); got != want {
			t.Fatalf("poll %d delivered %s, want %s", i, got, want)
		}
	}
	// The queue is empty now, and every command was delivered exactly once.
	_, err := do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")})
	assertCode(t, err, httpx.CodeNotFound)
	for _, id := range []string{"c1", "c2", "c3"} {
		if row, _ := f.command(t, id); row.Status.String != "delivered" {
			t.Fatalf("%s status = %q", id, row.Status.String)
		}
	}
}

// ---------- getCommand: the {cmd} ref is validated against the session ----------

func TestGetCommandValidatesCommandRef(t *testing.T) {
	f := newFixture(t)
	f.session(t, "ga", "app1", "dev-a", "active", time.Hour)
	f.session(t, "gb", "app1", "dev-b", "active", time.Hour)
	f.session(t, "gc", "app2", "dev-a", "active", time.Hour)
	f.session(t, "g-expired", "app1", "dev-a", "active", -time.Second)
	f.session(t, "g-closed", "app1", "dev-a", "revoked", time.Hour)
	stamp := f.stamp()
	f.queue(t, "cmd-a", "ga", "tap", `{"ref":"e1"}`, "pending", stamp)
	f.queue(t, "cmd-b", "gb", "tap", `{"ref":"e2"}`, "pending", stamp)
	f.queue(t, "cmd-c", "gc", "tap", `{"ref":"e3"}`, "pending", stamp)
	f.queue(t, "cmd-expired", "g-expired", "tap", `{}`, "pending", stamp)
	f.queue(t, "cmd-closed", "g-closed", "tap", `{}`, "pending", stamp)

	// A command ref is only readable through the session that owns it. A sibling session of the
	// same app, a session of another app, an unknown ref and a dead session all answer the same
	// NOT_FOUND, so a caller cannot probe which session holds a ref.
	for _, tc := range []struct{ sid, cid string }{
		{"ga", "cmd-b"},
		{"ga", "cmd-c"},
		{"gb", "cmd-a"},
		{"gc", "cmd-a"},
		{"ga", "no-such-command"},
		{"ga", ""},
		{"g-expired", "cmd-expired"},
		{"g-closed", "cmd-closed"},
		{"", "cmd-a"},
	} {
		_, err := do(t, f.sv.getCommand, "GET", "/?wait=0", req{actor: adminAll(), sid: tc.sid, cid: tc.cid})
		assertCode(t, err, httpx.CodeNotFound)
	}
	// A ref that does belong to the session, read by an admin scoped to another app, is a 403 - a
	// different answer from the 404 above, but only ever reachable for a session id the caller is
	// allowed to name at all.
	_, err := do(t, f.sv.getCommand, "GET", "/?wait=0", req{actor: adminApps("app2"), sid: "ga", cid: "cmd-a"})
	assertCode(t, err, httpx.CodeForbidden)
	if _, err = do(t, f.sv.getCommand, "GET", "/?wait=0", req{actor: adminApps("app1"), sid: "ga", cid: "cmd-a"}); err != nil {
		t.Fatalf("own app denied: %v", err)
	}
}

func TestGetCommandReportsTerminalStatesAndWaits(t *testing.T) {
	f := newFixture(t)
	f.session(t, "gs", "app1", "dev-a", "active", time.Hour)
	f.queue(t, "pend", "gs", "snapshot", "{}", "pending", f.stamp())
	f.queue(t, "done", "gs", "screenshot", "{}", "done", f.stamp())
	f.queue(t, "fail", "gs", "input", "{}", "failed", f.stamp())
	if _, err := f.db.Exec(`UPDATE debug_commands SET result_json='{"png":"abc"}' WHERE id='done'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec(`UPDATE debug_commands SET result_json='{"code":"UNAVAILABLE","message":"no surface"}' WHERE id='fail'`); err != nil {
		t.Fatal(err)
	}

	// A pending command with no wait reports pending and carries no result/error field.
	w, err := do(t, f.sv.getCommand, "GET", "/?wait=0", req{actor: adminAll(), sid: "gs", cid: "pend"})
	if err != nil {
		t.Fatal(err)
	}
	m := body(t, w)
	if m["id"] != "pend" || m["status"] != "pending" {
		t.Fatalf("pending poll = %v", m)
	}
	if _, ok := m["result"]; ok {
		t.Fatalf("pending poll leaked a result field: %v", m)
	}

	// Terminal states are returned immediately: result for success, error for failure, passed
	// through as JSON rather than re-encoded as a string.
	w, err = do(t, f.sv.getCommand, "GET", "/", req{actor: adminAll(), sid: "gs", cid: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if m = body(t, w); m["status"] != "done" {
		t.Fatalf("done poll = %v", m)
	} else if res, ok := m["result"].(map[string]any); !ok || res["png"] != "abc" {
		t.Fatalf("done result = %v", m["result"])
	}
	w, err = do(t, f.sv.getCommand, "GET", "/", req{actor: adminAll(), sid: "gs", cid: "fail"})
	if err != nil {
		t.Fatal(err)
	}
	m = body(t, w)
	if m["status"] != "failed" {
		t.Fatalf("failed poll = %v", m)
	}
	if _, ok := m["error"].(map[string]any); !ok {
		t.Fatalf("failed poll has no error object: %v", m)
	}
	if _, ok := m["result"]; ok {
		t.Fatalf("failed poll also carried result: %v", m)
	}

	// A wait bounds the long-poll and then reports the still-pending state: the CLI's --wait is a
	// deadline, not an error.
	start := time.Now()
	w, err = do(t, f.sv.getCommand, "GET", "/?wait=200ms", req{actor: adminAll(), sid: "gs", cid: "pend"})
	if err != nil {
		t.Fatal(err)
	}
	if body(t, w)["status"] != "pending" {
		t.Fatalf("waited poll = %v", body(t, w))
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Fatalf("wait=200ms returned after %v without polling", elapsed)
	}

	// A command that finishes during the wait is picked up on the next poll.
	f.queue(t, "wake", "gs", "inspect", "{}", "pending", f.stamp())
	wake := make(chan error, 1)
	go func() {
		r := httptest.NewRequest("GET", "/?wait=5s", nil)
		r = r.WithContext(httpx.WithActor(r.Context(), adminAll()))
		r.SetPathValue("id", "gs")
		r.SetPathValue("cmd", "wake")
		wake <- f.sv.getCommand(httptest.NewRecorder(), r)
	}()
	time.Sleep(120 * time.Millisecond)
	if _, err := f.db.Exec(`UPDATE debug_commands SET status='done', result_json='{"ok":true}' WHERE id='wake'`); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-wake:
		if err != nil {
			t.Fatalf("waited poll failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waited poll never woke")
	}

	// Bad waits are refused before any query runs.
	for _, q := range []string{"?wait=soon", "?wait=-1s", "?wait=30s", "?wait=25.001s", "?wait=1e3"} {
		_, err := do(t, f.sv.getCommand, "GET", "/"+q, req{actor: adminAll(), sid: "gs", cid: "pend"})
		assertCode(t, err, httpx.CodeInvalidArgument)
	}
}

func TestWaitTimeBoundsAndForms(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	set := func(v string) (time.Duration, error) {
		r.URL.RawQuery = "wait=" + v
		return waitTime(r)
	}
	if d, err := set(""); err != nil || d != 0 {
		t.Fatalf("absent wait = %v/%v", d, err)
	}
	for _, tc := range []struct {
		in   string
		want time.Duration
	}{{"100ms", 100 * time.Millisecond}, {"25s", 25 * time.Second}, {"5", 5 * time.Second}, {"0", 0}, {"0s", 0}, {"25", 25 * time.Second}} {
		d, err := set(tc.in)
		if err != nil {
			t.Fatalf("wait=%s: %v", tc.in, err)
		}
		if d != tc.want {
			t.Fatalf("wait=%s = %v, want %v", tc.in, d, tc.want)
		}
	}
	for _, in := range []string{"-1s", "-0.5s", "25.001s", "26s", "1h", "abc", "5x", "1e3", "ms", " 1s"} {
		if _, err := set(in); err == nil {
			t.Fatalf("wait=%s accepted", in)
		} else {
			assertCode(t, err, httpx.CodeInvalidArgument)
		}
	}
}

// TestPauseHonoursContext covers the sleep primitive both long-poll loops use: a vanished client
// is reported immediately, a passed deadline never sleeps, and a distant deadline is capped so a
// single poll cannot block the handler for the whole wait window.
func TestPauseHonoursContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := pause(ctx, time.Now().Add(time.Hour)); !errors.Is(err, context.Canceled) {
		t.Fatalf("pause with a canceled context = %v", err)
	}
	start := time.Now()
	if err := pause(context.Background(), time.Now().Add(-time.Second)); err != nil || time.Since(start) > 50*time.Millisecond {
		t.Fatalf("pause past its deadline = %v after %v", err, time.Since(start))
	}
	if err := pause(context.Background(), time.Now().Add(20*time.Millisecond)); err != nil {
		t.Fatalf("pause = %v", err)
	}
	start = time.Now()
	if err := pause(context.Background(), time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("pause = %v", err)
	}
	if d := time.Since(start); d > 400*time.Millisecond {
		t.Fatalf("pause slept %v; one poll must be capped at 100ms", d)
	}
}

// TestLongPollDisconnectLeavesNoState checks cleanup when the client goes away mid-poll: both
// long-poll loops stop at the context rather than at the (much longer) wait deadline, and the
// abandoned request consumes nothing from the queue.
func TestLongPollDisconnectLeavesNoState(t *testing.T) {
	f := newFixture(t)
	f.session(t, "dc", "app1", "dev-a", "active", time.Hour)

	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	disconnect := time.Now()
	if _, err := do(t, f.sv.next, "GET", "/?wait=25s", req{actor: device("dev-a"), ctx: ctx}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("next after disconnect: %v", err)
	}
	if elapsed := time.Since(disconnect); elapsed > 5*time.Second {
		t.Fatalf("next ignored the disconnect and ran %v into its 25s wait", elapsed)
	}
	// The dead request took nothing: a command queued afterwards is still delivered.
	f.queue(t, "dc-1", "dc", "tap", `{"ref":"e1"}`, "pending", addSeconds(f.stamp(), 1))
	w, err := do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")})
	if err != nil {
		t.Fatalf("next after a dead long-poll: %v", err)
	}
	if stringOf(body(t, w)["id"]) != "dc-1" {
		t.Fatalf("queue poisoned by the dead poll: %v", body(t, w))
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel2()
	f.queue(t, "dc-2", "dc", "snapshot", "{}", "pending", addSeconds(f.stamp(), 2))
	_, err = do(t, f.sv.getCommand, "GET", "/?wait=25s", req{actor: adminAll(), ctx: ctx2, sid: "dc", cid: "dc-2"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("getCommand after disconnect: %v", err)
	}
	if row, _ := f.command(t, "dc-2"); row.Status.String != "pending" {
		t.Fatalf("dead status poll left the command %q", row.Status.String)
	}
}

// ---------- next: device confinement ----------

func TestNextConfinesDeliveryToTheSessionOwner(t *testing.T) {
	f := newFixture(t)
	f.session(t, "na", "app1", "dev-a", "active", time.Hour)
	f.queue(t, "n1", "na", "tap", `{"ref":"e9"}`, "pending", f.stamp())

	// Another device polling its own queue finds nothing and cannot steal the pending command.
	_, err := do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-b")})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "n1"); row.Status.String != "pending" {
		t.Fatalf("foreign device consumed the command: %q", row.Status.String)
	}
	// A request with no device identity at all, or an admin identity in the device slot, is
	// treated the same way: the UPDATE is keyed on the authenticated device id.
	_, err = do(t, f.sv.next, "GET", "/?wait=0", req{actor: nil})
	assertCode(t, err, httpx.CodeNotFound)
	_, err = do(t, f.sv.next, "GET", "/?wait=0", req{actor: adminAll()})
	assertCode(t, err, httpx.CodeNotFound)
	// A malformed wait is refused before touching the queue.
	_, err = do(t, f.sv.next, "GET", "/?wait=nope", req{actor: device("dev-a")})
	assertCode(t, err, httpx.CodeInvalidArgument)

	w, err := do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")})
	if err != nil {
		t.Fatal(err)
	}
	m := body(t, w)
	if m["id"] != "n1" || m["sessionId"] != "na" || m["kind"] != "tap" {
		t.Fatalf("delivery = %v", m)
	}
	if args, ok := m["args"].(map[string]any); !ok || args["ref"] != "e9" {
		t.Fatalf("delivered args = %v", m["args"])
	}
	// Delivered is terminal for the queue: the same device polling again gets nothing, so a host
	// that crashed and restarted cannot replay a tap.
	_, err = do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "n1"); row.Status.String != "delivered" {
		t.Fatalf("status after a redelivery attempt = %q", row.Status.String)
	}
}

func TestNextStopsAtExpiryAndRevocation(t *testing.T) {
	f := newFixture(t)
	f.session(t, "nexp", "app1", "dev-a", "active", time.Hour)
	f.queue(t, "x1", "nexp", "snapshot", "{}", "pending", f.stamp())
	if _, err := do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")}); err != nil {
		t.Fatal(err)
	}
	f.queue(t, "x2", "nexp", "snapshot", "{}", "pending", addSeconds(f.stamp(), 1))

	// Close the session: whatever is still queued must never reach the device again, and the
	// device's poll reports "no command" rather than "session gone" (it must not learn app state).
	if _, err := do(t, f.sv.close, "POST", "/", req{actor: adminAll(), sid: "nexp"}); err != nil {
		t.Fatal(err)
	}
	_, err := do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "x2"); row.Status.String != "pending" {
		t.Fatalf("command delivered after close: %q", row.Status.String)
	}

	// The same holds for a session whose window elapsed on its own.
	f.session(t, "nexp2", "app1", "dev-a", "active", time.Hour)
	f.queue(t, "y1", "nexp2", "logs", "{}", "pending", f.stamp())
	f.advance(2 * time.Hour)
	_, err = do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "y1"); row.Status.String != "pending" {
		t.Fatalf("command delivered after expiry: %q", row.Status.String)
	}
}

// ---------- results: size bounds, single-writer guards, idempotency ----------

func TestResultRejectsForeignAndOversizedMessages(t *testing.T) {
	f := newFixture(t)
	f.session(t, "ra", "app1", "dev-a", "active", time.Hour)
	f.session(t, "rb", "app1", "dev-b", "active", time.Hour)
	f.queue(t, "r1", "ra", "screenshot", "{}", "delivered", f.stamp())
	f.queue(t, "r2", "ra", "snapshot", "{}", "pending", f.stamp())
	f.queue(t, "r3", "rb", "tap", "{}", "delivered", f.stamp())

	const fieldCap = 2 << 20 // the handler's per-field bound
	pad := fieldCap - len(`{"d":""}`)
	tooBig := `{"d":"` + strings.Repeat("A", pad+1) + `"}`
	justFits := `{"d":"` + strings.Repeat("A", pad) + `"}`

	// A device may not answer for another device's session, and the answer is the same 404 a
	// nonexistent session gives.
	_, err := do(t, f.sv.result, "POST", "/", req{actor: device("dev-b"), sid: "ra",
		body: `{"commandId":"r1","ok":true,"result":{"x":1}}`})
	assertCode(t, err, httpx.CodeNotFound)
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "nope", body: `{"commandId":"r1","ok":true}`})
	assertCode(t, err, httpx.CodeNotFound)
	_, err = do(t, f.sv.result, "POST", "/", req{actor: nil, sid: "ra", body: `{"commandId":"r1","ok":true}`})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "r1"); row.Status.String != "delivered" {
		t.Fatalf("a foreign write changed the command: %+v", row)
	}

	// A body over the wire limit (Route.MaxBody, applied by the api middleware) is reported by the
	// decoder as QUOTA, the same code the handler gives for an oversized payload.
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ra", maxBody: 64,
		body: `{"commandId":"r1","ok":true,"result":{"d":"` + strings.Repeat("A", 512) + `"}}`})
	assertCode(t, err, httpx.CodeQuota)

	// Payload-level bound: more than 2 MiB in either field is refused even though the framing
	// allowed the request through, and nothing is written.
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ra",
		body: `{"commandId":"r1","ok":true,"result":` + tooBig + `}`})
	assertCode(t, err, httpx.CodeQuota)
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ra",
		body: `{"commandId":"r1","ok":false,"error":` + tooBig + `}`})
	assertCode(t, err, httpx.CodeQuota)
	if row, _ := f.command(t, "r1"); row.Status.String != "delivered" || row.Result.Valid {
		t.Fatalf("an oversized result wrote state: %+v", row)
	}

	// A payload exactly at the cap is accepted and stored verbatim.
	if _, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ra",
		body: `{"commandId":"r1","ok":true,"result":` + justFits + `}`}); err != nil {
		t.Fatalf("payload at the size cap rejected: %v", err)
	}
	row, _ := f.command(t, "r1")
	if row.Status.String != "done" || row.Result.String != justFits {
		t.Fatalf("stored result mismatch: status=%q len=%d", row.Status.String, len(row.Result.String))
	}

	// Submitting the same command twice is refused; the first answer stands.
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ra",
		body: `{"commandId":"r1","ok":false,"error":{"code":"INTERNAL"}}`})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "r1"); row.Status.String != "done" || row.Result.String != justFits {
		t.Fatalf("a duplicate submit overwrote the result: %+v", row)
	}

	// A command that was never delivered cannot be answered, and a ref from another session of the
	// same device cannot be written through this session.
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ra",
		body: `{"commandId":"r2","ok":true,"result":{}}`})
	assertCode(t, err, httpx.CodeNotFound)
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-b"), sid: "rb",
		body: `{"commandId":"r1","ok":true,"result":{}}`})
	assertCode(t, err, httpx.CodeNotFound)
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-b"), sid: "rb",
		body: `{"commandId":"ghost","ok":true,"result":{}}`})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "r2"); row.Status.String != "pending" {
		t.Fatalf("undelivered command became %q", row.Status.String)
	}

	// Malformed envelopes never reach the database. The ok cases live in bounds_test.go, where the
	// reason each one is refused is pinned; these are the shapes that were already refused.
	for _, b := range []string{`[]`, `"r3"`, `{"commandId":"r3","extra":1}`, `{"commandId":"r3","ok":true,"result":{},"junk":1}`, `{bad`} {
		_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-b"), sid: "rb", body: b})
		assertCode(t, err, httpx.CodeInvalidArgument)
	}

	// A failure payload lands under status failed; ok:true with no payload stores JSON null.
	if _, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-b"), sid: "rb",
		body: `{"commandId":"r3","ok":false,"error":{"code":"UNAVAILABLE"}}`}); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.command(t, "r3"); row.Status.String != "failed" || row.Result.String != `{"code":"UNAVAILABLE"}` {
		t.Fatalf("failed result = %+v", row)
	}
	f.queue(t, "r4", "rb", "logs", "{}", "delivered", f.stamp())
	if _, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-b"), sid: "rb",
		body: `{"commandId":"r4","ok":true}`}); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.command(t, "r4"); row.Status.String != "done" || row.Result.String != "null" {
		t.Fatalf("empty result = %+v", row)
	}

	// Revocation stops the write path even for a command that was in flight.
	if _, err = do(t, f.sv.close, "POST", "/", req{actor: adminAll(), sid: "rb"}); err != nil {
		t.Fatal(err)
	}
	f.queue(t, "r5", "rb", "logs", "{}", "delivered", f.stamp())
	_, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-b"), sid: "rb",
		body: `{"commandId":"r5","ok":true,"result":{"a":1}}`})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "r5"); row.Status.String != "delivered" {
		t.Fatalf("a closed session accepted a result: %q", row.Status.String)
	}
}

// ---------- close: revocation is total, a second close is a 404, a lapsed session is closeable ----------

func TestCloseIsTotalAndIdempotent(t *testing.T) {
	f := newFixture(t)
	f.session(t, "ca", "app1", "dev-a", "active", time.Hour)
	f.session(t, "cb", "app2", "dev-a", "active", time.Hour)
	f.queue(t, "cq", "ca", "tap", `{"ref":"e1"}`, "pending", f.stamp())

	// A scoped admin cannot close a foreign session, and the refusal mutates nothing.
	_, err := do(t, f.sv.close, "POST", "/", req{actor: adminApps("app2"), sid: "ca"})
	assertCode(t, err, httpx.CodeForbidden)
	if f.sessionStatus(t, "ca") != "active" {
		t.Fatal("a foreign close revoked the session")
	}
	for _, sid := range []string{"ghost", ""} {
		_, err = do(t, f.sv.close, "POST", "/", req{actor: adminAll(), sid: sid})
		assertCode(t, err, httpx.CodeNotFound)
	}

	w, err := do(t, f.sv.close, "POST", "/", req{actor: adminAll(), sid: "ca"})
	if err != nil {
		t.Fatal(err)
	}
	if body(t, w)["closed"] != true {
		t.Fatalf("close response = %v", body(t, w))
	}
	if f.sessionStatus(t, "ca") != "revoked" {
		t.Fatalf("status after close = %q", f.sessionStatus(t, "ca"))
	}
	// Revocation is total but not destructive: no new commands, no status reads, no delivery, no
	// results, and whatever was queued when the operator closed the session keeps the state it had
	// (only a passed window retires a queue - see bounds_test.go).
	_, err = do(t, f.sv.close, "POST", "/", req{actor: adminAll(), sid: "ca"})
	assertCode(t, err, httpx.CodeNotFound)
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "ca", body: `{"kind":"tap"}`})
	assertCode(t, err, httpx.CodeNotFound)
	_, err = do(t, f.sv.getCommand, "GET", "/?wait=0", req{actor: adminAll(), sid: "ca", cid: "cq"})
	assertCode(t, err, httpx.CodeNotFound)
	_, err = do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")})
	assertCode(t, err, httpx.CodeNotFound)
	if row, _ := f.command(t, "cq"); row.Status.String != "pending" {
		t.Fatalf("queued command became %q after close", row.Status.String)
	}
	// Closing a session whose window merely lapsed is a different case, and closing it again after
	// that is not: TestLapsedWindowIsRecordedAndClosesAsRevoked pins both.
	// Another app's session is untouched.
	if f.sessionStatus(t, "cb") != "active" {
		t.Fatal("close leaked across sessions")
	}
}
