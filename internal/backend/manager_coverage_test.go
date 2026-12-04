// manager_coverage_test.go exercises the manager.go branches the wasm-backed
// tests do not reach: per-field limit clamping, invoke routing errors for
// unknown/undeployed apps, the concurrency semaphore, context cancellation and
// driver error mapping. Every driver here is a lifecycle fake; no real
// wasm/oci runtime is started.
package backend_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/obs"
	"github.com/dbirks/smush/internal/registry"
	"github.com/dbirks/smush/internal/releases"
	"github.com/dbirks/smush/internal/testutil"
)

// -----------------------------------------------------------------------------
// fakes
// -----------------------------------------------------------------------------

const (
	covApp        = "018f0000-0000-7000-8000-0000000000c0"
	covOtherApp   = "018f0000-0000-7000-8000-0000000000c1"
	covDevice     = "018f0000-0000-7000-8000-0000000000de"
	covOCIImage   = "registry.invalid/x@sha256:"
	covBundleName = "sha256:x"
)

// covDriver is a recording backend.Driver with injectable failures.
type covDriver struct {
	kindName string

	mu          sync.Mutex
	calls       map[string]int
	bundles     []string
	validateErr error
	prepareErr  error
	startErr    error
	healthErr   error
	stopErr     error
	logsErr     error
	cleanupErr  error
	logs        []string
	invokeFn    func(context.Context, backend.Context, backend.Request) (*backend.Response, error)
}

func newCovDriver(kind string) *covDriver {
	return &covDriver{kindName: kind, calls: map[string]int{}}
}

func (d *covDriver) bump(name string) {
	d.mu.Lock()
	d.calls[name]++
	d.mu.Unlock()
}

func (d *covDriver) count(name string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[name]
}

func (d *covDriver) snapshot() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]int, len(d.calls))
	for k, v := range d.calls {
		out[k] = v
	}
	return out
}

func (d *covDriver) setInvoke(fn func(context.Context, backend.Context, backend.Request) (*backend.Response, error)) {
	d.mu.Lock()
	d.invokeFn = fn
	d.mu.Unlock()
}

func (d *covDriver) setErrors(prepare, start, health, stop, cleanup error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.prepareErr, d.startErr, d.healthErr, d.stopErr, d.cleanupErr = prepare, start, health, stop, cleanup
}

func (d *covDriver) setLogsError(err error) {
	d.mu.Lock()
	d.logsErr = err
	d.mu.Unlock()
}

func (d *covDriver) setLogLines(lines ...string) {
	d.mu.Lock()
	d.logs = lines
	d.mu.Unlock()
}

func (d *covDriver) Kind() string { return d.kindName }

func (d *covDriver) Validate(context.Context, []byte) error { return d.validateErr }

func (d *covDriver) Prepare(_ context.Context, appID string, gen int64, bundle []byte) error {
	d.bump("prepare")
	d.mu.Lock()
	d.bundles = append(d.bundles, fmt.Sprintf("%s/%d/%s", appID, gen, bundle))
	d.mu.Unlock()
	return d.prepareErr
}

func (d *covDriver) Start(context.Context, string, int64) error {
	d.bump("start")
	return d.startErr
}

func (d *covDriver) Health(context.Context, string, int64) error {
	d.bump("health")
	return d.healthErr
}

func (d *covDriver) Invoke(ctx context.Context, bctx backend.Context, req backend.Request) (*backend.Response, error) {
	d.bump("invoke")
	d.mu.Lock()
	fn := d.invokeFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, bctx, req)
	}
	return &backend.Response{Status: 200, Headers: map[string]string{"x-kind": d.kindName}, Body: json.RawMessage(`{"ok":true}`)}, nil
}

func (d *covDriver) Stop(context.Context, string, int64) error {
	d.bump("stop")
	return d.stopErr
}

func (d *covDriver) Logs(_ context.Context, _ string, limit int) ([]string, error) {
	d.bump("logs")
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.logsErr != nil {
		return nil, d.logsErr
	}
	if limit >= 0 && limit < len(d.logs) {
		return d.logs[:limit], nil
	}
	return d.logs, nil
}

func (d *covDriver) Cleanup(context.Context, string) error {
	d.bump("cleanup")
	return d.cleanupErr
}

// covLoggingDriver returns a driver whose invoke logs one blank line plus two
// real lines through the per-invocation context.
func covLoggingDriver() *covDriver {
	d := newCovDriver("wasm-js")
	d.setInvoke(func(_ context.Context, bctx backend.Context, _ backend.Request) (*backend.Response, error) {
		bctx.Log("WARNING", "first line")
		bctx.Log("bogus", "second line")
		bctx.Log("info", "   ")
		return &backend.Response{Status: 200, Body: json.RawMessage(`{"ok":true}`)}, nil
	})
	return d
}

// covResolver answers app/generation lookups from maps.
type covResolver struct {
	apps map[string]*backend.AppInfo
	gens map[string]map[int64]*backend.GenerationMeta
}

func (r *covResolver) ResolveApp(_ context.Context, id string) (*backend.AppInfo, error) {
	if a, ok := r.apps[id]; ok {
		return a, nil
	}
	return nil, httpx.Errorf(httpx.CodeNotFound, "unknown app %q", id)
}

func (r *covResolver) GetGeneration(_ context.Context, appUUID string, gen int64) (*backend.GenerationMeta, error) {
	if m, ok := r.gens[appUUID][gen]; ok {
		return m, nil
	}
	return nil, httpx.Errorf(httpx.CodeNotFound, "app %s has no generation %d", appUUID, gen)
}

func (r *covResolver) LatestGeneration(_ context.Context, appUUID string) (*backend.GenerationMeta, error) {
	var best *backend.GenerationMeta
	for _, m := range r.gens[appUUID] {
		if best == nil || m.Generation > best.Generation {
			best = m
		}
	}
	if best == nil {
		return nil, httpx.Errorf(httpx.CodeNotFound, "app %s has no generation", appUUID)
	}
	return best, nil
}

func covMeta(appUUID string, gen int64, kind, object, image string) *backend.GenerationMeta {
	return &backend.GenerationMeta{AppUUID: appUUID, Generation: gen, BackendKind: kind, BackendObject: object, BackendImage: image}
}

// covResolverFor registers one app and its generations in a fresh resolver.
func covResolverFor(appUUID string, gens ...*backend.GenerationMeta) *covResolver {
	r := &covResolver{
		apps: map[string]*backend.AppInfo{appUUID: {UUID: appUUID, AppKey: "com.example.cov", Status: "active"}},
		gens: map[string]map[int64]*backend.GenerationMeta{appUUID: {}},
	}
	for _, g := range gens {
		r.gens[appUUID][g.Generation] = g
	}
	return r
}

// covResolverWith registers generations against covApp.
func covResolverWith(gens ...*backend.GenerationMeta) *covResolver {
	return covResolverFor(covApp, gens...)
}

// covObjects is an object reader that records the byte budget it was asked for.
type covObjects struct {
	mu    sync.Mutex
	data  map[string][]byte
	max   int64
	reads int
	err   error
}

func covTestObjects() *covObjects {
	return &covObjects{data: map[string][]byte{covBundleName: []byte("bundle")}}
}

func (o *covObjects) ReadAll(_ context.Context, hash string, max int64) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.max = max
	o.reads++
	if o.err != nil {
		return nil, o.err
	}
	b, ok := o.data[hash]
	if !ok {
		return nil, httpx.Errorf(httpx.CodeNotFound, "object %s not found", hash)
	}
	return b, nil
}

func (o *covObjects) stats() (int64, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.max, o.reads
}

func covLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func covReq(method, path string, body json.RawMessage) backend.Request {
	return backend.Request{Method: method, Path: path, Body: body}
}

// covOpts returns ready-to-extend manager options wired to the fakes above.
// A nil resolver or object store leaves that collaborator unset, which makes
// the manager fall back to its DB-backed defaults.
func covOpts(res *covResolver, objs *covObjects, drivers map[string]backend.Driver) backend.ManagerOptions {
	o := backend.ManagerOptions{Drivers: drivers, Log: covLogger()}
	if res != nil {
		o.Apps, o.Generations = res, res
	}
	if objs != nil {
		o.Objects = objs
	}
	return o
}

// covWantCode renders err through the HTTP boundary and fails unless a client
// would see the given problem code.
func covWantCode(t *testing.T, err error, want string) {
	t.Helper()
	code, status := covRender(t, err)
	if code != want {
		t.Fatalf("problem %s/%d (%v), want %s", code, status, err, want)
	}
}

// covRender renders err the way the HTTP boundary does and reports the problem
// code plus the status a client would see. Non-problem errors surface as
// INTERNAL/500, which is exactly the mapping the manager delegates to.
func covRender(t *testing.T, err error) (string, int) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, httptest.NewRequest(http.MethodPost, "/api/v1/apps/x/backend/hello", nil), err)
	var env struct {
		Error httpx.Problem `json:"error"`
	}
	if derr := json.NewDecoder(rec.Body).Decode(&env); derr != nil {
		t.Fatalf("decode error envelope: %v (%s)", derr, rec.Body)
	}
	return env.Error.Code, rec.Code
}

// covBlocker returns a driver whose Invoke blocks until the returned release
// func runs; entered is closed the first time the driver is entered.
func covBlocker(kind string) (drv *covDriver, entered <-chan struct{}, release func()) {
	d := newCovDriver(kind)
	in := make(chan struct{})
	out := make(chan struct{})
	var once sync.Once
	d.setInvoke(func(ctx context.Context, _ backend.Context, _ backend.Request) (*backend.Response, error) {
		once.Do(func() { close(in) })
		select {
		case <-out:
			return &backend.Response{Status: 200, Body: json.RawMessage(`{"ok":true}`)}, nil
		case <-ctx.Done():
			return nil, httpx.Errorf(httpx.CodeCancelled, "%s", ctx.Err())
		}
	})
	return d, in, func() { close(out) }
}

// covBlockerN returns a driver whose Invoke blocks until release runs; the n-th
// entry closes entered[n-1], so a test can observe the peak concurrency.
func covBlockerN(kind string, n int) (drv *covDriver, entered []chan struct{}, release func()) {
	d := newCovDriver(kind)
	entered = make([]chan struct{}, n)
	for i := range entered {
		entered[i] = make(chan struct{})
	}
	out := make(chan struct{})
	var mu sync.Mutex
	count := 0
	d.setInvoke(func(ctx context.Context, _ backend.Context, _ backend.Request) (*backend.Response, error) {
		mu.Lock()
		if count < n {
			close(entered[count])
			count++
		}
		mu.Unlock()
		select {
		case <-out:
			return &backend.Response{Status: 200, Body: json.RawMessage(`{"ok":true}`)}, nil
		case <-ctx.Done():
			return nil, httpx.Errorf(httpx.CodeCancelled, "%s", ctx.Err())
		}
	})
	return d, entered, func() { close(out) }
}

// -----------------------------------------------------------------------------
// limit clamping
// -----------------------------------------------------------------------------

