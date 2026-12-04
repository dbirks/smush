package backend_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/backend/wasm"
	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/obs"
	"github.com/dbirks/smush/internal/permissions"
	"github.com/dbirks/smush/internal/registry"
	"github.com/dbirks/smush/internal/releases"
	"github.com/dbirks/smush/internal/testutil"
)

type spyDriver struct {
	kind     string
	prepared []string
	started  []string
	stopped  []string
	cleaned  []string
	invoked  int
}

func (d *spyDriver) Kind() string                           { return d.kind }
func (d *spyDriver) Validate(context.Context, []byte) error { return nil }
func (d *spyDriver) Prepare(_ context.Context, appID string, gen int64, _ []byte) error {
	d.prepared = append(d.prepared, appID+":"+string(rune('0'+gen)))
	return nil
}
func (d *spyDriver) Start(_ context.Context, appID string, gen int64) error {
	d.started = append(d.started, appID+":"+string(rune('0'+gen)))
	return nil
}
func (d *spyDriver) Health(context.Context, string, int64) error { return nil }
func (d *spyDriver) Invoke(_ context.Context, bctx backend.Context, req backend.Request) (*backend.Response, error) {
	d.invoked++
	return &backend.Response{Status: 200, Headers: map[string]string{"x-driver": d.kind}, Body: json.RawMessage(`{"ok":true}`)}, nil
}
func (d *spyDriver) Stop(_ context.Context, appID string, gen int64) error {
	d.stopped = append(d.stopped, appID+":"+string(rune('0'+gen)))
	return nil
}
func (d *spyDriver) Logs(context.Context, string, int) ([]string, error) { return nil, nil }
func (d *spyDriver) Cleanup(_ context.Context, appID string) error {
	d.cleaned = append(d.cleaned, appID)
	return nil
}

type fakeGenResolver struct {
	apps map[string]*backend.AppInfo
	gens map[string]map[int64]*backend.GenerationMeta
}

func (f *fakeGenResolver) ResolveApp(_ context.Context, id string) (*backend.AppInfo, error) {
	if a, ok := f.apps[id]; ok {
		return a, nil
	}
	return nil, httpx.Errorf(httpx.CodeNotFound, "unknown app %q", id)
}

func (f *fakeGenResolver) GetGeneration(_ context.Context, appUUID string, gen int64) (*backend.GenerationMeta, error) {
	if m, ok := f.gens[appUUID][gen]; ok {
		return m, nil
	}
	return nil, httpx.Errorf(httpx.CodeNotFound, "generation %d not found", gen)
}

func (f *fakeGenResolver) LatestGeneration(_ context.Context, appUUID string) (*backend.GenerationMeta, error) {
	var best *backend.GenerationMeta
	for _, m := range f.gens[appUUID] {
		if best == nil || m.Generation > best.Generation {
			best = m
		}
	}
	if best == nil {
		return nil, httpx.Errorf(httpx.CodeNotFound, "no generations")
	}
	return best, nil
}

type mapObjects map[string][]byte

func (m mapObjects) ReadAll(_ context.Context, hash string, _ int64) ([]byte, error) {
	b, ok := m[hash]
	if !ok {
		return nil, httpx.Errorf(httpx.CodeNotFound, "object %s not found", hash)
	}
	return b, nil
}

