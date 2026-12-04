package auth

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// This file pins the anti-enumeration properties of Login without measuring wall-clock time:
// a rejected attempt always runs exactly one Argon2id verification (unknown or password-less
// usernames against the fixed dummy hash) and always returns the same problem. The verification
// count and the hash that was verified are observed through a verify hook, not through latency.

type verifyCall struct{ hash, pw string }

// verifyRecorder counts Login's password verifications and records which hash each used.
type verifyRecorder struct {
	n     atomic.Int64
	mu    sync.Mutex
	calls []verifyCall
}

func (r *verifyRecorder) count() int64 { return r.n.Load() }

func (r *verifyRecorder) last(t *testing.T) verifyCall {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		t.Fatal("no password verification was recorded")
	}
	return r.calls[len(r.calls)-1]
}

func (r *verifyRecorder) first(t *testing.T) verifyCall {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.calls) == 0 {
		t.Fatal("no password verification was recorded")
	}
	return r.calls[0]
}

// installVerifyRecorder replaces s's verify hook with one that delegates to VerifyPassword and
// records the call. The previous hook is restored on cleanup.
func installVerifyRecorder(t *testing.T, s *Service) *verifyRecorder {
	t.Helper()
	rec := &verifyRecorder{}
	st := s.state()
	prev := st.verifyHook
	st.verifyHook = func(hash, pw string) bool {
		rec.n.Add(1)
		rec.mu.Lock()
		rec.calls = append(rec.calls, verifyCall{hash: hash, pw: pw})
		rec.mu.Unlock()
		return VerifyPassword(hash, pw)
	}
	t.Cleanup(func() { st.verifyHook = prev })
	return rec
}

// sameProblem reports whether two login failures are indistinguishable to the client. DeepEqual
// is used because Problem carries a map field, which makes == panic at runtime.
func sameProblem(a, b *httpx.Problem) bool { return reflect.DeepEqual(*a, *b) }

func mustProblem(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("expected a login failure, got nil")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
	}
	return p
}

func loginFailure(t *testing.T, s *Service, username, pw, ip string) *httpx.Problem {
	t.Helper()
	cookie, csrf, err := s.Login(context.Background(), username, pw, ip)
	if cookie != "" || csrf != "" {
		t.Fatalf("failed Login returned cookie=%q csrf=%q", cookie, csrf[:min(8, len(csrf))])
	}
	return mustProblem(t, err)
}