func TestManagerClampsEveryLimitField(t *testing.T) {
	def := backend.DefaultLimits()
	cases := []struct {
		name string
		in   backend.Limits
		want backend.Limits
	}{
		{
			name: "unset fields fall back to defaults",
			in:   backend.Limits{},
			want: def,
		},
		{
			name: "negative fields fall back to defaults",
			in: backend.Limits{
				MemoryBytes: -1, CPUTime: -time.Second, WallTime: -time.Second,
				MaxRequestBytes: -4, MaxResponseBytes: -8, MaxConcurrent: -2,
			},
			want: def,
		},
		{
			name: "fields above the hard maximum clamp to the maximum",
			in: backend.Limits{
				MemoryBytes:      2 * def.MemoryBytes,
				CPUTime:          3 * def.CPUTime,
				WallTime:         3 * def.WallTime,
				MaxRequestBytes:  def.MaxRequestBytes + 1,
				MaxResponseBytes: 4 * def.MaxResponseBytes,
				MaxConcurrent:    def.MaxConcurrent + 1,
			},
			want: def,
		},
		{
			name: "in-range fields are preserved field by field",
			in: backend.Limits{
				MemoryBytes:      1 << 20,
				CPUTime:          250 * time.Millisecond,
				WallTime:         750 * time.Millisecond,
				MaxRequestBytes:  4096,
				MaxResponseBytes: 8192,
				MaxConcurrent:    1,
			},
			want: backend.Limits{
				MemoryBytes:      1 << 20,
				CPUTime:          250 * time.Millisecond,
				WallTime:         750 * time.Millisecond,
				MaxRequestBytes:  4096,
				MaxResponseBytes: 8192,
				MaxConcurrent:    1,
			},
		},
		{
			name: "fields exactly at the maximum survive untouched",
			in:   def,
			want: def,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := backend.NewManager(backend.ManagerOptions{Limits: tc.in, Log: covLogger()}).Limits()
			if got != tc.want {
				t.Fatalf("Limits() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestManagerBundleReadBudget(t *testing.T) {
	const defaultBundle = 10 << 20
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		set  int64
		want int64
	}{
		{name: "unset falls back to the default", set: 0, want: defaultBundle},
		{name: "negative falls back to the default", set: -5, want: defaultBundle},
		{name: "explicit value is honoured", set: 4096, want: 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := covOpts(covResolverWith(covMeta(covApp, 1, "wasm-js", covBundleName, "")), covTestObjects(),
				map[string]backend.Driver{"wasm-js": newCovDriver("wasm-js")})
			opts.MaxBundleBytes = tc.set
			mgr := backend.NewManager(opts)
			if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
				t.Fatal(err)
			}
			if max, reads := opts.Objects.(*covObjects).stats(); max != tc.want || reads != 1 {
				t.Fatalf("object store saw max=%d reads=%d, want %d/1", max, reads, tc.want)
			}
		})
	}
}

// -----------------------------------------------------------------------------
// invoke routing for unknown / undeployed apps
// -----------------------------------------------------------------------------

func TestManagerInvokeRoutingErrors(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		app      string
		gen      int64
		meta     *backend.GenerationMeta // nil => resolver miss
		wantCode string
		wantStat int
		wantMsg  string // substring of the manager's own problem message
	}{
		{
			name: "unknown app id", app: "app-does-not-exist", gen: 1,
			wantCode: httpx.CodeNotFound, wantStat: http.StatusNotFound,
		},
		{
			name: "known app with no such generation", app: covApp, gen: 77,
			wantCode: httpx.CodeNotFound, wantStat: http.StatusNotFound,
		},
		{
			name: "undeployed app (kind none)", app: covApp, gen: 1,
			meta:     covMeta(covApp, 1, "none", "", ""),
			wantCode: httpx.CodeNotFound, wantStat: http.StatusNotFound, wantMsg: "has no backend",
		},
		{
			name: "blank backend kind is not a backend", app: covApp, gen: 1,
			meta:     covMeta(covApp, 1, "   ", "", ""),
			wantCode: httpx.CodeNotFound, wantStat: http.StatusNotFound,
		},
		{
			name: "external backend is refused by the managed runtime", app: covApp, gen: 1,
			meta:     covMeta(covApp, 1, "external", "", ""),
			wantCode: httpx.CodeInvalidArgument, wantStat: http.StatusBadRequest, wantMsg: "accessed via connections",
		},
		{
			name: "unsupported backend kind", app: covApp, gen: 1,
			meta:     covMeta(covApp, 1, "python-sidecar", "", ""),
			wantCode: httpx.CodeInvalidArgument, wantStat: http.StatusBadRequest, wantMsg: "unsupported backend kind",
		},
		{
			name: "wasm-js driver not installed", app: covApp, gen: 1,
			meta:     covMeta(covApp, 1, "wasm-js", covBundleName, ""),
			wantCode: httpx.CodeUnavailable, wantStat: http.StatusServiceUnavailable, wantMsg: "is not available",
		},
		{
			name: "oci driver not installed", app: covApp, gen: 1,
			meta:     covMeta(covApp, 1, "oci", "", covOCIImage+strings.Repeat("a", 64)),
			wantCode: httpx.CodeUnavailable, wantStat: http.StatusServiceUnavailable,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := covResolverWith()
			if tc.meta != nil {
				res = covResolverWith(tc.meta)
			}
			mgr := backend.NewManager(covOpts(res, &covObjects{}, nil))
			_, err := mgr.Invoke(ctx, tc.app, tc.gen, "dev-1", covReq(http.MethodGet, "/hello", nil))
			code, status := covRender(t, err)
			if code != tc.wantCode || status != tc.wantStat {
				t.Fatalf("invoke: code=%s status=%d (%v), want %s/%d", code, status, err, tc.wantCode, tc.wantStat)
			}
			if tc.wantMsg != "" && !strings.Contains(err.Error(), tc.wantMsg) {
				t.Fatalf("invoke message = %q, want it to mention %q", err, tc.wantMsg)
			}
		})
	}

	t.Run("EnsureStarted without metadata is an invalid argument", func(t *testing.T) {
		mgr := backend.NewManager(backend.ManagerOptions{Log: covLogger()})
		_, err := mgr.EnsureStarted(ctx, nil)
		if code, status := covRender(t, err); code != httpx.CodeInvalidArgument || status != http.StatusBadRequest {
			t.Fatalf("EnsureStarted(nil): %s/%d (%v)", code, status, err)
		}
	})

	t.Run("job for an unknown app is refused before the driver runs", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		mgr := backend.NewManager(covOpts(covResolverWith(covMeta(covApp, 1, "wasm-js", covBundleName, "")),
			&covObjects{}, map[string]backend.Driver{"wasm-js": drv}))
		_, err := mgr.RunJob(ctx, backend.JobInvocation{AppID: "app-nope", Generation: 1})
		if code, status := covRender(t, err); code != httpx.CodeNotFound || status != http.StatusNotFound {
			t.Fatalf("RunJob unknown app: %s/%d (%v)", code, status, err)
		}
		if drv.count("prepare") != 0 {
			t.Fatalf("driver must not be prepared for an unknown app, calls=%d", drv.count("prepare"))
		}
	})

	t.Run("oci generation missing an image is refused", func(t *testing.T) {
		drv := newCovDriver("oci")
		mgr := backend.NewManager(covOpts(covResolverWith(covMeta(covApp, 1, "oci", "", "  ")),
			&covObjects{}, map[string]backend.Driver{"oci": drv}))
		_, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, status := covRender(t, err); code != httpx.CodeInvalidArgument || status != http.StatusBadRequest {
			t.Fatalf("oci without image: %s/%d (%v)", code, status, err)
		}
		if drv.count("prepare") != 0 {
			t.Fatal("oci driver prepared an image-less generation")
		}
	})

	t.Run("wasm generation without an object reference is refused", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		mgr := backend.NewManager(covOpts(covResolverWith(covMeta(covApp, 1, "wasm-js", "", "")),
			&covObjects{}, map[string]backend.Driver{"wasm-js": drv}))
		_, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, _ := covRender(t, err); code != httpx.CodeUnavailable {
			t.Fatalf("wasm without object: %s, want UNAVAILABLE", code)
		}
	})

	t.Run("oci image is handed to the driver as the bundle", func(t *testing.T) {
		drv := newCovDriver("oci")
		image := covOCIImage + strings.Repeat("c", 64)
		mgr := backend.NewManager(covOpts(covResolverWith(covMeta(covApp, 1, "oci", "", image)),
			&covObjects{}, map[string]backend.Driver{"oci": drv}))
		if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		drv.mu.Lock()
		bundles := append([]string(nil), drv.bundles...)
		drv.mu.Unlock()
		if len(bundles) != 1 || !strings.Contains(bundles[0], image) {
			t.Fatalf("prepared bundles = %v, want the image reference", bundles)
		}
	})
}

func TestManagerMissingCollaboratorsAreUnavailable(t *testing.T) {
	ctx := context.Background()
	mgr := backend.NewManager(backend.ManagerOptions{Log: covLogger()})

	checkUnavailable := func(what string, err error) {
		t.Helper()
		if code, _ := covRender(t, err); code != httpx.CodeUnavailable {
			t.Fatalf("%s: code %s, want UNAVAILABLE", what, code)
		}
	}
	_, rerr := mgr.ResolveApp(ctx, covApp)
	checkUnavailable("ResolveApp without registry", rerr)
	_, rerr = mgr.GetGeneration(ctx, covApp, 1)
	checkUnavailable("GetGeneration without store", rerr)
	_, rerr = mgr.LatestGeneration(ctx, covApp)
	checkUnavailable("LatestGeneration without store", rerr)
	_, rerr = mgr.RunJob(ctx, backend.JobInvocation{AppID: covApp, Generation: 1})
	checkUnavailable("RunJob without registry", rerr)
	checkUnavailable("Health for a backend that never started", mgr.Health(ctx, covApp, 1))
	// Stop and Cleanup of an app that was never started are no-ops, not errors.
	if err := mgr.Stop(ctx, covApp, 1); err != nil {
		t.Fatalf("Stop of inactive generation: %v", err)
	}
	if err := mgr.Cleanup(ctx, covApp); err != nil {
		t.Fatalf("Cleanup of unknown app: %v", err)
	}
	if logs, err := mgr.Logs(ctx, covApp, 10); err != nil || logs != nil {
		t.Fatalf("Logs of unknown app = %v/%v", logs, err)
	}
}

func TestManagerLatestGenerationRoutesInvoke(t *testing.T) {
	ctx := context.Background()
	res := covResolverWith(
		covMeta(covApp, 2, "wasm-js", "sha256:two", ""),
		covMeta(covApp, 9, "wasm-js", "sha256:nine", ""),
	)
	objs := &covObjects{data: map[string][]byte{"sha256:nine": []byte("bundle9")}}
	drv := newCovDriver("wasm-js")
	mgr := backend.NewManager(covOpts(res, objs, map[string]backend.Driver{"wasm-js": drv}))

	meta, err := mgr.LatestGeneration(ctx, covApp)
	if err != nil || meta.Generation != 9 {
		t.Fatalf("LatestGeneration = %+v (%v)", meta, err)
	}
	if _, err := mgr.Invoke(ctx, covApp, meta.Generation, "", covReq(http.MethodGet, "/", nil)); err != nil {
		t.Fatal(err)
	}
	if got := drv.count("prepare"); got != 1 {
		t.Fatalf("prepare calls = %d, want 1", got)
	}
	_, err = mgr.LatestGeneration(ctx, covOtherApp)
	if code, _ := covRender(t, err); code != httpx.CodeNotFound {
		t.Fatalf("LatestGeneration unknown app: %s", code)
	}
}