func TestManagerDriverSelectionAndLifecycle(t *testing.T) {
	ctx := context.Background()
	const appUUID = "018f0000-0000-7000-8000-000000000010"

	ociSpy := &spyDriver{kind: "oci"}
	wasmDrv := wasm.New(wasm.Options{Limits: backend.Limits{WallTime: 2 * time.Second}})

	helloBundle, err := os.ReadFile(filepath.Join("wasm", "testdata", "hello.js"))
	if err != nil {
		t.Fatal(err)
	}

	resolver := &fakeGenResolver{
		apps: map[string]*backend.AppInfo{
			appUUID: {UUID: appUUID, AppKey: "com.example.life", Status: "active"},
		},
		gens: map[string]map[int64]*backend.GenerationMeta{
			appUUID: {
				1: {AppUUID: appUUID, Generation: 1, BackendKind: "none"},
				2: {AppUUID: appUUID, Generation: 2, BackendKind: "external"},
				3: {AppUUID: appUUID, Generation: 3, BackendKind: "wasm-js", BackendObject: "sha256:hello"},
				4: {AppUUID: appUUID, Generation: 4, BackendKind: "wasm-js", BackendObject: "sha256:hello"},
				5: {AppUUID: appUUID, Generation: 5, BackendKind: "oci", BackendImage: "ghcr.io/example/app@sha256:" + strings.Repeat("a", 64)},
			},
		},
	}

	mgr := backend.NewManager(backend.ManagerOptions{
		Apps:        resolver,
		Generations: resolver,
		Objects:     mapObjects{"sha256:hello": helloBundle},
		Drivers: map[string]backend.Driver{
			"wasm-js": wasmDrv,
			"oci":     ociSpy,
		},
		Limits: backend.Limits{WallTime: 2 * time.Second},
	})

	// none -> NOT_FOUND
	if _, err := mgr.Invoke(ctx, appUUID, 1, "", backend.Request{Method: "GET", Path: "/"}); problemCode(t, err) != httpx.CodeNotFound {
		t.Fatalf("none backend: got %v, want NOT_FOUND", err)
	}
	// external -> INVALID_ARGUMENT
	if _, err := mgr.Invoke(ctx, appUUID, 2, "", backend.Request{Method: "GET", Path: "/"}); problemCode(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("external backend: got %v, want INVALID_ARGUMENT", err)
	}

	// Health before start -> UNAVAILABLE
	if err := mgr.Health(ctx, appUUID, 3); problemCode(t, err) != httpx.CodeUnavailable {
		t.Fatalf("health pre-start: got %v, want UNAVAILABLE", err)
	}

	// First invoke prepares and starts gen 3 lazily.
	resp, err := mgr.Invoke(ctx, appUUID, 3, "dev-1", backend.Request{Method: "GET", Path: "/hi"})
	if err != nil || resp.Status != 200 {
		t.Fatalf("gen 3 invoke: err=%v resp=%+v", err, resp)
	}
	if err := mgr.Health(ctx, appUUID, 3); err != nil {
		t.Fatalf("gen 3 health: %v", err)
	}

	// Switching to gen 4 stops gen 3 and starts gen 4.
	resp, err = mgr.Invoke(ctx, appUUID, 4, "dev-1", backend.Request{Method: "GET", Path: "/v4"})
	if err != nil || resp.Status != 200 {
		t.Fatalf("gen 4 invoke: err=%v resp=%+v", err, resp)
	}
	if err := wasmDrv.Health(ctx, appUUID, 3); problemCode(t, err) != httpx.CodeUnavailable {
		t.Fatalf("expected gen 3 stopped after switch to gen 4, got %v", err)
	}
	if err := mgr.Health(ctx, appUUID, 4); err != nil {
		t.Fatalf("gen 4 health: %v", err)
	}

	// Switching to gen 5 (oci) stops gen 4 (wasm) and uses oci driver.
	resp, err = mgr.Invoke(ctx, appUUID, 5, "dev-1", backend.Request{Method: "GET", Path: "/oci"})
	if err != nil || resp.Status != 200 || resp.Headers["x-driver"] != "oci" {
		t.Fatalf("gen 5 oci invoke: err=%v resp=%+v", err, resp)
	}
	if err := wasmDrv.Health(ctx, appUUID, 4); problemCode(t, err) != httpx.CodeUnavailable {
		t.Fatalf("expected gen 4 wasm stopped after switch to gen 5 oci, got %v", err)
	}
	if len(ociSpy.started) != 1 || ociSpy.invoked != 1 {
		t.Fatalf("ociSpy = %+v", ociSpy)
	}

	// Cleanup stops active generation and cleans up drivers.
	if err := mgr.Cleanup(ctx, appUUID); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if len(ociSpy.stopped) != 1 || len(ociSpy.cleaned) != 1 {
		t.Fatalf("ociSpy post-cleanup = %+v", ociSpy)
	}
}

