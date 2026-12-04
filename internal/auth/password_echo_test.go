package auth

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestSetPasswordNotFoundDoesNotEchoUsername locks the anti-enumeration fix: the NOT_FOUND
// problem returned by SetPassword for an unknown administrator must not contain the queried
// username, because the error can reach an HTTP response body.
func TestSetPasswordNotFoundDoesNotEchoUsername(t *testing.T) {
	s, _, _ := newTestService(t)
	ctx := context.Background()

	const ghost = "ghost-admin-42"
	err := s.SetPassword(ctx, ghost, testPW)
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("SetPassword error = %v, want *httpx.Problem", err)
	}
	if p.Code != httpx.CodeNotFound {
		t.Errorf("code = %q, want %q", p.Code, httpx.CodeNotFound)
	}
	if strings.Contains(p.Message, ghost) {
		t.Errorf("message %q echoes the queried username", p.Message)
	}
	if strings.Contains(err.Error(), ghost) {
		t.Errorf("Error() %q echoes the queried username", err.Error())
	}
}

// TestSetPasswordStillSucceedsForExistingAdmin guards against the generic-message change
// breaking the happy path.
func TestSetPasswordStillSucceedsForExistingAdmin(t *testing.T) {
	s, _, db := newTestService(t)
	ctx := context.Background()
	if _, _, err := s.Bootstrap(ctx); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if err := s.SetPassword(ctx, AdminUsername, testPW); err != nil {
		t.Fatalf("SetPassword: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM administrators WHERE password_hash IS NOT NULL`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	if n != 1 {
		t.Errorf("password rows set = %d, want 1", n)
	}
}