// -----------------------------------------------------------------------------
// concurrency slots
// -----------------------------------------------------------------------------

func TestManagerConcurrencySlotsRefuseTheOverflowInvoke(t *testing.T) {
	ctx := context.Background()
	opts := covOpts(covResolverWith(covMeta(covApp, 1, "wasm-js", covBundleName, "")), covTestObjects(), nil)
	drv, entered, release := covBlocker("wasm-js")
	opts.Drivers = map[string]backend.Driver{"wasm-js": drv}
	opts.Limits = backend.Limits{MaxConcurrent: 1}
	mgr := backend.NewManager(opts)

	// One in-flight invocation occupies the only slot.
	done := make(chan error, 1)
	go func() {
		_, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/slow", nil))
		done <- err
	}()
	<-entered

	// The N+1th invocation waits for a slot and is then refused with QUOTA.
	started := time.Now()
	_, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/overflow", nil))
	waited := time.Since(started)
	code, status := covRender(t, err)
	if code != httpx.CodeQuota || status != http.StatusTooManyRequests {
		t.Fatalf("overflow invoke: %s/%d (%v), want QUOTA/429", code, status, err)
	}
	if !strings.Contains(err.Error(), "capacity") {
		t.Fatalf("overflow message lost the capacity detail: %v", err)
	}
	if waited < 100*time.Millisecond || waited > 5*time.Second {
		t.Fatalf("overflow invoke waited %v, expected it to poll for a slot before refusing", waited)
	}
	if drv.count("invoke") != 1 {
		t.Fatalf("refused invocation reached the driver: invokes=%d", drv.count("invoke"))
	}

	// Freeing the slot makes later invocations work again.
	release()
	if err := <-done; err != nil {
		t.Fatalf("blocked invoke: %v", err)
	}
	if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/after", nil)); err != nil {
		t.Fatalf("invoke after the slot was released: %v", err)
	}
	if drv.count("invoke") != 2 {
		t.Fatalf("invokes = %d, want 2", drv.count("invoke"))
	}
}

func TestManagerMaxConcurrentClampSizesTheSlotPool(t *testing.T) {
	ctx := context.Background()
	wantSlots := backend.DefaultLimits().MaxConcurrent // 4: the hard maximum
	drv, entered, release := covBlockerN("wasm-js", wantSlots+1)
	opts := covOpts(covResolverWith(covMeta(covApp, 1, "wasm-js", covBundleName, "")), covTestObjects(),
		map[string]backend.Driver{"wasm-js": drv})
	opts.Limits = backend.Limits{MaxConcurrent: wantSlots * 16} // clamped down to wantSlots
	mgr := backend.NewManager(opts)
	if got := mgr.Limits().MaxConcurrent; got != wantSlots {
		t.Fatalf("reported MaxConcurrent = %d, want %d", got, wantSlots)
	}

	errs := make(chan error, wantSlots+1)
	for i := 0; i < wantSlots+1; i++ {
		go func() {
			_, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/burst", nil))
			errs <- err
		}()
	}
	// Exactly MaxConcurrent invocations may be inside the driver at once.
	for i := 0; i < wantSlots; i++ {
		select {
		case <-entered[i]:
		case <-time.After(5 * time.Second):
			t.Fatalf("only %d of %d allowed invocations entered the driver", i, wantSlots)
		}
	}
	if drv.count("invoke") != wantSlots {
		t.Fatalf("invokes in flight = %d, want %d", drv.count("invoke"), wantSlots)
	}

	// The overflow caller is the first to come back, refused; then everyone drains.
	var first error
	select {
	case first = <-errs:
	case <-time.After(5 * time.Second):
		t.Fatal("no invocation returned; the overflow caller was never refused")
	}
	if code, _ := covRender(t, first); code != httpx.CodeQuota {
		t.Fatalf("overflow invoke: %s", code)
	}
	release()
	rest := make([]error, 0, wantSlots)
	for i := 0; i < wantSlots; i++ {
		select {
		case e := <-errs:
			rest = append(rest, e)
		case <-time.After(5 * time.Second):
			t.Fatal("blocked invocations did not drain after release")
		}
	}
	for _, err := range rest {
		if err != nil {
			t.Fatalf("accepted invoke failed: %v", err)
		}
	}
}

func TestManagerContextCancellationReleasesSlot(t *testing.T) {
	ctx := context.Background()
	res := covResolverWith(covMeta(covApp, 1, "wasm-js", covBundleName, ""))

	// (a) cancellation while queued for a slot must not consume one.
	drv, entered, release := covBlocker("wasm-js")
	opts := covOpts(res, covTestObjects(), map[string]backend.Driver{"wasm-js": drv})
	opts.Limits = backend.Limits{MaxConcurrent: 1}
	mgr := backend.NewManager(opts)

	held := make(chan error, 1)
	go func() {
		_, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/hold", nil))
		held <- err
	}()
	<-entered

	// The waiter gives up 60ms into the 250ms slot wait.
	waitCtx, cancel := context.WithTimeout(ctx, 60*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := mgr.Invoke(waitCtx, covApp, 1, "", covReq(http.MethodGet, "/queued", nil))
	waited := time.Since(started)
	code, status := covRender(t, err)
	if code != httpx.CodeCancelled || status != 499 {
		t.Fatalf("cancelled queue: %s/%d (%v), want CANCELLED/499", code, status, err)
	}
	// No upper bound on wall time (hosted runners under -race are ~3x slower): the CANCELLED
	// code already proves the wait was cut short, since a full 250ms wait ends as QUOTA.
	if waited < 30*time.Millisecond {
		t.Fatalf("cancelled queue returned after %v, before its own 60ms deadline", waited)
	}
	release()
	if err := <-held; err != nil {
		t.Fatalf("holding invoke: %v", err)
	}
	// The cancelled waiter consumed no slot: a follow-up invoke runs at once.
	if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/after", nil)); err != nil {
		t.Fatalf("invoke after queued cancellation: %v", err)
	}

	// (b) cancellation while inside the driver must release the held slot.
	drv2, entered2, release2 := covBlocker("wasm-js")
	opts2 := covOpts(res, covTestObjects(), map[string]backend.Driver{"wasm-js": drv2})
	opts2.Limits = backend.Limits{MaxConcurrent: 1}
	mgr2 := backend.NewManager(opts2)

	inner, cancelInner := context.WithCancel(ctx)
	blocked := make(chan error, 1)
	go func() {
		_, err := mgr2.Invoke(inner, covApp, 1, "", covReq(http.MethodGet, "/in-flight", nil))
		blocked <- err
	}()
	<-entered2
	cancelInner()
	if code, status := covRender(t, <-blocked); code != httpx.CodeCancelled || status != 499 {
		t.Fatalf("cancelled in-flight invoke: %s/%d", code, status)
	}
	release2()
	if _, err := mgr2.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/again", nil)); err != nil {
		t.Fatalf("invoke after in-flight cancellation leaked the slot: %v", err)
	}
}

// -----------------------------------------------------------------------------
// driver errors and response normalisation
// -----------------------------------------------------------------------------

