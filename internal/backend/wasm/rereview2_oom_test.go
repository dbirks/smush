package wasm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/fastschema/qjs"
)

type rereview2LogSpy struct {
	mu    sync.Mutex
	lines []string
}

func (s *rereview2LogSpy) log(level, msg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, level+":"+msg)
}

func (s *rereview2LogSpy) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.lines...)
}

func newRereview2Driver(t *testing.T, memBytes int64, wallTime time.Duration, handlerSrc string) *Driver {
	t.Helper()
	lim := backend.DefaultLimits()
	lim.MemoryBytes = memBytes
	lim.WallTime = wallTime
	d := New(Options{Limits: lim})
	if err := d.Prepare(context.Background(), "app", 1, []byte(handlerSrc)); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(context.Background(), "app", 1); err != nil {
		t.Fatal(err)
	}
	return d
}

func assertProblemCode(t *testing.T, err error, code string, retryable bool, msgSubstr string) {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
	}
	if p.Code != code || p.Retryable != retryable || !strings.Contains(p.Message, msgSubstr) {
		t.Fatalf("got problem %+v (retryable=%v), want code=%s retryable=%v substr=%q", p, p.Retryable, code, retryable, msgSubstr)
	}
}

// TestRereview2ClosedFixes verifies SW-03, SW-10, SW-11, and SW-12 edge cases.
func TestRereview2ClosedFixes(t *testing.T) {
	bundle := `globalThis.__smushBackend = {
		handle: async (req, ctx) => {
			const m = req.path;
			if (m === "/jsnull-log") {
				const s = [];
				try {
					for (let i = 0; i < 1000000; i++) s.push({ a: i, b: "x".repeat(64) });
				} catch (e) {
					ctx.log("info", "after-oom");
					return { status: 200, body: "logged" };
				}
			}
			if (m === "/jsnull-db-delete") {
				const s = [];
				try {
					for (let i = 0; i < 1000000; i++) s.push({ a: i, b: "x".repeat(64) });
				} catch (e) {
					await ctx.db.delete("keep");
					return { status: 200, body: "deleted" };
				}
			}
			if (m === "/db-set-tojson-oom") {
				await ctx.db.set("k", { toJSON() { new ArrayBuffer(100 * 1024 * 1024); return 1; } });
				return { status: 200, body: "ok" };
			}
			if (m === "/log-tostring-oom") {
				ctx.log({ toString() { new ArrayBuffer(100 * 1024 * 1024); return "info"; } }, "msg");
				return { status: 200, body: "ok" };
			}
			if (m === "/headers-proxy-ownkeys-oom") {
				return { status: 200, headers: new Proxy({}, { ownKeys() { new ArrayBuffer(100 * 1024 * 1024); return []; } }) };
			}
			if (m === "/headers-proxy-get-oom") {
				return { status: 200, headers: new Proxy({ "x-a": "1" }, { get() { new ArrayBuffer(100 * 1024 * 1024); return "1"; } }) };
			}
			if (m === "/body-proxy-get-oom") {
				return { status: 200, body: new Proxy({ a: 1 }, { get() { new ArrayBuffer(100 * 1024 * 1024); return 1; } }) };
			}
			if (m === "/body-getter-catch-oom") {
				return {
					status: 200,
					body: {
						get a() {
							try { new ArrayBuffer(100 * 1024 * 1024); } catch (e) { return "caught"; }
							return "ok";
						}
					}
				};
			}
			if (m === "/status-getter-jsnull") {
				return {
					get status() {
						const s = [];
						for (let i = 0; i < 1000000; i++) s.push({ a: i, b: "x".repeat(64) });
						return 200;
					}
				};
			}
			return { status: 200, body: "default" };
		},
		jobs: {
			proxyOom: () => new Proxy({ a: 1 }, { get() { new ArrayBuffer(100 * 1024 * 1024); return 1; } }),
			getterOom: () => ({ get a() { new ArrayBuffer(100 * 1024 * 1024); return 1; } }),
		}
	};`

	d := newRereview2Driver(t, 4<<20, 5*time.Second, bundle)
	db := newRereviewMemDB()
	db.m["keep"] = json.RawMessage(`true`)
	logs := &rereview2LogSpy{}
	bctx := backend.Context{AppID: "app", DeviceID: "dev", Generation: 1, DB: db, Log: logs.log}

	for _, path := range []string{
		"/jsnull-log",
		"/jsnull-db-delete",
		"/db-set-tojson-oom",
		"/log-tostring-oom",
		"/headers-proxy-ownkeys-oom",
		"/headers-proxy-get-oom",
		"/body-proxy-get-oom",
		"/body-getter-catch-oom",
		"/status-getter-jsnull",
	} {
		t.Run("invoke"+path, func(t *testing.T) {
			_, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: path})
			assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		})
	}
	if len(logs.snapshot()) != 0 {
		t.Fatalf("unexpected log after OOM: %v", logs.snapshot())
	}
	if _, ok := db.m["keep"]; !ok {
		t.Fatalf("db.delete mutated DB after OOM")
	}
	if _, ok := db.m["k"]; ok {
		t.Fatalf("db.set mutated DB after toJSON OOM")
	}

	for _, jobType := range []string{"proxyOom", "getterOom"} {
		t.Run("job/"+jobType, func(t *testing.T) {
			_, err := d.InvokeJob(context.Background(), bctx, backend.JobRequest{
				ID: "j1", Type: jobType, Attempt: 1, Payload: json.RawMessage(`{}`),
			})
			assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		})
	}

	t.Run("await-oom-and-free", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		g, err := newGuestUnreported(ctx, guestConfig{denyDir: t.TempDir(), memoryBytes: 4 << 20})
		if err != nil {
			t.Fatal(err)
		}
		defer g.close()
		fn, err := g.eval("mkfn", `(async () => { await 0; new ArrayBuffer(100 * 1024 * 1024); })`)
		if err != nil {
			t.Fatal(err)
		}
		defer g.freeSafe(fn)
		undef := g.ctx.NewUndefined()
		defer g.freeSafe(undef)
		for i := 0; i < 5; i++ {
			pr, err := g.ctx.Invoke(fn, undef)
			if i == 0 {
				if err != nil {
					t.Fatal(err)
				}
				res, aerr := pr.Await()
				g.freeSafe(res)
				if !errors.Is(aerr, qjs.ErrOutOfMemory) {
					t.Fatalf("Await err = %v, want ErrOutOfMemory", aerr)
				}
				pr.Free()
			} else {
				g.freeSafe(pr)
				if !errors.Is(err, qjs.ErrOutOfMemory) {
					t.Fatalf("subsequent Invoke err = %v, want ErrOutOfMemory", err)
				}
			}
		}
	})
}

