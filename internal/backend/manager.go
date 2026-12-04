package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/obs"
	"github.com/dbirks/smush/internal/registry"
	"github.com/dbirks/smush/internal/releases"
	"github.com/google/uuid"
)

const (
	defaultMaxBundleBytes int64 = 10 << 20
	acquireWait                 = 250 * time.Millisecond
	acquirePoll                 = 20 * time.Millisecond
)

// AppInfo is the resolved app record required by the backend manager.
type AppInfo struct {
	UUID   string
	AppKey string
	Status string
}

// GenerationMeta is the generation metadata required to select and load a backend.
type GenerationMeta struct {
	AppUUID               string
	Generation            int64
	BackendKind           string
	BackendObject         string
	BackendImage          string
	RequestedCapabilities []string
}

// AppResolver resolves an app by UUID, appId, or slug.
type AppResolver interface {
	ResolveApp(ctx context.Context, idOrKeyOrSlug string) (*AppInfo, error)
}

// GenerationResolver resolves app release generations and their manifests.
type GenerationResolver interface {
	GetGeneration(ctx context.Context, appUUID string, generation int64) (*GenerationMeta, error)
	LatestGeneration(ctx context.Context, appUUID string) (*GenerationMeta, error)
}

// ObjectReader reads content-addressed backend bundles from the object store.
type ObjectReader interface {
	ReadAll(ctx context.Context, hash string, max int64) ([]byte, error)
}

// LogSink receives backend log lines for persistence into the app log ring.
type LogSink func(ctx context.Context, appUUID, deviceID, level, msg string)

// ManagerOptions configures a Manager.
type ManagerOptions struct {
	DB             *sql.DB
	Apps           AppResolver
	Generations    GenerationResolver
	Objects        ObjectReader
	AppData        *appdata.Manager
	OpenDB         func(appUUID string) (AppDB, error)
	Obs            *obs.Service
	LogSink        LogSink
	Drivers        map[string]Driver
	Limits         Limits
	MaxBundleBytes int64
	Log            *slog.Logger
	Now            func() time.Time
}

type activeBackend struct {
	generation int64
	kind       string
	driver     Driver
}

// Manager selects and coordinates backend drivers across app generations (BE-01).
// It prepares and starts each (app, generation) lazily on first use, stops the prior
// generation when the active generation changes or the app is cleaned up, enforces
// bounded concurrency, and wires per-app KV persistence and app log ring emission.
type Manager struct {
	db             *sql.DB
	apps           AppResolver
	gens           GenerationResolver
	objects        ObjectReader
	appData        *appdata.Manager
	openDBFn       func(appUUID string) (AppDB, error)
	obs            *obs.Service
	logSink        LogSink
	drivers        map[string]Driver
	limits         Limits
	maxBundleBytes int64
	log            *slog.Logger
	now            func() time.Time

	mu       sync.Mutex
	active   map[string]*activeBackend
	appLocks map[string]*sync.Mutex
	usedDrv  map[string]map[string]Driver
	sem      chan struct{}
}

// NewManager constructs a backend Manager with the given options and drivers.
func NewManager(opts ManagerOptions) *Manager {
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	lim := normalizeLimits(opts.Limits)
	maxBundle := opts.MaxBundleBytes
	if maxBundle <= 0 {
		maxBundle = defaultMaxBundleBytes
	}
	apps := opts.Apps
	if apps == nil && opts.DB != nil {
		apps = registryResolver{svc: registry.New(opts.DB, now)}
	}
	gens := opts.Generations
	if gens == nil && opts.DB != nil {
		gens = releaseResolver{store: releases.NewStore(opts.DB, nil, now)}
	}
	drivers := make(map[string]Driver, len(opts.Drivers))
	for k, d := range opts.Drivers {
		if d != nil {
			drivers[k] = d
		}
	}
	return &Manager{
		db:             opts.DB,
		apps:           apps,
		gens:           gens,
		objects:        opts.Objects,
		appData:        opts.AppData,
		openDBFn:       opts.OpenDB,
		obs:            opts.Obs,
		logSink:        opts.LogSink,
		drivers:        drivers,
		limits:         lim,
		maxBundleBytes: maxBundle,
		log:            log,
		now:            now,
		active:         make(map[string]*activeBackend),
		appLocks:       make(map[string]*sync.Mutex),
		usedDrv:        make(map[string]map[string]Driver),
		sem:            make(chan struct{}, lim.MaxConcurrent),
	}
}

