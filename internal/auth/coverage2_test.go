package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// This file raises statement coverage for branches the first-pass suites never reach:
// DB-failure -> INTERNAL mapping (via SQLite triggers and dropped tables, the same technique as
// internal/vault/coverage3_test.go), the busy/error predicates, malformed inputs, the preview
// session lifecycle, and the admin route handlers' guard rails. It adds no product code.

// cov2AssertInternal renders err through httpx and requires a non-leaking 500 INTERNAL, matching
// how errInternal-wrapped storage failures reach a client.
func cov2AssertInternal(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("expected a storage failure, got nil")
	}
	var p *httpx.Problem
	if errors.As(err, &p) && p.Code == httpx.CodeInvalidArgument {
		t.Fatalf("storage failure leaked as INVALID_ARGUMENT: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/tokens", nil)
	httpx.WriteError(rec, req, err)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 for %v", rec.Code, err)
	}
}

func cov2NewService(t *testing.T) (*Service, *testutil.Clock, *sql.DB) {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	return New(db, clk.Now), clk, db
}

// --- error predicates (auth.go) ----------------------------------------------

func TestCov2IsBusy(t *testing.T) {
	if isBusy(nil) {
		t.Error("isBusy(nil) = true, want false")
	}
	for _, m := range []string{"database is locked", "Database Table is Locked", "sqlite_busy: retry"} {
		if !isBusy(errors.New(m)) {
			t.Errorf("isBusy(%q) = false, want true", m)
		}
	}
	for _, m := range []string{"syntax error", "no such table", "constraint failed"} {
		if isBusy(errors.New(m)) {
			t.Errorf("isBusy(%q) = true, want false", m)
		}
	}
}

func TestCov2RetryBusyThenSuccessAndSentinels(t *testing.T) {
	s, _, _ := cov2NewService(t)
	ctx := context.Background()

	// A transient busy error is retried, then success is returned.
	var calls int
	err := s.retry(ctx, func() error {
		calls++
		if calls < 3 {
			return errors.New("database is locked")
		}
		return nil
	})
	if err != nil || calls != 3 {
		t.Fatalf("retry busy->success: err=%v calls=%d, want nil/3", err, calls)
	}

	// Sentinels short-circuit without retrying.
	if err := s.retry(ctx, func() error { return errNotRedeemable }); !errors.Is(err, errNotRedeemable) {
		t.Fatalf("retry sentinel: %v", err)
	}
	if err := s.retry(ctx, func() error { return errAlreadyExist }); !errors.Is(err, errAlreadyExist) {
		t.Fatalf("retry already-exist: %v", err)
	}

	// A non-busy error is returned unchanged.
	sentinel := errors.New("some other failure")
	if err := s.retry(ctx, func() error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("retry non-busy: %v", err)
	}

	// A persistently busy fn with a cancelled context gives up on ctx.Err().
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.retry(cctx, func() error { return errors.New("SQLITE_BUSY") }); !errors.Is(err, context.Canceled) {
		t.Fatalf("retry busy with cancelled ctx: %v, want context.Canceled", err)
	}
}

func TestCov2NewNilClockUsesRealTime(t *testing.T) {
	db := testutil.DB(t)
	s := New(db, nil) // now == nil branch installs time.Now().UTC()
	// The injected wall clock must produce a fresh, sane session timestamp.
	ctx := context.Background()
	if _, _, err := s.Bootstrap(ctx); err != nil {
		t.Fatalf("Bootstrap with default clock: %v", err)
	}
	var created string
	if err := db.QueryRow(`SELECT created_at FROM administrators`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if got := parseTimeOrZero(created); got.IsZero() || got.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("created_at = %q, want recent wall-clock time", created)
	}
}