// TestRereview2Patch03StackAndMemory verifies iterator closing is skipped on OOM
// and repeated OOM unwinds do not leak wazero linear memory or trap on UAF.
func TestRereview2Patch03StackAndMemory(t *testing.T) {
	t.Run("iterator-return-skipped", func(t *testing.T) {
		logs := &rereview2LogSpy{}
		bundle := `globalThis.__smushBackend = {
			handle: async (req, ctx) => {
				const it = {
					[Symbol.iterator]() { return this; },
					next() { return { value: 1, done: false }; },
					return() { ctx.log("info", "iter-return-called"); return { done: true }; }
				};
				for (const x of it) {
					new ArrayBuffer(100 * 1024 * 1024);
				}
				return { status: 200, body: "ok" };
			}
		};`
		d := newRereview2Driver(t, 4<<20, 5*time.Second, bundle)
		_, err := d.Invoke(context.Background(), backend.Context{
			AppID: "app", DeviceID: "dev", Generation: 1, Log: logs.log,
		}, backend.Request{Method: "GET", Path: "/"})
		assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		if len(logs.snapshot()) != 0 {
			t.Fatalf("iterator.return() ran during OOM unwind: %v", logs.snapshot())
		}
	})

	t.Run("repeated-oom-same-guest-memory", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		g, err := newGuestUnreported(ctx, guestConfig{denyDir: t.TempDir(), memoryBytes: 4 << 20})
		if err != nil {
			t.Fatal(err)
		}
		defer g.close()

		memStart := g.rt.Mem().Size()
		script := `(() => {
			function outer(a) {
				let captured = { buf: new Uint8Array(1024) };
				const it = { [Symbol.iterator]() { return this; }, next() { return { value: 1, done: false }; }, return() { return { done: true }; } };
				try {
					for (const x of it) {
						(function inner() {
							let local = [captured, a, { k: "v" }];
							new ArrayBuffer(100 * 1024 * 1024);
							return local;
						})();
					}
				} catch (e) {
					return "caught";
				}
			}
			return outer(42);
		})()`
		for i := 0; i < 100; i++ {
			v, err := g.eval("oom-loop", script)
			g.freeSafe(v)
			if !errors.Is(err, qjs.ErrOutOfMemory) {
				t.Fatalf("iter %d: got err=%v, want ErrOutOfMemory", i, err)
			}
		}
		memEnd := g.rt.Mem().Size()
		t.Logf("wazero linear memory: start=%d end=%d (after 100 OOM unwinds)", memStart, memEnd)
		if memEnd > memStart*2 {
			t.Fatalf("excessive wazero memory growth: start=%d end=%d", memStart, memEnd)
		}
	})
}

