package appconfig

import (
	"context"
	"encoding/json"
	"github.com/dbirks/smush/internal/httpx"
	"net/http"
)

type SchemaLookup func(context.Context, string) (json.RawMessage, error)

func Routes(s *Service, lookup SchemaLookup) []httpx.Route {
	handler := func(op string) httpx.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) error {
			app := r.PathValue("id")
			actor := httpx.ActorFrom(r.Context())
			if !actor.AllowsApp(app) {
				return httpx.Errorf(httpx.CodeForbidden, "app access denied")
			}
			schema, e := lookup(r.Context(), app)
			if e != nil {
				return e
			}
			var device *string
			if d := r.URL.Query().Get("deviceId"); d != "" {
				device = &d
			}
			switch op {
			case "schema":
				return httpx.WriteJSON(w, 200, schema)
			case "get":
				v, a, n, e := s.Effective(r.Context(), app, device, schema)
				if e != nil {
					return e
				}
				return httpx.WriteJSON(w, 200, map[string]any{"values": v, "aliases": a, "version": n})
			case "set":
				var body struct {
					Values map[string]any `json:"values"`
				}
				if e := httpx.DecodeJSON(r, &body); e != nil {
					return e
				}
				n, d, e := s.Set(r.Context(), app, device, schema, body.Values, actor.ID, r.URL.Query().Get("dryRun") == "1")
				if e != nil {
					return e
				}
				return httpx.WriteJSON(w, 200, map[string]any{"version": n, "diff": d})
			case "history":
				v, e := s.History(r.Context(), app, device)
				if e != nil {
					return e
				}
				return httpx.WriteJSON(w, 200, map[string]any{"items": v})
			default:
				var body struct {
					Version int `json:"version"`
				}
				if e := httpx.DecodeJSON(r, &body); e != nil {
					return e
				}
				n, e := s.Rollback(r.Context(), app, device, body.Version, schema, actor.ID)
				if e != nil {
					return e
				}
				return httpx.WriteJSON(w, 200, map[string]any{"version": n})
			}
		}
	}
	return []httpx.Route{{Method: "GET", Pattern: "/apps/{id}/config/schema", Auth: httpx.AuthAdmin, Scope: "dev", Handler: handler("schema")}, {Method: "GET", Pattern: "/apps/{id}/config", Auth: httpx.AuthAdmin, Scope: "dev", Handler: handler("get")}, {Method: "POST", Pattern: "/apps/{id}/config", Auth: httpx.AuthAdmin, Scope: "dev", Handler: handler("set")}, {Method: "GET", Pattern: "/apps/{id}/config/history", Auth: httpx.AuthAdmin, Scope: "dev", Handler: handler("history")}, {Method: "POST", Pattern: "/apps/{id}/config/rollback", Auth: httpx.AuthAdmin, Scope: "dev", Handler: handler("rollback")}}
}