func TestManagerDriverErrorsMapToProblemCodes(t *testing.T) {
	ctx := context.Background()
	objs := &covObjects{data: map[string][]byte{
		covBundleName: []byte("bundle"),
		"sha256:y":    []byte("bundle2"),
	}}
	newMgr := func(drv backend.Driver) *backend.Manager {
		res := covResolverWith(
			covMeta(covApp, 1, "wasm-js", covBundleName, ""),
			covMeta(covApp, 2, "wasm-js", "sha256:y", ""),
		)
		return backend.NewManager(covOpts(res, objs, map[string]backend.Driver{"wasm-js": drv}))
	}

	t.Run("prepare problem code survives", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		drv.setErrors(httpx.Errorf(httpx.CodeTimeout, "compile deadline"), nil, nil, nil, nil)
		_, err := newMgr(drv).Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, status := covRender(t, err); code != httpx.CodeTimeout || status != http.StatusGatewayTimeout {
			t.Fatalf("prepare: %s/%d (%v)", code, status, err)
		}
		if drv.count("start") != 0 {
			t.Fatal("start ran after a failed prepare")
		}
		if drv.count("invoke") != 0 {
			t.Fatal("invoke ran after a failed prepare")
		}
	})

	t.Run("plain prepare error becomes INTERNAL at the boundary", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		drv.setErrors(errors.New("wasm: engine exploded"), nil, nil, nil, nil)
		_, err := newMgr(drv).Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, status := covRender(t, err); code != httpx.CodeInternal || status != http.StatusInternalServerError {
			t.Fatalf("plain prepare error: %s/%d", code, status)
		}
	})

	t.Run("start failure leaves the app inactive", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		drv.setErrors(nil, httpx.Errorf(httpx.CodeUnavailable, "start refused"), nil, nil, nil)
		mgr := newMgr(drv)
		if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err == nil {
			t.Fatal("start failure was swallowed")
		}
		if code, _ := covRender(t, mgr.Health(ctx, covApp, 1)); code != httpx.CodeUnavailable {
			t.Fatalf("health after a failed start: %s, want UNAVAILABLE", code)
		}
		if err := mgr.Stop(ctx, covApp, 1); err != nil {
			t.Fatalf("Stop after a failed start must be a no-op: %v", err)
		}
	})

	t.Run("object store failure propagates", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		mgr := backend.NewManager(covOpts(covResolverWith(covMeta(covApp, 1, "wasm-js", "sha256:missing", "")),
			objs, map[string]backend.Driver{"wasm-js": drv}))
		_, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, _ := covRender(t, err); code != httpx.CodeNotFound {
			t.Fatalf("missing bundle object: %s (%v)", code, err)
		}
		if drv.count("prepare") != 0 {
			t.Fatal("prepare ran with an unreadable bundle")
		}
	})

	t.Run("invoke problem code survives", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		drv.setInvoke(func(context.Context, backend.Context, backend.Request) (*backend.Response, error) {
			return nil, httpx.Errorf(httpx.CodeQuota, "guest heap exhausted")
		})
		_, err := newMgr(drv).Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, _ := covRender(t, err); code != httpx.CodeQuota {
			t.Fatalf("invoke error mapping: %s (%v)", code, err)
		}
	})

	t.Run("nil response is an internal error", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		drv.setInvoke(func(context.Context, backend.Context, backend.Request) (*backend.Response, error) {
			return nil, nil
		})
		_, err := newMgr(drv).Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, _ := covRender(t, err); code != httpx.CodeInternal {
			t.Fatalf("nil response: %s, want INTERNAL (%v)", code, err)
		}
	})

	t.Run("missing headers and body are defaulted", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		drv.setInvoke(func(context.Context, backend.Context, backend.Request) (*backend.Response, error) {
			return &backend.Response{Status: 204}, nil
		})
		resp, err := newMgr(drv).Invoke(ctx, covApp, 1, "", covReq(http.MethodDelete, "/", nil))
		if err != nil {
			t.Fatal(err)
		}
		if resp.Headers == nil || len(resp.Headers) != 0 {
			t.Fatalf("headers = %v, want an empty non-nil map", resp.Headers)
		}
		if string(resp.Body) != "null" {
			t.Fatalf("body = %s, want null", resp.Body)
		}
	})

	t.Run("stop failure during a generation switch is tolerated", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		mgr := newMgr(drv)
		if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		drv.setErrors(nil, nil, nil, errors.New("stop failed"), nil)
		if _, err := mgr.Invoke(ctx, covApp, 2, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatalf("switch after a failed stop must still deploy gen 2: %v", err)
		}
		if drv.count("stop") != 1 || drv.count("prepare") != 2 {
			t.Fatalf("calls=%v", drv.snapshot())
		}
		if err := mgr.Health(ctx, covApp, 2); err != nil {
			t.Fatalf("gen 2 health after switch: %v", err)
		}
	})

	t.Run("health failure is returned by Health", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		mgr := newMgr(drv)
		if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		drv.setErrors(nil, nil, httpx.Errorf(httpx.CodeUnavailable, "guest wedged"), nil, nil)
		if code, _ := covRender(t, mgr.Health(ctx, covApp, 1)); code != httpx.CodeUnavailable {
			t.Fatalf("health: %s", code)
		}
		if drv.count("health") != 1 {
			t.Fatalf("health calls = %d, want 1", drv.count("health"))
		}
	})

	t.Run("stop and cleanup failures surface from the manager", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		mgr := newMgr(drv)
		if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		drv.setErrors(nil, nil, nil, errors.New("stop failed"), errors.New("cleanup failed"))
		if err := mgr.Stop(ctx, covApp, 1); err == nil {
			t.Fatal("Stop swallowed the driver error")
		}
		// Stop cleared the active generation; Cleanup still purges driver state.
		if err := mgr.Cleanup(ctx, covApp); err == nil {
			t.Fatal("Cleanup swallowed the driver error")
		}
		if drv.count("cleanup") != 1 {
			t.Fatalf("cleanup calls = %d, want 1", drv.count("cleanup"))
		}
		if logs, err := mgr.Logs(ctx, covApp, 5); err != nil || logs != nil {
			t.Fatalf("Logs after cleanup = %v (%v)", logs, err)
		}
	})

	t.Run("cleanup reports a failure from every used driver", func(t *testing.T) {
		res := covResolverWith(
			covMeta(covApp, 1, "wasm-js", covBundleName, ""),
			covMeta(covApp, 2, "oci", "", covOCIImage+strings.Repeat("b", 64)),
		)
		wasmDrv, ociDrv := newCovDriver("wasm-js"), newCovDriver("oci")
		mgr := backend.NewManager(covOpts(res, objs, map[string]backend.Driver{"wasm-js": wasmDrv, "oci": ociDrv}))
		if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := mgr.Invoke(ctx, covApp, 2, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		wasmDrv.setErrors(nil, nil, nil, nil, httpx.Errorf(httpx.CodeInternal, "wasm cleanup failed"))
		ociDrv.setErrors(nil, nil, nil, nil, httpx.Errorf(httpx.CodeUnavailable, "oci cleanup failed"))
		err := mgr.Cleanup(ctx, covApp)
		if code, status := covRender(t, err); code != httpx.CodeInternal && code != httpx.CodeUnavailable {
			t.Fatalf("cleanup error = %v", err)
		} else if code == httpx.CodeUnavailable && status != http.StatusServiceUnavailable {
			t.Fatalf("cleanup status = %d", status)
		}
		if wasmDrv.count("cleanup") != 1 || ociDrv.count("cleanup") != 1 {
			t.Fatalf("cleanup calls wasm=%d oci=%d, want 1/1", wasmDrv.count("cleanup"), ociDrv.count("cleanup"))
		}
	})

	t.Run("logs error from the driver propagates", func(t *testing.T) {
		drv := newCovDriver("wasm-js")
		mgr := newMgr(drv)
		if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		drv.setLogsError(httpx.Errorf(httpx.CodeUnavailable, "log ring gone"))
		_, err := mgr.Logs(ctx, covApp, 5)
		if code, _ := covRender(t, err); code != httpx.CodeUnavailable {
			t.Fatalf("Logs error: %s (%v)", code, err)
		}
	})
}

