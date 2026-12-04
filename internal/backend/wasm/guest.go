package wasm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/fastschema/qjs"
)

// qjsStackCap is the QuickJS stack size limit (bytes) for one guest. Deep
// recursion throws a stack error instead of growing linear memory without
// bound (BE-02: QuickJS heap/stack limits).
const qjsStackCap = 4 << 20

// guest is one throwaway QuickJS sandbox. A fresh guest is created per
// invocation (BE-02: no state across requests); the underlying WASM module
// is compiled once per process by fastschema/qjs and only re-instantiated
// here.
type guest struct {
	rt            *qjs.Runtime
	ctx           *qjs.Context
	callCtx       context.Context
	memLimit      int64
	dead          bool // a wasm call faulted (deadline/exit/trap): no more qjs calls
	out           *bytes.Buffer
	jsonStringify *qjs.Value
}

// guestConfig carries the per-invocation inputs for newGuest.
type guestConfig struct {
	denyDir     string // WASI filesystem root: a nonexistent path (see newDriver)
	memoryBytes int64  // QuickJS heap cap
	out         io.Writer
	log         *slog.Logger // engine identity log target; nil means slog.Default()
}

// newGuest instantiates a fresh guest. ctx is the wall-clock budget for the
// whole invocation: qjs passes it to every WASM call and wazero
// (WithCloseOnContextDone) closes the module when it expires — that is what
// terminates infinite loops (BE-02: context-cancellation close behavior).
// CloseOnContextDone must be true on the FIRST qjs.New of the process because
// fastschema/qjs caches the wazero runtime config on first use; every call
// site here passes true.
func newGuest(ctx context.Context, cfg guestConfig) (*guest, error) {
	warmEngine(cfg)
	g, err := newGuestUnreported(ctx, cfg)
	if err != nil {
		return nil, err
	}
	// First guest of the process: log which engine module was just loaded
	// (engine.go). Non-blocking on every later call (sync.Once).
	reportEngine(cfg.log, cfg)
	return g, nil
}

var warmOnce sync.Once

// warmEngine compiles the QuickJS wasm module once per process with no
// deadline. fastschema/qjs compiles lazily inside the first qjs.New, so
// without this the one-off compile (seconds under -race or on a slow CI
// runner) is charged to whichever request happens to run first and can blow
// its validate/invoke wall-time budget. Per-invocation budgets then cover only
// instantiation and guest execution. CloseOnContextDone stays true here: qjs
// caches the runtime config from this first call (see newGuest).
func warmEngine(cfg guestConfig) {
	warmOnce.Do(func() {
		g, err := newGuestUnreported(context.Background(), guestConfig{denyDir: cfg.denyDir, memoryBytes: 4 << 20})
		if err == nil {
			g.close()
		}
	})
}

// newGuestUnreported is newGuest without the one-off engine identity report,
// so probeEngineVersion can instantiate its own throwaway guest recursively.
func newGuestUnreported(ctx context.Context, cfg guestConfig) (*guest, error) {
	stdout := io.Discard
	if cfg.out != nil {
		stdout = cfg.out
	}
	rt, err := qjs.New(qjs.Option{
		Context:            ctx,
		QuickJSWasmBytes:   QuickJSWasmBytes(),
		CWD:                cfg.denyDir,
		CloseOnContextDone: true,
		MemoryLimit:        int(cfg.memoryBytes),
		MaxStackSize:       qjsStackCap,
		Stdout:             stdout,
		Stderr:             stdout,
	})
	if err != nil {
		return nil, err
	}
	return &guest{rt: rt, ctx: rt.Context(), callCtx: ctx, memLimit: cfg.memoryBytes, out: bytes.NewBuffer(nil)}, nil
}

// panicErr converts a recovered panic from a qjs call. NOTE: recover() must
// be called directly by the deferred closure (not from a helper), so every
// qjs call site uses:
//
//	defer func() {
//		if r := recover(); r != nil {
//			err = g.panicErr("what", r)
//		}
//	}()
//
// fastschema/qjs PANICS (with an embedded Go stack) when a WASM call fails —
// module closed by the deadline, proc_exit, wasm trap — so every qjs call
// site funnels through this to keep host stacks out of client-visible
// errors.
func (g *guest) panicErr(what string, r any) error {
	// A trap may leave the module callable; a closed module will panic here.
	if g.takeOOMSafe() {
		g.dead = true
		return classifyGuestError(what, qjs.ErrOutOfMemory, g.memLimit)
	}
	g.dead = true // the module is closed/dead: further qjs calls panic
	return classifyGuestFault(what, fmt.Sprintf("%v", r), g.memLimit)
}

// takeOOMSafe handles modules already closed by wazero on cancellation.
func (g *guest) takeOOMSafe() (oom bool) {
	defer func() { _ = recover() }()
	return g.ctx.TakeOutOfMemory()
}

