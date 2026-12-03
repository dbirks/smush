package providers

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/idempotency"
	"github.com/dbirks/smush/internal/permissions"
)

// Authorizer is the slice of internal/permissions.Service the provider proxy routes need
// (M1-R-002, SEC-03/V-03). *permissions.Service satisfies it directly, so the api wiring passes
// it without an adapter.
type Authorizer interface {
	Authorize(ctx context.Context, appID, deviceID, platform string, requested []string, method string, version int) (permissions.Decision, error)
}

// DeploymentCheck reports whether deviceID currently has a deployment of appID. The api wiring
// answers it from internal/devices; nil means "cannot tell", which denies every device call.
type DeploymentCheck func(ctx context.Context, deviceID, appID string) (bool, error)

// RequestedLookup returns the capabilities an app manifest requested and the platform of the
// device making the call, the same contract internal/permissions uses for its matrix route. When
// it is nil, Routes falls back to the caller's own `capabilities`/`platform` query parameters.
type RequestedLookup func(ctx context.Context, appID string) (requested []string, platform string, err error)

// RouteDeps carries the authorization dependencies of the device-facing provider routes. All of
// them are optional in the type sense and fail closed in the device sense: without a deployment
// check or an authorizer, devices cannot call ai.chat / voice.transcribe at all, while admin
// actors with the dev scope keep working (the console and the CLI use those).
type RouteDeps struct {
	Authorizer  Authorizer
	Deployments DeploymentCheck
	Requested   RequestedLookup
}

// Routes returns the provider routes. The optional deps argument exists so that wiring can add
// the M1-R-002 authorizers without changing the call sites that pass none.
func Routes(reg *Registry, s *Service, deps ...RouteDeps) []httpx.Route {
	var d RouteDeps
	if len(deps) > 0 {
		d = deps[0]
	}
	return []httpx.Route{
		{Method: "GET", Pattern: "/admin/providers", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			v, e := reg.List(r.Context())
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, map[string]any{"items": v})
		}},
		{Method: "POST", Pattern: "/admin/providers", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			var p Provider
			if e := httpx.DecodeJSON(r, &p); e != nil {
				return e
			}
			if e := reg.Upsert(r.Context(), p); e != nil {
				return e
			}
			v, e := reg.Get(r.Context(), p.Alias)
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, v)
		}},
		{Method: "DELETE", Pattern: "/admin/providers/{alias}", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			if e := reg.Delete(r.Context(), r.PathValue("alias")); e != nil {
				return e
			}
			w.WriteHeader(204)
			return nil
		}},
		{Method: "POST", Pattern: "/admin/providers/{alias}/probe", Auth: httpx.AuthAdmin, Scope: "admin", Handler: func(w http.ResponseWriter, r *http.Request) error {
			v, e := s.Probe(r.Context(), r.PathValue("alias"))
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, v)
		}},
		{Method: "POST", Pattern: "/providers/{alias}/chat", Auth: httpx.AuthAny, Scope: "dev", MaxBody: 256 << 10, Handler: func(w http.ResponseWriter, r *http.Request) error {
			if e := d.authorizeCall(r, methodChat); e != nil {
				return e
			}
			return idempotency.Execute(reg.db, reg.now, w, r, r.URL.Path+"?app="+r.URL.Query().Get("app"), func(w http.ResponseWriter, r *http.Request) error {
				var req ChatRequest
				if e := httpx.DecodeJSON(r, &req); e != nil {
					return e
				}
				v, e := s.Chat(r.Context(), r.PathValue("alias"), req)
				if e != nil {
					return e
				}
				return httpx.WriteJSON(w, 200, v)
			})
		}},
		{Method: "POST", Pattern: "/providers/{alias}/transcribe", Auth: httpx.AuthAny, Scope: "dev", MaxBody: 11 << 20, Handler: func(w http.ResponseWriter, r *http.Request) error {
			if e := d.authorizeCall(r, methodTranscribe); e != nil {
				return e
			}
			if e := r.ParseMultipartForm(11 << 20); e != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid multipart body")
			}
			if r.MultipartForm != nil {
				defer r.MultipartForm.RemoveAll()
			}
			f, h, e := r.FormFile("file")
			if e != nil {
				return httpx.Errorf(httpx.CodeInvalidArgument, "audio file required")
			}
			defer f.Close()
			n, _ := strconv.ParseInt(r.FormValue("bytes"), 10, 64)
			if n == 0 {
				n = h.Size
			}
			v, e := s.Transcribe(r.Context(), r.PathValue("alias"), TranscribeRequest{Audio: f, Filename: h.Filename, MediaType: h.Header.Get("Content-Type"), Bytes: n, Language: r.FormValue("language")})
			if e != nil {
				return e
			}
			return httpx.WriteJSON(w, 200, v)
		}}}
}

