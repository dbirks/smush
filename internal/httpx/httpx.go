// Package httpx holds the small shared HTTP vocabulary every domain package uses:
// routes, actors, problems (structured errors), JSON IO and request IDs.
package httpx

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"
)

// Error codes shared by the SDK (K-01) and the control plane.
const (
	CodeUnavailable     = "UNAVAILABLE"
	CodeDenied          = "DENIED"
	CodeOffline         = "OFFLINE"
	CodeQuota           = "QUOTA"
	CodeTimeout         = "TIMEOUT"
	CodeInvalidArgument = "INVALID_ARGUMENT"
	CodeConflict        = "CONFLICT"
	CodeStaleRevision   = "STALE_REVISION"
	CodeIncompatible    = "INCOMPATIBLE"
	CodeInternal        = "INTERNAL"
	CodeUnauthenticated = "UNAUTHENTICATED"
	CodeForbidden       = "FORBIDDEN"
	CodeNotFound        = "NOT_FOUND"
	CodeCancelled       = "CANCELLED"
)

// Problem is the structured error returned to every client.
type Problem struct {
	Code      string         `json:"code"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details,omitempty"`
}

func (p *Problem) Error() string { return p.Code + ": " + p.Message }

// Errorf builds a Problem.
func Errorf(code, format string, args ...any) *Problem {
	return &Problem{Code: code, Message: fmt.Sprintf(format, args...), Retryable: code == CodeUnavailable || code == CodeTimeout}
}

// Status maps a problem code to an HTTP status.
func Status(code string) int {
	switch code {
	case CodeInvalidArgument:
		return http.StatusBadRequest
	case CodeUnauthenticated:
		return http.StatusUnauthorized
	case CodeForbidden, CodeDenied:
		return http.StatusForbidden
	case CodeNotFound:
		return http.StatusNotFound
	case CodeConflict, CodeStaleRevision:
		return http.StatusConflict
	case CodeIncompatible:
		return http.StatusUnprocessableEntity
	case CodeQuota:
		return http.StatusTooManyRequests
	case CodeUnavailable, CodeOffline:
		return http.StatusServiceUnavailable
	case CodeTimeout:
		return http.StatusGatewayTimeout
	case CodeCancelled:
		return 499
	default:
		return http.StatusInternalServerError
	}
}

// ActorKind identifies who is calling.
type ActorKind string

const (
	ActorAnonymous ActorKind = "anonymous"
	ActorAdmin     ActorKind = "admin"
	ActorDevice    ActorKind = "device"
)

// Actor is attached to the request context by the api auth middleware.
type Actor struct {
	Kind     ActorKind
	ID       string   // admin id or device id
	Scopes   []string // admin scopes; "admin" means all
	AppIDs   []string // optional app restriction for scoped CLI tokens; empty = all
	Session  bool     // true when authenticated by browser session cookie
	ClientIP string
}

// HasScope reports whether the actor holds scope (or the "admin" superscope).
func (a *Actor) HasScope(scope string) bool {
	if a == nil || a.Kind != ActorAdmin {
		return false
	}
	for _, s := range a.Scopes {
		if s == "admin" || s == scope {
			return true
		}
	}
	return false
}

// AllowsApp reports whether a scoped token may touch appID.
func (a *Actor) AllowsApp(appID string) bool {
	if a == nil {
		return false
	}
	if len(a.AppIDs) == 0 {
		return true
	}
	for _, id := range a.AppIDs {
		if id == appID {
			return true
		}
	}
	return false
}

type ctxKey int

const (
	actorKey ctxKey = iota
	requestIDKey
)

// WithActor returns ctx carrying actor.
func WithActor(ctx context.Context, a *Actor) context.Context {
	return context.WithValue(ctx, actorKey, a)
}

// ActorFrom returns the request actor (never nil; anonymous when unset).
func ActorFrom(ctx context.Context) *Actor {
	if a, ok := ctx.Value(actorKey).(*Actor); ok && a != nil {
		return a
	}
	return &Actor{Kind: ActorAnonymous}
}

// WithRequestID returns ctx carrying id.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey, id)
}

// RequestID returns the request id from ctx ("" if none).
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

// NewID returns a random 16-byte hex id for request correlation.
func NewID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Auth requirement for a route.
type Auth int

const (
	AuthNone   Auth = iota // public (health, enrollment start/poll)
	AuthAdmin              // admin actor with Scope (if set)
	AuthDevice             // DPoP-authenticated device
	AuthAny                // admin or device
)

// HandlerFunc is a handler that returns an error; *Problem errors are rendered as structured errors.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// Route is one API endpoint. Pattern uses Go 1.22 ServeMux syntax, relative to /api/v1 unless Root is true.
type Route struct {
	Method  string // GET, POST, ...
	Pattern string // e.g. "/apps/{id}/generations"
	Auth    Auth
	Scope   string // required admin scope when Auth is AuthAdmin/AuthAny
	Root    bool   // mount at server root instead of /api/v1 (healthz, readyz)
	MaxBody int64  // request body limit in bytes; 0 => 1 MiB
	Handler HandlerFunc
}

// Deps carries shared dependencies into every package's Routes().
type Deps struct {
	DB      *sql.DB
	Log     *slog.Logger
	Now     func() time.Time
	DataDir string
	// Services is a late-bound registry so packages can find each other's services without import cycles
	// in the api wiring; domain packages should prefer explicit constructor arguments.
	Services map[string]any
}

// WriteJSON writes v with status.
func WriteJSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	return enc.Encode(v)
}

// WriteError renders err as a structured error response.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var p *Problem
	if !errors.As(err, &p) {
		if errors.Is(err, context.DeadlineExceeded) {
			p = Errorf(CodeTimeout, "request timed out")
		} else if errors.Is(err, context.Canceled) {
			p = Errorf(CodeCancelled, "request cancelled")
		} else {
			slog.Default().Error("internal error", "err", err, "requestId", RequestID(r.Context()))
			p = Errorf(CodeInternal, "internal error")
		}
	}
	_ = WriteJSON(w, Status(p.Code), map[string]any{"error": p, "requestId": RequestID(r.Context())})
}

// DecodeJSON strictly decodes the request body (unknown fields rejected) into v.
func DecodeJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return Errorf(CodeQuota, "request body too large")
		}
		return Errorf(CodeInvalidArgument, "invalid JSON body: %v", err)
	}
	if dec.More() {
		return Errorf(CodeInvalidArgument, "trailing data after JSON body")
	}
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		return Errorf(CodeInvalidArgument, "invalid body")
	}
	return nil
}

// Page is the standard paginated list envelope.
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"nextCursor"`
}

// Limit parses ?limit= (default 50, max 100).
func Limit(r *http.Request) int {
	n := 50
	if s := r.URL.Query().Get("limit"); s != "" {
		var v int
		if _, err := fmt.Sscanf(s, "%d", &v); err == nil && v > 0 {
			n = v
		}
	}
	if n > 100 {
		n = 100
	}
	return n
}
