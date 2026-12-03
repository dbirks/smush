package backend

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/idempotency"
	"github.com/dbirks/smush/internal/permissions"
)

const capabilityBackendRequest = "backend.request"

// Authorizer evaluates device capability grants before invoking a backend.
type Authorizer interface {
	Authorize(ctx context.Context, appID, deviceID, platform string, requested []string, method string, version int) (permissions.Decision, error)
}

// DeviceGenerationFunc returns the generation that deviceID is allowed to call for appUUID.
type DeviceGenerationFunc func(ctx context.Context, deviceID, appUUID string) (generation int64, ok bool, err error)

// DevicePlatformFunc returns the enrolled platform for deviceID.
type DevicePlatformFunc func(ctx context.Context, deviceID string) (string, error)

// RouteDeps configures caller authorization and optional idempotency for backend HTTP routes.
type RouteDeps struct {
	Authorizer       Authorizer
	DeviceGeneration DeviceGenerationFunc
	DevicePlatform   DevicePlatformFunc
	IdempotencyDB    *sql.DB
	Now              func() time.Time
}

// Routes returns the authenticated app backend invocation endpoints (BE-01, AC-14).
func Routes(mgr *Manager, deps ...RouteDeps) []httpx.Route {
	var d RouteDeps
	if len(deps) > 0 {
		d = deps[0]
	}
	if d.Now == nil {
		d.Now = func() time.Time { return time.Now().UTC() }
	}
	maxBody := int64(DefaultLimits().MaxRequestBytes)
	if mgr != nil && mgr.Limits().MaxRequestBytes > 0 {
		maxBody = int64(mgr.Limits().MaxRequestBytes)
	}
	h := &handlers{mgr: mgr, deps: d}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	routes := make([]httpx.Route, 0, len(methods))
	for _, m := range methods {
		routes = append(routes, httpx.Route{
			Method:  m,
			Pattern: "/apps/{id}/backend/{path...}",
			Auth:    httpx.AuthAny,
			Scope:   "dev",
			MaxBody: maxBody,
			Handler: h.invoke,
		})
	}
	return routes
}

type handlers struct {
	mgr  *Manager
	deps RouteDeps
}

