package auth

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

func TestLoginBurst50GoroutinesRealArgon2(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)

	const total = 50
	ready := make(chan struct{})
	var wg sync.WaitGroup
	var unauth, quota, other atomic.Int32

	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-ready
			_, _, err := s.Login(ctx, AdminUsername, "wrong-password-123", "203.0.113.10")
			if err == nil {
				other.Add(1)
				return
			}
			switch codeOf(t, err) {
			case httpx.CodeUnauthenticated:
				unauth.Add(1)
			case httpx.CodeQuota:
				quota.Add(1)
			default:
				other.Add(1)
			}
		}()
	}

	close(ready)
	wg.Wait()

	if o := other.Load(); o != 0 {
		t.Fatalf("unexpected error results = %d", o)
	}
	u := unauth.Load()
	q := quota.Load()
	if u < 1 || u > MaxFailedLogins {
		t.Fatalf("password verifications = %d, want 1..%d", u, MaxFailedLogins)
	}
	if u+q != total {
		t.Fatalf("unauth(%d) + quota(%d) = %d, want %d", u, q, u+q, total)
	}
}

func TestLoginBurstSemaphoreOf2AndBudgetReservation(t *testing.T) {
	t.Run("same user and IP caps total verifications at 5 across waves", func(t *testing.T) {
		s, _, db := newTestService(t)
		ctx := context.Background()
		setupAdmin(t, s, db, testPW)

		var calls, active, maxActive atomic.Int32
		s.state().verifyHook = func(hash, pw string) bool {
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			calls.Add(1)
			time.Sleep(5 * time.Millisecond)
			active.Add(-1)
			return false
		}

		const total = 50
		ready := make(chan struct{})
		var wg sync.WaitGroup
		var unauth, quota atomic.Int32
		for i := 0; i < total; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-ready
				if idx >= 10 {
					// Stagger some goroutines slightly so semaphore slots free up mid-burst,
					// verifying the atomic budget reservation still caps total attempts at 5.
					time.Sleep(time.Duration(idx%6) * 6 * time.Millisecond)
				}
				_, _, err := s.Login(ctx, AdminUsername, "bad-pw-attempt", "203.0.113.20")
				switch codeOf(t, err) {
				case httpx.CodeUnauthenticated:
					unauth.Add(1)
				case httpx.CodeQuota:
					quota.Add(1)
				default:
					t.Errorf("unexpected code: %v", err)
				}
			}(i)
		}
		close(ready)
		wg.Wait()

		if m := maxActive.Load(); m > maxConcurrentPasswordVerifies {
			t.Fatalf("max concurrent verifications = %d, want <= %d", m, maxConcurrentPasswordVerifies)
		}
		if c := calls.Load(); c > MaxFailedLogins {
			t.Fatalf("total verifications = %d, want <= %d", c, MaxFailedLogins)
		}
		if u, q := unauth.Load(), quota.Load(); u != calls.Load() || u+q != total {
			t.Fatalf("unauth=%d quota=%d calls=%d", u, q, calls.Load())
		}
	})

	t.Run("distinct IPs and users bounded by semaphore of 2 and excess refunded", func(t *testing.T) {
		s, _, db := newTestService(t)
		ctx := context.Background()
		setupAdmin(t, s, db, testPW)

		entered := make(chan struct{}, 2)
		release := make(chan struct{})
		var active, maxActive atomic.Int32
		s.state().verifyHook = func(hash, pw string) bool {
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			entered <- struct{}{}
			<-release
			active.Add(-1)
			return VerifyPassword(hash, pw)
		}

		// Occupy both semaphore slots with two in-flight logins.
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_, _, _ = s.Login(ctx, AdminUsername, "bad-pw", "198.51.100.1")
			}(i)
		}
		<-entered
		<-entered

		// A 3rd attempt from a fresh IP hits the semaphore -> QUOTA, and must refund its attempt.
		if _, _, err := s.Login(ctx, AdminUsername, "bad-pw", "198.51.100.99"); codeOf(t, err) != httpx.CodeQuota {
			t.Fatalf("3rd concurrent login = %v, want QUOTA", err)
		}

		close(release)
		wg.Wait()

		if maxActive.Load() != 2 {
			t.Fatalf("max concurrent verifications = %d, want 2", maxActive.Load())
		}
		// Reset hook and verify the refunded IP was not charged a failure.
		s.state().verifyHook = nil
		s.clearFails([]string{"user:" + AdminUsername})
		for i := 0; i < MaxFailedLogins; i++ {
			if _, _, err := s.Login(ctx, AdminUsername, "bad-pw", "198.51.100.99"); codeOf(t, err) != httpx.CodeUnauthenticated {
				t.Fatalf("attempt %d after semaphore refund = %v, want UNAUTHENTICATED", i, err)
			}
		}
	})
}

