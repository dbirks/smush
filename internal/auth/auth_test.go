package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

const testPW = "correct-horse-battery-staple"

// testStart is testutil.NewClock's base time.
var testStart = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func newTestService(t *testing.T) (*Service, *testutil.Clock, *sql.DB) {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	return New(db, clk.Now), clk, db
}

// setupAdmin performs first-run bootstrap, redeems the one-time token and sets a password.
func setupAdmin(t *testing.T, s *Service, db *sql.DB, pw string) (adminID, cliToken string) {
	t.Helper()
	ctx := context.Background()
	token, created, err := s.Bootstrap(ctx)
	if err != nil || !created {
		t.Fatalf("Bootstrap()=%q,%v,%v", token, created, err)
	}
	cliToken, err = s.RedeemBootstrap(ctx, token, "test-cli")
	if err != nil {
		t.Fatalf("RedeemBootstrap: %v", err)
	}
	if pw != "" {
		if err := s.SetPassword(ctx, AdminUsername, pw); err != nil {
			t.Fatalf("SetPassword: %v", err)
		}
	}
	if err := db.QueryRow(`SELECT id FROM administrators WHERE username = ?`, AdminUsername).Scan(&adminID); err != nil {
		t.Fatalf("admin id: %v", err)
	}
	return adminID, cliToken
}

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

func bearerReq(method, target, token string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func cookieReq(method, target, cookie string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	r.AddCookie(&http.Cookie{Name: SessionCookie, Value: cookie})
	return r
}

// --- bootstrap -------------------------------------------------------------

func TestBootstrapOnceOnly(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()

	token, created, err := s.Bootstrap(ctx)
	if err != nil || !created {
		t.Fatalf("first Bootstrap()=%q,%v,%v; want token,true,nil", token, created, err)
	}
	if !strings.HasPrefix(token, TokenPrefix) {
		t.Errorf("token prefix = %q", token)
	}
	if len(token) != len(TokenPrefix)+43 { // 32 random bytes, base64url unpadded
		t.Errorf("token length = %d, want %d", len(token), len(TokenPrefix)+43)
	}
	token2, created2, err := s.Bootstrap(ctx)
	if err != nil || created2 || token2 != "" {
		t.Fatalf("second Bootstrap()=%q,%v,%v; want \"\",false,nil", token2, created2, err)
	}

	var n int
	if err := db.QueryRow(`SELECT count(*) FROM administrators`).Scan(&n); err != nil || n != 1 {
		t.Errorf("administrators = %d (err %v), want 1", n, err)
	}
	var username string
	var phc sql.NullString
	if err := db.QueryRow(`SELECT username, password_hash FROM administrators`).Scan(&username, &phc); err != nil {
		t.Fatal(err)
	}
	if username != "admin" || phc.Valid {
		t.Fatalf("admin = (%q, hash valid %v); want admin, NULL hash (no default password)", username, phc.Valid)
	}
	// Only the sha256 hash is stored; scopes ["admin"]; single use; 15-minute expiry.
	var kind, scopes, hash, exp string
	var used sql.NullString
	if err := db.QueryRow(`SELECT kind, scopes, token_hash, expires_at, used_at FROM admin_tokens WHERE kind='bootstrap'`).
		Scan(&kind, &scopes, &hash, &exp, &used); err != nil {
		t.Fatal(err)
	}
	if hash == token || hash != hashSecret(token) {
		t.Errorf("stored token_hash = %q, want sha256 hex of the plaintext", hash)
	}
	if scopes != `["admin"]` {
		t.Errorf("bootstrap scopes = %s", scopes)
	}
	if want := testStart.Add(BootstrapTTL).Format(time.RFC3339); exp != want {
		t.Errorf("bootstrap expires_at = %s, want %s", exp, want)
	}
	if used.Valid {
		t.Errorf("bootstrap used_at set before redemption")
	}
}

func TestRedeemBootstrapSingleUseConcurrent(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	token, created, err := s.Bootstrap(ctx)
	if err != nil || !created {
		t.Fatalf("Bootstrap: %q %v %v", token, created, err)
	}

	const n = 10
	var wg sync.WaitGroup
	var ok int32
	tokens := make(chan string, n)
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cli, err := s.RedeemBootstrap(ctx, token, fmt.Sprintf("cli-%d", i))
			if err == nil {
				atomic.AddInt32(&ok, 1)
				tokens <- cli
			} else {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(tokens)
	close(errs)
	if got := atomic.LoadInt32(&ok); got != 1 {
		t.Fatalf("redeem successes = %d, want exactly 1", got)
	}
	for err := range errs {
		if c := codeOf(t, err); c != httpx.CodeUnauthenticated {
			t.Errorf("losing redeem error code = %s, want UNAUTHENTICATED", c)
		}
	}
	// The winning CLI token authenticates; a further redeem fails.
	cli := <-tokens
	if _, err := s.actorForToken(ctx, cli, "127.0.0.1"); err != nil {
		t.Errorf("redeemed CLI token rejected: %v", err)
	}
	if _, err := s.RedeemBootstrap(ctx, token, "late"); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("reused bootstrap token accepted")
	}
	var cliCount int
	if err := db.QueryRow(`SELECT count(*) FROM admin_tokens WHERE kind='cli'`).Scan(&cliCount); err != nil || cliCount != 1 {
		t.Errorf("cli tokens = %d (err %v), want 1", cliCount, err)
	}
	var used sql.NullString
	if err := db.QueryRow(`SELECT used_at FROM admin_tokens WHERE kind='bootstrap'`).Scan(&used); err != nil || !used.Valid {
		t.Errorf("bootstrap used_at = %v (err %v), want set", used, err)
	}
}

func TestBootstrapExpiryAndBadTokens(t *testing.T) {
	s, clk, _ := newTestService(t)
	ctx := context.Background()
	token, _, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(BootstrapTTL + time.Second)
	if _, err := s.RedeemBootstrap(ctx, token, "cli"); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("expired bootstrap redeem error = %v, want UNAUTHENTICATED", err)
	}
	if _, err := s.RedeemBootstrap(ctx, "smush_adm_nope", "cli"); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("unknown bootstrap redeem error = %v", err)
	}
	if _, err := s.RedeemBootstrap(ctx, "not-a-smush-token", "cli"); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("malformed redeem error = %v", err)
	}
}

