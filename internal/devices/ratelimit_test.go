package devices

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestRefreshSlidingLimiterFloodBounded(t *testing.T) {
	clk := testutil.NewClock()
	l := newSlidingLimiter(MaxRefreshAttemptsPerIP, refreshRateWindow, refreshLimiterMaxKeys)
	t0 := clk.Now()
	const ip = "198.51.100.9"

	for i := 0; i < MaxRefreshAttemptsPerIP; i++ {
		if !l.Allow(ip, t0) {
			t.Fatalf("seed hit %d should pass", i)
		}
	}
	for i := 0; i < 100000; i++ {
		if l.Allow(ip, t0) {
			t.Fatalf("rejected flood hit %d unexpectedly passed", i)
		}
	}
	if got := l.EntryCount(ip); got > MaxRefreshAttemptsPerIP {
		t.Fatalf("stored entries = %d, want <= %d", got, MaxRefreshAttemptsPerIP)
	}
	if !l.Allow(ip, t0.Add(refreshRateWindow+time.Second)) {
		t.Fatal("IP should be allowed again after refreshRateWindow")
	}
}

func TestRefreshPerIPFloodBounded(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)

	const floodIP = "198.51.100.10"
	callRefresh := func() *httpx.Problem {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh", strings.NewReader(`{}`))
		req.RemoteAddr = floodIP + ":4321"
		req.Header.Set("Content-Type", "application/json")
		err := svc.handleRefresh(httptest.NewRecorder(), req)
		if err == nil {
			t.Fatal("expected error from handleRefresh with empty body")
		}
		var p *httpx.Problem
		if !errors.As(err, &p) {
			t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
		}
		return p
	}

	for i := 0; i < MaxRefreshAttemptsPerIP; i++ {
		if p := callRefresh(); p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("seed %d: got %s, want INVALID_ARGUMENT (rate limiter should allow)", i, p.Code)
		}
	}
	for i := 0; i < 100000; i++ {
		if p := callRefresh(); p.Code != httpx.CodeQuota {
			t.Fatalf("flood %d: got %s, want QUOTA", i, p.Code)
		}
	}
	if got := svc.refreshLimit.EntryCount(floodIP); got > MaxRefreshAttemptsPerIP {
		t.Fatalf("refreshLimit stored entries = %d, want <= %d", got, MaxRefreshAttemptsPerIP)
	}

	// Allowed past the rate limiter again once refreshRateWindow elapses.
	clk.Advance(refreshRateWindow + time.Second)
	if p := callRefresh(); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("after window: got %s, want INVALID_ARGUMENT (rate limiter should allow)", p.Code)
	}
}