// Limits returns the effective backend execution limits enforced by this manager.
func (m *Manager) Limits() Limits {
	return m.limits
}

// ResolveApp resolves an app id, appId, or slug to its canonical metadata.
func (m *Manager) ResolveApp(ctx context.Context, idOrKeyOrSlug string) (*AppInfo, error) {
	if m.apps == nil {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "app registry unavailable")
	}
	return m.apps.ResolveApp(ctx, idOrKeyOrSlug)
}

// GetGeneration returns the manifest metadata for a specific app generation.
func (m *Manager) GetGeneration(ctx context.Context, appUUID string, generation int64) (*GenerationMeta, error) {
	if m.gens == nil {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "generation store unavailable")
	}
	return m.gens.GetGeneration(ctx, appUUID, generation)
}

// LatestGeneration returns the manifest metadata for the app's highest generation.
func (m *Manager) LatestGeneration(ctx context.Context, appUUID string) (*GenerationMeta, error) {
	if m.gens == nil {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "generation store unavailable")
	}
	return m.gens.LatestGeneration(ctx, appUUID)
}

// EnsureStarted selects the driver for meta, stops any different active generation for
// the app, and prepares and starts (appUUID, generation) on first use.
func (m *Manager) EnsureStarted(ctx context.Context, meta *GenerationMeta) (Driver, error) {
	if meta == nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "generation metadata is required")
	}
	drv, err := m.selectDriver(meta)
	if err != nil {
		return nil, err
	}

	mu := m.lockForApp(meta.AppUUID)
	mu.Lock()
	defer mu.Unlock()

	m.mu.Lock()
	cur := m.active[meta.AppUUID]
	m.mu.Unlock()

	if cur != nil && cur.generation == meta.Generation && cur.kind == drv.Kind() {
		return cur.driver, nil
	}

	if cur != nil {
		if err := cur.driver.Stop(ctx, meta.AppUUID, cur.generation); err != nil {
			m.log.Warn("stop prior backend generation failed", "appId", meta.AppUUID, "generation", cur.generation, "err", err)
		}
		m.recordBackendStop(ctx, meta.AppUUID, cur.generation)
		m.mu.Lock()
		delete(m.active, meta.AppUUID)
		m.mu.Unlock()
	}

	bundle, err := m.loadBundle(ctx, meta, drv.Kind())
	if err != nil {
		return nil, err
	}
	if err := drv.Prepare(ctx, meta.AppUUID, meta.Generation, bundle); err != nil {
		return nil, err
	}
	if err := drv.Start(ctx, meta.AppUUID, meta.Generation); err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.active[meta.AppUUID] = &activeBackend{
		generation: meta.Generation,
		kind:       drv.Kind(),
		driver:     drv,
	}
	used := m.usedDrv[meta.AppUUID]
	if used == nil {
		used = make(map[string]Driver)
		m.usedDrv[meta.AppUUID] = used
	}
	used[drv.Kind()] = drv
	m.mu.Unlock()

	m.recordBackendStart(ctx, meta.AppUUID, meta.Generation, drv.Kind())
	return drv, nil
}

// Invoke runs one JSON request against the specified app generation, starting the
// backend lazily on first use.
func (m *Manager) Invoke(ctx context.Context, appUUID string, generation int64, deviceID string, req Request) (*Response, error) {
	if err := validateRequest(req, m.limits.MaxRequestBytes); err != nil {
		return nil, err
	}
	meta, err := m.GetGeneration(ctx, appUUID, generation)
	if err != nil {
		return nil, err
	}
	drv, err := m.EnsureStarted(ctx, meta)
	if err != nil {
		return nil, err
	}
	db, err := m.openAppDB(appUUID)
	if err != nil {
		return nil, err
	}
	if err := m.acquire(ctx); err != nil {
		return nil, err
	}
	defer m.release()

	bctx := Context{
		AppID:      appUUID,
		DeviceID:   deviceID,
		Generation: generation,
		DB:         db,
		Log: func(level, msg string) {
			m.recordLog(ctx, appUUID, deviceID, level, msg)
		},
	}
	resp, err := drv.Invoke(ctx, bctx, req)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "backend returned empty response")
	}
	if resp.Headers == nil {
		resp.Headers = map[string]string{}
	}
	if len(resp.Body) == 0 {
		resp.Body = json.RawMessage("null")
	}
	return resp, nil
}

