package registry

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// cov2Handler picks one handler out of Routes() so a test can invoke it without
// the api middleware, exercising the in-handler dev-scope guard (routes.go).
func cov2Handler(t *testing.T, routes []httpx.Route, method, pattern string) httpx.HandlerFunc {
	t.Helper()
	for _, rt := range routes {
		if rt.Method == method && rt.Pattern == pattern {
			return rt.Handler
		}
	}
	t.Fatalf("no route %s %s", method, pattern)
	return nil
}

// cov2ActorReq builds a request whose context carries the given actor, exactly as
// the api middleware would attach it (docs/ARCHITECTURE.md §4). A nil actor means
// "unset", which httpx.ActorFrom reads back as anonymous.
func cov2ActorReq(t *testing.T, actor *httpx.Actor, method, target, body string) *http.Request {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, reader)
	if actor != nil {
		req = req.WithContext(httpx.WithActor(req.Context(), actor))
	}
	return req
}

// New must tolerate a nil clock by defaulting to real UTC wall time (B-01 stamping).
func TestNewDefaultsNilClock(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, nil)
	if svc.now == nil {
		t.Fatal("New(db, nil) left the clock nil; Create would panic")
	}
	ctx := context.Background()
	app, err := svc.Create(ctx, "com.example.nilnow", "Nil Now", "", false)
	if err != nil {
		t.Fatalf("Create with the default clock: %v", err)
	}
	// The default clock stamps real wall time, so the row sits at ~now, not the
	// fake 2026 epoch the other fixtures use.
	elapsed := time.Since(app.CreatedAt)
	if elapsed < -5*time.Second || elapsed > 5*time.Minute {
		t.Errorf("createdAt = %v, want within the last few minutes (real clock), elapsed=%v", app.CreatedAt, elapsed)
	}
	if app.UpdatedAt.IsZero() || !app.UpdatedAt.Equal(app.CreatedAt) {
		t.Errorf("updatedAt = %v, want it to equal createdAt %v on creation", app.UpdatedAt, app.CreatedAt)
	}
}

// A read failure at the duplicate-key probe (not just "no rows") must map to
// INTERNAL rather than being mistaken for an absent app (registry: <driver err>).
func TestCreateProbeReadFailureIsInternal(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := svc.Create(ctx, "com.example.cancelled", "Cancelled", "", false)
	if err == nil {
		t.Fatal("Create on a cancelled context succeeded")
	}
	if code := problemCode(err); code != httpx.CodeInternal {
		t.Fatalf("Create cancelled code = %s, want INTERNAL (%v)", code, err)
	}
	if !strings.Contains(err.Error(), "registry:") {
		t.Errorf("error = %v, want the registry-prefixed diagnosis", err)
	}
	// No row was inserted: the failure happened before the INSERT statement.
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM apps`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("apps rows = %d, want 0 after a pre-insert failure", n)
	}
}

// A lost Create race surfaces as CONFLICT, not INTERNAL: the driver's UNIQUE
// violation text is recognised and turned into the same problem a duplicate probe
// would produce (B-01 one row per appId).
func TestCreateUniqueRaceMapsToConflict(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TRIGGER cov2_race BEFORE INSERT ON apps
		BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: apps.app_key'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(`DROP TRIGGER cov2_race`); err != nil {
			t.Fatal(err)
		}
	}()

	_, err := svc.Create(ctx, "com.example.racedup", "Raced", "", false)
	if code := problemCode(err); code != httpx.CodeConflict {
		t.Fatalf("Create over a UNIQUE-violating trigger = %s, want CONFLICT (%v)", code, err)
	}
	if !isUniqueErr(err) && !isConflict(err) {
		t.Errorf("error %v should be recognised as a conflict", err)
	}
}

// An INSERT failure that is not a UNIQUE violation (a CHECK, a full disk, an
// arbitrary abort) must be reported as INTERNAL, keeping the raw diagnosis
// server-side while the client sees a generic internal error.
func TestCreateInsertFailureIsInternal(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx := context.Background()
	if _, err := db.Exec(`CREATE TRIGGER cov2_boom BEFORE INSERT ON apps
		BEGIN SELECT RAISE(ABORT, 'cov2 disk on fire'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(`DROP TRIGGER cov2_boom`); err != nil {
			t.Fatal(err)
		}
	}()

	_, err := svc.Create(ctx, "com.example.boom", "Boom", "", false)
	if code := problemCode(err); code != httpx.CodeInternal {
		t.Fatalf("Create over a non-UNIQUE trigger = %s, want INTERNAL (%v)", code, err)
	}
	if !strings.Contains(err.Error(), "registry: create:") {
		t.Errorf("error = %v, want the create-stage diagnosis", err)
	}
	// The driver text is for the server, not the wire: WriteError must not echo it.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/apps", nil)
	httpx.WriteError(rec, req, err)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, "disk on fire") || strings.Contains(body, "com.example.boom") {
		t.Errorf("internal detail echoed to the client: %s", body)
	}
}