// freeSafe releases a value unless the guest has faulted; a Free after a
// fault would itself panic (the module is closed).
func (g *guest) freeSafe(v *qjs.Value) {
	if g == nil || v == nil || g.dead {
		return
	}
	defer func() { _ = recover() }()
	v.Free()
}

// cleanupSafe runs a qjs cleanup op only while the guest is alive.
func (g *guest) cleanupSafe(op func()) {
	if g == nil || g.dead {
		return
	}
	defer func() { _ = recover() }()
	op()
}

// eval runs one top-level expression (panics-recoverably). QJS_Eval pumps
// the JS event loop itself: if the expression's value is a promise (an async
// handle(...) call), it awaits it and the returned value is already settled.
func (g *guest) eval(what, code string) (v *qjs.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = g.panicErr(what, r)
		}
	}()
	return g.ctx.Eval(what+".js", qjs.Code(code))
}

// evalBytes is like eval but runs precompiled QuickJS bytecode.
func (g *guest) evalBytes(what string, bc []byte) (v *qjs.Value, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = g.panicErr(what, r)
		}
	}()
	return g.ctx.Eval(what+".js", qjs.Bytecode(bc))
}

// close releases the guest and must never panic: after a deadline close the
// QuickJS runtime is already dead and qjs's own cleanup calls panic.
func (g *guest) close() {
	if g == nil || g.rt == nil {
		return
	}
	g.freeSafe(g.jsonStringify)
	g.jsonStringify = nil
	defer func() { _ = recover() }()
	g.rt.Close()
}

// lockdown strips the host globals fastschema/qjs exposes by default (C code
// js_set_global_objs): the qjs:std / qjs:os / qjs:bjson module namespaces
// (file, env, exit access) and the timer globals. Dynamic
// import("qjs:os"/"qjs:std"/"qjs:bjson") still resolves — the modules are
// registered inside the WASM engine and cannot be unregistered (ADR-0002
// gap); the deny-dir WASI mount keeps those imports unable to touch host
// data.
const lockdownScript = `(() => {
	const before = {};
	for (const k of ["std","os","bjson","navigator","setTimeout","setInterval","clearTimeout","clearInterval"]) {
		before[k] = typeof globalThis[k];
		delete globalThis[k];
	}
	return JSON.stringify(before);
})()`

func (g *guest) lockdown() error {
	// Capture native JSON.stringify before user code runs so guest bundles
	// cannot spoof globalThis.JSON, and so Go avoids qjs.Value.JSONStringify
	// (which has a use-after-free in fastschema/qjs v0.0.6 QJS_JSONStringify).
	jsonObj := g.ctx.Global().GetPropertyStr("JSON")
	if jsonObj != nil {
		g.jsonStringify = jsonObj.GetPropertyStr("stringify")
		g.freeSafe(jsonObj)
	}
	v, err := g.eval("lockdown", lockdownScript)
	if err != nil {
		return err
	}
	g.freeSafe(v)
	return nil
}

