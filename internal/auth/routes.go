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
	cookie, csrf, err := s.Login(r.Context(), body.Username, body.Password, ClientIP(r))
	// S-03 / spec "Audit administrative changes": every console login attempt is journalled,
	// successful or not. Only a successful attempt names the username: a rejected one may carry a
	// password typed into the wrong field, and the trail is append-only. Neither the password nor
	// the session cookie nor the CSRF token ever reaches the trail.
	loginTarget, loginCtx := "", map[string]any{"ip": ClientIP(r)}
	if err == nil {
		loginTarget = body.Username
		loginCtx["username"] = body.Username
	}
	auditErr := audit.Admin(r.Context(), s.db, s.now, "admin.login", loginTarget, loginOutcome(err), loginCtx)
	if err != nil {
		if auditErr != nil {
			httpx.Logger(r.Context()).Warn("audit write failed", "requestId", httpx.RequestID(r.Context()), "detail", auditErr.Error())
		}
		return err
	}
	if auditErr != nil {
		// Fail closed, matching internal/releases/deploy.go and internal/appconfig: an
		// administrative action that cannot be journalled does not succeed. The session row stays
		// behind but is dead weight — its cookie was never echoed to the caller.
		return auditErr
	}
	expiresAt := s.now().UTC().Add(SessionLifetime)
	http.SetCookie(w, CookieFor(cookie, r.TLS != nil, SessionLifetime))
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"csrfToken": csrf,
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
// is a failed action.
func loginOutcome(err error) string {
	if err != nil {
		return audit.Error
	}
	return audit.OK
}