// Health checks the health of the active backend deployment for (appUUID, generation).
func (m *Manager) Health(ctx context.Context, appUUID string, generation int64) error {
	m.mu.Lock()
	cur := m.active[appUUID]
	m.mu.Unlock()
	if cur == nil || cur.generation != generation {
		return httpx.Errorf(httpx.CodeUnavailable, "backend %s generation %d not active", appUUID, generation)
	}
	err := cur.driver.Health(ctx, appUUID, generation)
	health := "healthy"
	if err != nil {
		health = "unhealthy"
	}
	m.recordBackendHealth(ctx, appUUID, generation, health)
	return err
}

// Stop deactivates (appUUID, generation) if it is currently active.
func (m *Manager) Stop(ctx context.Context, appUUID string, generation int64) error {
	mu := m.lockForApp(appUUID)
	mu.Lock()
	defer mu.Unlock()

	m.mu.Lock()
	cur := m.active[appUUID]
	m.mu.Unlock()
	if cur == nil || cur.generation != generation {
		return nil
	}
	err := cur.driver.Stop(ctx, appUUID, generation)
	m.recordBackendStop(ctx, appUUID, generation)
	m.mu.Lock()
	delete(m.active, appUUID)
	m.mu.Unlock()
	return err
}

// Cleanup stops any active generation and releases all driver state for appUUID.
func (m *Manager) Cleanup(ctx context.Context, appUUID string) error {
	mu := m.lockForApp(appUUID)
	mu.Lock()
	defer mu.Unlock()

	m.mu.Lock()
	cur := m.active[appUUID]
	used := m.usedDrv[appUUID]
	delete(m.active, appUUID)
	delete(m.usedDrv, appUUID)
	m.mu.Unlock()

	var firstErr error
	if cur != nil {
		if err := cur.driver.Stop(ctx, appUUID, cur.generation); err != nil && firstErr == nil {
			firstErr = err
		}
		m.recordBackendStop(ctx, appUUID, cur.generation)
	}
	for _, drv := range used {
		if err := drv.Cleanup(ctx, appUUID); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Logs returns up to limit recent driver log lines for appUUID.
func (m *Manager) Logs(ctx context.Context, appUUID string, limit int) ([]string, error) {
	m.mu.Lock()
	cur := m.active[appUUID]
	var drv Driver
	if cur != nil {
		drv = cur.driver
	} else {
		for _, d := range m.usedDrv[appUUID] {
			drv = d
			break
		}
	}
	m.mu.Unlock()
	if drv == nil {
		return nil, nil
	}
	return drv.Logs(ctx, appUUID, limit)
}

func (m *Manager) selectDriver(meta *GenerationMeta) (Driver, error) {
	kind := strings.TrimSpace(meta.BackendKind)
	switch kind {
	case "", "none":
		return nil, httpx.Errorf(httpx.CodeNotFound, "app %s generation %d has no backend", meta.AppUUID, meta.Generation)
	case "external":
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "external backends are accessed via connections, not managed runtime")
	case "wasm-js", "oci":
		drv := m.drivers[kind]
		if drv == nil {
			return nil, httpx.Errorf(httpx.CodeUnavailable, "backend driver %q is not available", kind)
		}
		return drv, nil
	default:
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "unsupported backend kind %q", kind)
	}
}

func (m *Manager) loadBundle(ctx context.Context, meta *GenerationMeta, kind string) ([]byte, error) {
	switch kind {
	case "wasm-js":
		if meta.BackendObject == "" {
			return nil, httpx.Errorf(httpx.CodeUnavailable, "backend object missing for generation %d", meta.Generation)
		}
		if m.objects == nil {
			return nil, httpx.Errorf(httpx.CodeUnavailable, "object store unavailable")
		}
		return m.objects.ReadAll(ctx, meta.BackendObject, m.maxBundleBytes)
	case "oci":
		if strings.TrimSpace(meta.BackendImage) == "" {
			return nil, httpx.Errorf(httpx.CodeInvalidArgument, "backend image missing for generation %d", meta.Generation)
		}
		return []byte(meta.BackendImage), nil
	default:
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "unsupported backend kind %q", kind)
	}
}

func (m *Manager) openAppDB(appUUID string) (AppDB, error) {
	if m.openDBFn != nil {
		return m.openDBFn(appUUID)
	}
	if m.appData == nil {
		return nil, nil
	}
	db, err := m.appData.Open(appUUID)
	if err != nil {
		return nil, err
	}
	return appDBAdapter{db: db}, nil
}

