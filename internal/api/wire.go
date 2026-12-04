package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/dbirks/smush/internal/appconfig"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/backend/oci"
	"github.com/dbirks/smush/internal/backend/wasm"
	"github.com/dbirks/smush/internal/connections"
	"github.com/dbirks/smush/internal/debugsess"
	"github.com/dbirks/smush/internal/devices"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/jobs"
	"github.com/dbirks/smush/internal/obs"
	"github.com/dbirks/smush/internal/pairing"
	"github.com/dbirks/smush/internal/permissions"
	"github.com/dbirks/smush/internal/preview"
	"github.com/dbirks/smush/internal/providers"
	"github.com/dbirks/smush/internal/registry"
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
	signer := releases.NewSigner(s.db, s.paths.KeysDir(), s.now)
	deviceSvc := devices.New(s.db, s.now)
	pairingSvc := pairing.New(s.db, deviceSvc, pairingTrust{signer}, s.now)
	pairingSvc.SetPerIPLimit(s.pairingPerIPLimit) // 0 = default limit (A-02)
	gens := releases.NewStore(s.db, signer, s.now)
	deployer := releases.NewDeployer(s.db, gens, s.now)
	deployed := func(ctx context.Context, deviceID, appID string) (bool, error) {
		dep, err := deployer.Status(ctx, deviceID, appID)
		var problem *httpx.Problem
		if errors.As(err, &problem) && problem.Code == httpx.CodeNotFound {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		return dep.Status == releases.DeployHealthy, nil
	}
	wasmDriver := wasm.New(wasm.Options{})
	ociDriver := oci.New(oci.Config{})
	backendMgr := backend.NewManager(backend.ManagerOptions{
		DB:      s.db,
		Objects: s.objects,
		AppData: s.appData,
		Obs:     &obs.Service{DB: s.db, Now: s.now},
		Drivers: map[string]backend.Driver{
			wasmDriver.Kind(): wasmDriver,
			ociDriver.Kind():  ociDriver,
		},
		Log: s.log,
		Now: s.now,
	})
	deviceGeneration := func(ctx context.Context, deviceID, appUUID string) (int64, bool, error) {
		dep, err := deployer.PreviousHealthy(ctx, deviceID, appUUID)
		var problem *httpx.Problem
		if errors.As(err, &problem) && problem.Code == httpx.CodeNotFound {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		return dep.DesiredGeneration, true, nil
	}
	s.jobRunner.Fallback = func(ctx context.Context, j *jobs.Job) (json.RawMessage, error) {
		return backendMgr.RunJob(ctx, backend.JobInvocation{AppID: j.AppID, DeviceID: j.DeviceID, JobID: j.ID, Type: j.Type, Generation: j.Generation, Attempt: j.Attempt, Payload: j.Payload})
	}
	resolveJobs := func(ctx context.Context, appID string, actor *httpx.Actor) (int64, map[string]bool, error) {
		var gen *releases.Generation
		var err error
		if actor.Kind == httpx.ActorDevice {
			var number int64
			var ok bool
			number, ok, err = deviceGeneration(ctx, actor.ID, appID)
			if err != nil {
				return 0, nil, err
			}
			if !ok {
				return 0, nil, nil
			}
			gen, err = gens.Get(ctx, appID, number)
		} else {
			gen, err = gens.Latest(ctx, appID)
		}
		var p *httpx.Problem
		if errors.As(err, &p) && p.Code == httpx.CodeNotFound {
			return 0, nil, nil
		}
		if err != nil {
			return 0, nil, err
		}
		var manifest releases.Manifest
		if err := json.Unmarshal([]byte(gen.ManifestJSON), &manifest); err != nil {
			return 0, nil, err
		}
		if manifest.Backend == nil || manifest.Backend.Kind == "" || manifest.Backend.Kind == "none" {
			return 0, nil, nil
		}
		kinds := make(map[string]bool)
		for _, job := range manifest.Backend.Jobs {
			kinds[job.Type] = job.SafeToRetry
		}
		return gen.Generation, kinds, nil
	}
	devicePlatform := func(ctx context.Context, deviceID string) (string, error) {
		d, err := deviceSvc.Get(ctx, deviceID)
		if err != nil {
			return "", err
		}
		return d.Platform, nil
	}
	syncer := releases.NewSync(s.db, gens, signer, deployer, s.objects, s.now)
	syncer.SetConfig(s.appConfig)
	syncer.UseExtender(func(ctx context.Context, deviceID string, resp map[string]any) error {
		grants, err := s.permissions.DeviceGrants(ctx, deviceID)
		if err != nil {
			return err
		}
		type syncGrant struct {
			AppID      string     `json:"appId"`
			Capability string     `json:"capability"`
			Decision   string     `json:"decision"`
			ExpiresAt  *time.Time `json:"expiresAt,omitempty"`
		}
		out := make([]syncGrant, 0, len(grants))
		for _, g := range grants {
			out = append(out, syncGrant{g.AppID, g.Capability, g.Decision, g.ExpiresAt})
		}
		resp["grants"] = out
		return nil
	})
	return []routeGroup{
		{owner: "api", routes: s.ownRoutes()},
		{owner: "auth", routes: s.auth.Routes()},
		{owner: "vault", routes: s.vault.Routes()},
		{owner: "connections", routes: connections.Routes(s.connectionsReg, s.connectionsBroker, connections.RouteDeps{Authorizer: s.permissions, Requested: s.lookupRequested, Deployments: deployed})},
		{owner: "providers", routes: providers.Routes(s.providersReg, s.providers, providers.RouteDeps{Authorizer: s.permissions, Requested: s.lookupRequested, Deployments: deployed})},
		{owner: "appconfig", routes: appconfig.Routes(s.appConfig, s.lookupAppSchema)},
		{owner: "jobs", routes: jobs.Routes(s.jobsQueue, jobs.RouteDeps{Resolve: resolveJobs, Authorizer: s.permissions, Requested: s.lookupRequested, Deployments: deployed})},
		{owner: "permissions", routes: permissions.Routes(s.permissions, s.lookupRequested)},
		{owner: "snapshots", routes: s.snapshots.Routes()},
		{owner: "pairing", routes: pairingSvc.Routes()},
		{owner: "pairing", routes: pairing.QRRoutes(pairing.QROptions{PublicURL: s.cfg.PublicURL, TLSCertFile: s.cfg.TLSCert, TLSKeyFile: s.cfg.TLSKey})},
		{owner: "devices", routes: deviceSvc.Routes()},
		{owner: "registry", routes: registry.Routes(registry.New(s.db, s.now))},
		{owner: "releases", routes: releases.DeployRoutes(deployer, gens, s.objects)},
		{owner: "releases", routes: releases.SyncRoutes(syncer)},
		{owner: "backend", routes: backend.Routes(backendMgr, backend.RouteDeps{
			Authorizer:       s.permissions,
			DeviceGeneration: deviceGeneration,
			DevicePlatform:   devicePlatform,
			IdempotencyDB:    s.db,
			Now:              s.now,
		})},
		{owner: "preview", routes: previewSvc.Routes()},
		{owner: "debugsess", routes: debugsess.Routes(deps)},
		{owner: "audit", routes: audit.Routes(deps)},
		{owner: "obs", routes: obs.Routes(deps)},
	}
}

func (s *Server) latestManifest(ctx context.Context, appID string) (*releases.Manifest, error) {
	g, err := s.generations.Latest(ctx, appID)
	if err != nil {
		return nil, err
	}
	var m releases.Manifest
	if err := json.Unmarshal([]byte(g.ManifestJSON), &m); err != nil {
		return nil, fmt.Errorf("api: decode manifest: %w", err)
	}
	return &m, nil
}

func (s *Server) lookupAppSchema(ctx context.Context, appID string) (json.RawMessage, error) {
	m, err := s.latestManifest(ctx, appID)
	if err != nil {
		return nil, err
	}
	if len(m.ConfigSchema) == 0 {
		return nil, httpx.Errorf(httpx.CodeNotFound, "no config schema available for app %q", appID)
	}
	return m.ConfigSchema, nil
}

func (s *Server) lookupRequested(ctx context.Context, appID string) ([]string, string, error) {
	m, err := s.latestManifest(ctx, appID)
	if err != nil {
		return nil, "", err
	}
	platform := ""
	if actor := httpx.ActorFrom(ctx); actor.Kind == httpx.ActorDevice {
		d, err := devices.New(s.db, s.now).Get(ctx, actor.ID)
		if err != nil {
			return nil, "", err
		}
		platform = d.Platform
	}
	return m.RequestedCapabilities, platform, nil
}

type pairingTrust struct{ signer *releases.Signer }

func (t pairingTrust) TrustRoot(ctx context.Context) (any, error) {
	if _, _, err := t.signer.EnsureKey(ctx); err != nil {
		return nil, err
	}
	return t.signer.TrustRoot(ctx)
}

func (s *Server) buildAdminHandler() http.Handler {
	s.deviceAuth = devices.New(s.db, s.now).AuthenticateRequest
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
