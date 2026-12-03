package registry

import (
	"net/http"

	"github.com/dbirks/smush/internal/httpx"
)

// Routes returns the app catalogue surface (API-01). Everything here is the dev
// admin scope: a device actor never registers an app, never sets projectPath and
// never learns the catalogue beyond its own /device/sync payload.
func Routes(s *Service) []httpx.Route {
	return []httpx.Route{
		{Method: "GET", Pattern: "/apps", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.handleList},
		{Method: "POST", Pattern: "/apps", Auth: httpx.AuthAdmin, Scope: "dev", MaxBody: 64 << 10, Handler: s.handleCreate},
		{Method: "GET", Pattern: "/apps/{id}", Auth: httpx.AuthAdmin, Scope: "dev", Handler: s.handleGet},
		{Method: "POST", Pattern: "/apps/{id}/archive", Auth: httpx.AuthAdmin, Scope: "dev", MaxBody: 1 << 10, Handler: s.handleArchive},
	}
}

// handleList: GET /apps?limit=&cursor= (scope dev).
func (s *Service) handleList(w http.ResponseWriter, r *http.Request) error {
	if _, err := devActor(r); err != nil {
		return err
	}
	apps, err := s.List(r.Context())
	if err != nil {
		return err
	}
	if apps == nil {
		apps = []App{}
	}
	return httpx.WriteJSON(w, http.StatusOK, httpx.Page[App]{Items: apps})
}

// handleCreate: POST /apps {"appId":...,"name":...,"projectPath"?,"isLauncher"?}.
func (s *Service) handleCreate(w http.ResponseWriter, r *http.Request) error {
	if _, err := devActor(r); err != nil {
		return err
	}
	var body struct {
		AppID       string `json:"appId"`
		Name        string `json:"name"`
		ProjectPath string `json:"projectPath"`
		IsLauncher  bool   `json:"isLauncher"`
	}
	if err := httpx.DecodeJSON(r, &body); err != nil {
		return err
	}
	app, err := s.Create(r.Context(), body.AppID, body.Name, body.ProjectPath, body.IsLauncher)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusCreated, app)
}

// handleGet: GET /apps/{id} where {id} is an app id, appId or slug.
func (s *Service) handleGet(w http.ResponseWriter, r *http.Request) error {
	if _, err := devActor(r); err != nil {
		return err
	}
	app, err := s.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, app)
}

// handleArchive: POST /apps/{id}/archive (scope dev, no body required).
func (s *Service) handleArchive(w http.ResponseWriter, r *http.Request) error {
	if _, err := devActor(r); err != nil {
		return err
	}
	id := r.PathValue("id")
	if err := s.Archive(r.Context(), id); err != nil {
		return err
	}
	app, err := s.Get(r.Context(), id)
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, app)
}

// devActor enforces the dev admin scope in the handler as well as in the api
// middleware, so a route registered without wrapping still fails closed.
func devActor(r *http.Request) (*httpx.Actor, error) {
	a := httpx.ActorFrom(r.Context())
	if a.Kind != httpx.ActorAdmin {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "admin authentication required")
	}
	if !a.HasScope("dev") {
		return nil, httpx.Errorf(httpx.CodeForbidden, "missing dev scope")
	}
	return a, nil
}
