// Package preview implements the admin-side preview command relay.
package preview

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net"

	"database/sql"
	"encoding/json"
	"errors"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/auth"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

type Service struct {
	db      *sql.DB
	now     func() time.Time
	mu      sync.Mutex
	signals map[string]chan struct{}
	tokens  map[[32]byte]driverToken
	auth    *auth.Service
	bundles BundleSource
}

func New(db *sql.DB, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db: db, now: now, signals: map[string]chan struct{}{}, tokens: map[[32]byte]driverToken{}}
}

type BundleSource interface {
	Bundle(context.Context, string, int) (string, json.RawMessage, error)
}

func (s *Service) SetBundleSource(b BundleSource) { s.bundles = b }
func (s *Service) SetAuth(a *auth.Service)        { s.auth = a }

func (s *Service) signal(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.signals[id]; c != nil {
		close(c)
	}
	s.signals[id] = make(chan struct{})
}
func (s *Service) watch(id string) <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.signals[id] == nil {
		s.signals[id] = make(chan struct{})
	}
	return s.signals[id]
}
func (s *Service) pause(ctx context.Context, ch <-chan struct{}, deadline time.Time) error {
	d := time.Until(deadline)
	if d <= 0 {
		return context.DeadlineExceeded
	}
	if d > 250*time.Millisecond {
		d = 250 * time.Millisecond
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-ch:
		return nil
	case <-t.C:
		return nil
	}
}

type Session struct {
	ID         string `json:"id"`
	AppID      string `json:"appId"`
	Generation int    `json:"generation"`
	Profile    string `json:"profile"`
	ExpiresAt  string `json:"expiresAt"`
	ConsoleURL string `json:"consoleUrl"`
}

