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

type session struct {
	ID        string `json:"id"`
	AppID     string `json:"appId"`
	DeviceID  string `json:"deviceId"`
	Status    string `json:"status"`
	CreatedAt string `json:"createdAt"`
	ExpiresAt string `json:"expiresAt"`
}

func (s *Service) active(ctx context.Context, id string) (session, error) {
	var v session
	err := s.db.QueryRowContext(ctx, `SELECT id,app_id,device_id,status,created_at,expires_at FROM debug_sessions WHERE id=? AND status='active' AND expires_at>?`, id, s.now().UTC().Format(time.RFC3339Nano)).Scan(&v.ID, &v.AppID, &v.DeviceID, &v.Status, &v.CreatedAt, &v.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return v, httpx.Errorf(httpx.CodeNotFound, "session not found")
	}
	return v, err
}
func allowed(r *http.Request, v session) error {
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
	v := session{id.String(), in.AppID, in.DeviceID, "active", now.Format(time.RFC3339Nano), now.Add(time.Duration(in.TTL) * time.Second).Format(time.RFC3339Nano)}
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
	rows, e := s.db.QueryContext(r.Context(), `SELECT id,app_id,device_id,status,created_at,expires_at FROM debug_sessions WHERE (?='' OR app_id=?) ORDER BY created_at DESC`, app, app)
	if e != nil {
		return e
	}
	defer rows.Close()
	out := []session{}
	for rows.Next() {
		var v session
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
func (s *Service) close(w http.ResponseWriter, r *http.Request) error {
	v, e := s.active(r.Context(), r.PathValue("id"))
	if e != nil {
		return e
	}
	if e = allowed(r, v); e != nil {
		return e
	}
	_, e = s.db.ExecContext(r.Context(), `UPDATE debug_sessions SET status='revoked' WHERE id=?`, v.ID)
	if e != nil {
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
	id, e := uuid.NewV7()
	if e != nil {
		return e
	}
	now := s.now().UTC().Format(time.RFC3339Nano)
	res, e := s.db.ExecContext(r.Context(), `INSERT INTO debug_commands(id,session_id,command,args_json,status,created_at,updated_at) SELECT ?,id,?,?,'pending',?,? FROM debug_sessions WHERE id=? AND status='active' AND expires_at>?`, id.String(), in.Kind, string(in.Args), now, now, v.ID, now)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e != nil {
		return e
	}
	if n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "session not found")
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
	for {
		v, e := s.active(r.Context(), r.PathValue("id"))
		if e != nil {
			return e
		}
		if e = allowed(r, v); e != nil {
			return e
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
		if status == "done" || status == "failed" || !time.Now().Before(deadline) {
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
		OK        bool            `json:"ok"`
		Result    json.RawMessage `json:"result"`
		Error     json.RawMessage `json:"error"`
	}
	if e = httpx.DecodeJSON(r, &in); e != nil {
		return e
	}
	if len(in.Result) > 2<<20 || len(in.Error) > 2<<20 {
		return httpx.Errorf(httpx.CodeQuota, "result too large")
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
