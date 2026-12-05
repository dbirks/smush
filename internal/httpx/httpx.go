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
	"strings"
	"sync/atomic"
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
	loggerKey
)

// retryableDBTexts are the driver messages for SQLite lock contention: SQLITE_BUSY ("database is
// locked"), its SQLITE_BUSY_SNAPSHOT escalation ("database table is busy") and SQLITE_LOCKED
// ("database table is locked"). Some drivers print the result code instead of the message.
var retryableDBTexts = []string{
	"database is locked",
	"database table is busy",
	"database table is locked",
	"sqlite_busy",
	"sqlite_locked",
}

// IsRetryableDBError reports whether err is a SQLite lock-contention failure that retrying the same
// operation can clear. That is the only class it answers true for: the texts overlap the two lock
// cases store.MapError turns into UNAVAILABLE and add the "database table is locked" and result-code
// spellings that mapper does not test for. It matches driver text rather than error types because the
// sqlite driver is not imported here; any other storage failure (a missing table, a constraint
// violation) is outside this set, so it stays INTERNAL when it reaches WriteError unmapped. Capacity
// failures are not uniformly non-retryable in this repo: store.MapError, on the paths that run it,
// sends `database or disk is full` and `disk I/O error` to UNAVAILABLE too, and Errorf marks every
// UNAVAILABLE retryable. Callers that retry internally keep their own predicates.
func IsRetryableDBError(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	for _, s := range retryableDBTexts {
		if strings.Contains(lower, s) {
			return true
		}
	}
	return false
}

// internalClientMessage is the only text an INTERNAL problem ever sends to a client; the real cause
// stays server-side (see WriteError).
const internalClientMessage = "internal error"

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

// WithLogger returns ctx carrying l, the logger WriteError uses for server-side records (see Logger).
func WithLogger(ctx context.Context, l *slog.Logger) context.Context {
	if l == nil {
		return ctx
	}
	return context.WithValue(ctx, loggerKey, l)
}

var defaultLogger atomic.Pointer[slog.Logger]

// SetLogger installs the process-wide fallback for Logger (nil restores slog.Default()). Servers
// should install a redacting logger (internal/obs.NewLogger) so request-scoped detail that reaches
// the log passes redaction, and request middleware should attach it per request with WithLogger.
func SetLogger(l *slog.Logger) {
	if l == nil {
		defaultLogger.Store(nil)
		return
	}
	defaultLogger.Store(l)
}

// Logger returns the logger for server-side records for ctx: one attached by WithLogger, else the
// fallback from SetLogger, else slog.Default(). Never nil.
func Logger(ctx context.Context) *slog.Logger {
	if ctx != nil {
		if l, ok := ctx.Value(loggerKey).(*slog.Logger); ok && l != nil {
			return l
		}
	}
	if l := defaultLogger.Load(); l != nil {
		return l
	}
	return slog.Default()
}

// logInternal records internal-failure detail server-side, correlated by request id, and never
// returns it to the client. The detail is logged as a string: the obs handler JSON-marshals non-string
// values, which would flatten an error attr to "{}" and lose the message.
func logInternal(ctx context.Context, msg string, err error) {
	if msg == "" && err != nil {
		msg = err.Error()
	}
	Logger(ctx).Error("internal error", "requestId", RequestID(ctx), "detail", msg)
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
//
// INTERNAL is never echoed: handlers build ~150 Errorf(CodeInternal, "…: %v", err) problems whose
// text carries SQL driver output, filesystem paths or subprocess stderr, so the client receives the
// fixed "internal error" message plus the request id and the original message is logged at error
// level through Logger instead. 4xx/5xx codes other than INTERNAL keep their handler-chosen
// message; use a specific code when the detail is meant for the caller.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	var p *Problem
	if !errors.As(err, &p) {
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			p = Errorf(CodeTimeout, "request timed out")
		case errors.Is(err, context.Canceled):
			p = Errorf(CodeCancelled, "request cancelled")
		case IsRetryableDBError(err):
			// A busy/locked database error that a handler returned unmapped is lock contention, not a
			// server bug: the client gets UNAVAILABLE + retryable, the verdict store.MapError returns for
			// "database is locked" and "database table is busy", so the caller backs off instead of
			// treating it as INTERNAL, and the driver text stays server-side.
			Logger(r.Context()).Warn("unmapped database busy error",
				"requestId", RequestID(r.Context()), "detail", err.Error())
			p = Errorf(CodeUnavailable, "database is busy; retry")
		default:
			logInternal(r.Context(), "", err)
			p = Errorf(CodeInternal, "%s", internalClientMessage)
		}
	} else if p.Code == CodeInternal {
		if p.Message != internalClientMessage {
			logInternal(r.Context(), p.Message, nil)
		}
		p = Errorf(CodeInternal, "%s", internalClientMessage)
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
