package connections

import (
	"context"
	"net/http"

	"github.com/dbirks/smush/internal/permissions"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/idempotency"
)

// Routes returns the connection endpoints. Admin scope "admin" manages the registry; devices and
// dev-scoped tokens may only broker requests through aliases granted to their app.
type Authorizer interface {
	Authorize(context.Context, string, string, string, []string, string, int) (permissions.Decision, error)
}
type DeploymentCheck func(context.Context, string, string) (bool, error)
type RequestedLookup func(context.Context, string) ([]string, string, error)
type RouteDeps struct {
	Authorizer  Authorizer
	Deployments DeploymentCheck
	Requested   RequestedLookup
}

func Routes(reg *Registry, broker *Broker, deps ...RouteDeps) []httpx.Route {
	var d RouteDeps
	if len(deps) > 0 {
		d = deps[0]
	}
	h := &handlers{reg: reg, broker: broker, deps: d}
	return []httpx.Route{
		{Method: http.MethodGet, Pattern: "/admin/connections", Auth: httpx.AuthAdmin, Scope: "admin", Handler: h.list},
		{Method: http.MethodPost, Pattern: "/admin/connections", Auth: httpx.AuthAdmin, Scope: "admin", MaxBody: 64 << 10, Handler: h.upsert},
		{Method: http.MethodDelete, Pattern: "/admin/connections/{alias}", Auth: httpx.AuthAdmin, Scope: "admin", Handler: h.delete},
		{Method: http.MethodGet, Pattern: "/apps/{id}/connections", Auth: httpx.AuthAny, Scope: "dev", Handler: h.forApp},
		{Method: http.MethodPost, Pattern: "/apps/{id}/connections/{alias}/request", Auth: httpx.AuthAny, Scope: "dev", MaxBody: 1 << 20, Handler: h.request},
	}
}

type handlers struct {
	reg    *Registry
	broker *Broker
	deps   RouteDeps
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) error {
	items, err := h.reg.List(r.Context())
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.Page[Connection]{Items: items, NextCursor: nil})
}

func (h *handlers) upsert(w http.ResponseWriter, r *http.Request) error {
	var c Connection
	if err := httpx.DecodeJSON(r, &c); err != nil {
		return err
	}
	saved, err := h.reg.Upsert(r.Context(), c)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, saved)
}

func (h *handlers) delete(w http.ResponseWriter, r *http.Request) error {
	if err := h.reg.Delete(r.Context(), r.PathValue("alias")); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

// forApp lists the safe alias view for one app: the caller must be allowed for that app.
func (h *handlers) forApp(w http.ResponseWriter, r *http.Request) error {
	appID := r.PathValue("id")
	if err := requireApp(r, appID); err != nil {
		return err
	}
	items, err := h.reg.ForApp(r.Context(), appID)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.Page[SafeAlias]{Items: items, NextCursor: nil})
}

// request brokers one outbound call on behalf of the app named in the path.
func (h *handlers) request(w http.ResponseWriter, r *http.Request) error {
	appID := r.PathValue("id")
	if err := requireApp(r, appID); err != nil {
		return err
	}
	if actor := httpx.ActorFrom(r.Context()); actor.Kind == httpx.ActorDevice {
		d := h.deps
		if d.Deployments == nil || d.Authorizer == nil || d.Requested == nil {
			return httpx.Errorf(httpx.CodeDenied, "capability authorization unavailable")
		}
		ok, err := d.Deployments(r.Context(), actor.ID, appID)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.Errorf(httpx.CodeDenied, "device deployment unavailable")
		}
		requested, platform, err := d.Requested(r.Context(), appID)
		if err != nil {
			return err
		}
		if platform == "" {
			return httpx.Errorf(httpx.CodeDenied, "device platform unavailable")
		}
		decision, err := d.Authorizer.Authorize(r.Context(), appID, actor.ID, platform, requested, "connections.request", 1)
		if err != nil {
			return err
		}
		if !decision.Allowed {
			return httpx.Errorf(httpx.CodeDenied, "connection capability denied")
		}
	}
	return idempotency.Execute(h.reg.db, h.reg.now, w, r, r.URL.Path, func(w http.ResponseWriter, r *http.Request) error {
		var req Request
		if err := httpx.DecodeJSON(r, &req); err != nil {
			return err
		}
		// The path is authoritative for the app and alias; body fields cannot override them.
		resp, err := h.broker.Do(r.Context(), appID, r.PathValue("alias"), req)
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, resp)
	})
}

// requireApp checks that the actor may act for appID: devices are bound to their own app record by
// the auth middleware, admin actors must hold "dev" (or "admin") and any app-restricted token must
// list the app.
func requireApp(r *http.Request, appID string) error {
	actor := httpx.ActorFrom(r.Context())
	switch actor.Kind {
	case httpx.ActorDevice:
		if len(actor.AppIDs) > 0 && !containsString(actor.AppIDs, appID) {
			return httpx.Errorf(httpx.CodeForbidden, "device may not act for app %q", appID)
		}
		return nil
	case httpx.ActorAdmin:
		if !actor.HasScope("dev") {
			return httpx.Errorf(httpx.CodeForbidden, "admin token needs the dev scope to broker requests")
		}
		if !actor.AllowsApp(appID) {
			return httpx.Errorf(httpx.CodeForbidden, "token is not allowed for app %q", appID)
		}
		return nil
	default:
		return httpx.Errorf(httpx.CodeUnauthenticated, "authentication required")
	}
}
