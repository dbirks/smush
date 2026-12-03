package permissions

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

type RequestedLookup func(context.Context, string) ([]string, string, error)

func Routes(s *Service, lookup RequestedLookup) []httpx.Route {
	return []httpx.Route{
		{Method: "GET", Pattern: "/apps/{id}/permissions", Auth: httpx.AuthAdmin, Scope: "dev", Handler: func(w http.ResponseWriter, r *http.Request) error {
			id := r.PathValue("id")
			if !httpx.ActorFrom(r.Context()).AllowsApp(id) {
				return httpx.Errorf(httpx.CodeForbidden, "app access denied")
			}
			if lookup == nil {
				return httpx.Errorf(httpx.CodeUnavailable, "requested capabilities unavailable")
			}
			requested, platform, err := lookup(r.Context(), id)
			if err != nil {
				return err
			}
			grants, err := s.List(r.Context(), id)
			if err != nil {
				return err
			}
			matrix, err := s.Matrix(r.Context(), id, r.URL.Query().Get("deviceId"), platform, requested)
			if err != nil {
				return err
			}
			return httpx.WriteJSON(w, http.StatusOK, map[string]any{"grants": grants, "matrix": matrix})
		}},
		{Method: "POST", Pattern: "/admin/grants", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			var in struct {
				AppID       string         `json:"appId"`
				DeviceID    *string        `json:"deviceId"`
				Capability  string         `json:"capability"`
				Decision    string         `json:"decision"`
				ExpiresAt   *time.Time     `json:"expiresAt"`
				Constraints map[string]any `json:"constraints"`
				Confirm     bool           `json:"confirm"`
			}
			if err := httpx.DecodeJSON(r, &in); err != nil {
				return err
			}
			actor := httpx.ActorFrom(r.Context())
			if !actor.AllowsApp(in.AppID) {
				return httpx.Errorf(httpx.CodeForbidden, "app access denied")
			}
			if in.Decision == "allow" && !in.Confirm {
				for _, m := range s.reg.All() {
					if m.Sensitive && m.Grant != nil && (m.ID == in.Capability || *m.Grant == in.Capability) {
						return httpx.Errorf(httpx.CodeInvalidArgument, "confirmation required for sensitive capability")
					}
				}
			}
			g, err := s.Grant(r.Context(), in.AppID, in.DeviceID, in.Capability, in.Decision, in.Constraints, in.ExpiresAt, actor.ID)
			if err != nil {
				return err
			}
			return httpx.WriteJSON(w, http.StatusCreated, g)
		}},
		{Method: "POST", Pattern: "/admin/grants/{id}/revoke", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			var appID string
			err := s.db.QueryRowContext(r.Context(), `SELECT app_id FROM grants WHERE id=?`, r.PathValue("id")).Scan(&appID)
			if errors.Is(err, sql.ErrNoRows) {
				return httpx.Errorf(httpx.CodeNotFound, "grant not found")
			}
			if err != nil {
				return err
			}
			if !httpx.ActorFrom(r.Context()).AllowsApp(appID) {
				return httpx.Errorf(httpx.CodeForbidden, "app access denied")
			}
			if err := s.Revoke(r.Context(), r.PathValue("id")); err != nil {
				return err
			}
			return httpx.WriteJSON(w, http.StatusOK, map[string]any{"revoked": true})
		}},
		{Method: "GET", Pattern: "/sdk/capabilities", Auth: httpx.AuthAny, Handler: func(w http.ResponseWriter, r *http.Request) error {
			return httpx.WriteJSON(w, http.StatusOK, s.reg.Catalog(r.URL.Query().Get("target")))
		}},
		{Method: "GET", Pattern: "/sdk/capabilities/{method}", Auth: httpx.AuthAny, Handler: func(w http.ResponseWriter, r *http.Request) error {
			id := r.PathValue("method")
			raw, ok := s.reg.full[id]
			if !ok {
				return httpx.Errorf(httpx.CodeUnavailable, "unknown capability")
			}
			return httpx.WriteJSON(w, http.StatusOK, raw)
		}},
	}
}
