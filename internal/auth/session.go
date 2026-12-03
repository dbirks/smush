package auth

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

// Login authenticates a console administrator and opens a web session. Failed logins are rate
// limited per client IP and per username (MaxFailedLogins per FailedLoginWindow, in-memory,
// using the injected clock); further attempts return a QUOTA *httpx.Problem. On success the
// caller receives the raw cookie value (only its sha256 is stored) and the CSRF token for the
// session. Sessions live SessionLifetime absolutely and SessionIdle while unused.
func (s *Service) Login(ctx context.Context, username, password, clientIP string) (cookie, csrf string, err error) {
	if username == "" || password == "" {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "username and password are required")
	}
	keys := []string{"ip:" + clientIP, "user:" + username}
	if s.rateLimited(keys) {
		return "", "", httpx.Errorf(httpx.CodeQuota, "too many failed logins, try again later")
	}
	adminID, phc, err := s.passwordHashOf(ctx, username)
	if err == sql.ErrNoRows || (err == nil && (phc == "" || !VerifyPassword(phc, password))) {
		s.recordFail(keys)
		return "", "", errUnauth("invalid credentials") // do not distinguish user vs password
	}
	if err != nil {
		return "", "", err
	}
	cookie, err = newSecret(32)
	if err != nil {
		return "", "", err
	}
	csrf, err = newSecret(32)
	if err != nil {
		return "", "", err
	}
	now := s.now().UTC()
	scopes := encodeJSON([]string{"admin"})
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO admin_sessions (id_hash, admin_id, csrf_token, scopes, created_at, expires_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		hashSecret(cookie), adminID, csrf, scopes,
		store.FormatTime(now), store.FormatTime(now.Add(SessionLifetime)), store.FormatTime(now))
	if err != nil {
		return "", "", errInternal("create session", err)
	}
	s.clearFails(keys)
	return cookie, csrf, nil
}

// Logout drops the session identified by a raw cookie value. Unknown values are a no-op.
func (s *Service) Logout(ctx context.Context, cookie string) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE id_hash = ?`, hashSecret(cookie)); err != nil {
		return errInternal("logout", err)
	}
	return nil
}

// actorForSession resolves the smush_session cookie to an admin actor, enforcing absolute and
// idle expiry, CSRF on unsafe methods, and refreshing last_seen_at.
func (s *Service) actorForSession(r *http.Request, cookie string) (*httpx.Actor, error) {
	ctx := r.Context()
	var (
		adminID, csrf, scopes, createdAt, expiresAt, lastSeen string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT admin_id, csrf_token, scopes, created_at, expires_at, last_seen_at
		 FROM admin_sessions WHERE id_hash = ?`, hashSecret(cookie)).
		Scan(&adminID, &csrf, &scopes, &createdAt, &expiresAt, &lastSeen)
	if err == sql.ErrNoRows {
		return nil, errUnauth("invalid session")
	}
	if err != nil {
		return nil, errInternal("lookup session", err)
	}
	now := s.now()
	exp := parseTimeOrZero(expiresAt)
	idle := parseTimeOrZero(lastSeen)
	expired := !now.Before(exp) || now.Sub(idle) >= SessionIdle
	if expired {
		_ = s.dropSession(ctx, cookie)
		return nil, errUnauth("session expired")
	}
	if unsafeMethod(r.Method) && !subtleEqual([]byte(r.Header.Get(CSRFHeader)), []byte(csrf)) {
		return nil, httpx.Errorf(httpx.CodeForbidden, "missing or invalid X-CSRF-Token")
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE admin_sessions SET last_seen_at = ? WHERE id_hash = ?`,
		store.FormatTime(now.UTC()), hashSecret(cookie)); err != nil {
		return nil, errInternal("touch session", err)
	}
	return &httpx.Actor{
		Kind:     httpx.ActorAdmin,
		ID:       adminID,
		Scopes:   decodeStringList(scopes),
		AppIDs:   nil, // sessions are unscoped within the admin realm (they carry "admin")
		Session:  true,
		ClientIP: ClientIP(r),
	}, nil
}

func (s *Service) dropSession(ctx context.Context, cookie string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE id_hash = ?`, hashSecret(cookie))
	return err
}

// rateLimited reports whether any of the keys has reached the failure budget within the window.
func (s *Service) rateLimited(keys []string) bool {
	now := s.now()
	cutoff := now.Add(-FailedLoginWindow)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		recent := s.fails[k][:0]
		for _, t := range s.fails[k] {
			if t.After(cutoff) {
				recent = append(recent, t)
			}
		}
		s.fails[k] = recent
		if len(recent) >= MaxFailedLogins {
			return true
		}
	}
	return false
}

func (s *Service) recordFail(keys []string) {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		s.fails[k] = append(s.fails[k], now)
	}
}

func (s *Service) clearFails(keys []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		delete(s.fails, k)
	}
}

// MintSession creates a short-lived session with explicitly limited scopes.
func (s *Service) MintSession(ctx context.Context, adminID string, scopes []string, ttl time.Duration) (cookie, csrf string, err error) {
	if adminID == "" || ttl <= 0 || ttl > 2*time.Hour {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid administrator or session lifetime")
	}
	if err := ValidateScopes(scopes); err != nil {
		return "", "", err
	}
	for _, scope := range scopes {
		if scope == "admin" {
			return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "minted sessions cannot have admin scope")
		}
	}
	cookie, err = newSecret(32)
	if err != nil {
		return "", "", err
	}
	csrf, err = newSecret(32)
	if err != nil {
		return "", "", err
	}
	now := s.now().UTC()
	_, err = s.db.ExecContext(ctx, `INSERT INTO admin_sessions (id_hash, admin_id, csrf_token, scopes, created_at, expires_at, last_seen_at) VALUES (?, ?, ?, ?, ?, ?, ?)`, hashSecret(cookie), adminID, csrf, encodeJSON(scopes), store.FormatTime(now), store.FormatTime(now.Add(ttl)), store.FormatTime(now))
	if err != nil {
		return "", "", errInternal("create session", err)
	}
	return cookie, csrf, nil
}
