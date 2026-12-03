package audit

import (
	"net/http"
	"strconv"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

func Routes(d *httpx.Deps) []httpx.Route {
	l := New(d.DB, d.Now)
	return []httpx.Route{{Method: "GET", Pattern: "/admin/audit", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
		q := r.URL.Query()
		var cursor int64
		var err error
		if q.Get("cursor") != "" {
			cursor, err = strconv.ParseInt(q.Get("cursor"), 10, 64)
			if err != nil || cursor < 0 {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid cursor")
			}
		}
		var since time.Time
		if q.Get("since") != "" {
			since, err = time.Parse(time.RFC3339Nano, q.Get("since"))
			if err != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid since")
			}
		}
		actor := httpx.ActorFrom(r.Context())
		app := q.Get("app")
		if app != "" && !actor.AllowsApp(app) {
			return httpx.Errorf(httpx.CodeForbidden, "app not allowed")
		}
		items := []Event{}
		limit := httpx.Limit(r)
		var next *string
		for {
			events, n, e := l.List(r.Context(), Query{ActorID: q.Get("actor"), Action: q.Get("action"), Target: app, AfterSeq: cursor, Limit: 100})
			if e != nil {
				return e
			}
			for _, v := range events {
				cursor = v.Seq
				if !since.IsZero() && v.At.Before(since) {
					continue
				}
				if len(actor.AppIDs) > 0 && !actor.AllowsApp(v.Target) {
					continue
				}
				v.Context = Redact(v.Context)
				if len(items) == limit {
					x := strconv.FormatInt(items[len(items)-1].Seq, 10)
					next = &x
					return httpx.WriteJSON(w, 200, httpx.Page[Event]{Items: items, NextCursor: next})
				}
				items = append(items, v)
			}
			if n == 0 {
				break
			}
			cursor = n
		}
		return httpx.WriteJSON(w, 200, httpx.Page[Event]{Items: items, NextCursor: next})
	}}}
}
