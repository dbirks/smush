// Package wasm implements the Smush backend driver on QuickJS-NG compiled to
// WASM and run in wazero via github.com/fastschema/qjs (ADR-0002, BE-02).
//
// Model: a backend bundle is an IIFE that sets
// globalThis.__smushBackend = { handle } where async handle(request, context)
// returns {status, headers, body}. Every invocation runs in a FRESH guest
// (no state across requests); the WASM module is compiled once per process
// and only re-instantiated per call. The guest sees exactly one host
// capability surface: smush.db.{get,set,delete,list} over the app-scoped
// AppDB and smush.log. No fetch, no Node APIs; the WASI filesystem root is
// a nonexistent deny path and the engine's qjs:std/qjs:os globals are
// deleted at startup (residual dynamic import is contained by the deny
// mount — see docs/DECISIONS.md ADR-0002).
package wasm

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/fastschema/qjs"
)

const kind = "wasm-js"

// maxLogLines bounds the per-app ring buffer kept for Logs().
const maxLogLines = 256

// prepared is a validated, compiled backend bundle for one generation.
type prepared struct {
	appID      string
	generation int64
	source     []byte
	bytecode   []byte
}

// logRing is a small bounded per-app log buffer.
type logRing struct {
	mu    sync.Mutex
	lines []string
}

func (r *logRing) append(line string) {
	if line == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, line)
	if len(r.lines) > maxLogLines {
		r.lines = r.lines[len(r.lines)-maxLogLines:]
	}
}

func (r *logRing) last(n int) []string {
	if n <= 0 {
		n = 100
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) > n {
		return append([]string(nil), r.lines[len(r.lines)-n:]...)
	}
	return append([]string(nil), r.lines...)
}

// Driver is the wasm-js backend driver. It is safe for concurrent use.
type Driver struct {
	limits  backend.Limits
	denyDir string
	log     *slog.Logger

	mu       sync.RWMutex
	prepared map[string]*prepared // key: appID + "\x00" + generation
	active   map[string]int64     // appID -> active generation
	logs     map[string]*logRing  // appID -> ring

	sem chan struct{}
}

// Options configures a Driver. Zero Limits get the BE-02 defaults.
type Options struct {
	Limits backend.Limits

	// Log receives the one-off engine identity report (engine, version,
	// sha256) when the QuickJS module is first loaded. Nil uses slog.Default.
	Log *slog.Logger
}

// New creates a wasm driver. Zero Limit fields get the BE-02 defaults, and
// values exceeding BE-02 hard maxima are clamped to DefaultLimits().
func New(opts Options) *Driver {
	def := backend.DefaultLimits()
	lim := opts.Limits
	if lim.MemoryBytes <= 0 || lim.MemoryBytes > def.MemoryBytes {
		lim.MemoryBytes = def.MemoryBytes
	}
	if lim.CPUTime <= 0 || lim.CPUTime > def.CPUTime {
		lim.CPUTime = def.CPUTime
	}
	if lim.WallTime <= 0 || lim.WallTime > def.WallTime {
		lim.WallTime = def.WallTime
	}
	if lim.MaxRequestBytes <= 0 || lim.MaxRequestBytes > def.MaxRequestBytes {
		lim.MaxRequestBytes = def.MaxRequestBytes
	}
	if lim.MaxResponseBytes <= 0 || lim.MaxResponseBytes > def.MaxResponseBytes {
		lim.MaxResponseBytes = def.MaxResponseBytes
	}
	if lim.MaxConcurrent <= 0 || lim.MaxConcurrent > def.MaxConcurrent {
		lim.MaxConcurrent = def.MaxConcurrent
	}

	// WASI filesystem root: fastschema/qjs mounts CWD at "/" and cannot
	// disable the mount. A path that does not exist makes every guest file
	// operation fail (verified: open/stat/readdir all return errors, no
	// panics), which denies host data without a writable sandbox dir.
	denyDir := filepath.Join(os.TempDir(), "smush-wasm-deny-"+strconv.Itoa(os.Getpid())+"-never-exists")

	log := opts.Log
	if log == nil {
		log = slog.Default()
	}

	return &Driver{
		limits:   lim,
		denyDir:  denyDir,
		log:      log,
		prepared: map[string]*prepared{},
		active:   map[string]int64{},
		logs:     map[string]*logRing{},
		sem:      make(chan struct{}, lim.MaxConcurrent),
	}
}

// Kind implements backend.Driver.
func (d *Driver) Kind() string { return kind }

func prepKey(appID string, generation int64) string {
	return appID + "\x00" + strconv.FormatInt(generation, 10)
}

