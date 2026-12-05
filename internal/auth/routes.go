package auth

import (
	"database/sql"
	"net/http"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// Routes returns the auth/admin-token routes owned by this package (S-03). They are mounted at
// the server root: /auth/login and /auth/logout are handled before the API router and set
// cookies, and /admin/tokens is the CLI token surface. Auth/AuthScope fields are enforced by
// internal/api middleware via Service.AuthenticateRequest.
func (s *Service) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodPost, Pattern: "/auth/login", Auth: httpx.AuthNone, Handler: s.handleLogin},
		{Method: http.MethodPost, Pattern: "/auth/logout", Auth: httpx.AuthAdmin, Handler: s.handleLogout},
		{Method: http.MethodGet, Pattern: "/auth/me", Auth: httpx.AuthAdmin, Handler: s.handleMe},
		{Method: http.MethodGet, Pattern: "/admin/tokens", Auth: httpx.AuthAdmin, Scope: "admin", Handler: s.handleListTokens},
		{Method: http.MethodPost, Pattern: "/admin/tokens", Auth: httpx.AuthAdmin, Scope: "admin", Handler: s.handleCreateToken},
		{Method: http.MethodPost, Pattern: "/admin/tokens/{id}/revoke", Auth: httpx.AuthAdmin, Scope: "admin", Handler: s.handleRevokeToken},
	}
}

// handleLogin opens a console session. Remote administration requires TLS; loopback (local
// console development) may use plain HTTP (S-03).
func (s *Service) handleLogin(w http.ResponseWriter, r *http.Request) error {
	if r.TLS == nil && !IsLoopback(ClientIP(r)) {
		return httpx.Errorf(httpx.CodeForbidden, "remote login requires TLS")
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	res, err := s.LoginAttempt(r.Context(), body.Username, body.Password, ClientIP(r))
	// S-03 / spec "Audit administrative changes", RR40-001: one admin.login row is written per attempt,
	// where an attempt is a POST that made the server run a password verification. Everything else that
	// reaches this AuthNone route is free for an anonymous caller — an empty-credential POST stops
	// before the verifier, and a POST from an address that is already locked out is refused before it
	// too — so journalling them would hand that caller a way to grow the append-only trail at request
	// rate. Refused requests are not silent: the limiter writes exactly one admin.lockout row, at the
	// transition into locked-out, rather than one row per refusal. What the row may say about identity
	// is loginJournal's decision, and the password, the session cookie and the CSRF token are never
	// candidates for it.
	var auditErr, lockoutErr error
	if res.Attempted {
		loginTarget, loginCtx := loginJournal(ClientIP(r), body.Username, err == nil)
		if err == nil {
			// RR40-010: the actor is the administrator id Login derived from the verified credential —
			// not a body field — so GET /admin/audit?actor=… returns the logins that opened that
			// administrator's activity instead of leaving successful logins anonymous.
			auditErr = audit.AdminActor(r.Context(), s.db, s.now, string(httpx.ActorAdmin), res.AdminID,
				"admin.login", loginTarget, audit.OK, loginCtx)
		} else {
			auditErr = audit.Admin(r.Context(), s.db, s.now, "admin.login", loginTarget, loginOutcome(err), loginCtx)
		}
	}
	if res.Lockout && auditErr == nil {
		lockoutErr = audit.Admin(r.Context(), s.db, s.now, "admin.lockout", "", audit.Denied,
			map[string]any{"ip": ClientIP(r)})
	}
	auditFail := auditFirstError(auditErr, lockoutErr)
	if err != nil {
		if auditFail != nil {
			httpx.Logger(r.Context()).Warn("audit write failed", "requestId", httpx.RequestID(r.Context()), "detail", auditFail.Error())
		}
		return err
	}
	if auditFail != nil {
		// Fail closed, matching internal/releases/deploy.go and internal/appconfig: an
		// administrative action that cannot be journalled does not succeed. The session row stays
		// behind but is dead weight — its cookie was never echoed to the caller. RR40-014: this login
		// was withheld *because the trail was unavailable*, so it logs the way the rejected branch
		// above does rather than silently 5xx-ing.
		httpx.Logger(r.Context()).Warn("audit write failed; login refused", "requestId", httpx.RequestID(r.Context()), "detail", auditFail.Error())
		return auditFail
	}
	expiresAt := s.now().UTC().Add(SessionLifetime)
	http.SetCookie(w, CookieFor(res.Cookie, r.TLS != nil, SessionLifetime))
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"csrfToken": res.CSRF,
		"scopes":    []string{"admin"},
		"expiresAt": expiresAt,
	})
}

