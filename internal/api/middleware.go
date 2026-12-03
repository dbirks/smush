package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/httpx"
)

const defaultMaxBodyBytes int64 = 1 << 20 // 1 MiB

type accessCtxKey int

const accessInfoKey accessCtxKey = 0

type accessInfo struct {
	pattern   string
	actorKind httpx.ActorKind
}

func withAccessInfo(ctx context.Context, info *accessInfo) context.Context {
	return context.WithValue(ctx, accessInfoKey, info)
}

func accessInfoFrom(ctx context.Context) *accessInfo {
	info, _ := ctx.Value(accessInfoKey).(*accessInfo)
	return info
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (sr *statusRecorder) WriteHeader(code int) {
	if sr.wroteHeader {
		return
	}
	sr.status = code
	sr.wroteHeader = true
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	if !sr.wroteHeader {
		sr.WriteHeader(http.StatusOK)
	}
	return sr.ResponseWriter.Write(p)
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

func sanitizeRequestID(raw string) string {
	if raw == "" || len(raw) > 128 {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < 0x21 || c > 0x7e {
			return ""
		}
	}
	return raw
}

// withAdminMiddleware wraps the admin mux in the required outer middleware chain:
// request id -> panic recovery -> slog access log -> security headers.
func (s *Server) withAdminMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 1. Request ID (X-Request-Id echo or new)
		reqID := sanitizeRequestID(r.Header.Get("X-Request-Id"))
		if reqID == "" {
			reqID = httpx.NewID()
		}
		w.Header().Set("X-Request-Id", reqID)

		info := &accessInfo{actorKind: httpx.ActorAnonymous}
		ctx := httpx.WithRequestID(r.Context(), reqID)
		ctx = withAccessInfo(ctx, info)
		r = r.WithContext(ctx)

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()

		// 3. slog access log (deferred so it captures final status including recovered panics)
		defer func() {
			route := info.pattern
			if route == "" {
				route = r.Pattern
			}
			if route == "" {
				route = r.URL.Path
			}
			s.log.Info("http",
				"method", r.Method,
				"route", route,
				"status", rec.status,
				"durationMs", time.Since(start).Milliseconds(),
				"actorKind", string(info.actorKind),
				"requestId", reqID,
			)
		}()

		// 2. Panic recovery
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				s.log.Error("http panic recovered",
					"err", p,
					"requestId", reqID,
					"stack", string(debug.Stack()),
				)
				if !rec.wroteHeader {
					httpx.WriteError(rec, r, httpx.Errorf(httpx.CodeInternal, "internal error"))
				}
			}
		}()

		// 4. Security headers on admin origin (no CORS anywhere)
		s.writeAdminSecurityHeaders(rec, r)

		next.ServeHTTP(rec, r)
	})
}

func (s *Server) writeAdminSecurityHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", s.adminCSP())
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	if r.TLS != nil {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
}

func (s *Server) adminCSP() string {
	frameSrc := "'none'"
	if po := s.PreviewOrigin(); po != "" {
		frameSrc = po
	}
	return "default-src 'self'; " +
		"script-src 'self'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; " +
		"connect-src 'self'; " +
		"frame-src " + frameSrc + "; " +
		"frame-ancestors 'none'; " +
		"base-uri 'none'; " +
		"form-action 'self'"
}

// wrapRoute wraps a single httpx.Route with body limit, authentication, authorization,
// device app scoping, and error rendering.
func (s *Server) wrapRoute(rt httpx.Route, fullPattern string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if info := accessInfoFrom(r.Context()); info != nil {
			if rt.Method != "" {
				info.pattern = rt.Method + " " + fullPattern
			} else {
				info.pattern = fullPattern
			}
		}

		// 5. Body limit (Route.MaxBody or 1 MiB)
		maxBody := rt.MaxBody
		if maxBody <= 0 {
			maxBody = defaultMaxBodyBytes
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}

		// 6. Authentication: try auth.AuthenticateRequest, then devices.AuthenticateRequest
		actor, err := s.authenticate(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if info := accessInfoFrom(r.Context()); info != nil {
			info.actorKind = actor.Kind
		}
		r = r.WithContext(httpx.WithActor(r.Context(), actor))

		// 7. Authorization per Route.Auth / Route.Scope + device app scoping
		if err := s.authorizeRoute(r, rt, actor); err != nil {
			httpx.WriteError(w, r, err)
			return
		}

		// 8. Handler execution
		if err := rt.Handler(w, r); err != nil {
			httpx.WriteError(w, r, err)
		}
	})
}

func (s *Server) authenticate(r *http.Request) (*httpx.Actor, error) {
	if s.auth != nil {
		actor, err := s.auth.AuthenticateRequest(r)
		if err != nil {
			return nil, err
		}
		if actor != nil {
			return actor, nil
		}
	}
	if s.deviceAuth != nil {
		actor, err := s.deviceAuth(r)
		if err != nil {
			return nil, err
		}
		if actor != nil {
			return actor, nil
		}
	}
	return &httpx.Actor{
		Kind:     httpx.ActorAnonymous,
		ClientIP: auth.ClientIP(r),
	}, nil
}

