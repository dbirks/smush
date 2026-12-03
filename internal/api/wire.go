package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/dbirks/smush/internal/appconfig"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/connections"
	"github.com/dbirks/smush/internal/debugsess"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/obs"
	"github.com/dbirks/smush/internal/preview"
	"github.com/dbirks/smush/internal/providers"
	"github.com/dbirks/smush/internal/releases"
	"github.com/dbirks/smush/internal/web"
)

type routeGroup struct {
	owner  string
	routes []httpx.Route
}

func (s *Server) routeGroups() []routeGroup {
	previewSvc := preview.New(s.db, s.now)
	previewSvc.SetAuth(s.auth)
	previewSvc.SetBundleSource(previewBundles{s})
	deps := &httpx.Deps{DB: s.db, Log: s.log, Now: s.now}
	return []routeGroup{
		{owner: "api", routes: s.ownRoutes()},
		{owner: "auth", routes: s.auth.Routes()},
		{owner: "vault", routes: s.vault.Routes()},
		{owner: "connections", routes: connections.Routes(s.connectionsReg, s.connectionsBroker)},
		{owner: "providers", routes: providers.Routes(s.providersReg, s.providers)},
		{owner: "appconfig", routes: appconfig.Routes(s.appConfig, s.lookupAppSchema)},
		// TODO(jobs): wire jobs.Routes(s.jobsQueue) once internal/jobs compiles cleanly.
		// TODO(pairing): wire internal/pairing routes once package has Go files.
		// TODO(devices): wire internal/devices routes and DeviceAuthenticator once package has Go files.
		// TODO(registry): wire internal/registry routes once package exists.
		// TODO(releases): wire internal/releases routes once internal/releases builds cleanly.
		// TODO(permissions): wire internal/permissions routes once package exists.
		// TODO(snapshots): wire internal/snapshots routes once package exists.
		// TODO(backend): wire internal/backend routes and job handlers once HTTP routes exist.
		{owner: "preview", routes: previewSvc.Routes()},
		{owner: "debugsess", routes: debugsess.Routes(deps)},
		{owner: "audit", routes: audit.Routes(deps)},
		{owner: "obs", routes: obs.Routes(deps)},
	}
}

// TODO(releases): replace with manifest config schema lookup from internal/releases once it builds.
func (s *Server) lookupAppSchema(_ context.Context, appID string) (json.RawMessage, error) {
	return nil, httpx.Errorf(httpx.CodeNotFound, "no config schema available for app %q", appID)
}

func (s *Server) buildAdminHandler() http.Handler {
	mux := http.NewServeMux()
	mountRoutes(mux, s.routeGroups(), s.wrapRoute)

	// Unknown /api/v1 paths return structured NOT_FOUND JSON instead of falling through to SPA.
	mux.HandleFunc("/api/v1", notFoundAPIHandler)
	mux.HandleFunc("/api/v1/", notFoundAPIHandler)

	// Embedded console SPA (non-API GETs -> dist/index.html; non-GET -> 404 JSON).
	console := web.ConsoleHandler()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			notFoundAPIHandler(w, r)
			return
		}
		console.ServeHTTP(w, r)
	})

	return s.withAdminMiddleware(mux)
}

func (s *Server) buildPreviewHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		adminOrigin := originForListen(s.ListenAddr(), s.cfg.PublicURL, s.scheme())
		web.PreviewHandler(adminOrigin).ServeHTTP(w, r)
	})
}

func mountRoutes(mux *http.ServeMux, groups []routeGroup, wrap func(httpx.Route, string) http.Handler) {
	seen := make(map[string]string)
	for _, g := range groups {
		for _, rt := range g.routes {
			fullPattern := rt.Pattern
			if !rt.Root {
				fullPattern = "/api/v1" + rt.Pattern
			}
			key := rt.Method + " " + fullPattern
			if rt.Method == "" {
				key = fullPattern
			}
			if prev, exists := seen[key]; exists {
				panic(fmt.Sprintf("api: duplicate route %s (owners: %s, %s)", key, prev, g.owner))
			}
			seen[key] = g.owner
			mux.Handle(key, wrap(rt, fullPattern))
		}
	}
}

type previewBundles struct{ server *Server }

func (b previewBundles) Bundle(ctx context.Context, app string, generation int) (string, json.RawMessage, error) {
	g, err := releases.NewStore(b.server.db, nil, b.server.now).Get(ctx, app, int64(generation))
	if err != nil {
		return "", nil, err
	}
	data, err := b.server.objects.ReadAll(ctx, g.BundleObject, 0)
	if err != nil {
		return "", nil, err
	}
	return string(data), json.RawMessage(g.ManifestJSON), nil
}