func (m *Manager) lockForApp(appUUID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	mu := m.appLocks[appUUID]
	if mu == nil {
		mu = &sync.Mutex{}
		m.appLocks[appUUID] = mu
	}
	return mu
}

func (m *Manager) acquire(ctx context.Context) error {
	deadline := time.Now().Add(acquireWait)
	for {
		select {
		case m.sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			return httpx.Errorf(httpx.CodeCancelled, "%s", ctx.Err())
		case <-time.After(acquirePoll):
			if time.Now().After(deadline) {
				return httpx.Errorf(httpx.CodeQuota, "backend at capacity (%d concurrent invocations)", m.limits.MaxConcurrent)
			}
		}
	}
}

func (m *Manager) release() {
	select {
	case <-m.sem:
	default:
	}
}

func (m *Manager) recordLog(ctx context.Context, appUUID, deviceID, level, msg string) {
	if strings.TrimSpace(msg) == "" {
		return
	}
	lvl := normalizeLogLevel(level)
	if m.logSink != nil {
		m.logSink(ctx, appUUID, deviceID, lvl, msg)
		return
	}
	if m.obs == nil {
		return
	}
	var devPtr *string
	if deviceID != "" {
		d := deviceID
		devPtr = &d
	}
	logCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := m.obs.Insert(logCtx, obs.AppLog{
		AppID:    appUUID,
		DeviceID: devPtr,
		Source:   "backend",
		Level:    lvl,
		Message:  msg,
	}); err != nil && m.log != nil {
		m.log.Warn("backend app log insert failed", "appId", appUUID, "err", err)
	}
}

func (m *Manager) recordBackendStart(ctx context.Context, appUUID string, generation int64, driver string) {
	if m.db == nil {
		return
	}
	id, err := uuid.NewV7()
	if err != nil {
		return
	}
	stamp := m.now().UTC().Format(time.RFC3339Nano)
	_, _ = m.db.ExecContext(ctx, `UPDATE app_backends SET active = 0, updated_at = ? WHERE app_id = ? AND generation != ?`,
		stamp, appUUID, generation)
	_, _ = m.db.ExecContext(ctx,
		`INSERT INTO app_backends (id, app_id, generation, driver, health, config_json, active, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 'unknown', '{}', 1, ?, ?)
		 ON CONFLICT(app_id, generation) DO UPDATE SET driver = excluded.driver, active = 1, updated_at = excluded.updated_at`,
		id.String(), appUUID, generation, driver, stamp, stamp)
}

func (m *Manager) recordBackendStop(ctx context.Context, appUUID string, generation int64) {
	if m.db == nil {
		return
	}
	stamp := m.now().UTC().Format(time.RFC3339Nano)
	_, _ = m.db.ExecContext(ctx, `UPDATE app_backends SET active = 0, updated_at = ? WHERE app_id = ? AND generation = ?`,
		stamp, appUUID, generation)
}

func (m *Manager) recordBackendHealth(ctx context.Context, appUUID string, generation int64, health string) {
	if m.db == nil {
		return
	}
	stamp := m.now().UTC().Format(time.RFC3339Nano)
	_, _ = m.db.ExecContext(ctx, `UPDATE app_backends SET health = ?, updated_at = ? WHERE app_id = ? AND generation = ?`,
		health, stamp, appUUID, generation)
}

func normalizeLimits(lim Limits) Limits {
	def := DefaultLimits()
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
	return lim
}

func normalizeLogLevel(level string) string {
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug", "info", "warn", "error":
		return strings.ToLower(strings.TrimSpace(level))
	case "warning":
		return "warn"
	default:
		return "info"
	}
}

func validateRequest(req Request, maxRequestBytes int) error {
	switch req.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return httpx.Errorf(httpx.CodeInvalidArgument, "unsupported backend method %q", req.Method)
	}
	if err := validateSubPath(req.Path); err != nil {
		return err
	}
	if len(req.Body) > maxRequestBytes {
		return httpx.Errorf(httpx.CodeQuota, "request body %d bytes exceeds limit %d", len(req.Body), maxRequestBytes)
	}
	if len(req.Body) > 0 && !json.Valid(req.Body) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "request body must be valid JSON")
	}
	return nil
}