func TestCov2SmallHelpers(t *testing.T) {
	// encodeJSON falls back to "[]" on an unmarshalable value.
	if got := encodeJSON(make(chan int)); got != "[]" {
		t.Errorf("encodeJSON(chan) = %q, want \"[]\"", got)
	}
	// decodeStringList tolerates invalid JSON, non-arrays and "null".
	for _, in := range []string{"not json", `{"a":1}`, "null", ""} {
		got := decodeStringList(in)
		if got == nil || len(got) != 0 {
			t.Errorf("decodeStringList(%q) = %v, want empty non-nil slice", in, got)
		}
	}
	// parseTimeOrZero returns the zero time for unparseable values.
	if !parseTimeOrZero("yesterday").IsZero() {
		t.Error("parseTimeOrZero(garbage) not zero")
	}
	// ClientIP falls back to the raw RemoteAddr when it carries no port.
	r := httptest.NewRequest(http.MethodGet, "/x", nil)
	r.RemoteAddr = "203.0.113.9" // no port -> SplitHostPort error
	if got := ClientIP(r); got != "203.0.113.9" {
		t.Errorf("ClientIP(no-port) = %q", got)
	}
	// bearerToken rejects schemes other than Bearer, single-word values and empty tokens.
	for _, h := range []string{"", "Bearer", "Basic abc", "bearer", "Bearer   ", "Token xyz"} {
		if tok, ok := bearerToken(h); ok || tok != "" {
			t.Errorf("bearerToken(%q) = (%q,%v), want (\"\",false)", h, tok, ok)
		}
	}
	// A mixed-case "BEARER" scheme still parses.
	if tok, ok := bearerToken("BEARER smush_adm_x"); !ok || tok != "smush_adm_x" {
		t.Errorf("bearerToken(BEARER ...) = (%q,%v)", tok, ok)
	}
}

// --- password / hash validation (password.go) --------------------------------

func TestCov2VerifyPasswordMalformedHashes(t *testing.T) {
	cases := []string{
		"$argon2id$v=19$m=0,t=3,p=2$AAAA$AAAA", // zero params
		"$argon2id$v=19$m=65536,t=0,p=2$AAAA$AAAA",
		"$argon2id$v=19$m=65536,t=3,p=0$AAAA$AAAA",
		"$argon2id$v=19$m=65536,t=3,p=2$!!!!$AAAA", // salt not base64
		"$argon2id$v=19$m=65536,t=3,p=2$AAAA$!!!!", // digest not base64
		"$argon2id$v=19$m=65536,t=3,p=2$$AAAA",     // empty salt
	}
	for _, h := range cases {
		if VerifyPassword(h, "anything") {
			t.Errorf("VerifyPassword accepted malformed hash %q", h)
		}
	}
	// HashPassword/SetPassword reject the storage failure path via a blocked UPDATE.
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, "")
	if _, err := db.Exec(`CREATE TRIGGER cov2_pw_block BEFORE UPDATE ON administrators
		BEGIN SELECT RAISE(ABORT, 'cov2 update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	err := s.SetPassword(ctx, AdminUsername, testPW)
	cov2AssertInternal(t, err)
	if !strings.Contains(err.Error(), "auth: set password") {
		t.Errorf("SetPassword error = %v, want it to name the op", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov2_pw_block`); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPassword(ctx, AdminUsername, testPW); err != nil {
		t.Fatalf("SetPassword after trigger drop: %v", err)
	}
}

// --- session lifecycle DB failures (session.go) ------------------------------

func TestCov2SessionCreateFailuresMapToInternal(t *testing.T) {
	ctx := context.Background()
	s, _, db := newTestService(t)
	adminID, _ := setupAdmin(t, s, db, testPW)
	if _, err := db.Exec(`CREATE TRIGGER cov2_sess_block BEFORE INSERT ON admin_sessions
		BEGIN SELECT RAISE(ABORT, 'cov2 insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	// Login reaches the session insert with a valid password, then the write fails.
	if _, _, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1"); err == nil || !strings.Contains(err.Error(), "auth: create session") {
		t.Fatalf("Login create-session failure = %v, want auth: create session", err)
	}
	if _, _, err := s.MintSession(ctx, adminID, []string{"dev"}, time.Minute); err == nil || !strings.Contains(err.Error(), "auth: create session") {
		t.Fatalf("MintSession create-session failure = %v", err)
	}
	if _, _, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-a", time.Minute); err == nil || !strings.Contains(err.Error(), "auth: create session") {
		t.Fatalf("MintPreviewSession create-session failure = %v", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov2_sess_block`); err != nil {
		t.Fatal(err)
	}
}

