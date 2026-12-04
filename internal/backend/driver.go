// Package backend defines the driver interface for app server backends
// (BE-01/BE-02). Implementations live in subpackages: wasm (QuickJS-NG on
// wazero, ADR-0002) and, later, oci (Podman-compatible CLI).
package backend

import (
	"context"
	"encoding/json"
	"time"
)

// Request is one bounded JSON HTTP request routed to an app backend
// (BE-01: V1 backend requests are JSON with bounded body).
type Request struct {
	Method    string            `json:"method"`
	Path      string            `json:"path"`
	Headers   map[string]string `json:"headers,omitempty"`
	Body      json.RawMessage   `json:"body,omitempty"`
	RequestID string            `json:"requestId,omitempty"`
}

// Response is the backend's serializable answer (BE-02: handler export
// handle(request, context) returns {status, headers, body}).
type Response struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    json.RawMessage   `json:"body,omitempty"`
}

// Context is the per-invocation context a backend driver hands to a handler.
type Context struct {
	AppID      string
	DeviceID   string
	Generation int64
	DB         AppDB
	Log        func(level, msg string)
}

// AppDB is the app-scoped server KV/collection store a handler may use
// (implemented later by another package; all backend persistence goes
// through it, BE-02).
type AppDB interface {
	Get(ctx context.Context, key string) (json.RawMessage, bool, error)
	Set(ctx context.Context, key string, v json.RawMessage) error
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string, limit int) ([]string, error)
}

// Limits bounds one backend deployment (BE-02 default budgets: 32 MiB WASM
// memory, 2 s CPU / 5 s elapsed handler, 1 MiB request/response). Admins may
// configure lower values within these hard maxima (BE-02).
type Limits struct {
	MemoryBytes      int64         // QuickJS heap cap (32 MiB default)
	CPUTime          time.Duration // advisory: no CPU metering in the V1 engine (see ADR-0002)
	WallTime         time.Duration // hard wall clock for one invocation (5 s default)
	MaxRequestBytes  int           // 1 MiB default
	MaxResponseBytes int           // 1 MiB default
	MaxConcurrent    int           // concurrent guest invocations (4 default)
}

// DefaultLimits returns the BE-02 default budgets.
func DefaultLimits() Limits {
	return Limits{
		MemoryBytes:      32 << 20,
		CPUTime:          2 * time.Second,
		WallTime:         5 * time.Second,
		MaxRequestBytes:  1 << 20,
		MaxResponseBytes: 1 << 20,
		MaxConcurrent:    4,
	}
}

// Driver is the lifecycle contract every backend implementation satisfies
// (BE-01). Routing binds appId/generation to the caller; drivers must
// support cancellation (ctx) and enforce their quotas (Limits).
//
// SnapshotMetadata is intentionally not part of the V1 interface; it is added
// when the snapshot workstream lands (see ADR-0002, gaps).
type Driver interface {
	Kind() string

	// Validate checks the bundle without executing it (syntax/parse only).
	Validate(ctx context.Context, bundle []byte) error

	// Prepare compiles the bundle for the app/generation so later Invokes
	// can run it.
	Prepare(ctx context.Context, appID string, generation int64, bundle []byte) error

	// Start activates the prepared generation.
	Start(ctx context.Context, appID string, generation int64) error

	// Health reports whether the deployment is serving.
	Health(ctx context.Context, appID string, generation int64) error

	// Invoke runs one request in a fresh sandboxed guest.
	Invoke(ctx context.Context, bctx Context, req Request) (*Response, error)

	// Stop deactivates the generation.
	Stop(ctx context.Context, appID string, generation int64) error

	// Logs returns up to limit recent backend log lines for the app.
	Logs(ctx context.Context, appID string, limit int) ([]string, error)

	// Cleanup releases all driver state for the app.
	Cleanup(ctx context.Context, appID string) error
}

// JobInvocation identifies a job and its pinned backend generation.
type JobInvocation struct {
	AppID, DeviceID, JobID, Type string
	Generation                   int64
	Attempt                      int
	Payload                      json.RawMessage
}

// JobRequest is the job data passed to a backend driver.
type JobRequest struct {
	ID, Type string
	Attempt  int
	Payload  json.RawMessage
}

// JobDriver optionally supports app job handlers.
type JobDriver interface {
	InvokeJob(context.Context, Context, JobRequest) (json.RawMessage, error)
}
