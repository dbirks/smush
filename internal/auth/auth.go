// Package auth implements Smush control-plane administrator authentication (S-03, AC-02):
// loopback one-time bootstrap (no default passwords), Argon2id password hashes, web console
// sessions with CSRF protection, and scoped CLI tokens.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

// Protocol constants (S-03).
const (
	// TokenPrefix identifies admin tokens: "smush_adm_" + 43 base64url chars (32 random bytes).
	TokenPrefix = "smush_adm_"
	// SessionCookie is the web console session cookie name.
	SessionCookie = "smush_session"
	// CSRFHeader must equal the session CSRF token on unsafe methods.
	CSRFHeader = "X-CSRF-Token"
	// AdminUsername is the single built-in administrator (S-03: single admin, no registration).
	AdminUsername = "admin"

	// BootstrapTTL is the lifetime of the one-time bootstrap token.
	BootstrapTTL = 15 * time.Minute
	// SessionLifetime is the absolute web session lifetime.
	SessionLifetime = 12 * time.Hour
	// SessionIdle is the web session idle timeout.
	SessionIdle = 2 * time.Hour
	// MinPasswordLength is the minimum admin password length.
	MinPasswordLength = 12
	// MaxFailedLogins is the failed-login budget per IP and per username ...
	MaxFailedLogins = 5
	// FailedLoginWindow is the sliding window MaxFailedLogins applies to.
	FailedLoginWindow = 15 * time.Minute
)

// AllScopes lists the recognised admin scopes; "admin" is the superscope.
var AllScopes = []string{"admin", "dev", "deploy", "logs.read", "backend.admin", "vault", "devices"}

// ValidateScopes rejects empty scope lists and scopes outside AllScopes.
func ValidateScopes(scopes []string) error {
	if len(scopes) == 0 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "at least one scope is required")
	}
	for _, s := range scopes {
		if !slices.Contains(AllScopes, s) {
			return httpx.Errorf(httpx.CodeInvalidArgument, "unknown scope %q", s)
		}
	}
	return nil
}

// Service is the auth domain service. Login rate limiting is in-memory per process.
type Service struct {
	db  *sql.DB
	now func() time.Time

	mu    sync.Mutex
	fails map[string][]time.Time // "ip:<addr>" / "user:<name>" -> recent failed login times
}

// New returns a Service on db. now supplies UTC time (injectable clock for tests).
func New(db *sql.DB, now func() time.Time) *Service {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{db: db, now: now, fails: make(map[string][]time.Time)}
}

// nowTS returns the current time in the DB text format.
func (s *Service) nowTS() string { return store.FormatTime(s.now().UTC()) }

// errInternal wraps a storage failure; httpx renders it as INTERNAL.
func errInternal(op string, err error) error {
	return fmt.Errorf("auth: %s: %w", op, err)
}

// errUnauth is the standard credential rejection.
func errUnauth(msg string) error {
	return httpx.Errorf(httpx.CodeUnauthenticated, "%s", msg)
}

func newID() string {
	u, err := uuid.NewV7()
	if err != nil {
		panic("auth: uuid: " + err.Error())
	}
	return u.String()
}

// randomBytes returns n cryptographically random bytes.
func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("auth: rand: %w", err)
	}
	return b, nil
}

// newToken returns a fresh admin token and its sha256 hex hash.
func newToken() (plain, hash string, err error) {
	b, err := randomBytes(32)
	if err != nil {
		return "", "", err
	}
	plain = TokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	return plain, hashSecret(plain), nil
}

// newSecret returns base64url(n random bytes) without padding.
func newSecret(n int) (string, error) {
	b, err := randomBytes(n)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// hashSecret is the sha256 hex digest stored instead of the secret itself.
func hashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func encodeJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func decodeStringList(s string) []string {
	var out []string
	_ = json.Unmarshal([]byte(s), &out)
	if out == nil {
		out = []string{}
	}
	return out
}

// retryBusy runs fn, retrying while it fails with a SQLite busy/locked error (concurrent
// writers, including SQLITE_BUSY_SNAPSHOT escalations, which the busy timeout does not cover).
// Sentinel errors errNotRedeemable/errAlreadyExist are returned without retry.
func (s *Service) retry(ctx context.Context, fn func() error) error {
	var err error
	for attempt := 0; attempt < 100; attempt++ {
		err = fn()
		if err == nil || errors.Is(err, errNotRedeemable) || errors.Is(err, errAlreadyExist) || !isBusy(err) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		time.Sleep(time.Duration(1+attempt%10) * time.Millisecond)
	}
	return err
}

func isBusy(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "database is locked") ||
		strings.Contains(m, "database table is locked") ||
		strings.Contains(m, "sqlite_busy")
}

// bearerToken extracts the token from an "Authorization: Bearer <t>" header value.
func bearerToken(header string) (string, bool) {
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	t := strings.TrimSpace(parts[1])
	return t, t != ""
}

func unsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// ClientIP returns the peer IP of r (host part of RemoteAddr).
func ClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// IsLoopback reports whether ip is a loopback address.
func IsLoopback(ip string) bool {
	parsed := net.ParseIP(ip)
	return parsed != nil && parsed.IsLoopback()
}

// AuthenticateRequest resolves an admin actor from "Authorization: Bearer smush_adm_..." or the
// smush_session cookie. It returns (nil, nil) when no admin credential is present (device and
// anonymous requests are handled elsewhere). Cookie sessions on unsafe methods (POST/PUT/PATCH/
// DELETE) require header X-CSRF-Token to equal the session CSRF token (constant-time compare),
// else FORBIDDEN. On success last_seen_at is refreshed. Expired or revoked credentials yield an
// UNAUTHENTICATED *httpx.Problem.
func (s *Service) AuthenticateRequest(r *http.Request) (*httpx.Actor, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		if tok, ok := bearerToken(h); ok {
			if !strings.HasPrefix(tok, TokenPrefix) {
				return nil, nil // some other bearer credential (e.g. device): not ours
			}
			return s.actorForToken(r.Context(), tok, ClientIP(r))
		}
	}
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		return s.actorForSession(r, c.Value)
	}
	return nil, nil
}

// CookieFor returns the console session cookie to set. Pass a negative maxAge to clear it.
func CookieFor(value string, secure bool, maxAge time.Duration) *http.Cookie {
	maxAgeSec := int(maxAge / time.Second)
	if maxAge < 0 {
		maxAgeSec = -1 // explicit clear; integer division would truncate sub-second values to 0
	}
	return &http.Cookie{
		Name:     SessionCookie,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   maxAgeSec,
	}
}