// installHost exposes the host API to the guest as the only capability
// surface: smush.db.{get,set,delete,list} (async, backed by AppDB) and
// smush.log(level, msg). qjs SetFunc/SetAsyncFunc attach only to the global
// object, so each function is registered under a private name, moved onto
// the smush object, and the global name deleted.
func (g *guest) installHost(bctx backend.Context, onLog func(level, msg string)) error {
	global := g.ctx.Global()
	c := g.ctx
	dbCtx := g.callCtx

	smush := c.NewObject()
	db := c.NewObject()

	attach := func(target *qjs.Value, name string, async func(this *qjs.This)) {
		tmp := "__smush_host_" + name
		c.SetAsyncFunc(tmp, func(this *qjs.This) {
			if g.takeOOMSafe() {
				rejectErr(c, this, qjs.ErrOutOfMemory)
				return
			}
			async(this)
		})
		val := global.GetPropertyStr(tmp)
		target.SetPropertyStr(name, val)
		global.DeleteProperty(tmp)
	}

	if bctx.DB != nil {
		dbh := bctx.DB
		attach(db, "get", func(this *qjs.This) {
			key := strArg(c, this.Args(), 0)
			if g.takeOOMSafe() {
				rejectErr(c, this, qjs.ErrOutOfMemory)
				return
			}
			v, found, err := dbh.Get(dbCtx, key)
			if err != nil {
				rejectErr(c, this, err)
				return
			}
			if !found {
				resolveVal(c, this, c.NewNull())
				return
			}
			resolveVal(c, this, c.ParseJSON(string(v)))
		})
		attach(db, "set", func(this *qjs.This) {
			key := strArg(c, this.Args(), 0)
			raw, ok := g.jsonArg(this.Args(), 1)
			if !ok {
				rejectErr(c, this, fmt.Errorf("smush.db.set: value must be JSON-serializable"))
				return
			}
			if g.takeOOMSafe() {
				rejectErr(c, this, qjs.ErrOutOfMemory)
				return
			}
			if err := dbh.Set(dbCtx, key, raw); err != nil {
				rejectErr(c, this, err)
				return
			}
			resolveVal(c, this, c.NewUndefined())
		})
		attach(db, "delete", func(this *qjs.This) {
			key := strArg(c, this.Args(), 0)
			if g.takeOOMSafe() {
				rejectErr(c, this, qjs.ErrOutOfMemory)
				return
			}
			if err := dbh.Delete(dbCtx, key); err != nil {
				rejectErr(c, this, err)
				return
			}
			resolveVal(c, this, c.NewUndefined())
		})
		attach(db, "list", func(this *qjs.This) {
			prefix := strArg(c, this.Args(), 0)
			if g.takeOOMSafe() {
				rejectErr(c, this, qjs.ErrOutOfMemory)
				return
			}
			limit := 100
			if len(this.Args()) > 1 && this.Args()[1] != nil && this.Args()[1].IsNumber() {
				limit = int(this.Args()[1].Int64())
			}
			if limit <= 0 || limit > 1000 {
				limit = 1000
			}
			keys, err := dbh.List(dbCtx, prefix, limit)
			if err != nil {
				rejectErr(c, this, err)
				return
			}
			arr := c.NewArray()
			for i, k := range keys {
				arr.SetPropertyIndex(int64(i), c.NewString(k))
			}
			resolveVal(c, this, arr.Object())
		})
	}

	logTmp := "__smush_host_log"
	c.SetFunc(logTmp, func(this *qjs.This) (*qjs.Value, error) {
		if g.takeOOMSafe() {
			return nil, qjs.ErrOutOfMemory
		}
		level := strArg(c, this.Args(), 0)
		msg := strArg(c, this.Args(), 1)
		if g.takeOOMSafe() {
			return nil, qjs.ErrOutOfMemory
		}
		if onLog != nil {
			onLog(level, msg)
		}
		if bctx.Log != nil {
			bctx.Log(level, msg)
		}
		return c.NewUndefined(), nil
	})
	logVal := global.GetPropertyStr(logTmp)
	smush.SetPropertyStr("log", logVal)
	global.DeleteProperty(logTmp)

	smush.SetPropertyStr("db", db)
	global.SetPropertyStr("smush", smush)
	return nil
}

func strArg(c *qjs.Context, args []*qjs.Value, i int) string {
	if i >= len(args) || args[i] == nil || args[i].IsUndefined() || args[i].IsNull() {
		return ""
	}
	return args[i].String()
}

// stringifyJSON serializes a guest value via the captured native JSON.stringify
// rather than qjs.Value.JSONStringify (which frees the C string before returning
// its pointer in fastschema/qjs v0.0.6).
func (g *guest) stringifyJSON(v *qjs.Value) (s string, err error) {
	if g == nil || g.jsonStringify == nil || !g.jsonStringify.IsFunction() {
		return "", fmt.Errorf("JSON.stringify unavailable")
	}
	defer func() {
		if r := recover(); r != nil {
			err = g.panicErr("json", r)
		}
	}()
	undef := g.ctx.NewUndefined()
	defer g.freeSafe(undef)
	res, err := g.ctx.Invoke(g.jsonStringify, undef, v)
	if err != nil {
		return "", err
	}
	defer g.freeSafe(res)
	if res == nil || !res.IsString() {
		return "", fmt.Errorf("value is not JSON-serializable")
	}
	return res.String(), nil
}

// jsonArg serializes a guest value to JSON bytes (AppDB payload).
func (g *guest) jsonArg(args []*qjs.Value, i int) (json.RawMessage, bool) {
	if i >= len(args) || args[i] == nil {
		return json.RawMessage("null"), true
	}
	s, err := g.stringifyJSON(args[i])
	if err != nil || !json.Valid([]byte(s)) {
		return nil, false
	}
	return json.RawMessage(s), true
}

func resolveVal(c *qjs.Context, this *qjs.This, v *qjs.Value) {
	_ = this.Promise().Resolve(v)
}

func rejectErr(c *qjs.Context, this *qjs.This, err error) {
	_ = this.Promise().Reject(c.NewError(err))
}

// loadBundle executes the prepared bundle. Bytecode (compiled once at
// Prepare) is preferred; if loading the bytecode fails the original source is
// evaluated as a fallback. The bundle must set
// globalThis.__smushBackend = { handle }.
func (g *guest) loadBundle(p *prepared) error {
	if len(p.bytecode) > 0 {
		v, err := g.evalBytes("bundle", p.bytecode)
		if err == nil {
			g.freeSafe(v)
			return nil
		}
		if g.dead || errors.Is(err, qjs.ErrOutOfMemory) {
			return err
		}
	}
	v, err := g.eval("bundle", string(p.source))
	if err != nil {
		return err
	}
	g.freeSafe(v)
	return nil
}