// --- passwords -------------------------------------------------------------

func TestArgon2RoundTrip(t *testing.T) {
	h, err := HashPassword(testPW)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Errorf("hash format: %s", h)
	}
	if !VerifyPassword(h, testPW) {
		t.Error("VerifyPassword(correct) = false")
	}
	if VerifyPassword(h, testPW+"x") {
		t.Error("VerifyPassword(wrong) = true")
	}
	if VerifyPassword(h, "") {
		t.Error("VerifyPassword(empty) = true")
	}
	for _, bad := range []string{"", "x", "argon2id", "$argon2id$v=19$m=1,t=1,p=1$AAAA$AAAA",
		"$argon2i$v=19$m=65536,t=3,p=2$AAAA$AAAA", "$argon2id$v=20$m=65536,t=3,p=2$AAAA$AAAA"} {
		if VerifyPassword(bad, testPW) {
			t.Errorf("VerifyPassword accepted malformed hash %q", bad)
		}
	}
	h2, _ := HashPassword(testPW)
	if h == h2 {
		t.Error("salt reuse: identical hashes for the same password")
	}
}

func TestSetPasswordPolicyAndStorage(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, "")

	if err := s.SetPassword(ctx, AdminUsername, "tooshort"); codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Errorf("short password error = %v, want INVALID_ARGUMENT", err)
	}
	if err := s.SetPassword(ctx, AdminUsername, strings.Repeat("a", MinPasswordLength)); err != nil {
		t.Errorf("password of exactly MinPasswordLength rejected: %v", err)
	}
	if err := s.SetPassword(ctx, "ghost", testPW); codeOf(t, err) != httpx.CodeNotFound {
		t.Errorf("unknown admin error = %v, want NOT_FOUND", err)
	}
	if err := s.SetPassword(ctx, AdminUsername, testPW); err != nil {
		t.Fatal(err)
	}
	// The password is never stored in plaintext, only the Argon2id PHC hash.
	var stored string
	if err := db.QueryRow(`SELECT password_hash FROM administrators WHERE username='admin'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, testPW) {
		t.Error("plaintext password found in administrators table")
	}
	if !strings.HasPrefix(stored, "$argon2id$") {
		t.Errorf("stored hash is not Argon2id PHC: %s", stored)
	}
	if _, _, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1"); err != nil {
		t.Errorf("Login after SetPassword: %v", err)
	}
}

// --- sessions / CSRF / rate limit --------------------------------------------

func TestLoginRateLimitPerIPAndUsername(t *testing.T) {
	s, clk, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)

	for i := 0; i < MaxFailedLogins; i++ {
		if _, _, err := s.Login(ctx, AdminUsername, "wrong-password!", "203.0.113.5"); codeOf(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("attempt %d: want UNAUTHENTICATED, got %v", i, err)
		}
	}
	if _, _, err := s.Login(ctx, AdminUsername, testPW, "203.0.113.5"); codeOf(t, err) != httpx.CodeQuota {
		t.Errorf("blocked login = %v, want QUOTA", err)
	}
	// The counter is also kept per username: a fresh IP is blocked too.
	if _, _, err := s.Login(ctx, AdminUsername, testPW, "198.51.100.9"); codeOf(t, err) != httpx.CodeQuota {
		t.Errorf("fresh IP blocked by username counter = %v, want QUOTA", err)
	}
	// The window passes and the budget resets.
	clk.Advance(FailedLoginWindow + time.Second)
	if _, _, err := s.Login(ctx, AdminUsername, testPW, "203.0.113.5"); err != nil {
		t.Errorf("login after window: %v", err)
	}
}

func TestFailedLoginForUnknownUserAlsoQuotas(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)
	for i := 0; i < MaxFailedLogins; i++ {
		if _, _, err := s.Login(ctx, "root", testPW, "203.0.113.6"); codeOf(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("attempt %d = %v", i, err)
		}
	}
	if _, _, err := s.Login(ctx, "root", testPW, "203.0.113.6"); codeOf(t, err) != httpx.CodeQuota {
		t.Errorf("unknown-user flood = %v, want QUOTA", err)
	}
	// The real admin is unaffected: the flood keyed the "root" username and one IP; a fresh IP
	// for the admin username has no exhausted key. (An admin login from the flooded IP itself is
	// correctly blocked by the per-IP counter.)
	if _, _, err := s.Login(ctx, AdminUsername, testPW, "203.0.113.99"); err != nil {
		t.Errorf("admin login during unrelated flood: %v", err)
	}
}

func TestSessionIdleAndAbsoluteExpiry(t *testing.T) {
	s, clk, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)
	cookie, csrf, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	get := func() (*httpx.Actor, error) {
		return s.AuthenticateRequest(cookieReq(http.MethodGet, "/auth/me", cookie))
	}
	post := func() (*httpx.Actor, error) {
		r := cookieReq(http.MethodPost, "/admin/tokens", cookie)
		r.Header.Set(CSRFHeader, csrf)
		return s.AuthenticateRequest(r)
	}

	// Idle: keep touching the session inside each 2h window; it stays alive.
	for i := 0; i < 4; i++ {
		clk.Advance(SessionIdle - time.Minute)
		a, err := get()
		if err != nil || a == nil || !a.Session {
			t.Fatalf("touch %d: actor=%v err=%v", i, a, err)
		}
	}
	// Idle out: more than SessionIdle since the last touch.
	clk.Advance(SessionIdle + time.Minute)
	if _, err := get(); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("idle-expired session accepted")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM admin_sessions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("admin_sessions rows = %d (err %v), want 0 after idle expiry", n, err)
	}

	// Absolute: keep the session alive with touches inside every idle window until just before
	// the 12h mark, then cross it while still fresh by idle.
	cookie, csrf, err = s.Login(ctx, AdminUsername, testPW, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	var elapsed time.Duration
	for elapsed = time.Hour; elapsed <= SessionLifetime-time.Hour; elapsed += time.Hour {
		clk.Advance(time.Hour)
		if _, err := get(); err != nil {
			t.Fatalf("touch at %v: %v", elapsed, err)
		}
	}
	clk.Advance(59 * time.Minute) // 11h59m since creation, 59m since last touch
	if _, err := post(); err != nil {
		t.Fatalf("POST with CSRF at %v: %v", elapsed, err)
	}
	clk.Advance(2 * time.Minute) // 12h01m since creation, fresh by idle: absolute expiry applies
	if _, err := get(); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("absolutely-expired session accepted")
	}
}

func TestCSRFRequiredForCookieSessionsNotBearer(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	_, cli := setupAdmin(t, s, db, testPW)
	cookie, csrf, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	// GET with cookie: no CSRF header required.
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/auth/me", cookie)); err != nil {
		t.Errorf("GET with cookie: %v", err)
	}
	// POST with cookie, no CSRF header: FORBIDDEN.
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodPost, "/admin/tokens", cookie)); codeOf(t, err) != httpx.CodeForbidden {
		t.Errorf("POST without CSRF = %v, want FORBIDDEN", err)
	}
	// POST with cookie, wrong CSRF: FORBIDDEN.
	r := cookieReq(http.MethodPost, "/admin/tokens", cookie)
	r.Header.Set(CSRFHeader, "wrong-"+csrf)
	if _, err := s.AuthenticateRequest(r); codeOf(t, err) != httpx.CodeForbidden {
		t.Errorf("POST with wrong CSRF = %v, want FORBIDDEN", err)
	}
	// POST with cookie, correct CSRF: ok, session actor.
	r = cookieReq(http.MethodPost, "/admin/tokens", cookie)
	r.Header.Set(CSRFHeader, csrf)
	if a, err := s.AuthenticateRequest(r); err != nil || a == nil || !a.Session {
		t.Errorf("POST with CSRF: actor=%v err=%v", a, err)
	}
	// PUT and DELETE behave like POST.
	for _, m := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		if _, err := s.AuthenticateRequest(cookieReq(m, "/admin/tokens/x", cookie)); codeOf(t, err) != httpx.CodeForbidden {
			t.Errorf("%s without CSRF = %v, want FORBIDDEN", m, err)
		}
	}
	// Bearer CLI token on an unsafe method needs no CSRF.
	a, err := s.AuthenticateRequest(bearerReq(http.MethodPost, "/admin/tokens", cli))
	if err != nil || a == nil || a.Session {
		t.Errorf("bearer POST: actor=%v err=%v", a, err)
	}
}

func TestAuthenticateRequestNoCredential(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, testPW)

	r := httptest.NewRequest(http.MethodGet, "/auth/me", nil)
	a, err := s.AuthenticateRequest(r)
	if a != nil || err != nil {
		t.Errorf("(nil,nil) expected, got %v, %v", a, err)
	}
	// A non-admin bearer (e.g. device token) is not this middleware's business.
	if a, err := s.AuthenticateRequest(bearerReq(http.MethodGet, "/x", "device-token-not-admin")); a != nil || err != nil {
		t.Errorf("foreign bearer: got %v, %v", a, err)
	}
	// Bogus smush_adm_ token: UNAUTHENTICATED.
	bogus := TokenPrefix + strings.Repeat("A", 40) + "abcd"
	if _, err := s.AuthenticateRequest(bearerReq(http.MethodGet, "/x", bogus)); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("bogus admin token accepted")
	}
	// Cookie with unknown value: UNAUTHENTICATED.
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/x", "unknown-cookie")); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("unknown cookie accepted")
	}
}

func TestCookieForAttributes(t *testing.T) {
	c := CookieFor("v", true, SessionLifetime)
	if c.Name != "smush_session" || !c.HttpOnly || !c.Secure ||
		c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge != int(SessionLifetime/time.Second) {
		t.Errorf("secure cookie = %+v", c)
	}
	c = CookieFor("v", false, -1)
	if c.Secure || c.MaxAge >= 0 {
		t.Errorf("clear cookie = %+v", c)
	}
}

func TestLogout(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)
	cookie, _, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Logout(ctx, cookie); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/auth/me", cookie)); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("session survived Logout")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM admin_sessions`).Scan(&n); err != nil || n != 0 {
		t.Errorf("admin_sessions rows = %d (err %v), want 0", n, err)
	}
	if err := s.Logout(ctx, cookie); err != nil {
		t.Errorf("second Logout: %v", err)
	}
}