func TestCov2LogoutMapsDeleteFailure(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)
	cookie, _, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_del_block BEFORE DELETE ON admin_sessions
		BEGIN SELECT RAISE(ABORT, 'cov2 delete blocked'); END`); err != nil {
		t.Fatal(err)
	}
	cov2AssertInternal(t, s.Logout(ctx, cookie))
	if _, err := db.Exec(`DROP TRIGGER cov2_del_block`); err != nil {
		t.Fatal(err)
	}
	if err := s.Logout(ctx, cookie); err != nil {
		t.Fatalf("Logout after trigger drop: %v", err)
	}
}

func TestCov2ActorForSessionLookupAndTouchFailures(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)
	cookie, _, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	// Touch (last_seen_at) failure surfaces as INTERNAL.
	if _, err := db.Exec(`CREATE TRIGGER cov2_touch_block BEFORE UPDATE ON admin_sessions
		BEGIN SELECT RAISE(ABORT, 'cov2 touch blocked'); END`); err != nil {
		t.Fatal(err)
	}
	cov2AssertInternal(t, mustErr(s.AuthenticateRequest(cookieReq(http.MethodGet, "/auth/me", cookie))))
	if _, err := db.Exec(`DROP TRIGGER cov2_touch_block`); err != nil {
		t.Fatal(err)
	}
	// A lookup failure (missing table) surfaces as INTERNAL, distinct from an unknown session.
	if _, err := db.Exec(`DROP TABLE admin_sessions`); err != nil {
		t.Fatal(err)
	}
	cov2AssertInternal(t, mustErr(s.AuthenticateRequest(cookieReq(http.MethodGet, "/auth/me", cookie))))
}

func mustErr(_ *httpx.Actor, err error) error { return err }

// --- preview sessions (session.go) -------------------------------------------

func TestCov2PreviewGuards(t *testing.T) {
	s, _, _ := cov2NewService(t)
	ctx := context.Background()
	// PreviewSessionID on a nil request never panics.
	if id, ok := s.PreviewSessionID(nil); ok || id != "" {
		t.Errorf("PreviewSessionID(nil) = (%q,%v), want (\"\",false)", id, ok)
	}
	// A request without the session cookie is not bound.
	if id, ok := s.PreviewSessionID(httptest.NewRequest(http.MethodGet, "/x", nil)); ok || id != "" {
		t.Errorf("PreviewSessionID(no cookie) = (%q,%v)", id, ok)
	}
	// RevokePreviewSessions of an unknown id and of the empty id are no-ops.
	if err := s.RevokePreviewSessions(ctx, ""); err != nil {
		t.Errorf("RevokePreviewSessions(\"\") = %v", err)
	}
	if err := s.RevokePreviewSessions(ctx, "no-such-preview"); err != nil {
		t.Errorf("RevokePreviewSessions(unknown) = %v", err)
	}
}

func TestCov2MintPreviewSessionParamGuards(t *testing.T) {
	s, _, _ := cov2NewService(t)
	ctx := context.Background()
	cases := [][4]string{
		{"", "app", "prev", ""}, // empty admin
		{"adm", "", "prev", ""}, // empty app
		{"adm", "app", "", ""},  // empty preview
	}
	for _, c := range cases {
		if _, _, err := s.MintPreviewSession(ctx, c[0], c[1], c[2], time.Minute); codeOf(t, err) != httpx.CodeInvalidArgument {
			t.Errorf("MintPreviewSession(%q,%q,%q) = %v, want INVALID_ARGUMENT", c[0], c[1], c[2], err)
		}
	}
	for _, ttl := range []time.Duration{0, -time.Minute, 2*time.Hour + time.Second} {
		if _, _, err := s.MintPreviewSession(ctx, "adm", "app", "prev", ttl); codeOf(t, err) != httpx.CodeInvalidArgument {
			t.Errorf("MintPreviewSession ttl=%v = %v, want INVALID_ARGUMENT", ttl, err)
		}
	}
}

func TestCov2PreviewBindingExpiryAndRevocation(t *testing.T) {
	s, clk, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)
	cookie, _, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-a", 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// In-memory binding expired: authenticate fails closed and drops the session row.
	clk.Advance(31 * time.Minute)
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/x", cookie)); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("expired preview binding = %v, want UNAUTHENTICATED", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM admin_sessions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("admin_sessions rows = %d (err %v), want 0 after binding expiry", n, err)
	}
}

// preview_sessions DB rows exercising the status/expiry checks in actorForSession.
func TestCov2ActorForSessionConsultsPreviewSessionRow(t *testing.T) {
	s, clk, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)
	if _, err := db.Exec(`INSERT INTO apps (id, app_key, slug, display_name, status, created_at, updated_at)
		VALUES ('app-a','com.a','a','A','active',?,?)`, "2026-01-02T03:04:05Z", "2026-01-02T03:04:05Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO preview_sessions (id, app_id, generation, profile, status, created_at, expires_at)
		VALUES ('prev-a','app-a',1,'watch','active',?,?)`, "2026-01-02T03:04:05Z", "2099-01-02T03:04:05Z"); err != nil {
		t.Fatal(err)
	}
	cookie, _, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-a", 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// A live, active preview_session row keeps the session usable and scoped to the app.
	a, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/x", cookie))
	if err != nil || a == nil || !a.Session {
		t.Fatalf("active preview row authenticate: actor=%v err=%v", a, err)
	}
	if len(a.AppIDs) != 1 || a.AppIDs[0] != "app-a" {
		t.Errorf("AppIDs = %v, want [app-a]", a.AppIDs)
	}
	// Closing the preview session revokes the bound admin session.
	if _, err := db.Exec(`UPDATE preview_sessions SET status = 'closed' WHERE id = 'prev-a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/x", cookie)); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("closed preview row = %v, want UNAUTHENTICATED", err)
	}

	// A missing preview_sessions row (ErrNoRows) is distinct from a storage failure: actorForSession
	// only consults the row when present, so the still-valid in-memory binding keeps the session
	// usable (scoped to the app). This pins that asymmetry against the INTERNAL path below.
	cookie2, _, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-b", 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	if a, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/x", cookie2)); err != nil || a == nil {
		t.Fatalf("absent preview row (ErrNoRows): actor=%v err=%v, want an accepted session", a, err)
	}
	// Re-mint, then break the table so the lookup returns a real driver error -> INTERNAL.
	cookie3, _, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-c", 30*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE preview_sessions`); err != nil {
		t.Fatal(err)
	}
	cov2AssertInternal(t, mustErr(s.AuthenticateRequest(cookieReq(http.MethodGet, "/x", cookie3))))
}