// handleLogout drops the session carried by the request cookie.
func (s *Service) handleLogout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(SessionCookie); err == nil && c.Value != "" {
		if err := s.Logout(r.Context(), c.Value); err != nil {
			return err
		}
		if err := audit.Admin(r.Context(), s.db, s.now, "admin.logout", "", audit.OK, nil); err != nil {
			return err
		}
	}
	http.SetCookie(w, CookieFor("", r.TLS != nil, -1))
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleMe reports the calling administrator.
func (s *Service) handleMe(w http.ResponseWriter, r *http.Request) error {
	actor := httpx.ActorFrom(r.Context())
	if actor == nil || actor.Kind != httpx.ActorAdmin || actor.ID == "" {
		return errUnauth("admin authentication required")
	}
	var username string
	err := s.db.QueryRowContext(r.Context(), `SELECT username FROM administrators WHERE id = ?`, actor.ID).Scan(&username)
	if err == sql.ErrNoRows {
		return errUnauth("administrator not found")
	}
	if err != nil {
		return errInternal("lookup admin", err)
	}
	resp := map[string]any{
		"adminId":  actor.ID,
		"username": username,
		"scopes":   actor.Scopes,
		"session":  actor.Session,
	}
	// A browser session needs its CSRF token again after a page reload; it is only returned to the
	// holder of the HttpOnly session cookie (same-origin, SameSite=Strict).
	if actor.Session {
		if c, err := r.Cookie(SessionCookie); err == nil {
			var csrf string
			if err := s.db.QueryRowContext(r.Context(), `SELECT csrf_token FROM admin_sessions WHERE id_hash = ?`, hashSecret(c.Value)).Scan(&csrf); err == nil {
				resp["csrfToken"] = csrf
			}
		}
	}
	return httpx.WriteJSON(w, http.StatusOK, resp)
}

func (s *Service) handleListTokens(w http.ResponseWriter, r *http.Request) error {
	tokens, err := s.ListTokens(r.Context())
	if err != nil {
		return err
	}
	if tokens == nil {
		tokens = []Token{}
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": tokens})
}

func (s *Service) handleCreateToken(w http.ResponseWriter, r *http.Request) error {
	actor := httpx.ActorFrom(r.Context())
	if actor == nil || actor.Kind != httpx.ActorAdmin || actor.ID == "" {
		return errUnauth("admin authentication required")
	}
	var body struct {
		Label      string   `json:"label"`
		Scopes     []string `json:"scopes"`
		AppIDs     []string `json:"appIds"`
		TTLSeconds int64    `json:"ttlSeconds"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	var ttl time.Duration
	if body.TTLSeconds > 0 {
		ttl = time.Duration(body.TTLSeconds) * time.Second
	} else if body.TTLSeconds < 0 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "ttlSeconds must not be negative")
	}
	token, err := s.CreateToken(r.Context(), actor.ID, body.Label, body.Scopes, body.AppIDs, ttl)
	if err != nil {
		return err
	}
	// The plaintext token is shown exactly once; look up the row we just created by hash.
	var id string
	if err := s.db.QueryRowContext(r.Context(),
		`SELECT id FROM admin_tokens WHERE token_hash = ?`, hashSecret(token)).Scan(&id); err != nil {
		return errInternal("lookup created token", err)
	}
	// Metadata only: the plaintext token is never written to the trail.
	if err := audit.Admin(r.Context(), s.db, s.now, "token.create", id, audit.OK, map[string]any{
		"label": body.Label, "scopes": body.Scopes, "appIds": body.AppIDs, "ttlSeconds": body.TTLSeconds,
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id, "token": token})
}

func (s *Service) handleRevokeToken(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if err := s.RevokeToken(r.Context(), id); err != nil {
		return err
	}
	if err := audit.Admin(r.Context(), s.db, s.now, "token.revoke", id, audit.OK, nil); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// loginJournal says what an admin.login row may report about one console POST (S-03, RR40-001 /
// RR40-010). verified is whether LoginAttempt accepted the submitted credential pair; every failed
// outcome — wrong password, unknown username, a verifier error — counts as not verified.
//
// A refused attempt is recorded anonymously: target is empty and the context carries nothing but the
// client address, because the username in a rejected POST is unverified input that may well be a
// password typed into the wrong field, and the trail cannot be edited afterwards. Once the pair
// verifies, the submitted username has become the authenticated identity (the verifier only succeeds
// against the configured administrator), so it is safe to name as the row's target and to repeat in
// the context.
func loginJournal(remoteIP, submitted string, verified bool) (target string, fields map[string]any) {
	if !verified {
		return "", map[string]any{"ip": remoteIP}
	}
	return submitted, map[string]any{"ip": remoteIP, "username": submitted}
}

// loginOutcome maps a Login result to an audit outcome: a rejected attempt records error, a
// successful one records ok. The caller never records a denied login as 'denied': DENIED is
// reserved for an authorisation decision (internal/permissions), and an authentication failure
// is a failed action. (admin.lockout is the exception: a lockout *is* a refusal decision, and it
// records Denied.)
func loginOutcome(err error) string {
	if err != nil {
		return audit.Error
	}
	return audit.OK
}

// auditFirstError returns the first non-nil audit failure, so a login that failed to journal both
// its event and a lockout reports the failure that blocks it.
func auditFirstError(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