// -----------------------------------------------------------------------------
// request validation
// -----------------------------------------------------------------------------

func TestManagerInvokeRequestValidation(t *testing.T) {
	ctx := context.Background()
	drv := newCovDriver("wasm-js")
	opts := covOpts(covResolverWith(covMeta(covApp, 1, "wasm-js", covBundleName, "")), covTestObjects(),
		map[string]backend.Driver{"wasm-js": drv})
	opts.Limits = backend.Limits{MaxRequestBytes: 64}
	mgr := backend.NewManager(opts)

	cases := []struct {
		name     string
		req      backend.Request
		wantCode string
	}{
		{name: "HEAD is not an allowed backend method", req: covReq(http.MethodHead, "/", nil), wantCode: httpx.CodeInvalidArgument},
		{name: "lowercase method is rejected", req: covReq("get", "/", nil), wantCode: httpx.CodeInvalidArgument},
		{name: "empty method is rejected", req: covReq("", "/", nil), wantCode: httpx.CodeInvalidArgument},
		{name: "path must be absolute", req: covReq(http.MethodGet, "hello", nil), wantCode: httpx.CodeInvalidArgument},
		{name: "dot-dot segments are rejected", req: covReq(http.MethodGet, "/a/../b", nil), wantCode: httpx.CodeInvalidArgument},
		{name: "NUL bytes are rejected", req: covReq(http.MethodGet, "/a\x00b", nil), wantCode: httpx.CodeInvalidArgument},
		{name: "backslashes are rejected", req: covReq(http.MethodGet, `/a\b`, nil), wantCode: httpx.CodeInvalidArgument},
		{name: "CR/LF are rejected", req: covReq(http.MethodGet, "/a\nb", nil), wantCode: httpx.CodeInvalidArgument},
		{name: "path length is bounded", req: covReq(http.MethodGet, "/"+strings.Repeat("x", 300), nil), wantCode: httpx.CodeInvalidArgument},
		{name: "malformed JSON body is rejected", req: covReq(http.MethodPost, "/x", json.RawMessage(`{oops`)), wantCode: httpx.CodeInvalidArgument},
		{name: "oversized body is refused", req: covReq(http.MethodPost, "/x", json.RawMessage(`"`+strings.Repeat("y", 200)+`"`)), wantCode: httpx.CodeQuota},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := mgr.Invoke(ctx, covApp, 1, "", tc.req)
			code, status := covRender(t, err)
			wantStatus := http.StatusBadRequest
			if tc.wantCode == httpx.CodeQuota {
				wantStatus = http.StatusTooManyRequests
			}
			if code != tc.wantCode || status != wantStatus {
				t.Fatalf("%s: %s/%d (%v), want %s/%d", tc.name, code, status, err, tc.wantCode, wantStatus)
			}
		})
	}
	if drv.count("invoke") != 0 {
		t.Fatalf("rejected requests reached the driver (%d invokes)", drv.count("invoke"))
	}
	// A 256-character path is legal, a longer one is not.
	if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/"+strings.Repeat("z", 255), nil)); err != nil {
		t.Fatalf("256-char path rejected: %v", err)
	}
	// Query strings do not count towards the path bound.
	if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/x?"+strings.Repeat("q", 300), nil)); err != nil {
		t.Fatalf("long query rejected: %v", err)
	}
	// A body exactly at the limit is accepted.
	if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodPost, "/x", json.RawMessage(`"`+strings.Repeat("y", 62)+`"`))); err != nil {
		t.Fatalf("64-byte body at the limit rejected: %v", err)
	}
}

// -----------------------------------------------------------------------------
// lifecycle bookkeeping: app_backends rows, app logs, app data
// -----------------------------------------------------------------------------

func TestManagerRecordsBackendLifecycleRows(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	clk := testutil.NewClock()

	reg := registry.New(db, clk.Now)
	app, err := reg.Create(ctx, "com.example.coverage", "Coverage", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO devices (id,label,platform,jwk_thumbprint,public_jwk,runtime_version,features,status,created_at)
		VALUES (?, 'cov', 'watchos', 'tp-cov', '{}', '1.0.0', '{}', 'active', ?)`, covDevice, clk.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	res := covResolverFor(app.ID,
		covMeta(app.ID, 1, "wasm-js", covBundleName, ""),
		covMeta(app.ID, 2, "wasm-js", covBundleName, ""),
	)
	drv := covLoggingDriver()
	objs := covTestObjects()
	opts := covOpts(res, objs, map[string]backend.Driver{"wasm-js": drv})
	opts.DB = db
	opts.Obs = &obs.Service{DB: db, Now: clk.Now}
	opts.Now = clk.Now
	mgr := backend.NewManager(opts)

	// The first invoke records an active row with unknown health.
	if _, err := mgr.Invoke(ctx, app.ID, 1, covDevice, covReq(http.MethodGet, "/", nil)); err != nil {
		t.Fatal(err)
	}
	var (
		driver    string
		health    string
		active    int
		updatedAt string
	)
	q := `SELECT driver, health, active, updated_at FROM app_backends WHERE app_id = ? AND generation = 1`
	if err := db.QueryRow(q, app.ID).Scan(&driver, &health, &active, &updatedAt); err != nil {
		t.Fatalf("row after start: %v", err)
	}
	if driver != "wasm-js" || health != "unknown" || active != 1 {
		t.Fatalf("row after start = %s/%s/%d", driver, health, active)
	}
	if want := clk.Now().UTC().Format(time.RFC3339Nano); updatedAt != want {
		t.Fatalf("updated_at = %s, want the injected clock time %s", updatedAt, want)
	}

	// Logs went to app_logs with normalised levels; the blank line was dropped.
	var logCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM app_logs WHERE app_id = ? AND source = 'backend'`, app.ID).Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 2 {
		t.Fatalf("app_logs rows = %d, want 2 (blank line must be dropped)", logCount)
	}
	var level, devicePtr string
	q = `SELECT level, COALESCE(device_id,'') FROM app_logs WHERE app_id = ? AND message = 'first line'`
	if err := db.QueryRow(q, app.ID).Scan(&level, &devicePtr); err != nil {
		t.Fatal(err)
	}
	if level != "warn" || devicePtr != covDevice {
		t.Fatalf("log row = %s/%s, want warn/%s", level, devicePtr, covDevice)
	}
	if err := db.QueryRow(`SELECT level FROM app_logs WHERE app_id = ? AND message = 'second line'`, app.ID).Scan(&level); err != nil {
		t.Fatal(err)
	}
	if level != "info" {
		t.Fatalf("unknown level normalised to %q, want info", level)
	}

	// A health check records the row in both directions.
	if err := mgr.Health(ctx, app.ID, 1); err != nil {
		t.Fatalf("health: %v", err)
	}
	if err := db.QueryRow(`SELECT health FROM app_backends WHERE app_id = ? AND generation = 1`, app.ID).Scan(&health); err != nil || health != "healthy" {
		t.Fatalf("health after check = %q (%v)", health, err)
	}
	drv.setErrors(nil, nil, errors.New("wedged"), nil, nil)
	if err := mgr.Health(ctx, app.ID, 1); err == nil {
		t.Fatal("Health swallowed the driver error")
	}
	if err := db.QueryRow(`SELECT health FROM app_backends WHERE app_id = ? AND generation = 1`, app.ID).Scan(&health); err != nil || health != "unhealthy" {
		t.Fatalf("health after failure = %q (%v)", health, err)
	}
	drv.setErrors(nil, nil, nil, nil, nil)

	// A fresh manager instance (a process restart) has no in-memory state, so
	// only the start bookkeeping can deactivate the row its sibling left active.
	restartOpts := covOpts(res, objs, map[string]backend.Driver{"wasm-js": newCovDriver("wasm-js")})
	restartOpts.DB, restartOpts.Now = db, clk.Now
	if _, err := backend.NewManager(restartOpts).Invoke(ctx, app.ID, 2, "", covReq(http.MethodGet, "/", nil)); err != nil {
		t.Fatalf("invoke on a second manager: %v", err)
	}
	var sweepActive int
	if err := db.QueryRow(`SELECT active FROM app_backends WHERE app_id = ? AND generation = 1`, app.ID).Scan(&sweepActive); err != nil {
		t.Fatal(err)
	}
	if sweepActive != 0 {
		t.Fatal("generation 1 is still active after another instance deployed generation 2; the start sweep must deactivate it")
	}

	// Switching generations deactivates the old row instead of deleting it.
	if _, err := mgr.Invoke(ctx, app.ID, 2, "", covReq(http.MethodGet, "/", nil)); err != nil {
		t.Fatal(err)
	}
	var oldActive, newActive int
	if err := db.QueryRow(`SELECT active FROM app_backends WHERE app_id = ? AND generation = 1`, app.ID).Scan(&oldActive); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT active FROM app_backends WHERE app_id = ? AND generation = 2`, app.ID).Scan(&newActive); err != nil {
		t.Fatal(err)
	}
	if oldActive != 0 || newActive != 1 {
		t.Fatalf("active flags after switch: gen1=%d gen2=%d, want 0/1", oldActive, newActive)
	}
	// Re-invoking the same generation upserts the existing row.
	if _, err := mgr.Invoke(ctx, app.ID, 2, "", covReq(http.MethodGet, "/", nil)); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM app_backends WHERE app_id = ?`, app.ID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("app_backends rows = %d, want 2 (the upsert must not duplicate)", rows)
	}

	// Stop only touches the generation it is asked about: gen 1 is not the
	// active one, so it stays a no-op and gen 2 keeps running.
	if err := mgr.Stop(ctx, app.ID, 1); err != nil {
		t.Fatalf("Stop of a non-active generation must be a no-op: %v", err)
	}
	if got := drv.count("stop"); got != 1 { // only the gen1 -> gen2 switch so far
		t.Fatalf("stop calls = %d, want 1 (Stop(1) must not touch the active gen 2)", got)
	}
	// Stop deactivates; Logs still falls back to the driver that was used.
	if err := mgr.Stop(ctx, app.ID, 2); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := db.QueryRow(`SELECT active FROM app_backends WHERE app_id = ? AND generation = 2`, app.ID).Scan(&newActive); err != nil {
		t.Fatal(err)
	}
	if newActive != 0 {
		t.Fatalf("active after Stop = %d, want 0", newActive)
	}
	drv.setLogLines("one", "two", "three")
	logs, err := mgr.Logs(ctx, app.ID, 2)
	if err != nil || len(logs) != 2 || logs[0] != "one" {
		t.Fatalf("Logs fallback to the used driver = %v (%v)", logs, err)
	}
	if got := drv.count("stop"); got != 2 { // the gen1 -> gen2 switch plus the explicit Stop
		t.Fatalf("stop calls = %d, want 2", got)
	}

	// Cleanup drops driver state, so Logs has nowhere to read from any more.
	if err := mgr.Cleanup(ctx, app.ID); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if logs, err := mgr.Logs(ctx, app.ID, 10); err != nil || logs != nil {
		t.Fatalf("Logs after Cleanup = %v (%v)", logs, err)
	}
}

