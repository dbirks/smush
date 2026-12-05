package auth

import (
	"context"
	"database/sql"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

// ScopePreview is the restricted scope assigned to sessions minted from preview driver tokens.
const ScopePreview = "preview"

const maxConcurrentPasswordVerifies = 2

type previewBinding struct {
	appID            string
	previewSessionID string
	expiresAt        time.Time
}

type sessionState struct {
	verifySem  chan struct{}
	verifyHook func(hash, pw string) bool

	mu        sync.Mutex
	byHash    map[string]previewBinding
	byPreview map[string]map[string]struct{}
}

var (
	sessionStatesMu sync.Mutex
	sessionStates   = map[*Service]*sessionState{}
)

func (s *Service) state() *sessionState {
	sessionStatesMu.Lock()
	defer sessionStatesMu.Unlock()
	st, ok := sessionStates[s]
	if !ok {
		st = &sessionState{
			verifySem: make(chan struct{}, maxConcurrentPasswordVerifies),
			byHash:    make(map[string]previewBinding),
			byPreview: make(map[string]map[string]struct{}),
		}
		sessionStates[s] = st
	}
	return st
}

// LoginResult is what one console login attempt reports, so its caller can decide what belongs in
// the audit trail (RR40-001) and who to name as the actor (RR40-010).
type LoginResult struct {
	// Cookie and CSRF are set on success only.
	Cookie string
	CSRF   string
	// AdminID is the administrator the successful login authenticated; it is server-derived from the
	// credentials, never from a body field, which is what makes it safe to journal as the actor.
	AdminID string
	// Attempted reports that the request consumed a failed-login budget slot, i.e. it reached
	// password verification. Only such a request (and a successful one) is worth an admin.login row:
	// an empty-credential POST and a POST refused by the lockout cost the server nothing, so
	// journalling them would let an anonymous caller grow the append-only trail at request rate.
	Attempted bool
	// Lockout reports that this attempt is the one that exhausted the budget, i.e. the limiter
	// transitioned into locked-out here. It is true exactly once per lockout, so the trail carries
	// one admin.lockout row instead of one row per refused request.
	Lockout bool
}

// Login authenticates a console administrator and opens a web session. Failed logins are rate
// limited per client IP and per username (MaxFailedLogins per FailedLoginWindow, in-memory,
// using the injected clock); further attempts return a QUOTA *httpx.Problem. Attempts are reserved
// atomically before password verification (and cleared/refunded on success), and concurrent
// password verifications are bounded to 2. Every rejected attempt performs exactly one Argon2id
// verification (unknown or password-less usernames verify against a fixed dummy hash) and returns
// the identical UNAUTHENTICATED "invalid credentials" problem, so neither the message nor the
// timing discloses whether the account exists. On success the caller receives the raw cookie value
// (only its sha256 is stored) and the CSRF token for the session. Sessions live SessionLifetime
// absolutely and SessionIdle while unused.
//
// Callers that journal the attempt (the console login route) use LoginAttempt, which also reports
// whether the request was worth an event and whether it started a lockout.
func (s *Service) Login(ctx context.Context, username, password, clientIP string) (cookie, csrf string, err error) {
	res, err := s.LoginAttempt(ctx, username, password, clientIP)
	return res.Cookie, res.CSRF, err
}

// LoginAttempt is Login with the two facts the audit trail needs (see LoginResult).
func (s *Service) LoginAttempt(ctx context.Context, username, password, clientIP string) (LoginResult, error) {
	if username == "" || password == "" {
		return LoginResult{}, httpx.Errorf(httpx.CodeInvalidArgument, "username and password are required")
	}
	keys := []string{"ip:" + clientIP, "user:" + username}
	reservedAt, ok, exhausted := s.reserveAttempt(keys)
	if !ok {
		// The client is already locked out. The lockout itself was journalled when it started.
		return LoginResult{}, httpx.Errorf(httpx.CodeQuota, "too many failed logins, try again later")
	}
	st := s.state()
	select {
	case st.verifySem <- struct{}{}:
	default:
		s.refundAttempt(keys, reservedAt)
		return LoginResult{}, httpx.Errorf(httpx.CodeQuota, "too many concurrent logins, try again later")
	}
	verify := VerifyPassword
	if st.verifyHook != nil {
		verify = st.verifyHook
	}
	adminID, phc, err := s.passwordHashOf(ctx, username)
	// Constant work: an unknown username, or one whose login is disabled because no password is
	// configured, verifies against the fixed dummy hash with the same Argon2id parameters instead
	// of skipping the verification. Rejected logins therefore cost the same whether or not the
	// account exists, so response time is not a user-enumeration oracle. The dummy result is always
	// discarded: the dummy password is not a credential.
	constantWork := err == sql.ErrNoRows || (err == nil && phc == "")
	if constantWork {
		phc, err = dummyHash(), nil
	}
	matched := err == nil && phc != "" && verify(phc, password) && !constantWork
	<-st.verifySem
	if err != nil && err != sql.ErrNoRows {
		s.refundAttempt(keys, reservedAt)
		return LoginResult{}, err
	}
	if !matched {
		// The attempt cost a password verification, so it is a real (failed) administrative login
		// attempt worth one trail row; and if it was the attempt that filled the budget, one
		// admin.lockout row too. No username is named here: it may be a password typed into the wrong
		// field, and the trail is append-only.
		return LoginResult{Attempted: true, Lockout: exhausted}, errUnauth("invalid credentials") // do not distinguish user vs password
	}
	cookie, err := newSecret(32)
	if err != nil {
		s.refundAttempt(keys, reservedAt)
		return LoginResult{}, err
	}
	csrf, err := newSecret(32)
	if err != nil {
		s.refundAttempt(keys, reservedAt)
		return LoginResult{}, err
	}
	now := s.now().UTC()
	scopes := encodeJSON([]string{"admin"})
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO admin_sessions (id_hash, admin_id, csrf_token, scopes, created_at, expires_at, last_seen_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		hashSecret(cookie), adminID, csrf, scopes,
		store.FormatTime(now), store.FormatTime(now.Add(SessionLifetime)), store.FormatTime(now))
	if err != nil {
		s.refundAttempt(keys, reservedAt)
		return LoginResult{}, errInternal("create session", err)
	}
	s.clearFails(keys)
	return LoginResult{Cookie: cookie, CSRF: csrf, AdminID: adminID, Attempted: true}, nil
}

// Logout drops the session identified by a raw cookie value. Unknown values are a no-op.
func (s *Service) Logout(ctx context.Context, cookie string) error {
	idHash := hashSecret(cookie)
	s.removePreviewBinding(idHash)
	if _, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE id_hash = ?`, idHash); err != nil {
		return errInternal("logout", err)
	}
	return nil
}

// actorForSession resolves the smush_session cookie to an admin actor, enforcing absolute and
// idle expiry, preview-session bindings, CSRF on unsafe methods, and refreshing last_seen_at.
func (s *Service) actorForSession(r *http.Request, cookie string) (*httpx.Actor, error) {
	ctx := r.Context()
	idHash := hashSecret(cookie)
	var (
		adminID, csrf, scopes, createdAt, expiresAt, lastSeen string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT admin_id, csrf_token, scopes, created_at, expires_at, last_seen_at
		 FROM admin_sessions WHERE id_hash = ?`, idHash).
		Scan(&adminID, &csrf, &scopes, &createdAt, &expiresAt, &lastSeen)
	if err == sql.ErrNoRows {
		s.removePreviewBinding(idHash)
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
	scopeList := decodeStringList(scopes)
	var appIDs []string
	if slices.Contains(scopeList, ScopePreview) {
		binding, ok := s.lookupPreviewBinding(idHash, now)
		if !ok {
			_ = s.dropSession(ctx, cookie)
			return nil, errUnauth("session expired")
		}
		var pStatus, pExpires string
		pErr := s.db.QueryRowContext(ctx,
			`SELECT status, expires_at FROM preview_sessions WHERE id = ?`, binding.previewSessionID).
			Scan(&pStatus, &pExpires)
		if pErr == nil {
			pExp, parseErr := time.Parse(time.RFC3339Nano, pExpires)
			if pStatus != "active" || parseErr != nil || !now.Before(pExp) {
				_ = s.RevokePreviewSessions(ctx, binding.previewSessionID)
				return nil, errUnauth("session expired")
			}
		} else if pErr != sql.ErrNoRows {
			return nil, errInternal("lookup preview session", pErr)
		}
		appIDs = []string{binding.appID}
	}
	if unsafeMethod(r.Method) && !subtleEqual([]byte(r.Header.Get(CSRFHeader)), []byte(csrf)) {
		return nil, httpx.Errorf(httpx.CodeForbidden, "missing or invalid X-CSRF-Token")
	}
	if _, err := s.db.ExecContext(ctx,
		`UPDATE admin_sessions SET last_seen_at = ? WHERE id_hash = ?`,
		store.FormatTime(now.UTC()), idHash); err != nil {
		return nil, errInternal("touch session", err)
	}
	return &httpx.Actor{
		Kind:     httpx.ActorAdmin,
		ID:       adminID,
		Scopes:   scopeList,
		AppIDs:   appIDs,
		Session:  true,
		ClientIP: ClientIP(r),
	}, nil
}

func (s *Service) dropSession(ctx context.Context, cookie string) error {
	idHash := hashSecret(cookie)
	s.removePreviewBinding(idHash)
	_, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE id_hash = ?`, idHash)
	return err
}

// reserveAttempt atomically prunes expired entries and checks/reserves one failure slot across all
// keys. The third result reports that the reservation just *exhausted* the budget, i.e. this is the
// request that puts the client into locked-out state — reported once, because every later request is
// refused above the append (RR40-001: that is the transition worth journalling, not each refusal).
func (s *Service) reserveAttempt(keys []string) (time.Time, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	cutoff := now.Add(-FailedLoginWindow)
	for _, k := range keys {
		recent := s.fails[k][:0]
		for _, t := range s.fails[k] {
			if t.After(cutoff) {
				recent = append(recent, t)
			}
		}
		s.fails[k] = recent
		if len(recent) >= MaxFailedLogins {
			return time.Time{}, false, false
		}
	}
	exhausted := false
	for _, k := range keys {
		s.fails[k] = append(s.fails[k], now)
		if len(s.fails[k]) >= MaxFailedLogins {
			exhausted = true
		}
	}
	return now, true, exhausted
}

func (s *Service) refundAttempt(keys []string, reservedAt time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		list := s.fails[k]
		for i := len(list) - 1; i >= 0; i-- {
			if list[i].Equal(reservedAt) {
				s.fails[k] = append(list[:i], list[i+1:]...)
				break
			}
		}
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
		if scope == "admin" || scope == ScopePreview {
			return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "minted sessions cannot have %s scope", scope)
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

// MintPreviewSession creates a short-lived session restricted to ScopePreview, a single app, and
// a single preview session. Bindings are held in memory (the admin_sessions schema has no
// preview_session_id column) and fail closed on server restart or preview revocation.
func (s *Service) MintPreviewSession(ctx context.Context, adminID, appID, previewSessionID string, ttl time.Duration) (cookie, csrf string, err error) {
	if adminID == "" || appID == "" || previewSessionID == "" || ttl <= 0 || ttl > 2*time.Hour {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid preview session parameters")
	}
	cookie, err = newSecret(32)
	if err != nil {
		return "", "", err
	}
	csrf, err = newSecret(32)
	if err != nil {
		return "", "", err
	}
	idHash := hashSecret(cookie)
	now := s.now().UTC()
	exp := now.Add(ttl)
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO admin_sessions (id_hash, admin_id, csrf_token, scopes, created_at, expires_at, last_seen_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		idHash, adminID, csrf, encodeJSON([]string{ScopePreview}), store.FormatTime(now), store.FormatTime(exp), store.FormatTime(now))
	if err != nil {
		return "", "", errInternal("create session", err)
	}
	st := s.state()
	st.mu.Lock()
	st.byHash[idHash] = previewBinding{appID: appID, previewSessionID: previewSessionID, expiresAt: exp}
	if st.byPreview[previewSessionID] == nil {
		st.byPreview[previewSessionID] = make(map[string]struct{})
	}
	st.byPreview[previewSessionID][idHash] = struct{}{}
	st.mu.Unlock()
	return cookie, csrf, nil
}

// PreviewSessionID returns the bound preview session ID for the request's session cookie, if
// active and unexpired.
func (s *Service) PreviewSessionID(r *http.Request) (string, bool) {
	if r == nil {
		return "", false
	}
	c, err := r.Cookie(SessionCookie)
	if err != nil || c.Value == "" {
		return "", false
	}
	b, ok := s.lookupPreviewBinding(hashSecret(c.Value), s.now())
	if !ok {
		return "", false
	}
	return b.previewSessionID, true
}

// RevokePreviewSessions invalidates all minted sessions bound to previewSessionID.
func (s *Service) RevokePreviewSessions(ctx context.Context, previewSessionID string) error {
	if previewSessionID == "" {
		return nil
	}
	st := s.state()
	st.mu.Lock()
	hashesMap := st.byPreview[previewSessionID]
	if len(hashesMap) == 0 {
		st.mu.Unlock()
		return nil
	}
	hashes := make([]string, 0, len(hashesMap))
	for h := range hashesMap {
		hashes = append(hashes, h)
		delete(st.byHash, h)
	}
	delete(st.byPreview, previewSessionID)
	st.mu.Unlock()

	for _, h := range hashes {
		if _, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE id_hash = ?`, h); err != nil {
			return errInternal("revoke preview sessions", err)
		}
	}
	return nil
}

func (s *Service) lookupPreviewBinding(idHash string, now time.Time) (previewBinding, bool) {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	b, ok := st.byHash[idHash]
	if !ok {
		return previewBinding{}, false
	}
	if !now.Before(b.expiresAt) {
		delete(st.byHash, idHash)
		if m := st.byPreview[b.previewSessionID]; m != nil {
			delete(m, idHash)
			if len(m) == 0 {
				delete(st.byPreview, b.previewSessionID)
			}
		}
		return previewBinding{}, false
	}
	return b, true
}

func (s *Service) removePreviewBinding(idHash string) {
	st := s.state()
	st.mu.Lock()
	defer st.mu.Unlock()
	b, ok := st.byHash[idHash]
	if !ok {
		return
	}
	delete(st.byHash, idHash)
	if m := st.byPreview[b.previewSessionID]; m != nil {
		delete(m, idHash)
		if len(m) == 0 {
			delete(st.byPreview, b.previewSessionID)
		}
	}
}
