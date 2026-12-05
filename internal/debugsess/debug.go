// Package debugsess implements app-scoped device debug sessions.
package debugsess

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

type Service struct {
	db  *sql.DB
	now func() time.Time
}

func Routes(d *httpx.Deps) []httpx.Route {
	s := &Service{d.DB, d.Now}
	if s.now == nil {
		s.now = time.Now
	}
	return []httpx.Route{
		{Method: "POST", Pattern: "/debug/sessions", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.create},
		{Method: "GET", Pattern: "/debug/sessions", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.list},
		{Method: "POST", Pattern: "/debug/sessions/{id}/close", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.close},
		{Method: "POST", Pattern: "/debug/sessions/{id}/commands", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.command},
		{Method: "GET", Pattern: "/debug/sessions/{id}/commands/{cmd}", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.getCommand},
		{Method: "GET", Pattern: "/device/debug/next", Auth: httpx.AuthDevice, Handler: s.next},
		{Method: "POST", Pattern: "/debug/sessions/{id}/results", Auth: httpx.AuthDevice, MaxBody: (2 << 20) + (64 << 10), Handler: s.result},
	}
}

// Session is the debug-session record as the API answers it (D-01). Exported as a pure
// rename of the former package-private `session`, with no behaviour change, so internal/api
// can pin these JSON tags against the DebugSession schema in api/openapi.json.
type Session struct {
	ID        string `json:"id"`
	AppID     string `json:"appId"`
	DeviceID  string `json:"deviceId"`
	Status    string `json:"status"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
}

const (
	// maxPendingCommands is how many commands one session may have outstanding at a time, counted
	// over the statuses that are still waiting on the device ('pending' and 'delivered'). Completed
	// (done/failed) and expired commands never count. The device relay has no synchronous caller
	// holding a command the way the preview relay does, so without a count bound a single session is
	// limited only by the request-body cap and its hour-long TTL.
	maxPendingCommands = 32
	// commandStaleAfter is how long a command the device never picked up keeps its queue slot before
	// the relay expires it. It mirrors internal/preview, whose caller-side wait defaults to and is
	// capped at 30 s (Service.command, validate's timeoutMs ceiling) and which marks the command it
	// gave up on 'expired'; here the same bound is applied by age, because no caller is blocking on
	// the row. A command already delivered is left alone until the session's window passes: a host
	// legitimately spends seconds on a screenshot, and its answer must not be cut off.
	commandStaleAfter = 30 * time.Second
)

// load reads a session by id whatever its status. Only an unknown id is a 404 here.
func (s *Service) load(ctx context.Context, id string) (Session, error) {
	var v Session
	err := s.db.QueryRowContext(ctx, `SELECT id,app_id,device_id,status,created_at,expires_at FROM debug_sessions WHERE id=?`, id).
		Scan(&v.ID, &v.AppID, &v.DeviceID, &v.Status, &v.CreatedAt, &v.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return v, httpx.Errorf(httpx.CodeNotFound, "session not found")
	}
	return v, err
}

// lapsed reports whether a session's approval window is behind the service clock. The comparison is
// the textual one the SQL guards in this file use, so the Go-side judgement and the SQL-side guard
// can never disagree about the same row.
func lapsed(v Session, now time.Time) bool {
	return v.ExpiresAt <= now.UTC().Format(time.RFC3339Nano)
}

// active returns a session only while it may still be used: approved, not revoked, and inside its
// window. A window that has passed is written down as 'expired' before the 404, so the stored status
// stops reading 'active' forever and nothing the device never took stays queued.
func (s *Service) active(ctx context.Context, id string) (Session, error) {
	v, err := s.load(ctx, id)
	if err != nil {
		return v, err
	}
	if v.Status == "active" && !lapsed(v, s.now()) {
		return v, nil
	}
	if err := s.retire(ctx, v, s.now()); err != nil {
		return v, err
	}
	return v, httpx.Errorf(httpx.CodeNotFound, "session not found")
}

// retire records that a session's window has passed: the row stops saying 'active', and the commands
// no device ever ran or answered go with it. Idempotent, and a no-op for a session that is live or
// that an operator already revoked (close leaves its queue as it is).
func (s *Service) retire(ctx context.Context, v Session, now time.Time) error {
	if v.Status == "revoked" || v.Status == "pending" {
		return nil
	}
	if v.Status == "active" && !lapsed(v, now) {
		return nil
	}
	return s.expireQueued(ctx, v.ID, now)
}

// expireQueued marks commands the device will never run as expired: the whole queue once the
// session's window has passed, and inside a live window only the commands the device has not picked
// up for longer than commandStaleAfter. Those rows hold a slot in maxPendingCommands for a host that
// is not listening, which is how a live session would otherwise reach its bound and stay there.
// A 'delivered' command is only retired with its session: a host that took it may still be working.
func (s *Service) expireQueued(ctx context.Context, id string, now time.Time) error {
	x := now.UTC().Format(time.RFC3339Nano)
	if _, e := s.db.ExecContext(ctx, `UPDATE debug_commands SET status='expired',updated_at=? WHERE session_id=? AND status IN ('pending','delivered') AND EXISTS (SELECT 1 FROM debug_sessions WHERE id=? AND expires_at<=?)`, x, id, id, x); e != nil {
		return e
	}
	if _, e := s.db.ExecContext(ctx, `UPDATE debug_commands SET status='expired',updated_at=? WHERE session_id=? AND status='pending' AND datetime(created_at,?)<=datetime(?)`, x, id, "+"+strconv.Itoa(int(commandStaleAfter/time.Second))+" seconds", x); e != nil {
		return e
	}
	if _, e := s.db.ExecContext(ctx, `UPDATE debug_sessions SET status='expired' WHERE id=? AND status='active' AND expires_at<=?`, id, x); e != nil {
		return e
	}
	return nil
}
func allowed(r *http.Request, v Session) error {
	if !httpx.ActorFrom(r.Context()).AllowsApp(v.AppID) {
		return httpx.Errorf(httpx.CodeForbidden, "app not allowed")
	}
	return nil
}
func (s *Service) create(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		AppID    string `json:"appId"`
		DeviceID string `json:"deviceId"`
		TTL      int    `json:"ttlSeconds"`
	}
	if e := httpx.DecodeJSON(r, &in); e != nil {
		return e
	}
	if in.TTL == 0 {
		in.TTL = 900
	}
	if in.AppID == "" || in.DeviceID == "" || in.TTL < 1 || in.TTL > 3600 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid session")
	}
	if !httpx.ActorFrom(r.Context()).AllowsApp(in.AppID) {
		return httpx.Errorf(httpx.CodeForbidden, "app not allowed")
	}
	var exists int
	e := s.db.QueryRowContext(r.Context(), `SELECT 1 FROM deployments WHERE app_id=? AND device_id=? LIMIT 1`, in.AppID, in.DeviceID).Scan(&exists)
	if errors.Is(e, sql.ErrNoRows) {
		return httpx.Errorf(httpx.CodeNotFound, "deployment not found")
	}
	if e != nil {
		return e
	}
	id, e := uuid.NewV7()
	if e != nil {
		return e
	}
	now := s.now().UTC()
	v := Session{id.String(), in.AppID, in.DeviceID, "active", now.Format(time.RFC3339Nano), now.Add(time.Duration(in.TTL) * time.Second).Format(time.RFC3339Nano)}
	tx, e := s.db.BeginTx(r.Context(), nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	_, e = tx.ExecContext(r.Context(), `INSERT INTO debug_sessions(id,app_id,device_id,status,approved_by,created_at,expires_at) VALUES(?,?,?,'active',?,?,?)`, v.ID, v.AppID, v.DeviceID, httpx.ActorFrom(r.Context()).ID, v.CreatedAt, v.ExpiresAt)
	if e != nil {
		return e
	}
	if e = audit.New(s.db, s.now).RecordTx(r.Context(), tx, audit.Event{Action: "debug.start", Target: v.AppID, Context: map[string]any{"sessionId": v.ID, "deviceId": v.DeviceID}}); e != nil {
		return e
	}
	if e = tx.Commit(); e != nil {
		return e
	}
	return httpx.WriteJSON(w, 201, v)
}
func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	app := r.URL.Query().Get("app")
	actor := httpx.ActorFrom(r.Context())
	if app != "" && !actor.AllowsApp(app) {
		return httpx.Errorf(httpx.CodeForbidden, "app not allowed")
	}
	if e := s.reapWindows(r.Context(), s.now()); e != nil {
		return e
	}
	rows, e := s.db.QueryContext(r.Context(), `SELECT id,app_id,device_id,status,created_at,expires_at FROM debug_sessions WHERE (?='' OR app_id=?) ORDER BY created_at DESC`, app, app)
	if e != nil {
		return e
	}
	defer rows.Close()
	out := []Session{}
	for rows.Next() {
		var v Session
		if e = rows.Scan(&v.ID, &v.AppID, &v.DeviceID, &v.Status, &v.CreatedAt, &v.ExpiresAt); e != nil {
			return e
		}
		if actor.AllowsApp(v.AppID) {
			out = append(out, v)
		}
	}
	if e = rows.Err(); e != nil {
		return e
	}
	return httpx.WriteJSON(w, 200, map[string]any{"items": out})
}

// reapWindows makes every lapsed window real in one go, so an inventory read can never report
// 'active' for a session that has ended. Only sessions still marked 'active' are touched: a session
// an operator revoked keeps the queue state close left behind.
func (s *Service) reapWindows(ctx context.Context, now time.Time) error {
	x := now.UTC().Format(time.RFC3339Nano)
	if _, e := s.db.ExecContext(ctx, `UPDATE debug_commands SET status='expired',updated_at=? WHERE status IN ('pending','delivered') AND session_id IN (SELECT id FROM debug_sessions WHERE status='active' AND expires_at<=?)`, x, x); e != nil {
		return e
	}
	_, e := s.db.ExecContext(ctx, `UPDATE debug_sessions SET status='expired' WHERE status='active' AND expires_at<=?`, x)
	return e
}

// outstanding counts the commands of one session that still wait for the device: the rows the queue
// bound is measured over.
func (s *Service) outstanding(ctx context.Context, id string) (int, error) {
	var n int
	e := s.db.QueryRowContext(ctx, `SELECT count(*) FROM debug_commands WHERE session_id=? AND status IN ('pending','delivered')`, id).Scan(&n)
	return n, e
}

// close revokes a session. A session whose window has passed is closed too, idempotently: the
// request that used to answer 404 could never mark the row revoked, so the session stayed 'active' in
// the table forever. Closing one retires whatever its device never ran or answered; a session an
// operator already revoked keeps answering 404 (a second close is not a handle on whatever else uses
// that id) and keeps the queue state the close left behind.
func (s *Service) close(w http.ResponseWriter, r *http.Request) error {
	v, e := s.load(r.Context(), r.PathValue("id"))
	if e != nil {
		return e
	}
	if v.Status == "revoked" || v.Status == "pending" {
		return httpx.Errorf(httpx.CodeNotFound, "session not found")
	}
	live := v.Status == "active" && !lapsed(v, s.now())
	if e = allowed(r, v); e != nil {
		if live {
			return e
		}
		// A session that is already beyond its window stays as unconfirmable to a token that may not
		// name its app as an unknown id was.
		return httpx.Errorf(httpx.CodeNotFound, "session not found")
	}
	if !live {
		if e := s.expireQueued(r.Context(), v.ID, s.now()); e != nil {
			return e
		}
	}
	if _, e = s.db.ExecContext(r.Context(), `UPDATE debug_sessions SET status='revoked' WHERE id=? AND status IN ('active','expired')`, v.ID); e != nil {
		return e
	}
	// D-01: closing a debug session is the other half of the audited lifecycle whose start
	// internal/debugsess already journals as debug.start.
	if e := audit.Admin(r.Context(), s.db, s.now, "debug.close", v.ID, audit.OK, map[string]any{
		"appId": v.AppID, "deviceId": v.DeviceID,
	}); e != nil {
		return e
	}
	return httpx.WriteJSON(w, 200, map[string]bool{"closed": true})
}
func (s *Service) command(w http.ResponseWriter, r *http.Request) error {
	v, e := s.active(r.Context(), r.PathValue("id"))
	if e != nil {
		return e
	}
	if e = allowed(r, v); e != nil {
		return e
	}
	var in struct {
		Kind string          `json:"kind"`
		Args json.RawMessage `json:"args"`
	}
	if e = httpx.DecodeJSON(r, &in); e != nil {
		return e
	}
	switch in.Kind {
	case "snapshot", "tap", "input", "scroll", "wait", "screenshot", "inspect", "logs":
	default:
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid command")
	}
	if len(in.Args) == 0 {
		in.Args = []byte("{}")
	}
	// Retire first, then bound: an expired row must never be the reason a live session is told it has
	// no room left.
	if e := s.expireQueued(r.Context(), v.ID, s.now()); e != nil {
		return e
	}
	id, e := uuid.NewV7()
	if e != nil {
		return e
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	// One statement, so the window guard and the queue bound cannot be raced: the row appears only if
	// the session is still live inside its window and holds fewer than maxPendingCommands.
	res, e := s.db.ExecContext(r.Context(), `INSERT INTO debug_commands(id,session_id,command,args_json,status,created_at,updated_at) SELECT ?,id,?,?,'pending',?,? FROM debug_sessions WHERE id=? AND status='active' AND expires_at>? AND (SELECT count(*) FROM debug_commands c WHERE c.session_id=debug_sessions.id AND c.status IN ('pending','delivered')) < ?`, id.String(), in.Kind, string(in.Args), now, now, v.ID, now, maxPendingCommands)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return e
	}
	if n == 0 {
		cur, e := s.load(r.Context(), v.ID)
		if e != nil {
			return e
		}
		if cur.Status != "active" || lapsed(cur, s.now()) {
			// The window closed underneath the request, which is the race the guard is here for.
			return httpx.Errorf(httpx.CodeNotFound, "session not found")
		}
		outstanding, e := s.outstanding(r.Context(), v.ID)
		if e != nil {
			return e
		}
		return httpx.Errorf(httpx.CodeQuota, "debug session queue is full: %d commands are waiting for the device (limit %d per session); the device is not draining them", outstanding, maxPendingCommands)
	}
	return httpx.WriteJSON(w, 201, map[string]string{"id": id.String(), "status": "pending"})
}
func waitTime(r *http.Request) (time.Duration, error) {
	x := r.URL.Query().Get("wait")
	if x == "" {
		return 0, nil
	}
	d, e := time.ParseDuration(x)
	if e != nil {
		n, err := strconv.Atoi(x)
		if err != nil {
			return 0, httpx.Errorf(httpx.CodeInvalidArgument, "invalid wait")
		}
		d = time.Duration(n) * time.Second
	}
	if d < 0 || d > 25*time.Second {
		return 0, httpx.Errorf(httpx.CodeInvalidArgument, "invalid wait")
	}
	return d, nil
}
func pause(ctx context.Context, deadline time.Time) error {
	d := time.Until(deadline)
	if d > 100*time.Millisecond {
		d = 100 * time.Millisecond
	}
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
func (s *Service) getCommand(w http.ResponseWriter, r *http.Request) error {
	d, e := waitTime(r)
	if e != nil {
		return e
	}
	deadline := time.Now().Add(d)
	reaped := false
	for {
		v, e := s.active(r.Context(), r.PathValue("id"))
		if e != nil {
			return e
		}
		if e = allowed(r, v); e != nil {
			return e
		}
		if !reaped {
			// Once per read, before the status is reported: a command the device abandoned has to read
			// 'expired' here rather than 'pending' for the rest of the session's hour.
			reaped = true
			if e := s.expireQueued(r.Context(), v.ID, s.now()); e != nil {
				return e
			}
		}
		var status string
		var result sql.NullString
		e = s.db.QueryRowContext(r.Context(), `SELECT status,result_json FROM debug_commands WHERE id=? AND session_id=?`, r.PathValue("cmd"), v.ID).Scan(&status, &result)
		if errors.Is(e, sql.ErrNoRows) {
			return httpx.Errorf(httpx.CodeNotFound, "command not found")
		}
		if e != nil {
			return e
		}
		if status == "done" || status == "failed" || status == "expired" || !time.Now().Before(deadline) {
			out := map[string]any{"id": r.PathValue("cmd"), "status": status}
			if result.Valid {
				key := "result"
				if status == "failed" {
					key = "error"
				}
				out[key] = json.RawMessage(result.String)
			}
			return httpx.WriteJSON(w, 200, out)
		}
		if e = pause(r.Context(), deadline); e != nil {
			return e
		}
	}
}
func (s *Service) next(w http.ResponseWriter, r *http.Request) error {
	d, e := waitTime(r)
	if e != nil {
		return e
	}
	deadline := time.Now().Add(d)
	for {
		now := s.now().UTC().Format(time.RFC3339Nano)
		var id, sid, kind, args string
		e = s.db.QueryRowContext(r.Context(), `UPDATE debug_commands SET status='delivered',updated_at=? WHERE id=(SELECT c.id FROM debug_commands c JOIN debug_sessions s ON s.id=c.session_id WHERE s.device_id=? AND s.status='active' AND s.expires_at>? AND c.status='pending' ORDER BY c.created_at,c.id LIMIT 1) AND status='pending' RETURNING id,session_id,command,args_json`, now, httpx.ActorFrom(r.Context()).ID, now).Scan(&id, &sid, &kind, &args)
		if e == nil {
			return httpx.WriteJSON(w, 200, map[string]any{"id": id, "sessionId": sid, "kind": kind, "args": json.RawMessage(args)})
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if !time.Now().Before(deadline) {
			return httpx.Errorf(httpx.CodeNotFound, "no command available")
		}
		if e = pause(r.Context(), deadline); e != nil {
			return e
		}
	}
}
func (s *Service) result(w http.ResponseWriter, r *http.Request) error {
	v, e := s.active(r.Context(), r.PathValue("id"))
	if e != nil {
		return e
	}
	if v.DeviceID != httpx.ActorFrom(r.Context()).ID {
		return httpx.Errorf(httpx.CodeNotFound, "session not found")
	}
	var in struct {
		CommandID string          `json:"commandId"`
		OK        *bool           `json:"ok"`
		Result    json.RawMessage `json:"result"`
		Error     json.RawMessage `json:"error"`
	}
	if e = httpx.DecodeJSON(r, &in); e != nil {
		return e
	}
	// A host that says nothing about success must not have its envelope stored as a failure with a
	// null payload: 'ok' is required, and it has to be a boolean (a non-boolean never survives the
	// decoder). Anything else is the host's bug, not a command result.
	if in.OK == nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, `result envelope must carry a boolean "ok"`)
	}
	if len(in.Result) > 2<<20 || len(in.Error) > 2<<20 {
		return httpx.Errorf(httpx.CodeQuota, "result too large")
	}
	payload := in.Result
	status := "done"
	if !*in.OK {
		payload = in.Error
		status = "failed"
	}
	if len(payload) == 0 {
		payload = []byte("null")
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, e := s.db.ExecContext(r.Context(), `UPDATE debug_commands SET status=?,result_json=?,updated_at=? WHERE id=? AND session_id=? AND status='delivered' AND EXISTS (SELECT 1 FROM debug_sessions WHERE id=? AND device_id=? AND status='active' AND expires_at>?)`, status, string(payload), now, in.CommandID, v.ID, v.ID, v.DeviceID, now)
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
	return httpx.WriteJSON(w, 200, map[string]bool{"accepted": true})
}