// Capability method ids (V-03) checked for the two device-facing proxy routes.
const (
	methodChat       = "ai.chat"
	methodTranscribe = "voice.transcribe"
	// capabilityVersion is the only version of those methods the routes accept.
	capabilityVersion = 1
)

// authorizeCall enforces M1-R-002: every proxy call names the app it acts for, and a device must
// have a deployment of that app plus a live capability grant for the invoked method. Admin actors
// need the dev scope and must not be restricted to another app by their token.
func (d RouteDeps) authorizeCall(r *http.Request, method string) error {
	app := r.URL.Query().Get("app")
	if app == "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "app is required")
	}
	actor := httpx.ActorFrom(r.Context())
	switch actor.Kind {
	case httpx.ActorAdmin:
		if !actor.HasScope("dev") {
			return httpx.Errorf(httpx.CodeForbidden, "missing required scope %q", "dev")
		}
		if !actor.AllowsApp(app) {
			return httpx.Errorf(httpx.CodeForbidden, "app access denied")
		}
		return nil
	case httpx.ActorDevice:
		if d.Deployments == nil {
			return httpx.Errorf(httpx.CodeDenied, "device deployment cannot be verified")
		}
		ok, e := d.Deployments(r.Context(), actor.ID, app)
		if e != nil {
			return e
		}
		if !ok {
			return httpx.Errorf(httpx.CodeDenied, "device has no deployment for app %q", app)
		}
		if d.Authorizer == nil {
			return httpx.Errorf(httpx.CodeDenied, "capability authorization unavailable")
		}
		requested, platform, e := d.grantContext(r, app, method)
		if e != nil {
			return e
		}
		if platform == "" {
			return httpx.Errorf(httpx.CodeDenied, "device platform unavailable")
		}
		decision, e := d.Authorizer.Authorize(r.Context(), app, actor.ID, platform, requested, method, capabilityVersion)
		if e != nil {
			return e
		}
		if !decision.Allowed {
			return httpx.Errorf(httpx.CodeDenied, "capability %s denied (%s)", method, decision.Reason)
		}
		return nil
	default:
		return httpx.Errorf(httpx.CodeUnauthenticated, "authentication required")
	}
}

// grantContext resolves the capability list and platform handed to the authorizer. A wired
// RequestedLookup is authoritative: a device may not pick its own platform or claim capabilities
// its manifest never requested. Without one, the route can only trust the caller's query
// parameters, which is enough for the dev/preview flows that wire no lookup.
func (d RouteDeps) grantContext(r *http.Request, app, method string) ([]string, string, error) {
	if d.Requested != nil {
		requested, platform, e := d.Requested(r.Context(), app)
		if e != nil {
			return nil, "", e
		}
		return requested, platform, nil
	}
	platform := r.URL.Query().Get("platform")
	list := []string{}
	for _, c := range strings.Split(r.URL.Query().Get("capabilities"), ",") {
		if c = strings.TrimSpace(c); c != "" {
			list = append(list, c)
		}
	}
	if len(list) == 0 {
		// No manifest lookup wired: the call itself is the request for this capability.
		list = []string{method}
	}
	return list, platform, nil
}