func TestCov2RevokePreviewSessionsMapsDeleteFailure(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)
	if _, _, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-a", time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_pv_del BEFORE DELETE ON admin_sessions
		BEGIN SELECT RAISE(ABORT, 'cov2 preview delete blocked'); END`); err != nil {
		t.Fatal(err)
	}
	cov2AssertInternal(t, s.RevokePreviewSessions(ctx, "prev-a"))
	if _, err := db.Exec(`DROP TRIGGER cov2_pv_del`); err != nil {
		t.Fatal(err)
	}
}

// --- token DB failures (tokens.go) -------------------------------------------

func TestCov2BootstrapCountFailureMapsToInternal(t *testing.T) {
	s, _, db := newTestService(t)
	if _, err := db.Exec(`DROP TABLE administrators`); err != nil {
		t.Fatal(err)
	}
	_, created, err := s.Bootstrap(context.Background())
	if created {
		t.Fatal("Bootstrap reported created after a count failure")
	}
	cov2AssertInternal(t, err)
}

func TestCov2BootstrapWriteFailureMapsToInternal(t *testing.T) {
	s, _, db := newTestService(t)
	if _, err := db.Exec(`CREATE TRIGGER cov2_adm_block BEFORE INSERT ON administrators
		BEGIN SELECT RAISE(ABORT, 'cov2 admin insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Bootstrap(context.Background())
	cov2AssertInternal(t, err)
	if _, err := db.Exec(`DROP TRIGGER cov2_adm_block`); err != nil {
		t.Fatal(err)
	}
}

