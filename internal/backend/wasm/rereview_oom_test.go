package wasm

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/fastschema/qjs"
)

type rereviewMemDB struct {
	mu sync.Mutex
	m  map[string]json.RawMessage
}

func newRereviewMemDB() *rereviewMemDB { return &rereviewMemDB{m: map[string]json.RawMessage{}} }

func (d *rereviewMemDB) Get(_ context.Context, k string) (json.RawMessage, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.m[k]
	return v, ok, nil
}
func (d *rereviewMemDB) Set(_ context.Context, k string, v json.RawMessage) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.m[k] = v
	return nil
}
func (d *rereviewMemDB) Delete(_ context.Context, k string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.m, k)
	return nil
}
func (d *rereviewMemDB) List(_ context.Context, _ string, _ int) ([]string, error) { return nil, nil }

func newRereviewDriver(t *testing.T, memBytes int64, wallTime time.Duration) *Driver {
	t.Helper()
	lim := backend.DefaultLimits()
	lim.MemoryBytes = memBytes
	lim.WallTime = wallTime
	d := New(Options{Limits: lim})
	bundle := []byte(`globalThis.__smushBackend = {
		handle: async (req, ctx) => {
			const mode = req.path;
			if (mode === "/async-oom-after-await") {
				await 0;
				return { status: 200, body: new ArrayBuffer(100 * 1024 * 1024) };
			}
			if (mode === "/detached-oom") {
				Promise.resolve().then(() => new ArrayBuffer(100 * 1024 * 1024));
				await 0;
				return { status: 200, body: "ok" };
			}
			if (mode === "/sync-detached-oom") {
				Promise.resolve().then(() => new ArrayBuffer(100 * 1024 * 1024));
				return { status: 200, body: "ok" };
			}
			if (mode === "/forged-error") {
				throw new Error("out of memory");
			}
			if (mode === "/forged-internal-error") {
				throw new InternalError("out of memory");
			}
			if (mode === "/forged-reject") {
				return Promise.reject("out of memory");
			}
			if (mode === "/oom-finally") {
				try { throw new Error("x"); } finally { new ArrayBuffer(100 * 1024 * 1024); }
			}
			if (mode === "/oom-rejection-handler") {
				await Promise.reject(1).catch(() => new ArrayBuffer(100 * 1024 * 1024));
				return { status: 200, body: "ok" };
			}
			if (mode === "/oom-detached-rejection-handler") {
				Promise.reject(1).catch(() => new ArrayBuffer(100 * 1024 * 1024));
				await 0;
				return { status: 200, body: "ok" };
			}
			if (mode === "/oom-tojson") {
				return { status: 200, body: { toJSON() { new ArrayBuffer(100 * 1024 * 1024); return 1; } } };
			}
			if (mode === "/oom-status-getter") {
				return { get status() { new ArrayBuffer(100 * 1024 * 1024); return 200; }, body: "ok" };
			}
			if (mode === "/oom-body-getter") {
				return { status: 200, get body() { new ArrayBuffer(100 * 1024 * 1024); return "ok"; } };
			}
			if (mode === "/oom-headers-getter-nobody") {
				return { status: 200, headers: { get "x-foo"() { new ArrayBuffer(100 * 1024 * 1024); return "bar"; } } };
			}
			if (mode === "/oom-jsnull-catch-return") {
				const small = [];
				try {
					for (let i = 0; i < 1000000; i++) {
						small.push({ a: i, b: "x".repeat(64) });
					}
				} catch (e) {
					return { status: 200, body: { caughtIsNull: e === null } };
				}
				return { status: 200, body: "no-oom" };
			}
			if (mode === "/oom-jsnull-catch-db") {
				const small = [];
				try {
					for (let i = 0; i < 1000000; i++) {
						small.push({ a: i, b: "x".repeat(64) });
					}
				} catch (e) {
					if (e === null) {
						small.length = 0;
						await ctx.db.set("after_oom", { caughtNull: true });
						return { status: 200, body: "db-mutated" };
					}
				}
				return { status: 200, body: "no-oom" };
			}
			if (mode === "/oom-jsnull-catch-loop") {
				const small = [];
				try {
					for (let i = 0; i < 1000000; i++) {
						small.push({ a: i, b: "x".repeat(64) });
					}
				} catch (e) {
					if (e === null) {
						while (true) {}
					}
				}
				return { status: 200, body: "no-oom" };
			}
			return { status: 200, body: "default" };
		},
		jobs: {
			asyncOomAfterAwait: async () => {
				await 0;
				return new ArrayBuffer(100 * 1024 * 1024);
			},
			syncOom: () => new ArrayBuffer(100 * 1024 * 1024),
			detachedOom: async () => {
				Promise.resolve().then(() => new ArrayBuffer(100 * 1024 * 1024));
				await 0;
				return "ok";
			},
			forgedOom: () => { throw new Error("out of memory"); },
			toJsonOom: () => ({ toJSON() { new ArrayBuffer(100 * 1024 * 1024); return 1; } }),
			jsNullCatchLoop: () => {
				const small = [];
				try {
					for (let i = 0; i < 1000000; i++) {
						small.push({ a: i, b: "x".repeat(64) });
					}
				} catch (e) {
					if (e === null) {
						while (true) {}
					}
				}
				return "ok";
			},
		}
	};`)
	if err := d.Prepare(context.Background(), "app", 1, bundle); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background(), "app", 1); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestRereviewSW01To05ClosedCases(t *testing.T) {
	d := newRereviewDriver(t, 4<<20, 3*time.Second)
	bctx := backend.Context{AppID: "app", DeviceID: "dev", Generation: 1}

	for _, tc := range []struct {
		path    string
		wantOOM bool
	}{
		{"/async-oom-after-await", true},
		{"/detached-oom", true},
		{"/sync-detached-oom", true},
		{"/oom-finally", true},
		{"/oom-rejection-handler", true},
		{"/oom-detached-rejection-handler", true},
		{"/oom-tojson", true},
		{"/oom-jsnull-catch-return", true},
		{"/forged-error", false},
		{"/forged-internal-error", false},
		{"/forged-reject", false},
	} {
		t.Run("invoke"+tc.path, func(t *testing.T) {
			resp, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: tc.path})
			if err == nil {
				t.Fatalf("expected error, got resp=%+v", resp)
			}
			var p *httpx.Problem
			if !errors.As(err, &p) {
				t.Fatalf("expected Problem, got %T: %v", err, err)
			}
			isOOM := strings.Contains(p.Message, "sandbox out of memory")
			if isOOM != tc.wantOOM {
				t.Fatalf("path %s: got problem %+v (isOOM=%v), wantOOM=%v", tc.path, p, isOOM, tc.wantOOM)
			}
			if p.Code != httpx.CodeInternal || p.Retryable {
				t.Fatalf("path %s: unexpected problem %+v", tc.path, p)
			}
		})
	}

	for _, tc := range []struct {
		typ     string
		wantOOM bool
	}{
		{"asyncOomAfterAwait", true},
		{"syncOom", true},
		{"detachedOom", true},
		{"toJsonOom", true},
		{"forgedOom", false},
	} {
		t.Run("job/"+tc.typ, func(t *testing.T) {
			res, err := d.InvokeJob(context.Background(), bctx, backend.JobRequest{
				ID: "j1", Type: tc.typ, Attempt: 1, Payload: json.RawMessage(`{}`),
			})
			if err == nil {
				t.Fatalf("expected error, got %s", res)
			}
			var p *httpx.Problem
			if !errors.As(err, &p) {
				t.Fatalf("expected Problem, got %T: %v", err, err)
			}
			isOOM := strings.Contains(p.Message, "sandbox out of memory")
			if isOOM != tc.wantOOM {
				t.Fatalf("job %s: got %+v (isOOM=%v), wantOOM=%v", tc.typ, p, isOOM, tc.wantOOM)
			}
			if tc.wantOOM && p.Retryable {
				t.Fatalf("job %s: OOM was retryable: %+v", tc.typ, p)
			}
		})
	}

	for _, tc := range []struct {
		name string
		opts []qjs.EvalOptionFunc
		code string
	}{
		{"global-async-jsnull", nil, `(async () => { await 0; const s = []; for (let i = 0; i < 1000000; i++) s.push({a:i, b:"x".repeat(64)}); })()`},
		{"module-async-oom", []qjs.EvalOptionFunc{qjs.TypeModule()}, `await 0; new ArrayBuffer(100 * 1024 * 1024);`},
		{"module-async-jsnull", []qjs.EvalOptionFunc{qjs.TypeModule()}, `await 0; const s = []; for (let i = 0; i < 1000000; i++) s.push({a:i, b:"x".repeat(64)});`},
		{"flag-async-oom", []qjs.EvalOptionFunc{qjs.FlagAsync()}, `await 0; new ArrayBuffer(100 * 1024 * 1024);`},
		{"flag-async-jsnull", []qjs.EvalOptionFunc{qjs.FlagAsync()}, `await 0; const s = []; for (let i = 0; i < 1000000; i++) s.push({a:i, b:"x".repeat(64)});`},
	} {
		t.Run("patch02/"+tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			g, err := newGuestUnreported(ctx, guestConfig{denyDir: t.TempDir(), memoryBytes: 4 << 20})
			if err != nil {
				t.Fatal(err)
			}
			defer g.close()
			opts := append(tc.opts, qjs.Code(tc.code))
			v, err := g.ctx.Eval("probe.js", opts...)
			g.freeSafe(v)
			if !errors.Is(err, qjs.ErrOutOfMemory) {
				t.Fatalf("%s: got err=%v, want ErrOutOfMemory", tc.name, err)
			}
		})
	}
}