func TestManagerLogSinkOverridesObs(t *testing.T) {
	type sinkRec struct{ appUUID, deviceID, level, msg string }
	var (
		mu   sync.Mutex
		sink []sinkRec
	)
	opts := covOpts(covResolverWith(covMeta(covApp, 1, "wasm-js", covBundleName, "")), covTestObjects(),
		map[string]backend.Driver{"wasm-js": covLoggingDriver()})
	opts.LogSink = func(_ context.Context, appUUID, deviceID, level, msg string) {
		mu.Lock()
		sink = append(sink, sinkRec{appUUID, deviceID, level, msg})
		mu.Unlock()
	}
	mgr := backend.NewManager(opts)
	if _, err := mgr.Invoke(context.Background(), covApp, 1, "dev-9", covReq(http.MethodGet, "/", nil)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sink) != 2 {
		t.Fatalf("log sink calls = %d, want 2 (the blank line must be dropped): %+v", len(sink), sink)
	}
	if sink[0] != (sinkRec{covApp, "dev-9", "warn", "first line"}) {
		t.Fatalf("sink[0] = %+v", sink[0])
	}
	if sink[1] != (sinkRec{covApp, "dev-9", "info", "second line"}) {
		t.Fatalf("sink[1] = %+v", sink[1])
	}
}

func TestManagerAppDBWiring(t *testing.T) {
	ctx := context.Background()
	res := covResolverWith(covMeta(covApp, 1, "wasm-js", covBundleName, ""))

	t.Run("openAppDB failure aborts the invocation", func(t *testing.T) {
		opts := covOpts(res, covTestObjects(), map[string]backend.Driver{"wasm-js": newCovDriver("wasm-js")})
		opts.OpenDB = func(string) (backend.AppDB, error) {
			return nil, httpx.Errorf(httpx.CodeUnavailable, "app namespace is closed")
		}
		_, err := backend.NewManager(opts).Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, _ := covRender(t, err); code != httpx.CodeUnavailable {
			t.Fatalf("openAppDB error: %s (%v)", code, err)
		}
	})

	t.Run("injected AppDB reaches the driver context", func(t *testing.T) {
		fake := &covKV{}
		var seen backend.AppDB
		d := newCovDriver("wasm-js")
		d.setInvoke(func(_ context.Context, bctx backend.Context, _ backend.Request) (*backend.Response, error) {
			seen = bctx.DB
			return &backend.Response{Status: 200, Body: json.RawMessage(`{}`)}, nil
		})
		opts := covOpts(res, covTestObjects(), map[string]backend.Driver{"wasm-js": d})
		opts.OpenDB = func(string) (backend.AppDB, error) { return fake, nil }
		if _, err := backend.NewManager(opts).Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		if seen != backend.AppDB(fake) {
			t.Fatalf("driver got DB %#v, want the injected handle", seen)
		}
	})

	t.Run("appdata-backed KV round-trips through the adapter", func(t *testing.T) {
		adm, err := appdata.NewManager(t.TempDir(), time.Now)
		if err != nil {
			t.Fatal(err)
		}
		defer adm.Close()
		d := newCovDriver("wasm-js")
		d.setInvoke(func(ctx context.Context, bctx backend.Context, _ backend.Request) (*backend.Response, error) {
			if bctx.DB == nil {
				return nil, errors.New("expected an app DB handle")
			}
			if _, ok, err := bctx.DB.Get(ctx, "missing"); err != nil || ok {
				t.Errorf("Get(missing) = %v/%v", ok, err)
			}
			for _, k := range []string{"notes/a", "notes/b"} {
				if err := bctx.DB.Set(ctx, k, json.RawMessage(`{"n":1}`)); err != nil {
					t.Error(err)
				}
			}
			keys, err := bctx.DB.List(ctx, "notes/", 10)
			if err != nil {
				t.Error(err)
			}
			if len(keys) != 2 || keys[0] != "notes/a" {
				t.Errorf("List = %v", keys)
			}
			if err := bctx.DB.Delete(ctx, "notes/a"); err != nil {
				t.Error(err)
			}
			if _, ok, err := bctx.DB.Get(ctx, "notes/a"); err != nil || ok {
				t.Errorf("Get after Delete = %v/%v", ok, err)
			}
			if _, err := bctx.DB.List(ctx, "", -1); err != nil {
				t.Errorf("List with a negative limit: %v", err)
			}
			return &backend.Response{Status: 200, Body: json.RawMessage(`{"ok":true}`)}, nil
		})
		opts := covOpts(res, covTestObjects(), map[string]backend.Driver{"wasm-js": d})
		opts.AppData = adm
		if _, err := backend.NewManager(opts).Invoke(ctx, covApp, 1, "", covReq(http.MethodPost, "/kv", json.RawMessage(`{}`))); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("appdata refuses a non-UUID app id", func(t *testing.T) {
		adm, err := appdata.NewManager(t.TempDir(), time.Now)
		if err != nil {
			t.Fatal(err)
		}
		defer adm.Close()
		r := covResolverFor("not-a-uuid", covMeta("not-a-uuid", 1, "wasm-js", covBundleName, ""))
		opts := covOpts(r, covTestObjects(), map[string]backend.Driver{"wasm-js": newCovDriver("wasm-js")})
		opts.AppData = adm
		_, err = backend.NewManager(opts).Invoke(ctx, "not-a-uuid", 1, "", covReq(http.MethodGet, "/", nil))
		if code, status := covRender(t, err); code != httpx.CodeInvalidArgument || status != http.StatusBadRequest {
			t.Fatalf("non-UUID app id: %s/%d (%v)", code, status, err)
		}
	})

	t.Run("closed appdata manager reports UNAVAILABLE", func(t *testing.T) {
		adm, err := appdata.NewManager(t.TempDir(), time.Now)
		if err != nil {
			t.Fatal(err)
		}
		opts := covOpts(res, covTestObjects(), map[string]backend.Driver{"wasm-js": newCovDriver("wasm-js")})
		opts.AppData = adm
		mgr := backend.NewManager(opts)
		if _, err := mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil)); err != nil {
			t.Fatal(err)
		}
		if err := adm.Close(); err != nil {
			t.Fatal(err)
		}
		_, err = mgr.Invoke(ctx, covApp, 1, "", covReq(http.MethodGet, "/", nil))
		if code, _ := covRender(t, err); code != httpx.CodeUnavailable {
			t.Fatalf("closed appdata manager: %s (%v)", code, err)
		}
	})
}

