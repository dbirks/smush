package connections

import (
	"net/http"

	"github.com/dbirks/smush/internal/httpx"
)

// Routes returns the connection endpoints. Admin scope "admin" manages the registry; devices and
// dev-scoped tokens may only broker requests through aliases granted to their app.
func Routes(reg *Registry, broker *Broker) []httpx.Route {
	h := &handlers{reg: reg, broker: broker}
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