func TestLoginRefundOnSuccess(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	setupAdmin(t, s, db, testPW)

	for i := 0; i < MaxFailedLogins-1; i++ {
		if _, _, err := s.Login(ctx, AdminUsername, "wrong-pw", "203.0.113.30"); codeOf(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("fail %d = %v", i, err)
		}
	}
	// 5th attempt succeeds: clears/refunds reserved attempt so subsequent logins are not rate-limited.
	if _, _, err := s.Login(ctx, AdminUsername, testPW, "203.0.113.30"); err != nil {
		t.Fatalf("5th attempt with right password failed: %v", err)
	}
	if _, _, err := s.Login(ctx, AdminUsername, testPW, "203.0.113.30"); err != nil {
		t.Fatalf("subsequent login after success failed: %v", err)
	}
}

func TestMintPreviewSessionRestrictedAndFailClosedOnRestart(t *testing.T) {
	s, clk, db := newTestService(t)
	ctx := context.Background()
	adminID, _ := setupAdmin(t, s, db, testPW)

	// MintSession cannot be used to create an unbound preview session.
	if _, _, err := s.MintSession(ctx, adminID, []string{ScopePreview}, time.Minute); codeOf(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("MintSession with preview scope = %v, want INVALID_ARGUMENT", err)
	}

	cookie, csrf, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-a", 30*time.Minute)
	if err != nil || csrf == "" {
		t.Fatalf("MintPreviewSession: %v", err)
	}

	req := cookieReq(http.MethodGet, "/api/v1/preview/sessions/prev-a", cookie)
	actor, err := s.AuthenticateRequest(req)
	if err != nil {
		t.Fatalf("AuthenticateRequest: %v", err)
	}
	if !actor.Session || !actor.HasScope(ScopePreview) || actor.HasScope("dev") || actor.HasScope("admin") {
		t.Fatalf("unexpected actor scopes/session: %+v", actor)
	}
	if !actor.AllowsApp("app-a") || actor.AllowsApp("app-b") {
		t.Fatalf("unexpected actor app restrictions: %+v", actor.AppIDs)
	}
	if bound, ok := s.PreviewSessionID(req); !ok || bound != "prev-a" {
		t.Fatalf("PreviewSessionID = (%q, %v), want (prev-a, true)", bound, ok)
	}

	// Revocation kills the minted cookie immediately.
	if err := s.RevokePreviewSessions(ctx, "prev-a"); err != nil {
		t.Fatalf("RevokePreviewSessions: %v", err)
	}
	if _, err := s.AuthenticateRequest(req); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("revoked preview cookie = %v, want UNAUTHENTICATED", err)
	}

	// Simulated server restart: fresh Service on the same DB fails closed on preview-scoped DB rows.
	cookie2, _, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-a2", 30*time.Minute)
	if err != nil {
		t.Fatalf("MintPreviewSession 2: %v", err)
	}
	sRestarted := New(db, clk.Now)
	if _, err := sRestarted.AuthenticateRequest(cookieReq(http.MethodGet, "/api/v1/preview/sessions/prev-a2", cookie2)); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("post-restart preview cookie = %v, want UNAUTHENTICATED", err)
	}

	// Expiry kills the minted cookie.
	cookie3, _, err := s.MintPreviewSession(ctx, adminID, "app-a", "prev-a3", 10*time.Minute)
	if err != nil {
		t.Fatalf("MintPreviewSession 3: %v", err)
	}
	clk.Advance(10 * time.Minute)
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "/api/v1/preview/sessions/prev-a3", cookie3)); codeOf(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("expired preview cookie = %v, want UNAUTHENTICATED", err)
	}
}
