package obs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/dbirks/smush/internal/httpx"
)

type AppLog struct {
	ID        int64   `json:"id"`
	AppID     string  `json:"appId"`
	DeviceID  *string `json:"deviceId"`
	Source    string  `json:"source"`
	Level     string  `json:"level"`
	Message   string  `json:"message"`
	CreatedAt string  `json:"createdAt"`
}
type Service struct {
	DB  *sql.DB
	Now func() time.Time
}

func (s *Service) Insert(ctx context.Context, v AppLog) error {
	switch v.Source {
	case "device", "preview", "backend", "server":
	default:
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid log source")
	}
	v.Message = redact(v.Message)
	if len(v.Message) > 2048 {
		v.Message = v.Message[:2048]
		for !utf8.ValidString(v.Message) {
			v.Message = v.Message[:len(v.Message)-1]
		}
	}
	if v.CreatedAt == "" {
		now := s.Now
		if now == nil {
			now = time.Now
		}
		v.CreatedAt = now().UTC().Format(time.RFC3339Nano)
	}
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	_, e = tx.ExecContext(ctx, `INSERT INTO app_logs(app_id,device_id,source,level,message,created_at) VALUES(?,?,?,?,?,?)`, v.AppID, v.DeviceID, v.Source, v.Level, v.Message, v.CreatedAt)
	if e != nil {
		return e
	}
	_, e = tx.ExecContext(ctx, `DELETE FROM app_logs WHERE app_id=? AND id NOT IN (SELECT id FROM app_logs WHERE app_id=? ORDER BY id DESC LIMIT 5000)`, v.AppID, v.AppID)
	if e != nil {
		return e
	}
	return tx.Commit()
}
func logRoutes(d *httpx.Deps) []httpx.Route {
	s := &Service{d.DB, d.Now}
	return []httpx.Route{{Method: "POST", Pattern: "/device/logs", Auth: httpx.AuthDevice, MaxBody: 64 << 10, Handler: s.upload}, {Method: "GET", Pattern: "/admin/logs", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.list}}
}
func (s *Service) upload(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		App     string `json:"appUuid"`
		Entries []struct {
			Level   string `json:"level"`
			Message string `json:"message"`
			At      string `json:"at"`
		} `json:"entries"`
	}
	if e := httpx.DecodeJSON(r, &in); e != nil {
		return e
	}
	if in.App == "" || len(in.Entries) > 100 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid log batch")
	}
	device := httpx.ActorFrom(r.Context()).ID
	var n int
	e := s.DB.QueryRowContext(r.Context(), `SELECT 1 FROM deployments WHERE app_id=? AND device_id=? LIMIT 1`, in.App, device).Scan(&n)
	if errors.Is(e, sql.ErrNoRows) {
		return httpx.Errorf(httpx.CodeForbidden, "app not deployed to device")
	}
	if e != nil {
		return e
	}
	for _, entry := range in.Entries {
		if entry.At != "" {
			t, err := time.Parse(time.RFC3339Nano, entry.At)
			if err != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid log time")
			}
			entry.At = t.UTC().Format(time.RFC3339Nano)
		}
		if e = s.Insert(r.Context(), AppLog{AppID: in.App, DeviceID: &device, Source: "device", Level: entry.Level, Message: entry.Message, CreatedAt: entry.At}); e != nil {
			return e
		}
	}
	return httpx.WriteJSON(w, 200, map[string]bool{"accepted": true})
}
func (s *Service) list(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	actor := httpx.ActorFrom(r.Context())
	app := q.Get("app")
	if app != "" && !actor.AllowsApp(app) {
		return httpx.Errorf(httpx.CodeForbidden, "app not allowed")
	}
	cursor := int64(0)
	if x := q.Get("cursor"); x != "" {
		v, e := strconv.ParseInt(x, 10, 64)
		if e != nil || v < 0 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid cursor")
		}
		cursor = v
	}
	since := q.Get("since")
	if since != "" {
		t, e := time.Parse(time.RFC3339Nano, since)
		if e != nil {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid since")
		}
		since = t.UTC().Format(time.RFC3339Nano)
	}
	rows, e := s.DB.QueryContext(r.Context(), `SELECT id,app_id,device_id,source,level,message,created_at FROM app_logs WHERE id>? AND (?='' OR app_id=?) AND (?='' OR device_id=?) AND (?='' OR level=?) AND (?='' OR created_at>=?) ORDER BY id`, cursor, app, app, q.Get("device"), q.Get("device"), q.Get("level"), q.Get("level"), since, since)
	if e != nil {
		return e
	}
	defer rows.Close()
	items := []AppLog{}
	limit := httpx.Limit(r)
	var next *string
	for rows.Next() {
		var v AppLog
		var device sql.NullString
		if e = rows.Scan(&v.ID, &v.AppID, &device, &v.Source, &v.Level, &v.Message, &v.CreatedAt); e != nil {
			return e
		}
		if !actor.AllowsApp(v.AppID) {
			continue
		}
		if len(items) == limit {
			x := fmt.Sprint(items[len(items)-1].ID)
			next = &x
			break
		}
		if device.Valid {
			v.DeviceID = &device.String
		}
		items = append(items, v)
	}
	if e = rows.Err(); e != nil {
		return e
	}
	return httpx.WriteJSON(w, 200, httpx.Page[AppLog]{Items: items, NextCursor: next})
}