// --- tokens -----------------------------------------------------------------

func TestScopedTokensAndRevocation(t *testing.T) {
	s, clk, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)

	// Unknown / empty scopes and labels are rejected.
	if _, err := s.CreateToken(ctx, adminID, "ci", []string{"nope"}, nil, 0); codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Errorf("unknown scope accepted")
	}
	if _, err := s.CreateToken(ctx, adminID, "ci", nil, nil, 0); codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Errorf("empty scopes accepted")
	}
	if _, err := s.CreateToken(ctx, adminID, "", []string{"dev"}, nil, 0); codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Errorf("empty label accepted")
	}
	if _, err := s.CreateToken(ctx, "no-such-admin", "ci", []string{"dev"}, nil, 0); codeOf(t, err) != httpx.CodeNotFound {
		t.Errorf("unknown admin accepted")
	}

	tok, err := s.CreateToken(ctx, adminID, "ci", []string{"deploy", "logs.read"}, []string{"app-1"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.actorForToken(ctx, tok, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if a.Kind != httpx.ActorAdmin || a.ID != adminID || a.Session {
		t.Errorf("actor = %+v", a)
	}
	if !a.HasScope("deploy") || !a.HasScope("logs.read") {
		t.Error("granted scopes missing")
	}
	if a.HasScope("dev") || a.HasScope("vault") {
		t.Error("ungranted scope present")
	}
	if !a.AllowsApp("app-1") || a.AllowsApp("app-2") {
		t.Errorf("app restriction wrong: %+v", a.AppIDs)
	}
	// The "admin" superscope covers everything and all apps.
	root, err := s.CreateToken(ctx, adminID, "root", []string{"admin"}, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, err = s.actorForToken(ctx, root, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if !a.HasScope("deploy") || !a.HasScope("vault") || len(a.AppIDs) != 0 || !a.AllowsApp("anything") {
		t.Errorf("admin-scoped actor wrong: %+v", a)
	}

	// TTL expiry.
	clk.Advance(time.Hour + time.Minute)
	if _, err := s.actorForToken(ctx, tok, "127.0.0.1"); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("expired scoped token accepted")
	}
	if _, err := s.actorForToken(ctx, root, "127.0.0.1"); err != nil {
		t.Errorf("no-expiry token rejected: %v", err)
	}

	// Revocation.
	list, err := s.ListTokens(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byLabel := map[string]Token{}
	for _, tl := range list {
		byLabel[tl.Label] = tl
	}
	if err := s.RevokeToken(ctx, byLabel["root"].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.actorForToken(ctx, root, "127.0.0.1"); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Errorf("revoked token accepted")
	}
	if err := s.RevokeToken(ctx, "no-such-id"); codeOf(t, err) != httpx.CodeNotFound {
		t.Errorf("revoke unknown id = %v", err)
	}
	// Only hashes are stored, never the plaintext token.
	var hash string
	if err := db.QueryRow(`SELECT token_hash FROM admin_tokens WHERE id = ?`, byLabel["ci"].ID).Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if hash == tok || hash != hashSecret(tok) {
		t.Errorf("plaintext token stored: %q", hash)
	}
}

func TestSessionActorScopesAndHashedCookie(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)
	cookie, _, err := s.Login(ctx, AdminUsername, testPW, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/auth/me", cookie))
	if err != nil {
		t.Fatal(err)
	}
	if !a.Session || !a.HasScope("admin") || a.ID == "" {
		t.Errorf("session actor = %+v", a)
	}
	var h string
	if err := db.QueryRow(`SELECT id_hash FROM admin_sessions`).Scan(&h); err != nil {
		t.Fatal(err)
	}
	if h == cookie || h != hashSecret(cookie) {
		t.Errorf("raw session cookie stored: %q", h)
	}
}