// Validate parses the bundle without executing it (compile-only), so an
// untrusted bundle cannot run during validation.
// compileBudget bounds the bundle parse in Validate/Prepare. They compile only
// (no guest code runs, heap capped at 4 MiB), so the deadline is a backstop against a
// pathological parse, not a request budget; 10 s timed out on loaded -race CI runners.
// Invoke keeps Limits.WallTime (5 s). A successful compile is remembered by
// compileBundleCached, so the budget can only be spent once per (engine, bundle bytes).
const compileBudget = 30 * time.Second

func (d *Driver) Validate(ctx context.Context, bundle []byte) error {
	_, err := d.compileBundleCached(ctx, bundle)
	return err
}

// compileBundleCached returns the QuickJS bytecode for bundle, compiling it in
// a short-lived guest on a cache miss so Invoke never pays the parse cost.
// Compile is compile-only (no execution). See compilecache.go for the cache's
// safety argument; the returned slice is shared with the cache and must be
// treated as read-only.
func (d *Driver) compileBundleCached(ctx context.Context, bundle []byte) ([]byte, error) {
	if len(bundle) == 0 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "empty backend bundle")
	}
	engine, _ := engineCacheID()
	key := compileCacheKey{engine: engine, bundle: bundleHash(bundle)}
	if bc, ok := compileBytecode.get(key); ok {
		return bc, nil
	}
	ctx, cancel := context.WithTimeout(ctx, compileBudget)
	defer cancel()
	g, err := newGuest(ctx, guestConfig{denyDir: d.denyDir, memoryBytes: 4 << 20, log: d.log})
	if err != nil {
		return nil, classifyGuestError("validate", err, 4<<20)
	}
	defer g.close()
	bytecode, err := g.compileBundle(ctx, string(bundle))
	if err != nil {
		// Deliberately not cached: a failed parse must stay a failed parse.
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "backend bundle: %s", sanitize(err))
	}
	compileBytecode.put(key, bytecode)
	return bytecode, nil
}

// Prepare validates the bundle, compiles it to QuickJS bytecode once, and
// stores it for the app/generation.
func (d *Driver) Prepare(ctx context.Context, appID string, generation int64, bundle []byte) error {
	bytecode, err := d.compileBundleCached(ctx, bundle)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.prepared[prepKey(appID, generation)] = &prepared{
		appID:      appID,
		generation: generation,
		source:     append([]byte(nil), bundle...),
		bytecode:   bytecode,
	}
	d.mu.Unlock()
	return nil
}

// compileBundle runs qjs Compile (JS_EVAL_FLAG_COMPILE_ONLY) — syntax check
// and bytecode extraction without executing the bundle.
func (g *guest) compileBundle(ctx context.Context, source string) ([]byte, error) {
	_ = ctx
	bc, err := func() (b []byte, e error) {
		defer func() {
			if r := recover(); r != nil {
				e = g.panicErr("compile", r)
			}
		}()
		return g.ctx.Compile("bundle.js", qjs.Code(source))
	}()
	if err != nil {
		return nil, err
	}
	return bc, nil
}

// Start activates a prepared generation.
func (d *Driver) Start(ctx context.Context, appID string, generation int64) error {
	d.mu.RLock()
	p := d.prepared[prepKey(appID, generation)]
	d.mu.RUnlock()
	if p == nil {
		return httpx.Errorf(httpx.CodeUnavailable, "backend %s generation %d not prepared", appID, generation)
	}
	d.mu.Lock()
	d.active[appID] = generation
	d.mu.Unlock()
	return nil
}

// Health checks the generation is active and that a guest can be
// instantiated and evaluated (catches engine/wasm corruption).
func (d *Driver) Health(ctx context.Context, appID string, generation int64) error {
	if !d.isActive(appID, generation) {
		return httpx.Errorf(httpx.CodeUnavailable, "backend %s generation %d not active", appID, generation)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	g, err := newGuest(ctx, guestConfig{denyDir: d.denyDir, memoryBytes: 4 << 20, log: d.log})
	if err != nil {
		return classifyGuestError("health", err, 4<<20)
	}
	defer g.close()
	v, err := g.eval("health", "1")
	if err != nil {
		return classifyGuestError("health", err, 4<<20)
	}
	g.freeSafe(v)
	return nil
}

// Stop deactivates the generation.
func (d *Driver) Stop(ctx context.Context, appID string, generation int64) error {
	d.mu.Lock()
	if g := d.active[appID]; g == generation {
		delete(d.active, appID)
	}
	d.mu.Unlock()
	return nil
}

// Logs returns up to limit recent log lines for the app.
func (d *Driver) Logs(ctx context.Context, appID string, limit int) ([]string, error) {
	d.mu.RLock()
	r := d.logs[appID]
	d.mu.RUnlock()
	if r == nil {
		return nil, nil
	}
	return r.last(limit), nil
}

// Cleanup releases all driver state for the app.
func (d *Driver) Cleanup(ctx context.Context, appID string) error {
	d.mu.Lock()
	delete(d.active, appID)
	delete(d.logs, appID)
	for k := range d.prepared {
		if p := d.prepared[k]; p != nil && p.appID == appID {
			delete(d.prepared, k)
		}
	}
	d.mu.Unlock()
	return nil
}

func (d *Driver) isActive(appID string, generation int64) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.active[appID] == generation
}