func sessionCount(t *testing.T, s *Service) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM admin_sessions`).Scan(&n); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	return n
}

// phcParams returns the algorithm/version/params segment of a PHC hash.
func phcParams(t *testing.T, hash string) string {
	t.Helper()
	parts := strings.Split(hash, "$")
	if len(parts) != 6 {
		t.Fatalf("hash %q is not a 6-field PHC string", hash)
	}
	return strings.Join(parts[1:4], "$")
}

const (
	constantWorkPW     = "wrong-password-123456789012"
	constantWorkAdmin  = "no-such-administrator"
	constantWorkIPBase = "198.51.100."
)

func TestLoginUnknownUserMatchesWrongPasswordError(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, testPW)
	rec := installVerifyRecorder(t, s)

	wrong := loginFailure(t, s, AdminUsername, constantWorkPW, constantWorkIPBase+"1")
	unknown := loginFailure(t, s, constantWorkAdmin, constantWorkPW, constantWorkIPBase+"2")

	if codeOf(t, wrong) != httpx.CodeUnauthenticated {
		t.Fatalf("wrong password code = %q, want UNAUTHENTICATED", wrong.Code)
	}
	if !sameProblem(wrong, unknown) {
		t.Fatalf("unknown-user problem %+v differs from wrong-password problem %+v", unknown, wrong)
	}
	if wrong.Error() != unknown.Error() {
		t.Fatalf("unknown-user error %q differs from wrong-password error %q", unknown.Error(), wrong.Error())
	}
	if unknown.Message != "invalid credentials" {
		t.Fatalf("unknown-user message = %q, want %q", unknown.Message, "invalid credentials")
	}

	// Exactly one Argon2id verification per attempt, and the unknown-user one used the dummy hash.
	if n := rec.count(); n != 2 {
		t.Fatalf("password verifications = %d, want 1 per attempt (2)", n)
	}
	if got := rec.first(t); got.hash == dummyHash() || got.hash == "" {
		t.Fatalf("wrong-password attempt verified against %q, want the stored hash", got.hash)
	}
	last := rec.last(t)
	if last.hash != dummyHash() {
		t.Fatalf("unknown-user attempt verified against a non-dummy hash")
	}
	if last.pw != constantWorkPW {
		t.Fatalf("unknown-user attempt verified submitted password %q, want %q", last.pw, constantWorkPW)
	}
	if n := sessionCount(t, s); n != 0 {
		t.Fatalf("admin_sessions rows = %d, want 0", n)
	}
}

func TestLoginPasswordlessAdminUsesDummyVerify(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, "") // bootstrap admin exists with a NULL password_hash: login disabled
	rec := installVerifyRecorder(t, s)

	known := loginFailure(t, s, AdminUsername, constantWorkPW, constantWorkIPBase+"3")
	unknown := loginFailure(t, s, constantWorkAdmin, constantWorkPW, constantWorkIPBase+"4")

	if !sameProblem(known, unknown) {
		t.Fatalf("passwordless-admin problem %+v differs from unknown-user problem %+v", unknown, known)
	}
	if n := rec.count(); n != 2 {
		t.Fatalf("password verifications = %d, want 1 per attempt (2)", n)
	}
	if first := rec.first(t); first.hash != dummyHash() {
		t.Fatal("passwordless-admin attempt skipped the dummy verify path")
	}
	if last := rec.last(t); last.hash != dummyHash() {
		t.Fatal("unknown-user attempt skipped the dummy verify path")
	}
	if n := sessionCount(t, s); n != 0 {
		t.Fatalf("admin_sessions rows = %d, want 0", n)
	}
}

func TestLoginIgnoresDummyPasswordMatch(t *testing.T) {
	s, _, db := newTestService(t)
	setupAdmin(t, s, db, testPW)
	rec := installVerifyRecorder(t, s)

	// Submitting the dummy password for an unknown user must not authenticate anyone.
	got := loginFailure(t, s, constantWorkAdmin, dummyPassword, constantWorkIPBase+"5")
	if got.Code != httpx.CodeUnauthenticated || got.Message != "invalid credentials" {
		t.Fatalf("dummy-password login = %v, want UNAUTHENTICATED invalid credentials", got)
	}
	if n := rec.count(); n != 1 {
		t.Fatalf("password verifications = %d, want 1", n)
	}
	if last := rec.last(t); last.hash != dummyHash() {
		t.Fatal("expected the dummy verify path for an unknown username")
	}
	if n := sessionCount(t, s); n != 0 {
		t.Fatalf("admin_sessions rows = %d, want 0", n)
	}
}

func TestDummyHashUsesRealParameters(t *testing.T) {
	real, err := HashPassword(testPW)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	dummy := dummyHash()
	if phcParams(t, dummy) != phcParams(t, real) {
		t.Fatalf("dummy params %q differ from real params %q", phcParams(t, dummy), phcParams(t, real))
	}
	if dummy != dummyHash() {
		t.Fatal("dummy hash is not stable; it must be computed once lazily")
	}
	if dummy == real {
		t.Fatal("dummy hash must not equal a freshly computed real hash")
	}
	// The dummy hash is a genuine Argon2id verification target ...
	if !VerifyPassword(dummy, dummyPassword) {
		t.Fatal("dummy hash does not verify against dummyPassword; its cost is not a real verification")
	}
	// ... that nothing else matches.
	if VerifyPassword(dummy, testPW) || VerifyPassword(dummy, constantWorkPW) {
		t.Fatal("dummy hash verified a non-dummy password")
	}
}