func TestManagerDefaultResolversReadTheControlDB(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	const hex = "0123456789abcdef"
	fake := func(b byte) string { return "sha256:" + strings.Repeat(string(hex[b%16]), 64) }

	reg := registry.New(db, clk.Now)
	app, err := reg.Create(ctx, "com.example.defaulted", "Defaulted", "", false)
	if err != nil {
		t.Fatal(err)
	}
	gens := releases.NewStore(db, releases.NewSigner(db, t.TempDir(), clk.Now), clk.Now)
	manifest := func(withBackend bool) *releases.Manifest {
		m := &releases.Manifest{
			SchemaVersion:         releases.SchemaVersion,
			AppID:                 app.AppKey,
			AppUUID:               app.ID,
			DisplayName:           app.DisplayName,
			RuntimeRange:          ">=1.0.0",
			SDKVersion:            "1.0.0",
			UIProtocolVersion:     releases.UIProtocolVersion,
			Targets:               []string{"preview"},
			EntryKind:             "script",
			EntryObject:           fake(1),
			EntryBytes:            18,
			Assets:                []releases.Asset{},
			RequestedCapabilities: []string{"backend"},
			StorageSchemaVersion:  1,
		}
		if withBackend {
			m.Backend = &releases.Backend{Kind: "wasm-js", Object: fake(2)}
		}
		return m
	}
	deployed, err := gens.Create(ctx, app.ID, manifest(true), "test")
	if err != nil {
		t.Fatal(err)
	}
	frontend, err := gens.Create(ctx, app.ID, manifest(false), "test")
	if err != nil {
		t.Fatal(err)
	}

	objs := &covObjects{data: map[string][]byte{fake(2): []byte("bundle")}}
	drv := newCovDriver("wasm-js")
	// No Apps/Generations are injected: the manager must fall back to the
	// registry and generation stores built from DB.
	opts := covOpts(nil, objs, map[string]backend.Driver{"wasm-js": drv})
	opts.DB = db
	opts.Now = clk.Now
	mgr := backend.NewManager(opts)

	info, err := mgr.ResolveApp(ctx, app.AppKey)
	if err != nil || info.UUID != app.ID || info.AppKey != app.AppKey || info.Status != "active" {
		t.Fatalf("ResolveApp through the registry = %+v (%v)", info, err)
	}
	_, err = mgr.ResolveApp(ctx, "no-such-app")
	covWantCode(t, err, httpx.CodeNotFound)
	meta, err := mgr.GetGeneration(ctx, app.ID, deployed.Generation)
	if err != nil || meta.BackendKind != "wasm-js" || meta.BackendObject != fake(2) {
		t.Fatalf("GetGeneration = %+v (%v)", meta, err)
	}
	_, err = mgr.GetGeneration(ctx, app.ID, 4242)
	covWantCode(t, err, httpx.CodeNotFound)
	latest, err := mgr.LatestGeneration(ctx, app.ID)
	if err != nil || latest.Generation != frontend.Generation {
		t.Fatalf("LatestGeneration = %+v (%v)", latest, err)
	}
	_, err = mgr.LatestGeneration(ctx, "018f0000-0000-7000-8000-0000000000ee")
	covWantCode(t, err, httpx.CodeNotFound)

	// The deployed generation routes to the driver, the frontend-only one is
	// reported as an app without a backend.
	if _, err := mgr.Invoke(ctx, app.ID, deployed.Generation, "", covReq(http.MethodGet, "/", nil)); err != nil {
		t.Fatalf("invoke deployed generation: %v", err)
	}
	drv.mu.Lock()
	prepared := append([]string(nil), drv.bundles...)
	drv.mu.Unlock()
	if len(prepared) != 1 || !strings.HasSuffix(prepared[0], "/bundle") {
		t.Fatalf("prepared bundles = %v, want the manifest's object from the store", prepared)
	}
	_, err = mgr.Invoke(ctx, app.ID, frontend.Generation, "", covReq(http.MethodGet, "/", nil))
	covWantCode(t, err, httpx.CodeNotFound)

	// A corrupt manifest row surfaces as a decoding failure, not a panic.
	if _, err := db.Exec(`UPDATE generations SET manifest_json = '{' WHERE app_id = ? AND generation = ?`, app.ID, deployed.Generation); err != nil {
		t.Fatal(err)
	}
	_, err = mgr.GetGeneration(ctx, app.ID, deployed.Generation)
	if code, status := covRender(t, err); code != httpx.CodeInternal || status != http.StatusInternalServerError {
		t.Fatalf("corrupt manifest: %s/%d (%v)", code, status, err)
	}
	if !strings.Contains(err.Error(), "backend: decode manifest") {
		t.Fatalf("corrupt manifest error lost its context: %v", err)
	}
}

// covKV is a backend.AppDB double used to prove the manager hands the driver
// the handle returned by ManagerOptions.OpenDB.
type covKV struct{}

func (c *covKV) Get(context.Context, string) (json.RawMessage, bool, error) {
	return nil, false, nil
}
func (c *covKV) Set(context.Context, string, json.RawMessage) error { return nil }
func (c *covKV) Delete(context.Context, string) error               { return nil }
func (c *covKV) List(context.Context, string, int) ([]string, error) {
	return nil, nil
}