// Invoke runs one request in a fresh guest within the driver limits
// (BE-02 budgets). Errors are *httpx.Problem.
func (d *Driver) Invoke(ctx context.Context, bctx backend.Context, req backend.Request) (resp *backend.Response, err error) {
	if err := ctx.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeCancelled, "%s", err)
	}
	if !d.isActive(bctx.AppID, bctx.Generation) {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "backend %s generation %d not active", bctx.AppID, bctx.Generation)
	}
	if len(req.Body) > d.limits.MaxRequestBytes {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "request body %d bytes exceeds limit %d", len(req.Body), d.limits.MaxRequestBytes)
	}
	if len(req.Body) > 0 && !json.Valid(req.Body) {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "request body is not valid JSON")
	}

	d.mu.RLock()
	p := d.prepared[prepKey(bctx.AppID, bctx.Generation)]
	d.mu.RUnlock()
	if p == nil {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "backend %s generation %d not prepared", bctx.AppID, bctx.Generation)
	}

	if err := d.acquire(ctx); err != nil {
		return nil, err
	}
	defer d.release()

	ring := d.ringFor(bctx.AppID)

	// Wall-time budget: the context deadline closes the guest module
	// (wazero WithCloseOnContextDone), terminating infinite loops.
	callCtx, cancel := context.WithTimeout(ctx, d.limits.WallTime)
	defer cancel()

	g, err := newGuest(callCtx, guestConfig{
		denyDir:     d.denyDir,
		memoryBytes: d.limits.MemoryBytes,
		log:         d.log,
	})
	if err != nil {
		return nil, classifyGuestError("invoke", err, d.limits.MemoryBytes)
	}
	defer g.close()
	defer func() {
		if r := recover(); r != nil {
			resp = nil
			err = g.panicErr("invoke", r)
		}
		if g.takeOOMSafe() {
			resp = nil
			err = classifyGuestError("invoke", qjs.ErrOutOfMemory, d.limits.MemoryBytes)
		}
	}()

	if err := g.lockdown(); err != nil {
		return nil, asProblem(err, classifyGuestError("invoke", err, d.limits.MemoryBytes))
	}
	if err := g.installHost(bctx, func(level, msg string) {
		ring.append(level + ": " + msg)
	}); err != nil {
		return nil, classifyGuestError("invoke", err, d.limits.MemoryBytes)
	}
	if err := g.loadBundle(p); err != nil {
		return nil, asProblem(err, httpx.Errorf(httpx.CodeInternal, "backend bundle failed to load: %s", sanitize(err)))
	}
	ok, err := g.handleOK()
	if err != nil {
		return nil, asProblem(err, classifyGuestError("invoke", err, d.limits.MemoryBytes))
	}
	if !ok {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "backend bundle does not export globalThis.__smushBackend.handle")
	}

	reqVal := g.buildRequest(req)
	ctxVal := g.buildGuestContext(bctx, req.RequestID)
	result, err := g.callHandle(reqVal, ctxVal)
	if err != nil {
		d.guestLog(ring, g)
		return nil, asProblem(err, classifyGuestError("invoke", err, d.limits.MemoryBytes))
	}
	defer g.freeSafe(result)

	resp, err = extractResponse(g, result, d.limits.MaxResponseBytes)
	if errors.Is(err, qjs.ErrOutOfMemory) {
		return nil, classifyGuestError("invoke", err, d.limits.MemoryBytes)
	}
	d.guestLog(ring, g)
	return resp, err
}