// TestRereview2ClosedEnginePaths verifies engine paths that Patch 02 + Patch 03
// already close (generators, async generators, Promise reactions, FinalizationRegistry,
// Array.prototype.sort, Proxy traps, JSON.stringify getters, dynamic import()).
func TestRereview2ClosedEnginePaths(t *testing.T) {
	const wall = 5 * time.Second
	bundle := `globalThis.__smushBackend = {
		handle: async (req, ctx) => {
			const m = req.path;
			if (m === "/gen-try-catch") {
				function* gen() {
					try { yield 1; new ArrayBuffer(100 * 1024 * 1024); }
					catch (e) { while (true) {} }
				}
				const it = gen();
				it.next();
				it.next();
				return { status: 200, body: "ok" };
			}
			if (m === "/gen-throw-oom-catch") {
				function* gen() {
					try { yield 1; }
					catch (e) { new ArrayBuffer(100 * 1024 * 1024); }
				}
				const it = gen();
				it.next();
				try { it.throw(new Error("boom")); } catch (e) { while (true) {} }
				return { status: 200, body: "ok" };
			}
			if (m === "/gen-yield-star-oom") {
				function* inner() { new ArrayBuffer(100 * 1024 * 1024); yield 1; }
				function* outer() { try { yield* inner(); } catch (e) { while (true) {} } }
				const it = outer();
				it.next();
				return { status: 200, body: "ok" };
			}
			if (m === "/agen-catch-spin") {
				async function* ag() {
					await 0;
					new ArrayBuffer(100 * 1024 * 1024);
				}
				await ag().next().catch(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/agen-sync-catch-spin") {
				async function* ag() {
					new ArrayBuffer(100 * 1024 * 1024);
					yield 1;
				}
				await ag().next().catch(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/agen-for-await-try-catch") {
				async function* ag() { await 0; new ArrayBuffer(100 * 1024 * 1024); }
				try { for await (const x of ag()) {} } catch (e) { while (true) {} }
				return { status: 200, body: "ok" };
			}
			if (m === "/async-finally-spin") {
				await (async () => { await 0; new ArrayBuffer(100 * 1024 * 1024); })()
					.finally(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/new-promise-finally-spin") {
				await new Promise(() => { new ArrayBuffer(100 * 1024 * 1024); })
					.finally(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/new-promise-catch-spin") {
				await new Promise(() => { new ArrayBuffer(100 * 1024 * 1024); })
					.catch(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/promise-try-catch-spin") {
				await Promise.try(() => { new ArrayBuffer(100 * 1024 * 1024); })
					.catch(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/promise-all-iter-catch-spin") {
				const badIter = { [Symbol.iterator]() { return { next() { new ArrayBuffer(100 * 1024 * 1024); } }; } };
				await Promise.all(badIter).catch(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/promise-race-iter-catch-spin") {
				const badIter = { [Symbol.iterator]() { return { next() { new ArrayBuffer(100 * 1024 * 1024); } }; } };
				await Promise.race(badIter).catch(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/promise-thenable-catch-spin") {
				await Promise.resolve({ then() { new ArrayBuffer(100 * 1024 * 1024); } })
					.catch(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			if (m === "/finalization-registry") {
				const fr = new FinalizationRegistry(() => {
					ctx.log("info", "finrec-ran");
					while (true) {}
				});
				(() => {
					const obj = {};
					fr.register(obj, "held");
				})();
				try { new ArrayBuffer(100 * 1024 * 1024); } catch (e) {}
				await 0;
				return { status: 200, body: "ok" };
			}
			if (m === "/array-sort-try-catch") {
				try {
					[1, 2, 3].sort(() => { new ArrayBuffer(100 * 1024 * 1024); return 0; });
				} catch (e) {
					while (true) {}
				}
				return { status: 200, body: "ok" };
			}
			if (m === "/proxy-get-try-catch") {
				const p = new Proxy({}, { get() { new ArrayBuffer(100 * 1024 * 1024); return 1; } });
				try { return { status: 200, body: p.a }; } catch (e) { while (true) {} }
			}
			if (m === "/json-getter-spin") {
				return {
					status: 200,
					body: {
						get a() { new ArrayBuffer(100 * 1024 * 1024); return 1; },
						get b() { while (true) {} return 2; }
					}
				};
			}
			if (m === "/dynamic-import-catch-spin") {
				await import({ toString() { new ArrayBuffer(100 * 1024 * 1024); return "x"; } })
					.catch(() => { while (true) {} });
				return { status: 200, body: "ok" };
			}
			return { status: 200, body: "default" };
		}
	};`

	d := newRereview2Driver(t, 4<<20, wall, bundle)
	logs := &rereview2LogSpy{}
	bctx := backend.Context{AppID: "app", DeviceID: "dev", Generation: 1, Log: logs.log}

	for _, path := range []string{
		"/gen-try-catch",
		"/gen-throw-oom-catch",
		"/gen-yield-star-oom",
		"/agen-catch-spin",
		"/agen-sync-catch-spin",
		"/agen-for-await-try-catch",
		"/async-finally-spin",
		"/new-promise-finally-spin",
		"/new-promise-catch-spin",
		"/promise-try-catch-spin",
		"/promise-all-iter-catch-spin",
		"/promise-race-iter-catch-spin",
		"/promise-thenable-catch-spin",
		"/finalization-registry",
		"/array-sort-try-catch",
		"/proxy-get-try-catch",
		"/json-getter-spin",
		"/dynamic-import-catch-spin",
	} {
		t.Run(path, func(t *testing.T) {
			_, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: path})
			assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		})
	}
	if len(logs.snapshot()) != 0 {
		t.Fatalf("unexpected log: %v", logs.snapshot())
	}
}

