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
	// S-03 / spec "Audit administrative changes": a console login attempt is journalled when it is
	// an attempt — one that cost the server a password verification — and not otherwise (RR40-001).
	// This route is AuthNone, so journalling every POST would let an anonymous caller append to the
	// append-only trail at request rate for free: an empty-credential POST never reaches the
	// verifier, and a POST from a locked-out client is refused *before* the verifier, so both are
	// cheaper than the request they would record. What the refused requests do get is one
	// admin.lockout row, written when the limiter transitions into locked-out — one row per lockout,
	// not one per refusal. Only a successful attempt names the username: a rejected one may carry a
	// password typed into the wrong field. Neither the password nor the session cookie nor the CSRF
	// token ever reaches the trail.
	loginTarget, loginCtx := "", map[string]any{"ip": ClientIP(r)}
	var auditErr, lockoutErr error
	if res.Attempted {
		if err == nil {
			loginTarget = body.Username
			loginCtx["username"] = body.Username
			// RR40-010: name the administrator this login authenticated instead of leaving the row
			// anonymous, so GET /admin/audit?actor=… returns the logins that opened an admin's
			// activity. The id is what Login resolved from the verified credential, not a body field.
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