func (d *Driver) InvokeJob(ctx context.Context, bctx backend.Context, job backend.JobRequest) (resp json.RawMessage, err error) {
	if err := ctx.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeCancelled, "%s", err)
	}
	if !d.isActive(bctx.AppID, bctx.Generation) {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "backend %s generation %d not active", bctx.AppID, bctx.Generation)
	}
	if len(job.Payload) > d.limits.MaxRequestBytes || (len(job.Payload) > 0 && !json.Valid(job.Payload)) {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid job payload")
	}

	d.mu.RLock()
	p := d.prepared[prepKey(bctx.AppID, bctx.Generation)]
	d.mu.RUnlock()
	if p == nil {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "backend %s generation %d not prepared", bctx.AppID, bctx.Generation)
	}

	if err := d.acquire(ctx); err != nil {
		return nil, err
	}
	defer d.release()

	ring := d.ringFor(bctx.AppID)

	// Wall-time budget: the context deadline closes the guest module
	// (wazero WithCloseOnContextDone), terminating infinite loops.
	callCtx, cancel := context.WithTimeout(ctx, d.limits.WallTime)
	defer cancel()

	g, err := newGuest(callCtx, guestConfig{
		denyDir:     d.denyDir,
		memoryBytes: d.limits.MemoryBytes,
		log:         d.log,
	})
	if err != nil {
		return nil, classifyGuestError("invoke", err, d.limits.MemoryBytes)
	}
	defer g.close()
	defer func() {
		if r := recover(); r != nil {
			resp = nil
			err = g.panicErr("invoke", r)
		}
		if g.takeOOMSafe() {
			resp = nil
			err = classifyGuestError("invoke", qjs.ErrOutOfMemory, d.limits.MemoryBytes)
		}
	}()

	if err := g.lockdown(); err != nil {
		return nil, asProblem(err, classifyGuestError("invoke", err, d.limits.MemoryBytes))
	}
	if err := g.installHost(bctx, func(level, msg string) {
		ring.append(level + ": " + msg)
	}); err != nil {
		return nil, classifyGuestError("invoke", err, d.limits.MemoryBytes)
	}
	if err := g.loadBundle(p); err != nil {
		return nil, asProblem(err, httpx.Errorf(httpx.CodeInternal, "backend bundle failed to load: %s", sanitize(err)))
	}
	payload := job.Payload
	if len(payload) == 0 {
		payload = json.RawMessage("null")
	}
	reqVal := g.ctx.ParseJSON(string(payload))
	ctxVal := g.buildGuestContext(bctx, "")
	jobVal := g.ctx.NewObject()
	jobVal.SetPropertyStr("id", g.ctx.NewString(job.ID))
	jobVal.SetPropertyStr("type", g.ctx.NewString(job.Type))
	jobVal.SetPropertyStr("attempt", g.ctx.NewInt64(int64(job.Attempt)))
	ctxVal.SetPropertyStr("job", jobVal)
	result, err := g.callExpression(reqVal, ctxVal, `(async () => {
        const handler = globalThis.__smushBackend?.jobs?.[__SMUSH_CTX__.job.type];
        if (typeof handler !== "function") return JSON.stringify({missing:true});
        try { const value = await handler(__SMUSH_REQ__, __SMUSH_CTX__); return JSON.stringify({value: value === undefined ? null : value}); }
        catch (e) { return JSON.stringify({thrown: true, error: String(e), retryable: !(e && e.retryable === false)}); }
    })()`)
	if err != nil {
		return nil, asProblem(err, classifyGuestError("invoke", err, d.limits.MemoryBytes))
	}
	defer g.freeSafe(result)
	d.guestLog(ring, g)
	var envelope struct {
		Thrown    bool            `json:"thrown"`
		Missing   bool            `json:"missing"`
		Error     string          `json:"error"`
		Retryable bool            `json:"retryable"`
		Value     json.RawMessage `json:"value"`
	}
	if result == nil || !result.IsString() || json.Unmarshal([]byte(result.String()), &envelope) != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "job result is not JSON-serializable")
	}
	if envelope.Missing {
		return nil, &httpx.Problem{Code: httpx.CodeUnavailable, Message: "job handler unavailable"}
	}
	if envelope.Thrown {
		return nil, &httpx.Problem{Code: httpx.CodeInternal, Message: envelope.Error, Retryable: envelope.Retryable}
	}
	if len(envelope.Value) > d.limits.MaxResponseBytes {
		return nil, &httpx.Problem{Code: httpx.CodeQuota, Message: "job result exceeds response limit"}
	}
	return envelope.Value, nil
}

// guestLog appends captured guest stdout/stderr to the app log ring.
func (d *Driver) guestLog(ring *logRing, g *guest) {
	if g.out == nil {
		return
	}
	for _, line := range strings.Split(strings.TrimRight(g.out.String(), "\n"), "\n") {
		if line != "" {
			ring.append("guest: " + line)
		}
	}
}

// ringFor returns (creating if needed) the log ring for an app.
func (d *Driver) ringFor(appID string) *logRing {
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.logs[appID]
	if r == nil {
		r = &logRing{}
		d.logs[appID] = r
	}
	return r
}

// asProblem returns err if it is already a *httpx.Problem, else fallback.
// Guest faults classified deeper in the stack (e.g. TIMEOUT from the
// wall-time deadline) must not be re-wrapped as INTERNAL.
func asProblem(err error, fallback *httpx.Problem) *httpx.Problem {
	if errors.Is(err, qjs.ErrOutOfMemory) {
		return httpx.Errorf(httpx.CodeInternal, "sandbox out of memory")
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p
	}
	return fallback
}