// TestRereviewOpenRegressionProbes records current behavior of open SW-03 /
// newly discovered QJS-SW-10..12 issues so the suite stays green while
// preserving reproducible evidence.
func TestRereviewOpenRegressionProbes(t *testing.T) {
	d := newRereviewDriver(t, 4<<20, 1*time.Second)
	db := newRereviewMemDB()
	bctx := backend.Context{AppID: "app", DeviceID: "dev", Generation: 1, DB: db}

	// QJS-SW-10: catchable JS_NULL + Context.Invoke(TakeOutOfMemory) in db.set hides OOM as 200 OK and mutates AppDB.
	resp, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: "/oom-jsnull-catch-db"})
	if err != nil || resp == nil || resp.Status != 200 || string(db.m["after_oom"]) != `{"caughtNull":true}` {
		t.Fatalf("unexpected /oom-jsnull-catch-db result: resp=%+v err=%v db=%v", resp, err, db.m)
	}

	// QJS-SW-03 / QJS-SW-10: catchable JS_NULL + while(true){} maps to TIMEOUT (Retryable: true).
	_, err = d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: "/oom-jsnull-catch-loop"})
	var p *httpx.Problem
	if !errors.As(err, &p) || p.Code != httpx.CodeTimeout || !p.Retryable {
		t.Fatalf("unexpected /oom-jsnull-catch-loop result: %v", err)
	}
	_, err = d.InvokeJob(context.Background(), bctx, backend.JobRequest{
		ID: "j-loop", Type: "jsNullCatchLoop", Attempt: 1, Payload: json.RawMessage(`{}`),
	})
	if !errors.As(err, &p) || p.Code != httpx.CodeTimeout || !p.Retryable {
		t.Fatalf("unexpected InvokeJob jsNullCatchLoop result: %v", err)
	}

	// QJS-SW-11: extractResponse getters bypass TakeOutOfMemory; headers getter without body returns 200 OK.
	resp, err = d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: "/oom-headers-getter-nobody"})
	if err != nil || resp == nil || resp.Status != 200 {
		t.Fatalf("unexpected /oom-headers-getter-nobody result: resp=%+v err=%v", resp, err)
	}

	// QJS-SW-12: Value.Await() passes v.Raw() without cloning, so freeing v afterwards double-frees obj.
	t.Run("await-double-free", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		g, err := newGuestUnreported(ctx, guestConfig{denyDir: t.TempDir(), memoryBytes: 8 << 20})
		if err != nil {
			t.Fatal(err)
		}
		fn, err := g.eval("mkfn", `(async () => { await 0; return 42; })`)
		if err != nil {
			g.close()
			t.Fatal(err)
		}
		undef := g.ctx.NewUndefined()
		pr, err := g.ctx.Invoke(fn, undef)
		g.freeSafe(fn)
		g.freeSafe(undef)
		if err != nil {
			g.close()
			t.Fatal(err)
		}
		res, err := pr.Await()
		if err != nil {
			g.close()
			t.Fatal(err)
		}
		g.freeSafe(res)
		var panicked any
		func() {
			defer func() { panicked = recover() }()
			pr.Free()
		}()
		if panicked == nil {
			g.close()
			t.Fatal("expected pr.Free() after pr.Await() to panic on double-free")
		}
		// Skip g.rt.Close() on the intentionally double-freed runtime; close module safely.
		defer func() { _ = recover() }()
		g.rt.Close()
	})
}