func validateSubPath(p string) error {
	if !strings.HasPrefix(p, "/") {
		return httpx.Errorf(httpx.CodeInvalidArgument, "backend path must start with '/'")
	}
	if strings.ContainsRune(p, 0) || strings.ContainsRune(p, '\\') || strings.ContainsAny(p, "\r\n") {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid characters in backend path")
	}
	pathOnly, _, _ := strings.Cut(p, "?")
	if len(pathOnly) > 256 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "backend path exceeds 256 characters")
	}
	for _, seg := range strings.Split(pathOnly, "/") {
		if seg == ".." {
			return httpx.Errorf(httpx.CodeInvalidArgument, "dot-dot segments are not allowed in backend path")
		}
	}
	return nil
}

// appDBAdapter bridges *appdata.DB (Delete returns (bool, error), List returns []Entry)
// to the narrower backend.AppDB interface.
type appDBAdapter struct {
	db *appdata.DB
}

func (a appDBAdapter) Get(ctx context.Context, key string) (json.RawMessage, bool, error) {
	return a.db.Get(ctx, key)
}

func (a appDBAdapter) Set(ctx context.Context, key string, v json.RawMessage) error {
	return a.db.Set(ctx, key, v)
}

func (a appDBAdapter) Delete(ctx context.Context, key string) error {
	_, err := a.db.Delete(ctx, key)
	return err
}

func (a appDBAdapter) List(ctx context.Context, prefix string, limit int) ([]string, error) {
	entries, err := a.db.List(ctx, prefix, limit)
	if err != nil {
		return nil, err
	}
	keys := make([]string, len(entries))
	for i, e := range entries {
		keys[i] = e.Key
	}
	return keys, nil
}

type registryResolver struct {
	svc *registry.Service
}

func (r registryResolver) ResolveApp(ctx context.Context, idOrKeyOrSlug string) (*AppInfo, error) {
	app, err := r.svc.Get(ctx, idOrKeyOrSlug)
	if err != nil {
		return nil, err
	}
	return &AppInfo{
		UUID:   app.ID,
		AppKey: app.AppKey,
		Status: app.Status,
	}, nil
}

type releaseResolver struct {
	store *releases.Store
}

func (r releaseResolver) GetGeneration(ctx context.Context, appUUID string, generation int64) (*GenerationMeta, error) {
	g, err := r.store.Get(ctx, appUUID, generation)
	if err != nil {
		return nil, err
	}
	return metaFromGeneration(g)
}

func (r releaseResolver) LatestGeneration(ctx context.Context, appUUID string) (*GenerationMeta, error) {
	g, err := r.store.Latest(ctx, appUUID)
	if err != nil {
		return nil, err
	}
	return metaFromGeneration(g)
}

func metaFromGeneration(g *releases.Generation) (*GenerationMeta, error) {
	var m releases.Manifest
	if err := json.Unmarshal([]byte(g.ManifestJSON), &m); err != nil {
		return nil, fmt.Errorf("backend: decode manifest for %s generation %d: %w", g.AppID, g.Generation, err)
	}
	meta := &GenerationMeta{
		AppUUID:               g.AppID,
		Generation:            g.Generation,
		RequestedCapabilities: m.RequestedCapabilities,
	}
	if m.Backend != nil {
		meta.BackendKind = m.Backend.Kind
		meta.BackendObject = m.Backend.Object
		meta.BackendImage = m.Backend.Image
	}
	if meta.BackendObject == "" {
		meta.BackendObject = g.BackendObject
	}
	return meta, nil
}

// RunJob invokes a job against its pinned generation.
func (m *Manager) RunJob(ctx context.Context, job JobInvocation) (json.RawMessage, error) {
	app, err := m.ResolveApp(ctx, job.AppID)
	if err != nil {
		return nil, err
	}
	meta, err := m.GetGeneration(ctx, app.UUID, job.Generation)
	if err != nil {
		return nil, err
	}
	drv, err := m.EnsureStarted(ctx, meta)
	if err != nil {
		return nil, err
	}
	jd, ok := drv.(JobDriver)
	if !ok {
		return nil, &httpx.Problem{Code: httpx.CodeUnavailable, Message: "backend driver does not support jobs"}
	}
	db, err := m.openAppDB(app.UUID)
	if err != nil {
		return nil, err
	}
	if err := m.acquire(ctx); err != nil {
		return nil, err
	}
	defer m.release()
	bctx := Context{AppID: app.UUID, DeviceID: job.DeviceID, Generation: job.Generation, DB: db, Log: func(level, msg string) { m.recordLog(ctx, app.UUID, job.DeviceID, level, msg) }}
	return jd.InvokeJob(ctx, bctx, JobRequest{ID: job.JobID, Type: job.Type, Attempt: job.Attempt, Payload: job.Payload})
}
