package auth

import (
	"context"
	"net/http"
	"testing"
	"time"
)

func TestMintSessionScopeAndExpiry(t *testing.T) {
	s, clock, db := newTestService(t)
	id, _ := setupAdmin(t, s, db, "")
	cookie, csrf, err := s.MintSession(context.Background(), id, []string{"dev"}, time.Minute)
	if err != nil || csrf == "" {
		t.Fatalf("mint: %v", err)
	}
	actor, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "http://example.test/", cookie))
	if err != nil || !actor.HasScope("dev") || actor.HasScope("vault") {
		t.Fatalf("actor: %+v, %v", actor, err)
	}
	clock.Advance(time.Minute)
	if _, err := s.AuthenticateRequest(cookieReq(http.MethodGet, "http://example.test/", cookie)); err == nil {
		t.Fatal("expired session accepted")
	}
	for _, ttl := range []time.Duration{0, 2*time.Hour + time.Second} {
		if _, _, err := s.MintSession(context.Background(), id, []string{"dev"}, ttl); err == nil {
			t.Fatalf("accepted ttl %v", ttl)
		}
	}
	if _, _, err := s.MintSession(context.Background(), id, []string{"admin"}, time.Minute); err == nil {
		t.Fatal("accepted admin scope")
	}
}