func TestCov2RedeemBootstrapWriteFailure(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	token, _, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_tok_upd BEFORE UPDATE ON admin_tokens
		BEGIN SELECT RAISE(ABORT, 'cov2 redeem blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = s.RedeemBootstrap(ctx, token, "cli")
	cov2AssertInternal(t, err)
	if _, err := db.Exec(`DROP TRIGGER cov2_tok_upd`); err != nil {
		t.Fatal(err)
	}
}

func TestCov2CreateTokenFailures(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)

	// Lookup of the owning admin fails at the DB level (not a missing row) -> INTERNAL.
	if _, err := db.Exec(`DROP TABLE administrators`); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateToken(ctx, adminID, "ci", []string{"dev"}, nil, 0)
	cov2AssertInternal(t, err)
}

func TestCov2CreateTokenInsertFailure(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)
	if _, err := db.Exec(`CREATE TRIGGER cov2_tok_ins BEFORE INSERT ON admin_tokens
		BEGIN SELECT RAISE(ABORT, 'cov2 token insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateToken(ctx, adminID, "ci", []string{"dev"}, nil, 0)
	cov2AssertInternal(t, err)
	if _, err := db.Exec(`DROP TRIGGER cov2_tok_ins`); err != nil {
		t.Fatal(err)
	}
}

func TestCov2ListTokensErrors(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)

	// A row with a NULL admin_id cannot be scanned into the token struct -> INTERNAL.
	if _, err := db.Exec(`INSERT INTO admin_tokens
		(id, token_hash, admin_id, kind, label, scopes, app_ids, created_at)
		VALUES ('damaged','hash-dam',NULL,'cli','l','[]','[]','2026-01-02T03:04:05Z')`); err != nil {
		t.Fatal(err)
	}
	_, err := s.ListTokens(ctx)
	cov2AssertInternal(t, err)
	if _, err := db.Exec(`DELETE FROM admin_tokens WHERE id = 'damaged'`); err != nil {
		t.Fatal(err)
	}

	// A missing table fails the query itself -> INTERNAL.
	if _, err := db.Exec(`DROP TABLE admin_tokens`); err != nil {
		t.Fatal(err)
	}
	_, err = s.ListTokens(ctx)
	cov2AssertInternal(t, err)
}

func TestCov2RevokeTokenFailure(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)
	tok, err := s.CreateToken(ctx, adminID, "ci", []string{"dev"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = tok
	var id string
	if err := db.QueryRow(`SELECT id FROM admin_tokens WHERE kind='cli' AND label='ci'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_rev_block BEFORE UPDATE ON admin_tokens
		BEGIN SELECT RAISE(ABORT, 'cov2 revoke blocked'); END`); err != nil {
		t.Fatal(err)
	}
	cov2AssertInternal(t, s.RevokeToken(ctx, id))
	if _, err := db.Exec(`DROP TRIGGER cov2_rev_block`); err != nil {
		t.Fatal(err)
	}
}

func TestCov2ActorForTokenLookupFailureAndShortToken(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	// Exactly the prefix length is rejected before the DB is consulted.
	if _, err := s.actorForToken(ctx, TokenPrefix, "127.0.0.1"); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("short token = %v, want UNAUTHENTICATED", err)
	}
	setupAdmin(t, s, db, testPW)
	if _, err := db.Exec(`DROP TABLE admin_tokens`); err != nil {
		t.Fatal(err)
	}
	cov2AssertInternal(t, mustErr(s.actorForToken(ctx, TokenPrefix+strings.Repeat("A", 43), "127.0.0.1")))
}

// --- admin route handlers (routes.go) ----------------------------------------

func TestCov2HandleMeGuards(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()

	// No actor in context: the handler refuses rather than trusting the caller.
	req := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	if err := s.handleMe(httptest.NewRecorder(), req); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("handleMe no-actor = %v", err)
	}

	// An actor whose admin row is gone yields UNAUTHENTICATED, not 404.
	adminID, _ := setupAdmin(t, s, db, testPW)
	actorCtx := httpx.WithActor(context.Background(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "ghost-admin"})
	req = httptest.NewRequest(http.MethodGet, "/auth/me", nil).WithContext(actorCtx)
	if err := s.handleMe(httptest.NewRecorder(), req); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("handleMe unknown admin = %v", err)
	}

	// A storage failure while resolving the admin surfaces as INTERNAL.
	actorCtx = httpx.WithActor(context.Background(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: adminID})
	if _, err := db.Exec(`DROP TABLE administrators`); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/auth/me", nil).WithContext(actorCtx)
	cov2AssertInternal(t, s.handleMe(httptest.NewRecorder(), req))
	_ = ctx
}

func TestCov2HandleListTokens(t *testing.T) {
	s, _, _ := cov2NewService(t)
	// No tokens yet -> the empty result renders as [], never null.
	rec := httptest.NewRecorder()
	if err := s.handleListTokens(rec, httptest.NewRequest(http.MethodGet, "/admin/tokens", nil)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rec.Body.String(), `"items":[]`) {
		t.Errorf("empty list body = %s, want items:[]", rec.Body)
	}
}

func TestCov2HandleListTokensError(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, testPW)
	if _, err := db.Exec(`DROP TABLE admin_tokens`); err != nil {
		t.Fatal(err)
	}
	err := s.handleListTokens(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/admin/tokens", nil))
	cov2AssertInternal(t, err)
}

func TestCov2HandleCreateTokenGuards(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)

	// Missing actor.
	if err := s.handleCreateToken(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/admin/tokens", nil)); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatal("handleCreateToken no-actor accepted")
	}

	actorCtx := httpx.WithActor(ctx, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin", Scopes: []string{"admin"}})
	// Negative TTL is rejected outright.
	bad := httptest.NewRequest(http.MethodPost, "/admin/tokens", strings.NewReader(`{"label":"ci","scopes":["dev"],"ttlSeconds":-5}`))
	bad = bad.WithContext(actorCtx)
	if err := s.handleCreateToken(httptest.NewRecorder(), bad); codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("negative ttl = %v, want INVALID_ARGUMENT", err)
	}
	// Malformed body.
	mal := httptest.NewRequest(http.MethodPost, "/admin/tokens", strings.NewReader(`{bad`))
	mal = mal.WithContext(actorCtx)
	if err := s.handleCreateToken(httptest.NewRecorder(), mal); codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("malformed body = %v, want INVALID_ARGUMENT", err)
	}
}

func TestCov2HandleRevokeTokenError(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)
	if _, err := s.CreateToken(ctx, adminID, "ci", []string{"dev"}, nil, 0); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := db.QueryRow(`SELECT id FROM admin_tokens WHERE kind='cli' AND label='ci'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_rt BEFORE UPDATE ON admin_tokens
		BEGIN SELECT RAISE(ABORT, 'cov2 revoke blocked'); END`); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/admin/tokens/"+id+"/revoke", nil)
	r.SetPathValue("id", id)
	err := s.handleRevokeToken(httptest.NewRecorder(), r.WithContext(ctx))
	cov2AssertInternal(t, err)
}

// --- login + token DB failures (session.go Login, routes handleLogin) --------

func TestCov2LoginPasswordLookupFailure(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)
	// Drop the table so passwordHashOf returns a raw lookup error (not ErrNoRows).
	if _, err := db.Exec(`DROP TABLE administrators`); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1")
	cov2AssertInternal(t, err)
}

func TestCov2CreateTokenAdminNotFound(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, testPW)
	if _, err := s.CreateToken(context.Background(), "missing-admin", "ci", []string{"dev"}, nil, 0); codeOf(t, err) != httpx.CodeNotFound {
		t.Fatalf("unknown admin = %v, want NOT_FOUND", err)
	}
}