// EnsureByKey must distinguish "the app is absent" (create it) from "the lookup
// broke" (surface it): a non-NOT_FOUND error from Get aborts immediately instead
// of racing into a create against a broken store (B-04).
func TestEnsureByKeyPropagatesNonNotFoundGetError(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := svc.EnsureByKey(ctx, "com.example.broken", "Broken", false)
	if err == nil {
		t.Fatal("EnsureByKey on a broken store succeeded")
	}
	if isNotFound(err) {
		t.Fatalf("EnsureByKey mis-read a read failure as NOT_FOUND: %v", err)
	}
	// Get's raw driver/context error is returned unmapped; the api layer renders
	// it by error class (a cancelled context is not a 404 and leaks no detail).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/apps/com.example.broken", nil)
	httpx.WriteError(rec, req, err)
	if rec.Code == http.StatusNotFound {
		t.Errorf("status = %d, a read failure must not render as NOT_FOUND", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, "com.example.broken") || strings.Contains(body, "canceled") {
		t.Errorf("raw error leaked to the client: %s", body)
	}
}

// EnsureByKey that loses the create race (a UNIQUE-violating INSERT) retries the
// read exactly once and returns the winner's row rather than surfacing CONFLICT.
func TestEnsureByKeyRacingCreateRefallsToGet(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx := context.Background()
	// The trigger blocks the INSERT, so the retry Get still finds no row and
	// reports NOT_FOUND: the key point is that a CONFLICT from Create is caught
	// and turned into a re-read instead of bubbling up.
	if _, err := db.Exec(`CREATE TRIGGER cov2_race2 BEFORE INSERT ON apps
		BEGIN SELECT RAISE(ABORT, 'UNIQUE constraint failed: apps.app_key'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(`DROP TRIGGER cov2_race2`); err != nil {
			t.Fatal(err)
		}
	}()

	_, err := svc.EnsureByKey(ctx, "com.example.race2", "Race2", false)
	// Either the retried Get finds the row (nil err) or the race never landed
	// (NOT_FOUND); both are acceptable. A CONFLICT bubbling up would be wrong.
	if code := problemCode(err); code == httpx.CodeConflict {
		t.Fatalf("EnsureByKey leaked CONFLICT from the lost race: %v", err)
	}
	if err != nil && !isNotFound(err) {
		t.Fatalf("EnsureByKey = %v, want NOT_FOUND (re-read found no row) or nil", err)
	}
}

// Get's scan error branch (a read that is neither a found row nor ErrNoRows) must
// return the raw error, not fabricate NOT_FOUND.
func TestGetReadFailureIsNotMistakenForNotFound(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := svc.Get(ctx, "com.example.anything")
	if err == nil {
		t.Fatal("Get on a cancelled context succeeded")
	}
	if code := problemCode(err); code == httpx.CodeNotFound {
		t.Fatalf("Get mapped a read failure to NOT_FOUND: %v", err)
	}
	// It is returned unmapped (no Problem wrapper) — the api layer turns it into a 500.
	if p := problemCode(err); p != "" {
		t.Errorf("Get returned an unexpected problem code %q (%v)", p, err)
	}
}

// List must fail closed on a query error and on a damaged row: neither a broken
// store nor a hand-corrupted column may be silently dropped from the page.
func TestListFailuresAreReported(t *testing.T) {
	t.Run("query error", func(t *testing.T) {
		db := testutil.DB(t)
		svc := New(db, testutil.NewClock().Now)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := svc.List(ctx)
		if code := problemCode(err); code != httpx.CodeInternal {
			t.Fatalf("List cancelled code = %s, want INTERNAL (%v)", code, err)
		}
		if !strings.Contains(err.Error(), "registry: list:") {
			t.Errorf("error = %v, want the list-stage diagnosis", err)
		}
	})
	t.Run("damaged row", func(t *testing.T) {
		db := testutil.DB(t)
		svc := New(db, testutil.NewClock().Now)
		ctx := context.Background()
		if _, err := svc.Create(ctx, "com.example.damaged", "Damaged", "", false); err != nil {
			t.Fatal(err)
		}
		// SQLite stores the column untyped; a garbage is_launcher must break the
		// scan instead of being read as zero/false.
		if _, err := db.Exec(`UPDATE apps SET is_launcher = 'not-a-number'`); err != nil {
			t.Fatal(err)
		}
		apps, err := svc.List(ctx)
		if err == nil {
			t.Fatalf("List over a damaged row succeeded: %+v", apps)
		}
		if apps != nil {
			t.Errorf("List returned %+v alongside an error", apps)
		}
	})
}

// Archive's UPDATE failure must surface as INTERNAL and must not flip the status:
// an app a device is still running cannot be half-archived (AC-06).
func TestArchiveUpdateFailureIsInternal(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	ctx := context.Background()
	if _, err := svc.Create(ctx, "com.example.blockarch", "BlockArch", "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_block_update BEFORE UPDATE ON apps
		BEGIN SELECT RAISE(ABORT, 'cov2 update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(`DROP TRIGGER cov2_block_update`); err != nil {
			t.Fatal(err)
		}
	}()

	err := svc.Archive(ctx, "com.example.blockarch")
	if code := problemCode(err); code != httpx.CodeInternal {
		t.Fatalf("Archive over a blocked update = %s, want INTERNAL (%v)", code, err)
	}
	if !strings.Contains(err.Error(), "registry: archive:") {
		t.Errorf("error = %v, want the archive-stage diagnosis", err)
	}
	// The row stays active: a failed archive must not hide the app from sync.
	var status string
	if err := db.QueryRow(`SELECT status FROM apps WHERE app_key='com.example.blockarch'`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != StatusActive {
		t.Errorf("status = %s after a failed archive, want %s", status, StatusActive)
	}
}

// Every dev route fails closed when the handler is reached without a wrapped
// middleware: the in-handler devActor guard rejects a wrong actor kind and an
// admin token lacking the dev scope, even though the api layer should have stopped
// them first (defense in depth, API-01).
func TestHandlerDevScopeGuardFailsClosed(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	routes := Routes(svc)

	badActors := map[string]*httpx.Actor{
		"anonymous": {Kind: httpx.ActorAnonymous},
		"device":    {Kind: httpx.ActorDevice, ID: "dev-1"},
		"admin-no-dev": {Kind: httpx.ActorAdmin, ID: "a",
			Scopes: []string{"logs.read"}},
	}
	cases := []struct {
		method, pattern, target string
		body                    string
	}{
		{http.MethodGet, "/apps", "/api/v1/apps", ""},
		{http.MethodPost, "/apps", "/api/v1/apps", `{"appId":"com.example.sneak","name":"Sneak"}`},
		{http.MethodGet, "/apps/{id}", "/api/v1/apps/anything", ""},
		{http.MethodPost, "/apps/{id}/archive", "/api/v1/apps/anything/archive", ""},
	}
	for _, tc := range cases {
		h := cov2Handler(t, routes, tc.method, tc.pattern)
		for name, actor := range badActors {
			rec := httptest.NewRecorder()
			err := h(rec, cov2ActorReq(t, actor, tc.method, tc.target, tc.body))
			if err == nil {
				t.Fatalf("%s with actor %s: handler accepted an unauthorised caller", tc.pattern, name)
			}
			want := httpx.CodeUnauthenticated
			if actor.Kind == httpx.ActorAdmin {
				want = httpx.CodeForbidden // admin without the dev scope is forbidden, not unauthenticated
			}
			if code := problemCode(err); code != want {
				t.Errorf("%s with actor %s: code = %s, want %s (%v)", tc.pattern, name, code, want, err)
			}
		}
	}

	// The archive handler propagates Archive's error (unknown app -> NOT_FOUND).
	rec := httptest.NewRecorder()
	err := cov2Handler(t, routes, http.MethodPost, "/apps/{id}/archive")(
		rec, cov2ActorReq(t, devActorOf(), http.MethodPost, "/api/v1/apps/nope/archive", ""))
	if code := problemCode(err); code != httpx.CodeNotFound {
		t.Errorf("archive unknown: code = %s, want NOT_FOUND (%v)", code, err)
	}

	// handleList propagates List's read failure.
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	lreq := httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil).WithContext(
		httpx.WithActor(cctx, devActorOf()))
	err = cov2Handler(t, routes, http.MethodGet, "/apps")(httptest.NewRecorder(), lreq)
	if code := problemCode(err); code != httpx.CodeInternal {
		t.Errorf("handleList on a broken store: code = %s, want INTERNAL (%v)", code, err)
	}
}

// The devActor guard accepts the dev scope and the admin superscope.
func TestHandlerDevScopeGuardAccepts(t *testing.T) {
	db := testutil.DB(t)
	svc := New(db, testutil.NewClock().Now)
	routes := Routes(svc)
	h := cov2Handler(t, routes, http.MethodGet, "/apps")
	for _, actor := range []*httpx.Actor{
		{Kind: httpx.ActorAdmin, ID: "a", Scopes: []string{"dev"}},
		{Kind: httpx.ActorAdmin, ID: "root", Scopes: []string{"admin"}},
	} {
		rec := httptest.NewRecorder()
		if err := h(rec, cov2ActorReq(t, actor, http.MethodGet, "/api/v1/apps", "")); err != nil {
			t.Errorf("handleList rejected scopes %v: %v", actor.Scopes, err)
		}
	}
}