type rereview2GetOnlyDB struct {
	rereviewMemDB
	getCalls  int
	listCalls int
}

func (d *rereview2GetOnlyDB) Get(ctx context.Context, k string) (json.RawMessage, bool, error) {
	d.mu.Lock()
	d.getCalls++
	d.mu.Unlock()
	return d.rereviewMemDB.Get(ctx, k)
}

func (d *rereview2GetOnlyDB) List(ctx context.Context, prefix string, limit int) ([]string, error) {
	d.mu.Lock()
	d.listCalls++
	d.mu.Unlock()
	return d.rereviewMemDB.List(ctx, prefix, limit)
}

// TestRereview2OpenFindings exercises the synchronous OOM paths and host boundaries.
func TestRereview2OpenFindings(t *testing.T) {
	const wall = 5 * time.Second
	bundle := `globalThis.__smushBackend = {
		handle: async (req, ctx) => {
			const m = req.path;
			if (m === "/console-log-swallow-spin") {
				console.log({ toString() { new ArrayBuffer(100 * 1024 * 1024); return "x"; } });
				while (true) {}
			}
			if (m === "/reflect-define-typedarray-spin") {
				Reflect.defineProperty(new Float64Array(1), 0, {
					value: { valueOf() { new ArrayBuffer(100 * 1024 * 1024); return 1; } }
				});
				while (true) {}
			}
			if (m === "/disposable-stack-spin") {
				const ds = new DisposableStack();
				ds.defer(() => { while (true) {} });
				ds.defer(() => { new ArrayBuffer(100 * 1024 * 1024); });
				ds.dispose();
				return { status: 200, body: "ok" };
			}
			if (m === "/using-dispose-spin") {
				{
					using outer = { [Symbol.dispose]() { while (true) {} } };
					using inner = { [Symbol.dispose]() { new ArrayBuffer(100 * 1024 * 1024); } };
				}
				return { status: 200, body: "ok" };
			}
			if (m === "/iterator-close-array-from-spin") {
				const it = {
					[Symbol.iterator]() { return this; },
					next() { return { value: 1, done: false }; },
					return() { while (true) {} }
				};
				Array.from(it, () => { new ArrayBuffer(100 * 1024 * 1024); });
				return { status: 200, body: "ok" };
			}
			if (m === "/prepare-stack-trace-spin") {
				Error.prepareStackTrace = () => { while (true) {} };
				new ArrayBuffer(100 * 1024 * 1024);
				return { status: 200, body: "ok" };
			}
			if (m === "/custom-promise-try-spin") {
				class SyncRejectPromise {
					constructor(exec) { exec(() => {}, () => { while (true) {} }); }
				}
				Promise.try.call(SyncRejectPromise, () => { new ArrayBuffer(100 * 1024 * 1024); });
				return { status: 200, body: "ok" };
			}
			if (m === "/console-log-then-db-set") {
				console.log({ toString() { new ArrayBuffer(100 * 1024 * 1024); return "x"; } });
				await ctx.db.set("after_swallow", { ok: true });
				return { status: 200, body: "db-mutated" };
			}
			if (m === "/db-get-after-swallow") {
				await ctx.db.get({
					toString() {
						Reflect.defineProperty(new Float64Array(1), 0, {
							value: { valueOf() { new ArrayBuffer(100 * 1024 * 1024); return 1; } }
						});
						return "probe_key";
					}
				});
				return { status: 200, body: "ok" };
			}
			if (m === "/db-list-after-swallow") {
				await ctx.db.list({ toString() {
					Reflect.defineProperty(new Float64Array(1), 0, {
						value: { valueOf() { new ArrayBuffer(100 * 1024 * 1024); return 1; } }
					});
					return "probe_prefix";
				} });
				return { status: 200, body: "ok" };
			}
			if (m === "/host-log-strarg-catch-spin") {
				try {
					ctx.log({ toString() { new ArrayBuffer(100 * 1024 * 1024); return "info"; } }, "x");
				} catch (e) {
					while (true) {}
				}
				return { status: 200, body: "ok" };
			}
			if (m === "/host-dbset-strarg-catch-spin") {
				try {
					await ctx.db.set({ toString() { new ArrayBuffer(100 * 1024 * 1024); return "k"; } }, 1);
				} catch (e) {
					while (true) {}
				}
				return { status: 200, body: "ok" };
			}
			return { status: 200, body: "default" };
		},
		jobs: {
			consoleLogSwallowSpin: () => {
				console.log({ toString() { new ArrayBuffer(100 * 1024 * 1024); return "x"; } });
				while (true) {}
			},
			reflectDefineTypedArraySpin: () => {
				Reflect.defineProperty(new Float64Array(1), 0, {
					value: { valueOf() { new ArrayBuffer(100 * 1024 * 1024); return 1; } }
				});
				while (true) {}
			},
			iteratorCloseSpin: () => {
				const it = {
					[Symbol.iterator]() { return this; },
					next() { return { value: 1, done: false }; },
					return() { while (true) {} }
				};
				Array.from(it, () => { new ArrayBuffer(100 * 1024 * 1024); });
				return "ok";
			},
		}
	};`

	d := newRereview2Driver(t, 4<<20, wall, bundle)
	db := &rereview2GetOnlyDB{rereviewMemDB: *newRereviewMemDB()}
	bctx := backend.Context{AppID: "app", DeviceID: "dev", Generation: 1, DB: db}

	// Patch 04 prevents synchronous engine callbacks after OOM.
	for _, path := range []string{
		"/console-log-swallow-spin",
		"/reflect-define-typedarray-spin",
		"/disposable-stack-spin",
		"/using-dispose-spin",
		"/iterator-close-array-from-spin",
		"/prepare-stack-trace-spin",
		"/custom-promise-try-spin",
	} {
		t.Run("sw20/invoke"+path, func(t *testing.T) {
			if fmt.Sprintf("%x", sha256.Sum256(QuickJSWasmBytes())) == "95a02d92da1131056a49dc4ddb320bc26362465e5ace94df717853cfe925e753" {
				t.Skip("needs engine patch 04 (rebuilt qjs.wasm)")
			}
			_, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: path})
			assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		})
	}
	for _, jt := range []string{"consoleLogSwallowSpin", "reflectDefineTypedArraySpin", "iteratorCloseSpin"} {
		t.Run("sw20/job/"+jt, func(t *testing.T) {
			if fmt.Sprintf("%x", sha256.Sum256(QuickJSWasmBytes())) == "95a02d92da1131056a49dc4ddb320bc26362465e5ace94df717853cfe925e753" {
				t.Skip("needs engine patch 04 (rebuilt qjs.wasm)")
			}
			_, err := d.InvokeJob(context.Background(), bctx, backend.JobRequest{
				ID: "j1", Type: jt, Attempt: 1, Payload: json.RawMessage(`{}`),
			})
			assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		})
	}

	// Verify DB mutations are still blocked even after synchronous OOM swallow.
	t.Run("sw20/db-set-still-blocked", func(t *testing.T) {
		_, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: "/console-log-then-db-set"})
		assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		if len(db.m) != 0 {
			t.Fatalf("DB mutated after OOM swallow: %v", db.m)
		}
	})

	// QJS-SW-21: argument conversion must not dispatch a read after OOM.
	t.Run("sw21/db-get-after-strarg-oom", func(t *testing.T) {
		before := db.getCalls
		_, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: "/db-get-after-swallow"})
		assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		if db.getCalls != before {
			t.Fatalf("db.get ran after strArg OOM, getCalls=%d->%d", before, db.getCalls)
		}
	})
	t.Run("sw21/db-list-after-strarg-oom", func(t *testing.T) {
		before := db.listCalls
		_, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: "/db-list-after-swallow"})
		assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
		if db.listCalls != before {
			t.Fatalf("db.list ran after strArg OOM, listCalls=%d->%d", before, db.listCalls)
		}
	})

	// QJS-SW-22 (Low): Handle.String() -> Context.Exception() -> TakeOutOfMemory() clears rt->smush_out_of_memory in C
	// while latching c.outOfMemory in Go; if OOM occurs inside host strArg(), try/catch catches the resulting Error
	// and can burn the full wall-time budget (overall Invoke still ends as OOM thanks to Go latch).
	for _, path := range []string{"/host-log-strarg-catch-spin", "/host-dbset-strarg-catch-spin"} {
		t.Run("sw22"+path, func(t *testing.T) {
			start := time.Now()
			_, err := d.Invoke(context.Background(), bctx, backend.Request{Method: "GET", Path: path})
			elapsed := time.Since(start)
			assertProblemCode(t, err, httpx.CodeInternal, false, "sandbox out of memory")
			if elapsed < wall/2 {
				t.Fatalf("expected catch-spin to burn wall budget (%v), elapsed=%v", wall, elapsed)
			}
		})
	}
}