func (s *Server) authorizeRoute(r *http.Request, rt httpx.Route, actor *httpx.Actor) error {
	switch rt.Auth {
	case httpx.AuthNone:
		return nil
	case httpx.AuthAdmin:
		if actor.Kind == httpx.ActorAnonymous {
			return httpx.Errorf(httpx.CodeUnauthenticated, "authentication required")
		}
		if actor.Kind != httpx.ActorAdmin {
			return httpx.Errorf(httpx.CodeForbidden, "admin authentication required")
		}
		if err := s.authorizeAdminScope(r, rt, actor); err != nil {
			return err
		}
	case httpx.AuthDevice:
		if actor.Kind == httpx.ActorAnonymous {
			return httpx.Errorf(httpx.CodeUnauthenticated, "device authentication required")
		}
		if actor.Kind != httpx.ActorDevice {
			return httpx.Errorf(httpx.CodeForbidden, "device authentication required")
		}
	case httpx.AuthAny:
		if actor.Kind == httpx.ActorAnonymous {
			return httpx.Errorf(httpx.CodeUnauthenticated, "authentication required")
		}
		if actor.Kind == httpx.ActorAdmin {
			if err := s.authorizeAdminScope(r, rt, actor); err != nil {
				return err
			}
		} else if actor.Kind != httpx.ActorDevice {
			return httpx.Errorf(httpx.CodeForbidden, "unsupported actor")
		}
	default:
		return httpx.Errorf(httpx.CodeForbidden, "unknown auth requirement")
	}

	// Device / app scoping on routes with {id} app param (deny IDOR).
	if !rt.Root && hasAppIDParam(rt.Pattern) {
		appID := r.PathValue("id")
		if appID != "" {
			if actor.Kind == httpx.ActorDevice {
				if err := s.requireDeviceDeployment(r.Context(), actor.ID, appID); err != nil {
					return err
				}
			} else if actor.Kind == httpx.ActorAdmin && !actor.AllowsApp(appID) {
				return httpx.Errorf(httpx.CodeForbidden, "token not allowed for app %q", appID)
			}
		}
	}

	return nil
}

func (s *Server) authorizeAdminScope(r *http.Request, rt httpx.Route, actor *httpx.Actor) error {
	if isPreviewRestricted(actor) {
		if rt.Method == http.MethodGet && rt.Pattern == "/auth/me" {
			return nil // the console shell identifies the session on mount
		}
		if !isPreviewDriverRoute(rt) {
			return httpx.Errorf(httpx.CodeForbidden, "preview session cannot access this route")
		}
		if !actor.Session || s.auth == nil {
			return httpx.Errorf(httpx.CodeForbidden, "preview session not allowed")
		}
		boundID, ok := s.auth.PreviewSessionID(r)
		if !ok || boundID == "" || boundID != r.PathValue("id") {
			return httpx.Errorf(httpx.CodeForbidden, "preview session not allowed")
		}
		return nil
	}
	if rt.Scope != "" && !actor.HasScope(rt.Scope) {
		return httpx.Errorf(httpx.CodeForbidden, "missing required scope %q", rt.Scope)
	}
	return nil
}

func isPreviewRestricted(actor *httpx.Actor) bool {
	if actor == nil || actor.Kind != httpx.ActorAdmin || actor.HasScope("admin") {
		return false
	}
	return slices.Contains(actor.Scopes, auth.ScopePreview)
}

func isPreviewDriverRoute(rt httpx.Route) bool {
	if rt.Root {
		return false
	}
	switch rt.Method + " " + rt.Pattern {
	case http.MethodGet + " /preview/sessions/{id}",
		http.MethodGet + " /preview/sessions/{id}/bundle",
		http.MethodGet + " /preview/sessions/{id}/driver-next",
		http.MethodGet + " /preview/sessions/{id}/next",
		http.MethodPost + " /preview/sessions/{id}/results":
		return true
	}
	return false
}

func hasAppIDParam(pattern string) bool {
	return pattern == "/apps/{id}" || strings.HasPrefix(pattern, "/apps/{id}/")
}

func (s *Server) requireDeviceDeployment(ctx context.Context, deviceID, appID string) error {
	var ok int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM deployments WHERE device_id = ? AND app_id = ? LIMIT 1`,
		deviceID, appID).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.Errorf(httpx.CodeForbidden, "device does not have a deployment for app %q", appID)
	}
	if err != nil {
		return err
	}
	return nil
}

func notFoundAPIHandler(w http.ResponseWriter, r *http.Request) {
	if info := accessInfoFrom(r.Context()); info != nil {
		info.pattern = r.Method + " " + r.URL.Path
	}
	httpx.WriteError(w, r, httpx.Errorf(httpx.CodeNotFound, "not found"))
}