func (h *handlers) invoke(w http.ResponseWriter, r *http.Request) error {
	if h.mgr == nil {
		return httpx.Errorf(httpx.CodeUnavailable, "backend manager unavailable")
	}

	rawAppID := r.PathValue("id")
	actor := httpx.ActorFrom(r.Context())
	switch actor.Kind {
	case httpx.ActorAdmin:
		if !actor.HasScope("dev") {
			return httpx.Errorf(httpx.CodeForbidden, "admin token needs the dev scope to invoke backends")
		}
		if !actor.AllowsApp(rawAppID) {
			return httpx.Errorf(httpx.CodeForbidden, "token is not allowed for app %q", rawAppID)
		}
	case httpx.ActorDevice:
		if len(actor.AppIDs) > 0 && !containsString(actor.AppIDs, rawAppID) {
			return httpx.Errorf(httpx.CodeForbidden, "device may not act for app %q", rawAppID)
		}
	default:
		return httpx.Errorf(httpx.CodeUnauthenticated, "authentication required")
	}

	app, err := h.mgr.ResolveApp(r.Context(), rawAppID)
	if err != nil {
		return err
	}
	if actor.Kind == httpx.ActorAdmin && !actor.AllowsApp(app.UUID) {
		return httpx.Errorf(httpx.CodeForbidden, "token is not allowed for app %q", rawAppID)
	}
	if actor.Kind == httpx.ActorDevice {
		if rawAppID != app.UUID {
			return httpx.Errorf(httpx.CodeForbidden, "device calls must address app by UUID")
		}
		if len(actor.AppIDs) > 0 && !containsString(actor.AppIDs, app.UUID) {
			return httpx.Errorf(httpx.CodeForbidden, "device may not act for app %q", rawAppID)
		}
	}
	if app.Status != "active" {
		return httpx.Errorf(httpx.CodeForbidden, "app %s is archived", app.AppKey)
	}

	requestedGen, err := parseOptionalGeneration(r.URL.Query().Get("generation"))
	if err != nil {
		return err
	}

	var (
		targetGen int64
		deviceID  string
	)
	if actor.Kind == httpx.ActorDevice {
		d := h.deps
		if d.DeviceGeneration == nil || d.Authorizer == nil || d.DevicePlatform == nil {
			return httpx.Errorf(httpx.CodeDenied, "capability authorization unavailable")
		}
		allowedGen, ok, err := d.DeviceGeneration(r.Context(), actor.ID, app.UUID)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.Errorf(httpx.CodeDenied, "device deployment unavailable")
		}
		if requestedGen != nil && *requestedGen != allowedGen {
			return httpx.Errorf(httpx.CodeForbidden, "generation %d is not allowed for this device", *requestedGen)
		}
		targetGen = allowedGen
		deviceID = actor.ID

		meta, err := h.mgr.GetGeneration(r.Context(), app.UUID, targetGen)
		if err != nil {
			return err
		}
		platform, err := d.DevicePlatform(r.Context(), actor.ID)
		if err != nil {
			return err
		}
		if platform == "" {
			return httpx.Errorf(httpx.CodeDenied, "device platform unavailable")
		}
		decision, err := d.Authorizer.Authorize(r.Context(), app.UUID, actor.ID, platform, meta.RequestedCapabilities, capabilityBackendRequest, 1)
		if err != nil {
			return err
		}
		if !decision.Allowed {
			return httpx.Errorf(httpx.CodeDenied, "backend capability denied")
		}
	} else {
		if requestedGen != nil {
			targetGen = *requestedGen
		} else {
			meta, err := h.mgr.LatestGeneration(r.Context(), app.UUID)
			if err != nil {
				return err
			}
			targetGen = meta.Generation
		}
	}

	subPath := buildSubPath(r)
	if err := validateSubPath(subPath); err != nil {
		return err
	}
	fwdHeaders := forwardHeaders(r)

	run := func(w http.ResponseWriter, r *http.Request) error {
		body, err := readJSONBody(r, int64(h.mgr.Limits().MaxRequestBytes))
		if err != nil {
			return err
		}
		resp, err := h.mgr.Invoke(r.Context(), app.UUID, targetGen, deviceID, Request{
			Method:    r.Method,
			Path:      subPath,
			Headers:   fwdHeaders,
			Body:      body,
			RequestID: httpx.RequestID(r.Context()),
		})
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, resp)
	}

	if h.deps.IdempotencyDB != nil && r.Header.Get("Idempotency-Key") != "" {
		idempRoute := r.Method + " " + r.URL.Path
		if requestedGen != nil {
			idempRoute += "?generation=" + strconv.FormatInt(*requestedGen, 10)
		}
		return idempotency.Execute(h.deps.IdempotencyDB, h.deps.Now, w, r, idempRoute, run)
	}
	return run(w, r)
}

func parseOptionalGeneration(raw string) (*int64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	gen, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || gen < 1 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "generation must be a positive integer")
	}
	return &gen, nil
}

func buildSubPath(r *http.Request) string {
	subPath := "/" + strings.TrimPrefix(r.PathValue("path"), "/")
	q := r.URL.Query()
	q.Del("generation")
	if encoded := q.Encode(); encoded != "" {
		subPath += "?" + encoded
	}
	return subPath
}

func forwardHeaders(r *http.Request) map[string]string {
	out := make(map[string]string, 3)
	for _, key := range []string{"Content-Type", "Accept"} {
		if v := strings.TrimSpace(r.Header.Get(key)); v != "" {
			out[strings.ToLower(key)] = v
		}
	}
	if reqID := httpx.RequestID(r.Context()); reqID != "" {
		out["x-request-id"] = reqID
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func readJSONBody(r *http.Request, maxBytes int64) (json.RawMessage, error) {
	if r.Body == nil {
		return nil, nil
	}
	if maxBytes <= 0 {
		maxBytes = int64(DefaultLimits().MaxRequestBytes)
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, httpx.Errorf(httpx.CodeQuota, "request body too large")
		}
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid request body")
	}
	if int64(len(raw)) > maxBytes {
		return nil, httpx.Errorf(httpx.CodeQuota, "request body exceeds %d bytes", maxBytes)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if !json.Valid(trimmed) {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "request body must be valid JSON")
	}
	return json.RawMessage(trimmed), nil
}

func containsString(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}