func (s *Service) session(ctx context.Context, id, origin string) (Session, error) {
	var v Session
	var status string
	err := s.db.QueryRowContext(ctx, `SELECT id, app_id, generation, profile, expires_at, status FROM preview_sessions WHERE id=?`, id).Scan(&v.ID, &v.AppID, &v.Generation, &v.Profile, &v.ExpiresAt, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return v, httpx.Errorf(httpx.CodeNotFound, "preview session not found")
	}
	if err != nil {
		return v, err
	}
	expiry, err := time.Parse(time.RFC3339Nano, v.ExpiresAt)
	if err != nil {
		return v, err
	}
	if status != "active" || !s.now().Before(expiry) {
		if s.auth != nil {
			_ = s.auth.RevokePreviewSessions(ctx, id)
		}
		return v, httpx.Errorf(httpx.CodeNotFound, "preview session not found")
	}
	v.ConsoleURL = origin + "/#/preview/" + v.ID
	return v, nil
}
func origin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}
func (s *Service) allowedDev(r *http.Request, v Session) error {
	actor := httpx.ActorFrom(r.Context())
	if !actor.HasScope("dev") {
		return httpx.Errorf(httpx.CodeForbidden, "missing required scope \"dev\"")
	}
	if !actor.AllowsApp(v.AppID) {
		return httpx.Errorf(httpx.CodeNotFound, "preview session not found")
	}
	return nil
}
func (s *Service) allowedDriver(r *http.Request, v Session) error {
	actor := httpx.ActorFrom(r.Context())
	if actor.HasScope("dev") {
		if !actor.AllowsApp(v.AppID) {
			return httpx.Errorf(httpx.CodeNotFound, "preview session not found")
		}
		return nil
	}
	if actor.HasScope(auth.ScopePreview) {
		if !actor.Session || s.auth == nil {
			return httpx.Errorf(httpx.CodeForbidden, "preview session not allowed")
		}
		boundID, ok := s.auth.PreviewSessionID(r)
		if !ok || boundID != v.ID || !actor.AllowsApp(v.AppID) {
			return httpx.Errorf(httpx.CodeForbidden, "preview session not allowed")
		}
		return nil
	}
	return httpx.Errorf(httpx.CodeForbidden, "missing required scope \"dev\"")
}
func Routes(d *httpx.Deps) []httpx.Route {
	s := New(d.DB, d.Now)
	if x, ok := d.Services["preview"].(*Service); ok {
		s = x
	}
	return s.Routes()
}
func (s *Service) Routes() []httpx.Route {
	base := "/preview/sessions"
	return []httpx.Route{
		{Method: "POST", Pattern: base, Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.create},
		{Method: "GET", Pattern: base + "/{id}/bundle", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.bundle},
		{Method: "GET", Pattern: base + "/{id}", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.get},
		{Method: "POST", Pattern: base + "/{id}/close", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.close},
		{Method: "POST", Pattern: base + "/{id}/commands", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.command},
		{Method: "POST", Pattern: base + "/{id}/driver-token", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.issueDriverToken},
		{Method: "POST", Pattern: "/preview/driver/redeem", Auth: httpx.AuthNone, Handler: s.redeemDriverToken},
		{Method: "GET", Pattern: base + "/{id}/driver-next", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.driverNext},
		{Method: "GET", Pattern: base + "/{id}/next", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.next},
		{Method: "POST", Pattern: base + "/{id}/results", Auth: httpx.AuthAdmin, Scope: "dev", MaxBody: 2 << 20, Handler: s.result},
	}
}
func (s *Service) create(w http.ResponseWriter, r *http.Request) error {
	actor := httpx.ActorFrom(r.Context())
	if !actor.HasScope("dev") {
		return httpx.Errorf(httpx.CodeForbidden, "missing required scope \"dev\"")
	}
	var in struct {
		AppID      string `json:"appId"`
		Generation int    `json:"generation"`
		Profile    string `json:"profile"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		return err
	}
	if in.AppID == "" || (in.Profile != "watch" && in.Profile != "iphone" && in.Profile != "android") || in.Generation < 0 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid app, generation or profile")
	}
	if !actor.AllowsApp(in.AppID) {
		return httpx.Errorf(httpx.CodeNotFound, "app not found")
	}
	var gen int
	var err error
	if in.Generation == 0 {
		err = s.db.QueryRowContext(r.Context(), `SELECT COALESCE(MAX(generation),0) FROM generations WHERE app_id=?`, in.AppID).Scan(&gen)
	} else {
		err = s.db.QueryRowContext(r.Context(), `SELECT generation FROM generations WHERE app_id=? AND generation=?`, in.AppID, in.Generation).Scan(&gen)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.Errorf(httpx.CodeNotFound, "generation not found")
	}
	if err != nil {
		return err
	}
	if gen == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "generation not found")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	now := s.now().UTC()
	v := Session{ID: id.String(), AppID: in.AppID, Generation: gen, Profile: in.Profile, ExpiresAt: now.Add(2 * time.Hour).Format(time.RFC3339Nano)}
	v.ConsoleURL = origin(r) + "/#/preview/" + v.ID
	_, err = s.db.ExecContext(r.Context(), `INSERT INTO preview_sessions (id,app_id,generation,profile,status,created_at,expires_at) VALUES (?,?,?,?,?,?,?)`, v.ID, v.AppID, gen, v.Profile, "active", now.Format(time.RFC3339Nano), v.ExpiresAt)
	if err != nil {
		return err
	}
	// V-01: opening a preview session hands a released bundle to a browser, so its lifecycle is
	// journalled like the debug-session lifecycle internal/debugsess already records.
	if e := audit.Admin(r.Context(), s.db, s.now, "preview.start", v.ID, audit.OK, map[string]any{
		"appId": v.AppID, "generation": gen, "profile": v.Profile,
	}); e != nil {
		return e
	}
	return httpx.WriteJSON(w, http.StatusCreated, v)
}
func (s *Service) get(w http.ResponseWriter, r *http.Request) error {
	v, e := s.session(r.Context(), r.PathValue("id"), origin(r))
	if e != nil {
		return e
	}
	if e = s.allowedDriver(r, v); e != nil {
		return e
	}
	return httpx.WriteJSON(w, 200, v)
}
func (s *Service) close(w http.ResponseWriter, r *http.Request) error {
	v, e := s.session(r.Context(), r.PathValue("id"), origin(r))
	if e != nil {
		return e
	}
	if e = s.allowedDev(r, v); e != nil {
		return e
	}
	_, e = s.db.ExecContext(r.Context(), `UPDATE preview_sessions SET status='closed' WHERE id=?`, v.ID)
	s.mu.Lock()
	for k, t := range s.tokens {
		if t.session == v.ID {
			delete(s.tokens, k)
		}
	}
	s.mu.Unlock()
	s.signal(v.ID)
	if e != nil {
		return e
	}
	if s.auth != nil {
		if e = s.auth.RevokePreviewSessions(r.Context(), v.ID); e != nil {
			return e
		}
	}
	if e := audit.Admin(r.Context(), s.db, s.now, "preview.close", v.ID, audit.OK, map[string]any{
		"appId": v.AppID, "generation": v.Generation,
	}); e != nil {
		return e
	}
	return httpx.WriteJSON(w, 200, map[string]bool{"closed": true})
}

var refPattern = regexp.MustCompile(`^e[0-9]{1,5}$`)

func validate(command string, args map[string]any) error {
	switch command {
	case "snapshot", "tap", "input", "scroll", "wait", "inspect", "logs", "eval", "reset", "simulate", "screenshot":
	default:
		return httpx.Errorf(httpx.CodeInvalidArgument, "unknown command")
	}
	if command == "tap" || command == "input" || command == "scroll" || command == "inspect" {
		v, ok := args["ref"].(string)
		if !ok || !refPattern.MatchString(v) {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid ref")
		}
	}
	if command == "input" {
		v, ok := args["text"].(string)
		if !ok || len(v) > 4096 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid text")
		}
	}
	if command == "scroll" {
		v, _ := args["direction"].(string)
		if v != "up" && v != "down" && v != "left" && v != "right" {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid direction")
		}
	}
	if command == "eval" {
		v, ok := args["code"].(string)
		if !ok || len(v) == 0 || len(v) > 65536 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid code")
		}
	}
	if x, ok := args["timeoutMs"]; ok {
		v, ok := x.(float64)
		if !ok || v < 1 || v > 30000 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid timeoutMs")
		}
	}
	return nil
}
func (s *Service) command(w http.ResponseWriter, r *http.Request) error {
	v, e := s.session(r.Context(), r.PathValue("id"), origin(r))
	if e != nil {
		return e
	}
	if e = s.allowedDev(r, v); e != nil {
		return e
	}
	var in struct {
		Command string         `json:"command"`
		Args    map[string]any `json:"args"`
	}
	if e = httpx.DecodeJSON(r, &in); e != nil {
		return e
	}
	if e = validate(in.Command, in.Args); e != nil {
		return e
	}
	id, e := uuid.NewV7()
	if e != nil {
		return e
	}
	b, e := json.Marshal(in.Args)
	if e != nil {
		return e
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	_, e = s.db.ExecContext(r.Context(), `INSERT INTO debug_commands(id,session_id,command,args_json,status,created_at,updated_at) VALUES(?,?,?,?, 'pending',?,?)`, id.String(), v.ID, in.Command, string(b), now, now)
	if e != nil {
		return e
	}
	s.signal(v.ID)
	duration := 30 * time.Second
	if n, ok := in.Args["timeoutMs"].(float64); ok {
		duration = time.Duration(n) * time.Millisecond
	}
	deadline := time.Now().Add(duration)
	for {
		ch := s.watch(v.ID)
		if _, e = s.session(r.Context(), v.ID, origin(r)); e != nil {
			return e
		}
		var status string
		var result sql.NullString
		e = s.db.QueryRowContext(r.Context(), `SELECT status,result_json FROM debug_commands WHERE id=? AND session_id=?`, id.String(), v.ID).Scan(&status, &result)
		if e != nil {
			return e
		}
		if status == "done" || status == "failed" {
			var payload any
			if result.Valid {
				if e = json.Unmarshal([]byte(result.String), &payload); e != nil {
					return e
				}
			}
			key := "result"
			if status == "failed" {
				key = "error"
			}
			return httpx.WriteJSON(w, 200, map[string]any{"id": id.String(), "status": status, key: payload})
		}
		if !time.Now().Before(deadline) {
			_, _ = s.db.ExecContext(r.Context(), `UPDATE debug_commands SET status='expired' WHERE id=? AND status IN ('pending','delivered')`, id.String())
			return httpx.Errorf(httpx.CodeTimeout, "no preview page is attached — open %s or run `smush preview start` with Playwright available", v.ConsoleURL)
		}
		if e = s.pause(r.Context(), ch, deadline); e != nil && !errors.Is(e, context.DeadlineExceeded) {
			return e
		}
	}
}
func (s *Service) next(w http.ResponseWriter, r *http.Request) error       { return s.poll(w, r, false) }
func (s *Service) driverNext(w http.ResponseWriter, r *http.Request) error { return s.poll(w, r, true) }
func (s *Service) poll(w http.ResponseWriter, r *http.Request, driver bool) error {
	if !httpx.ActorFrom(r.Context()).Session {
		return httpx.Errorf(httpx.CodeForbidden, "a browser session is required")
	}
	v, e := s.session(r.Context(), r.PathValue("id"), origin(r))
	if e != nil {
		return e
	}
	if e = s.allowedDriver(r, v); e != nil {
		return e
	}
	wait := 25
	if x := r.URL.Query().Get("wait"); x != "" {
		wait, e = strconv.Atoi(x)
		if e != nil || wait < 0 || wait > 25 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid wait")
		}
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		ch := s.watch(v.ID)
		if _, e = s.session(r.Context(), v.ID, origin(r)); e != nil {
			return e
		}
		var id, command, args string
		op := "!="
		if driver {
			op = "="
		}
		e = s.db.QueryRowContext(r.Context(), `UPDATE debug_commands SET status='delivered',updated_at=? WHERE id=(SELECT id FROM debug_commands WHERE session_id=? AND status='pending' AND command `+op+` 'screenshot' ORDER BY created_at,id LIMIT 1) AND status='pending' RETURNING id,command,args_json`, s.now().UTC().Format(time.RFC3339Nano), v.ID).Scan(&id, &command, &args)
		if e == nil {
			var a any
			if e = json.Unmarshal([]byte(args), &a); e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, map[string]any{"id": id, "command": command, "args": a})
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if !time.Now().Before(deadline) {
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
		if e = s.pause(r.Context(), ch, deadline); e != nil && !errors.Is(e, context.DeadlineExceeded) {
			return e
		}
	}
}
func (s *Service) result(w http.ResponseWriter, r *http.Request) error {
	if !httpx.ActorFrom(r.Context()).Session {
		return httpx.Errorf(httpx.CodeForbidden, "a browser session is required")
	}
	v, e := s.session(r.Context(), r.PathValue("id"), origin(r))
	if e != nil {
		return e
	}
	if e = s.allowedDriver(r, v); e != nil {
		return e
	}
	var in struct {
		CommandID string          `json:"commandId"`
		OK        bool            `json:"ok"`
		Result    json.RawMessage `json:"result"`
		Error     json.RawMessage `json:"error"`
	}
	if e = httpx.DecodeJSON(r, &in); e != nil {
		return e
	}
	payload := in.Result
	status := "done"
	if !in.OK {
		payload = in.Error
		status = "failed"
	}
	if len(payload) == 0 {
		payload = []byte("null")
	}
	res, e := s.db.ExecContext(r.Context(), `UPDATE debug_commands SET status=?,result_json=?,updated_at=? WHERE id=? AND session_id=? AND status='delivered'`, status, string(payload), s.now().UTC().Format(time.RFC3339Nano), in.CommandID, v.ID)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return e
	}
	if n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "command not found")
	}
	s.signal(v.ID)
	return httpx.WriteJSON(w, 200, map[string]bool{"accepted": true})
}

type driverToken struct {
	session, admin string
	expires        time.Time
}

func (s *Service) issueDriverToken(w http.ResponseWriter, r *http.Request) error {
	v, err := s.session(r.Context(), r.PathValue("id"), origin(r))
	if err != nil {
		return err
	}
	if err = s.allowedDev(r, v); err != nil {
		return err
	}
	actor := httpx.ActorFrom(r.Context())
	if actor == nil || actor.Kind != httpx.ActorAdmin || actor.ID == "" {
		return httpx.Errorf(httpx.CodeForbidden, "admin actor required")
	}
	var raw [32]byte
	if _, err = rand.Read(raw[:]); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(token))
	s.mu.Lock()
	for k, t := range s.tokens {
		if !s.now().Before(t.expires) {
			delete(s.tokens, k)
		}
	}
	s.tokens[hash] = driverToken{v.ID, actor.ID, s.now().Add(5 * time.Minute)}
	s.mu.Unlock()
	// RR40-011: minting a bearer credential that redeems into an app-scoped console session is an
	// administrative change even though its value may never be written down, so the trail carries
	// the event with metadata only — the session id, never the token — exactly like token.create.
	if e := audit.Admin(r.Context(), s.db, s.now, "preview.driver_token", v.ID, audit.OK, map[string]any{
		"sessionId": v.ID, "appId": v.AppID, "generation": v.Generation,
	}); e != nil {
		s.mu.Lock()
		delete(s.tokens, hash)
		s.mu.Unlock()
		return e
	}
	return httpx.WriteJSON(w, http.StatusCreated, map[string]string{"token": token})
}
func (s *Service) redeemDriverToken(w http.ResponseWriter, r *http.Request) error {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return httpx.Errorf(httpx.CodeForbidden, "loopback required")
	}
	var in struct {
		Token string `json:"token"`
	}
	if err := httpx.DecodeJSON(r, &in); err != nil {
		return err
	}
	hash := sha256.Sum256([]byte(in.Token))
	s.mu.Lock()
	token, ok := s.tokens[hash]
	delete(s.tokens, hash)
	s.mu.Unlock()
	if !ok || !s.now().Before(token.expires) {
		return httpx.Errorf(httpx.CodeUnauthenticated, "invalid driver token")
	}
	v, err := s.session(r.Context(), token.session, origin(r))
	if err != nil {
		return err
	}
	if s.auth == nil {
		return httpx.Errorf(httpx.CodeUnavailable, "session minting unavailable")
	}
	ttl := 2 * time.Hour
	exp, err := time.Parse(time.RFC3339Nano, v.ExpiresAt)
	if err != nil {
		return err
	}
	if remaining := exp.Sub(s.now()); remaining < ttl {
		ttl = remaining
	}
	cookie, csrf, err := s.auth.MintPreviewSession(r.Context(), token.admin, v.AppID, v.ID, ttl)
	if err != nil {
		return err
	}
	http.SetCookie(w, auth.CookieFor(cookie, r.TLS != nil, ttl))
	return httpx.WriteJSON(w, http.StatusOK, map[string]string{"csrfToken": csrf, "consoleUrl": v.ConsoleURL})
}

func (s *Service) bundle(w http.ResponseWriter, r *http.Request) error {
	v, err := s.session(r.Context(), r.PathValue("id"), origin(r))
	if err != nil {
		return err
	}
	if err = s.allowedDriver(r, v); err != nil {
		return err
	}
	if s.bundles == nil {
		return httpx.Errorf(httpx.CodeUnavailable, "preview bundle source unavailable")
	}
	bundle, manifest, err := s.bundles.Bundle(r.Context(), v.AppID, v.Generation)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, 200, map[string]any{"bundle": bundle, "manifest": manifest})
}