// handleFn checks that the bundle exported globalThis.__smushBackend.handle.
func (g *guest) handleOK() (bool, error) {
	v, err := g.eval("handle-lookup", `(() => {
		const b = globalThis.__smushBackend;
		return b && typeof b.handle === "function" ? true : false;
	})()`)
	if err != nil {
		return false, err
	}
	defer g.freeSafe(v)
	return v.Bool(), nil
}

// callHandle invokes handle(request, context). The request/context objects
// are stashed in globals (host functions cannot pass JS values into the
// call), then the call expression is evaluated; QJS_Eval pumps the promise
// to settled state. If the value is still a promise (nothing left to pump)
// one more explicit await round runs; a still-pending result is a contract
// violation that must not hang the host.
func (g *guest) callHandle(req, ctxObj *qjs.Value) (result *qjs.Value, err error) {
	return g.callExpression(req, ctxObj, "globalThis.__smushBackend.handle(__SMUSH_REQ__, __SMUSH_CTX__)")
}

func (g *guest) callExpression(req, ctxObj *qjs.Value, expression string) (result *qjs.Value, err error) {
	global := g.ctx.Global()
	global.SetPropertyStr("__SMUSH_REQ__", req)
	global.SetPropertyStr("__SMUSH_CTX__", ctxObj)
	defer g.cleanupSafe(func() {
		global.DeleteProperty("__SMUSH_REQ__")
		global.DeleteProperty("__SMUSH_CTX__")
	})

	v, err := g.eval("handle-call", expression)
	if err != nil {
		return nil, err
	}
	if !v.IsPromise() {
		return v, nil
	}
	defer g.freeSafe(v)
	av, aerr := func() (a *qjs.Value, e error) {
		defer func() {
			if r := recover(); r != nil {
				e = g.panicErr("handle-call", r)
			}
		}()
		return v.Await()
	}()
	if aerr != nil {
		return nil, aerr
	}
	if av == nil || av.IsPromise() {
		g.freeSafe(av)
		return nil, g.fault("handle-call", "handler promise did not settle")
	}
	return av, nil
}

// buildRequest marshals the incoming request for the guest.
func (g *guest) buildRequest(req backend.Request) *qjs.Value {
	c := g.ctx
	obj := c.NewObject()
	obj.SetPropertyStr("method", c.NewString(req.Method))
	obj.SetPropertyStr("path", c.NewString(req.Path))
	obj.SetPropertyStr("requestId", c.NewString(req.RequestID))
	hdrs := c.NewObject()
	for k, v := range req.Headers {
		hdrs.SetPropertyStr(k, c.NewString(v))
	}
	obj.SetPropertyStr("headers", hdrs)
	if len(req.Body) > 0 {
		obj.SetPropertyStr("body", c.ParseJSON(string(req.Body)))
	} else {
		obj.SetPropertyStr("body", c.NewNull())
	}
	return obj
}

// buildGuestContext marshals the per-invocation context for the guest.
func (g *guest) buildGuestContext(bctx backend.Context, requestID string) *qjs.Value {
	c := g.ctx
	obj := c.NewObject()
	obj.SetPropertyStr("appID", c.NewString(bctx.AppID))
	obj.SetPropertyStr("appId", c.NewString(bctx.AppID))
	obj.SetPropertyStr("deviceID", c.NewString(bctx.DeviceID))
	obj.SetPropertyStr("deviceId", c.NewString(bctx.DeviceID))
	obj.SetPropertyStr("generation", c.NewInt64(bctx.Generation))
	obj.SetPropertyStr("requestId", c.NewString(requestID))
	// Also expose db and log directly on context so @smush/server handlers
	// (ctx.db, ctx.log) work out of the box with BundleBackend.
	if smushVal := c.Global().GetPropertyStr("smush"); smushVal != nil {
		if !smushVal.IsUndefined() && !smushVal.IsNull() {
			if dbVal := smushVal.GetPropertyStr("db"); dbVal != nil && !dbVal.IsUndefined() {
				obj.SetPropertyStr("db", dbVal)
			} else {
				g.freeSafe(dbVal)
			}
			if logVal := smushVal.GetPropertyStr("log"); logVal != nil && !logVal.IsUndefined() {
				obj.SetPropertyStr("log", logVal)
			} else {
				g.freeSafe(logVal)
			}
		}
		g.freeSafe(smushVal)
	}
	return obj
}

// fault classifies a guest failure with this guest's memory budget.
func (g *guest) fault(what, raw string) *httpx.Problem {
	return classifyGuestFault(what, raw, g.memLimit)
}