func TestManagerConcurrencyLimit(t *testing.T) {
	ctx := context.Background()
	const appUUID = "018f0000-0000-7000-8000-000000000020"
	busyBundle, err := os.ReadFile(filepath.Join("wasm", "testdata", "busy.js"))
	if err != nil {
		t.Fatal(err)
	}
	resolver := &fakeGenResolver{
		apps: map[string]*backend.AppInfo{appUUID: {UUID: appUUID, AppKey: "com.example.busy", Status: "active"}},
		gens: map[string]map[int64]*backend.GenerationMeta{
			appUUID: {1: {AppUUID: appUUID, Generation: 1, BackendKind: "wasm-js", BackendObject: "sha256:busy"}},
		},
	}
	lim := backend.Limits{WallTime: 5 * time.Second, MaxConcurrent: 2}
	mgr := backend.NewManager(backend.ManagerOptions{
		Apps:        resolver,
		Generations: resolver,
		Objects:     mapObjects{"sha256:busy": busyBundle},
		Drivers:     map[string]backend.Driver{"wasm-js": wasm.New(wasm.Options{Limits: lim})},
		Limits:      lim,
	})

	// Warm up prepare/start before concurrent saturation test.
	if _, err := mgr.Invoke(ctx, appUUID, 1, "", backend.Request{Method: "POST", Path: "/busy", Body: json.RawMessage(`{"ms":10}`)}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex
	okCount, quotaCount := 0, 0
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := mgr.Invoke(ctx, appUUID, 1, "", backend.Request{
				Method: "POST", Path: "/busy", Body: json.RawMessage(`{"ms":600}`),
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				okCount++
			} else if p, ok := err.(*httpx.Problem); ok && p.Code == httpx.CodeQuota {
				quotaCount++
			} else {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	if okCount > 2 || quotaCount == 0 {
		t.Fatalf("concurrency enforcement failed: ok=%d quota=%d", okCount, quotaCount)
	}
}

func bundleDemoBackend(t *testing.T) (string, string, []byte) {
	t.Helper()
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	repoRoot := filepath.Join("..", "..")
	demoDir := filepath.Join(repoRoot, "examples", "backend-demo")
	tmp := t.TempDir()

	copyFile := func(src, dst string) {
		t.Helper()
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	copyFile(filepath.Join(demoDir, "smush.toml"), filepath.Join(tmp, "smush.toml"))
	copyFile(filepath.Join(demoDir, "backend", "handler.ts"), filepath.Join(tmp, "backend", "handler.ts"))
	// Bundle @smush/server from its TypeScript source (no imports) so `go test` does not need a prior pnpm build.
	copyFile(filepath.Join(repoRoot, "packages", "server", "src", "index.ts"), filepath.Join(tmp, "node_modules", "@smush", "server", "src", "index.ts"))
	if err := os.WriteFile(filepath.Join(tmp, "node_modules", "@smush", "server", "package.json"),
		[]byte(`{"name":"@smush/server","version":"0.1.0","private":true,"type":"module","exports":{".":{"import":"./src/index.ts"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmp, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "src", "main.ts"), []byte("export default function() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "pnpm-lock.yaml"), []byte("lockfileVersion: '9.0'\npackages:\n  '@smush/server@0.1.0': {}\nsnapshots:\n  '@smush/server@0.1.0': {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	proj, err := build.LoadProject(tmp)
	if err != nil {
		t.Fatal(err)
	}
	built, err := build.BundleBackend(context.Background(), proj, build.Options{Target: "preview"})
	if err != nil {
		t.Fatal(err)
	}
	return proj.Manifest.ID, proj.Manifest.Name, built.Bundle
}

func TestManagerPersistenceAndObsLogsWithDemoBundle(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	clk := testutil.NewClock()

	appKey, appName, backendBundle := bundleDemoBackend(t)

	dataDir := t.TempDir()
	appDataMgr, err := appdata.NewManager(dataDir, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer appDataMgr.Close()

	objStore, err := objects.New(filepath.Join(dataDir, "objects"), db, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	backendHash, _, err := objStore.Put(ctx, strings.NewReader(string(backendBundle)), "application/javascript")
	if err != nil {
		t.Fatal(err)
	}
	bundleHash, _, err := objStore.Put(ctx, strings.NewReader("export default {};"), "application/javascript")
	if err != nil {
		t.Fatal(err)
	}

	reg := registry.New(db, clk.Now)
	app, err := reg.Create(ctx, appKey, appName, "", false)
	if err != nil {
		t.Fatal(err)
	}
	signer := releases.NewSigner(db, filepath.Join(dataDir, "keys"), clk.Now)
	gens := releases.NewStore(db, signer, clk.Now)
	gen, err := gens.Create(ctx, app.ID, &releases.Manifest{
		SchemaVersion:         releases.SchemaVersion,
		AppID:                 app.AppKey,
		AppUUID:               app.ID,
		DisplayName:           app.DisplayName,
		RuntimeRange:          ">=1.0.0",
		SDKVersion:            "1.0.0",
		UIProtocolVersion:     releases.UIProtocolVersion,
		Targets:               []string{"preview", "watchos"},
		EntryKind:             "script",
		EntryObject:           bundleHash,
		EntryBytes:            18,
		Assets:                []releases.Asset{},
		RequestedCapabilities: []string{"backend"},
		StorageSchemaVersion:  1,
		Backend:               &releases.Backend{Kind: "wasm-js", Object: backendHash},
	}, "test")
	if err != nil {
		t.Fatal(err)
	}

	obsSvc := &obs.Service{DB: db, Now: clk.Now}
	newMgr := func() *backend.Manager {
		return backend.NewManager(backend.ManagerOptions{
			DB:      db,
			Objects: objStore,
			AppData: appDataMgr,
			Obs:     obsSvc,
			Drivers: map[string]backend.Driver{"wasm-js": wasm.New(wasm.Options{})},
			Now:     clk.Now,
		})
	}

	mgr1 := newMgr()
	r1, err := mgr1.Invoke(ctx, app.ID, gen.Generation, "", backend.Request{
		Method: "POST", Path: "/notes", Body: json.RawMessage(`{"text":"first note"}`),
	})
	if err != nil || r1.Status != 200 || !strings.Contains(string(r1.Body), `"note-0001"`) {
		t.Fatalf("first note: err=%v resp=%+v", err, r1)
	}

	// Second manager instance shares the same appdata store and sees persisted state.
	mgr2 := newMgr()
	r2, err := mgr2.Invoke(ctx, app.ID, gen.Generation, "", backend.Request{
		Method: "POST", Path: "/notes", Body: json.RawMessage(`{"text":"second note"}`),
	})
	if err != nil || r2.Status != 200 || !strings.Contains(string(r2.Body), `"note-0002"`) {
		t.Fatalf("second note: err=%v resp=%+v", err, r2)
	}

	r3, err := mgr2.Invoke(ctx, app.ID, gen.Generation, "", backend.Request{
		Method: "GET", Path: "/notes",
	})
	if err != nil || r3.Status != 200 {
		t.Fatalf("list notes: err=%v resp=%+v", err, r3)
	}
	var listed struct {
		Notes []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"notes"`
	}
	if err := json.Unmarshal(r3.Body, &listed); err != nil {
		t.Fatalf("decode notes: %v (%s)", err, r3.Body)
	}
	if len(listed.Notes) != 2 || listed.Notes[0].ID != "note-0001" || listed.Notes[1].Text != "second note" {
		t.Fatalf("unexpected persisted notes: %+v", listed)
	}

	// Verify backend logs landed in app_logs with source='backend'.
	var logCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM app_logs WHERE app_id = ? AND source = 'backend' AND message LIKE '%created note-%'`, app.ID).Scan(&logCount); err != nil {
		t.Fatal(err)
	}
	if logCount != 2 {
		t.Fatalf("app_logs backend count = %d, want 2", logCount)
	}
}

func TestBackendRoutesAuthAndRunaway(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	clk := testutil.NewClock()

	const appUUID = "018f0000-0000-7000-8000-000000000030"
	const deviceID = "018f0000-0000-7000-8000-0000000000d1"

	loopBundle, err := os.ReadFile(filepath.Join("wasm", "testdata", "loop.js"))
	if err != nil {
		t.Fatal(err)
	}
	helloBundle, err := os.ReadFile(filepath.Join("wasm", "testdata", "hello.js"))
	if err != nil {
		t.Fatal(err)
	}

	resolver := &fakeGenResolver{
		apps: map[string]*backend.AppInfo{
			appUUID: {UUID: appUUID, AppKey: "com.example.routes", Status: "active"},
		},
		gens: map[string]map[int64]*backend.GenerationMeta{
			appUUID: {
				1: {AppUUID: appUUID, Generation: 1, BackendKind: "wasm-js", BackendObject: "sha256:hello", RequestedCapabilities: []string{"backend"}},
				2: {AppUUID: appUUID, Generation: 2, BackendKind: "wasm-js", BackendObject: "sha256:loop", RequestedCapabilities: []string{"backend"}},
			},
		},
	}

	lim := backend.Limits{WallTime: 500 * time.Millisecond, MaxRequestBytes: 1024, MaxResponseBytes: 1024, MaxConcurrent: 4}
	mgr := backend.NewManager(backend.ManagerOptions{
		Apps:        resolver,
		Generations: resolver,
		Objects:     mapObjects{"sha256:hello": helloBundle, "sha256:loop": loopBundle},
		Drivers:     map[string]backend.Driver{"wasm-js": wasm.New(wasm.Options{Limits: lim})},
		Limits:      lim,
	})

	caps, err := permissions.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	permSvc := permissions.New(db, caps, nil, clk.Now)
	// Insert app row for FK on grants table.
	stamp := clk.Now().UTC().Format(time.RFC3339Nano)
	if _, err := db.Exec(`INSERT INTO apps (id, app_key, slug, display_name, status, created_at, updated_at) VALUES (?, 'com.example.routes', 'routes', 'Routes', 'active', ?, ?)`, appUUID, stamp, stamp); err != nil {
		t.Fatal(err)
	}

	var actor *httpx.Actor
	allowedGen := int64(1)
	deployed := true

	routes := backend.Routes(mgr, backend.RouteDeps{
		Authorizer: permSvc,
		DeviceGeneration: func(_ context.Context, dID, aID string) (int64, bool, error) {
			if deployed && dID == deviceID && aID == appUUID {
				return allowedGen, true, nil
			}
			return 0, false, nil
		},
		DevicePlatform: func(context.Context, string) (string, error) { return "watchos", nil },
	})

	mux := http.NewServeMux()
	for _, rt := range routes {
		route := rt
		mux.HandleFunc(route.Method+" /api/v1"+route.Pattern, func(w http.ResponseWriter, r *http.Request) {
			if actor != nil {
				r = r.WithContext(httpx.WithActor(r.Context(), actor))
			}
			if err := route.Handler(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		})
	}
	srv := httptest.NewServer(mux)
	defer srv.Close()

	doReq := func(method, path, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+"/api/v1"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// Anonymous -> 401
	actor = nil
	if resp := doReq("POST", "/apps/"+appUUID+"/backend/hi", `{}`); resp.StatusCode != 401 {
		t.Fatalf("anonymous status = %d, want 401", resp.StatusCode)
	}

	// Admin missing dev scope -> 403
	actor = &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"logs.read"}}
	if resp := doReq("POST", "/apps/"+appUUID+"/backend/hi", `{}`); resp.StatusCode != 403 {
		t.Fatalf("missing scope status = %d, want 403", resp.StatusCode)
	}

	// Device without grant -> 403
	actor = &httpx.Actor{Kind: httpx.ActorDevice, ID: deviceID}
	if resp := doReq("GET", "/apps/"+appUUID+"/backend/hi", ""); resp.StatusCode != 403 {
		t.Fatalf("device without grant status = %d, want 403", resp.StatusCode)
	}

	// Grant backend capability to app.
	if _, err := permSvc.Grant(ctx, appUUID, nil, "backend", "allow", nil, nil, "admin"); err != nil {
		t.Fatal(err)
	}

	// Device with disallowed generation -> 403
	if resp := doReq("GET", "/apps/"+appUUID+"/backend/hi?generation=2", ""); resp.StatusCode != 403 {
		t.Fatalf("device wrong generation status = %d, want 403", resp.StatusCode)
	}

	// Device with allowed generation -> 200
	if resp := doReq("GET", "/apps/"+appUUID+"/backend/hi?generation=1", ""); resp.StatusCode != 200 {
		t.Fatalf("device allowed generation status = %d, want 200", resp.StatusCode)
	}

	// Admin calls runaway generation 2 -> 504 TIMEOUT, then generation 1 still works!
	actor = &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"admin"}}
	resp := doReq("POST", "/apps/"+appUUID+"/backend/spin?generation=2", `{}`)
	defer resp.Body.Close()
	if resp.StatusCode != 504 {
		t.Fatalf("runaway status = %d, want 504", resp.StatusCode)
	}
	var errEnv struct {
		Error httpx.Problem `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&errEnv); err != nil || errEnv.Error.Code != httpx.CodeTimeout {
		t.Fatalf("runaway problem = %+v (%v)", errEnv, err)
	}

	if okResp := doReq("GET", "/apps/"+appUUID+"/backend/after?generation=1", ""); okResp.StatusCode != 200 {
		t.Fatalf("post-runaway recovery status = %d, want 200", okResp.StatusCode)
	}
}

func problemCode(t *testing.T, err error) string {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
	}
	return p.Code
}

type jobSpyDriver struct {
	spyDriver
	context backend.Context
	request backend.JobRequest
}

func (d *jobSpyDriver) InvokeJob(_ context.Context, ctx backend.Context, req backend.JobRequest) (json.RawMessage, error) {
	d.context, d.request = ctx, req
	return json.RawMessage(`{"ok":true}`), nil
}

func TestManagerRunJobPinnedGeneration(t *testing.T) {
	ctx := context.Background()
	const app = "app-job"
	resolver := &fakeGenResolver{apps: map[string]*backend.AppInfo{app: {UUID: app, Status: "active"}}, gens: map[string]map[int64]*backend.GenerationMeta{app: {1: {AppUUID: app, Generation: 1, BackendKind: "wasm-js", BackendObject: "one"}, 2: {AppUUID: app, Generation: 2, BackendKind: "wasm-js", BackendObject: "two"}, 3: {AppUUID: app, Generation: 3, BackendKind: "oci", BackendImage: "fake"}}}}
	driver := &jobSpyDriver{spyDriver: spyDriver{kind: "wasm-js"}}
	mgr := backend.NewManager(backend.ManagerOptions{Apps: resolver, Generations: resolver, Objects: mapObjects{"one": []byte("one"), "two": []byte("two")}, Drivers: map[string]backend.Driver{"wasm-js": driver, "oci": &spyDriver{kind: "oci"}}})
	got, err := mgr.RunJob(ctx, backend.JobInvocation{AppID: app, Generation: 1, DeviceID: "device", JobID: "job", Type: "research", Attempt: 2, Payload: json.RawMessage(`{"x":1}`)})
	if err != nil || string(got) != `{"ok":true}` {
		t.Fatalf("RunJob: %s %v", got, err)
	}
	if driver.context.Generation != 1 || driver.context.AppID != app || driver.context.DeviceID != "device" || driver.request.ID != "job" || driver.request.Type != "research" || driver.request.Attempt != 2 || string(driver.request.Payload) != `{"x":1}` {
		t.Fatalf("invocation: %+v %+v", driver.context, driver.request)
	}
	if len(driver.started) != 1 || driver.started[0] != app+":1" {
		t.Fatalf("started: %v", driver.started)
	}
	if _, err = mgr.RunJob(ctx, backend.JobInvocation{AppID: app, Generation: 99}); problemCode(t, err) != httpx.CodeNotFound {
		t.Fatalf("missing generation: %v", err)
	}
	if _, err = mgr.RunJob(ctx, backend.JobInvocation{AppID: app, Generation: 3}); problemCode(t, err) != httpx.CodeUnavailable {
		t.Fatalf("unsupported driver: %v", err)
	}
}
