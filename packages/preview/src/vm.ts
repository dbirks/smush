import {
  newQuickJSWASMModuleFromVariant,
  newVariant,
  type QuickJSContext,
  type QuickJSHandle,
  type QuickJSRuntime,
  type QuickJSWASMModule,
} from "quickjs-emscripten-core";
import quickjsNgVariant from "@jitl/quickjs-ng-wasmfile-release-sync";
import { MAX_MESSAGE_BYTES, type LogLevel, type PreviewProfile } from "./protocol/types.js";

export const WATCH_MEMORY_LIMIT = 16 * 1024 * 1024;
export const PHONE_MEMORY_LIMIT = 32 * 1024 * 1024;
export const MAX_STACK_SIZE = 512 * 1024;
export const EVAL_SLICE_MS = 2000;
export const EXECUTION_SLICE_MS = 100;
export const MAX_PENDING_TIMERS = 256;
export const INTERRUPT_ERROR_MESSAGE = "Script exceeded time slice (infinite loop?)";
// QJS-PV-07: an emscripten abort (a C assert inside the engine) kills the whole WebAssembly
// instance, so the VM cannot survive it: reported as a fatal with the VM disposed, exactly like
// the OOM / opaque-exception cases.
export const ENGINE_ABORT_ERROR_MESSAGE = "Script failed with an engine abort";

const encoder = new TextEncoder();

// QuickJS-NG 0.18.0 reports heap exhaustion as an *uncatchable* InternalError. For big single
// allocations its "out of memory" message still reaches the host; for gradual heap fill the
// exception value is `null` — the host cannot read it. That case is classified after the fact
// from the runtime's C-side memory counter (rt.dumpMemoryUsage), which allocates no guest
// memory and stays readable after the OOM. At the OOM the counter sits below the configured
// cap because the malloc arena retains dirty blocks and the OOM retry's GC frees garbage
// before giving up; measured slack: ~2.7 MiB at a 16 MiB cap, ~5 MiB at 32 MiB.
const OOM_COUNTER_SLACK_MIN_BYTES = 3 * 1024 * 1024;
const OOM_COUNTER_SLACK_FACTOR = 0.17;

export interface VmCallbacks {
  onPost: (json: string) => void;
  onLog: (level: LogLevel, message: string) => void;
  onFatal: (message: string) => void;
  now?: () => number;
}

export interface VmLimits {
  memoryBytes: number;
  stackBytes: number;
  evalSliceMs: number;
  sliceMs: number;
  maxPendingTimers: number;
  maxMessageBytes: number;
}

export function defaultLimitsForProfile(profile: PreviewProfile): VmLimits {
  return {
    memoryBytes: profile === "watch" ? WATCH_MEMORY_LIMIT : PHONE_MEMORY_LIMIT,
    stackBytes: MAX_STACK_SIZE,
    evalSliceMs: EVAL_SLICE_MS,
    sliceMs: EXECUTION_SLICE_MS,
    maxPendingTimers: MAX_PENDING_TIMERS,
    maxMessageBytes: MAX_MESSAGE_BYTES,
  };
}

const moduleCache = new Map<string, Promise<QuickJSWASMModule>>();

export async function loadQuickJSModule(wasmUrl?: string): Promise<QuickJSWASMModule> {
  const key = wasmUrl ?? "__default__";
  let cached = moduleCache.get(key);
  if (!cached) {
    const variant = wasmUrl
      ? newVariant(quickjsNgVariant, {
          locateFile: (fileName: string) => (fileName.endsWith(".wasm") ? wasmUrl : fileName),
        })
      : quickjsNgVariant;
    cached = newQuickJSWASMModuleFromVariant(variant);
    moduleCache.set(key, cached);
  }
  return cached;
}

/**
 * Whether an exception escaping the engine is an emscripten abort: the message emscripten throws
 * for `abort()` starts with `Aborted(`, and a wasm trap surfaces as `WebAssembly.RuntimeError`.
 */
export function isEngineAbort(err: unknown, message: string): boolean {
  if (err instanceof WebAssembly.RuntimeError) return true;
  return /^(?:Error:\s*)?Aborted\(/.test(message);
}

interface PendingTimer {
  timerId: ReturnType<typeof setTimeout>;
  fnHandle: QuickJSHandle;
  argHandles: QuickJSHandle[];
}

export class SmushVm {
  private readonly rt: QuickJSRuntime;
  private readonly ctx: QuickJSContext;
  private readonly limits: VmLimits;
  private readonly callbacks: VmCallbacks;
  private readonly timers = new Map<number, PendingTimer>();
  private nextTimerId = 1;
  private deadlineMs = Number.POSITIVE_INFINITY;
  private interrupted = false;
  private disposed = false;
  /** The timer whose callback is running now; freed by dispose() before the runtime. */
  private inFlight: PendingTimer | null = null;

  private constructor(
    rt: QuickJSRuntime,
    ctx: QuickJSContext,
    limits: VmLimits,
    callbacks: VmCallbacks,
  ) {
    this.rt = rt;
    this.ctx = ctx;
    this.limits = limits;
    this.callbacks = callbacks;
    this.rt.setMemoryLimit(limits.memoryBytes);
    this.rt.setMaxStackSize(limits.stackBytes);
    this.rt.setInterruptHandler(() => {
      if (Date.now() > this.deadlineMs) {
        this.interrupted = true;
        return true;
      }
      return false;
    });
    this.installHostGlobals();
  }

  static async create(
    profile: PreviewProfile,
    callbacks: VmCallbacks,
    options: { wasmUrl?: string; limits?: Partial<VmLimits> } = {},
  ): Promise<SmushVm> {
    const mod = await loadQuickJSModule(options.wasmUrl);
    const rt = mod.newRuntime();
    const ctx = rt.newContext();
    const limits = { ...defaultLimitsForProfile(profile), ...options.limits };
    return new SmushVm(rt, ctx, limits, callbacks);
  }

  get isDisposed(): boolean {
    return this.disposed;
  }

  private installHostGlobals(): void {
    const ctx = this.ctx;

    // __smushHost = { post(json), now() }
    const hostObj = ctx.newObject();

    const postFn = ctx.newFunction("post", (arg) => {
      if (this.disposed) return;
      if (ctx.typeof(arg) !== "string") {
        throw new TypeError("__smushHost.post expects a JSON string");
      }
      const json = ctx.getString(arg);
      if (encoder.encode(json).byteLength > this.limits.maxMessageBytes) {
        throw new RangeError(`Message exceeds ${this.limits.maxMessageBytes} bytes`);
      }
      this.callbacks.onPost(json);
    });
    ctx.setProp(hostObj, "post", postFn);
    postFn.dispose();

    const nowFn = ctx.newFunction("now", () => {
      const now = this.callbacks.now ? this.callbacks.now() : Date.now();
      return ctx.newNumber(now);
    });
    ctx.setProp(hostObj, "now", nowFn);
    nowFn.dispose();

    ctx.setProp(ctx.global, "__smushHost", hostObj);
    hostObj.dispose();

    // console.{log,info,warn,error,debug}
    const consoleObj = ctx.newObject();
    const installConsoleMethod = (name: string, level: LogLevel) => {
      const fn = ctx.newFunction(name, (...args) => {
        if (this.disposed) return;
        const parts: string[] = [];
        for (const h of args) {
          const dumped = this.formatHandleForLog(h);
          parts.push(dumped);
        }
        const msg = parts.join(" ").slice(0, 8192);
        this.callbacks.onLog(level, msg);
      });
      ctx.setProp(consoleObj, name, fn);
      fn.dispose();
    };
    installConsoleMethod("log", "info");
    installConsoleMethod("info", "info");
    installConsoleMethod("warn", "warn");
    installConsoleMethod("error", "error");
    installConsoleMethod("debug", "debug");
    ctx.setProp(ctx.global, "console", consoleObj);
    consoleObj.dispose();

    // setTimeout / clearTimeout (bounded, max 256 pending)
    const setTimeoutFn = ctx.newFunction("setTimeout", (fnArg, delayArg, ...restArgs) => {
      if (this.disposed) return ctx.newNumber(0);
      if (ctx.typeof(fnArg) !== "function") {
        throw new TypeError("setTimeout callback must be a function");
      }
      if (this.timers.size >= this.limits.maxPendingTimers) {
        throw new Error(`Pending timer quota exceeded (max ${this.limits.maxPendingTimers})`);
      }
      const rawDelay = delayArg && ctx.typeof(delayArg) === "number" ? ctx.getNumber(delayArg) : 0;
      const delayMs = Number.isFinite(rawDelay) ? Math.max(0, Math.min(rawDelay, 0x7fffffff)) : 0;
      const id = this.nextTimerId++;
      const fnHandle = fnArg.dup();
      const argHandles = restArgs.map((a) => a.dup());
      const timerId = setTimeout(() => {
        const entry = this.timers.get(id);
        if (!entry) return;
        this.timers.delete(id);
        this.fireTimer(entry);
      }, delayMs);
      this.timers.set(id, { timerId, fnHandle, argHandles });
      return ctx.newNumber(id);
    });
    ctx.setProp(ctx.global, "setTimeout", setTimeoutFn);
    setTimeoutFn.dispose();

    const clearTimeoutFn = ctx.newFunction("clearTimeout", (idArg) => {
      if (!idArg || ctx.typeof(idArg) !== "number") return;
      const id = ctx.getNumber(idArg);
      const entry = this.timers.get(id);
      if (!entry) return;
      clearTimeout(entry.timerId);
      this.timers.delete(id);
      entry.fnHandle.dispose();
      for (const h of entry.argHandles) h.dispose();
    });
    ctx.setProp(ctx.global, "clearTimeout", clearTimeoutFn);
    clearTimeoutFn.dispose();
  }

  private formatHandleForLog(handle: QuickJSHandle): string {
    const t = this.ctx.typeof(handle);
    if (t === "string") return this.ctx.getString(handle);
    if (t === "undefined") return "undefined";
    try {
      const dumped = this.ctx.dump(handle);
      if (typeof dumped === "string") return dumped;
      return JSON.stringify(dumped) ?? String(dumped);
    } catch {
      return `[${t}]`;
    }
  }

  private fireTimer(entry: PendingTimer): void {
    this.inFlight = entry;
    try {
      if (this.disposed) return;
      this.runWithDeadline(this.limits.sliceMs, () => {
        const res = this.ctx.callFunction(entry.fnHandle, this.ctx.undefined, ...entry.argHandles);
        this.checkEvalResult(res);
        this.drainJobsWithinDeadline();
      });
    } finally {
      // `dispose()` frees the in-flight handles before it frees the runtime (QJS-PV-02), so only
      // free them here while the runtime is still alive; freeing them after JS_FreeRuntimeContext
      // would itself be a use-after-free.
      const stillLive = !this.disposed;
      this.inFlight = null;
      if (stillLive) this.disposeHandles(entry.fnHandle, entry.argHandles);
    }
  }

  /**
   * Free a timer's callback/argument handles, collecting instead of stopping at the first failure:
   * one handle that cannot be freed must not leave the rest live when `dispose()` reaches
   * JS_FreeContext/JS_FreeRuntime (the assert-enabled preview wasm aborts the whole WebAssembly
   * instance on a live handle there). Errors only escape while the runtime is still usable.
   */
  private disposeHandles(handle: QuickJSHandle, rest: QuickJSHandle[]): void {
    let firstError: unknown = null;
    try {
      handle.dispose();
    } catch (err) {
      firstError = err;
    }
    for (const h of rest) {
      try {
        h.dispose();
      } catch (err) {
        if (firstError === null) firstError = err;
      }
    }
    if (firstError !== null && !this.disposed) throw firstError;
  }

  evalBundle(code: string, filename = "bundle.js"): boolean {
    if (this.disposed) return false;
    return this.runWithDeadline(this.limits.evalSliceMs, () => {
      const res = this.ctx.evalCode(code, filename, { type: "global", strict: false });
      this.checkEvalResult(res);
      this.drainJobsWithinDeadline();
    });
  }

  start(): boolean {
    if (this.disposed) return false;
    return this.runWithDeadline(this.limits.sliceMs, () => {
      const guestHandle = this.ctx.getProp(this.ctx.global, "__smushGuest");
      try {
        if (this.ctx.typeof(guestHandle) === "object") {
          const startHandle = this.ctx.getProp(guestHandle, "start");
          try {
            if (this.ctx.typeof(startHandle) === "function") {
              const res = this.ctx.callFunction(startHandle, guestHandle);
              this.checkEvalResult(res);
            }
          } finally {
            startHandle.dispose();
          }
        }
      } finally {
        guestHandle.dispose();
      }
      this.drainJobsWithinDeadline();
    });
  }

  deliver(json: string): boolean {
    if (this.disposed) return false;
    if (encoder.encode(json).byteLength > this.limits.maxMessageBytes) {
      this.callbacks.onLog("error", "Host message exceeds maximum size (1 MiB)");
      return false;
    }
    return this.runWithDeadline(this.limits.sliceMs, () => {
      const guestHandle = this.ctx.getProp(this.ctx.global, "__smushGuest");
      try {
        if (this.ctx.typeof(guestHandle) !== "object") {
          throw new Error("Guest did not install globalThis.__smushGuest");
        }
        const receiveHandle = this.ctx.getProp(guestHandle, "receive");
        try {
          if (this.ctx.typeof(receiveHandle) !== "function") {
            throw new Error("globalThis.__smushGuest.receive is not a function");
          }
          const argHandle = this.ctx.newString(json);
          try {
            const res = this.ctx.callFunction(receiveHandle, guestHandle, argHandle);
            this.checkEvalResult(res);
          } finally {
            argHandle.dispose();
          }
        } finally {
          receiveHandle.dispose();
        }
      } finally {
        guestHandle.dispose();
      }
      this.drainJobsWithinDeadline();
    });
  }

  private runWithDeadline(sliceMs: number, fn: () => void): boolean {
    if (this.disposed) return false;
    this.interrupted = false;
    this.deadlineMs = Date.now() + sliceMs;
    try {
      fn();
      return true;
    } catch (err) {
      if (this.interrupted) {
        this.fatalWithDispose(INTERRUPT_ERROR_MESSAGE);
        return false;
      }
      const message = err instanceof Error ? err.message : String(err);
      if (isEngineAbort(err, message)) {
        // QJS-PV-07: the engine itself aborted (an assert firing inside eval, see QJS-PV-02).
        // Dispose like every other containment path so no later call can reach the dead runtime
        // and report further fatals.
        this.fatalWithDispose(ENGINE_ABORT_ERROR_MESSAGE);
        return false;
      }
      const opaque = message === "null" || message === "undefined";
      if (message.includes("out of memory") || message.includes("OutOfMemory") || (opaque && this.isHeapExhaustion())) {
        this.fatalWithDispose(`Script exceeded memory limit (${Math.round(this.limits.memoryBytes / (1024 * 1024))} MiB)`);
        return false;
      }
      if (opaque) {
        // An unreadable exception value means an uncatchable internal engine error (in 0.18.0
        // the guest cannot even catch it). The runtime state after one cannot be trusted — a
        // fresh context on the same runtime can crash — so contain it the same way as OOM.
        this.fatalWithDispose("Script failed with an unreadable engine error");
        return false;
      }
      this.callbacks.onFatal(message);
      return false;
    } finally {
      this.deadlineMs = Number.POSITIVE_INFINITY;
    }
  }

  /**
   * Dispose the VM, then report the fatal. If disposing itself aborts the wasm instance (the
   * QJS-PV-02 assert path: a JSValue handle still live at JS_FreeRuntime), the requested fatal is
   * still reported and the abort is reported after it, so a guest OOM can never surface as an
   * escaping `Aborted(...)` error.
   */
  private fatalWithDispose(message: string): void {
    let disposeFailure: string | null = null;
    try {
      this.dispose();
    } catch (err) {
      disposeFailure = err instanceof Error ? err.message : String(err);
    }
    this.callbacks.onFatal(message);
    if (disposeFailure !== null) {
      this.callbacks.onFatal(`${ENGINE_ABORT_ERROR_MESSAGE} (${disposeFailure})`);
    }
  }

  /** Parse "memory used <count> <bytes>" out of the C-side usage dump; 0 if unreadable. */
  private memoryUsedBytes(): number {
    let dump: string;
    try {
      dump = this.rt.dumpMemoryUsage();
    } catch {
      return 0;
    }
    const match = /memory used\s+\d+\s+(\d+)/.exec(dump);
    return match ? Number(match[1]) : 0;
  }

  /**
   * Whether the heap counter is consistent with having just OOM'd: within a bounded slack of
   * the cap (see OOM_COUNTER_SLACK_* above). Only consulted for opaque exceptions, so a guest
   * error with a readable message is never misattributed.
   */
  private isHeapExhaustion(): boolean {
    const slack = Math.max(
      OOM_COUNTER_SLACK_MIN_BYTES,
      Math.floor(this.limits.memoryBytes * OOM_COUNTER_SLACK_FACTOR),
    );
    return this.memoryUsedBytes() >= this.limits.memoryBytes - slack;
  }

  /**
   * Read a handle's message and ALWAYS free it before returning or throwing (QJS-PV-02): the
   * assert-enabled preview wasm aborts the whole WebAssembly instance in JS_FreeRuntime when a
   * handle is still live at dispose time, and the OOM path disposes right after this returns.
   */
  private takeErrorMessage(handle: QuickJSHandle): string {
    let dumped: unknown;
    try {
      dumped = this.ctx.dump(handle);
    } finally {
      handle.dispose();
    }
    return typeof dumped === "object" && dumped !== null && "message" in dumped
      ? String((dumped as { message: unknown }).message)
      : String(dumped);
  }

  private checkEvalResult(res: ReturnType<QuickJSContext["evalCode"]>): void {
    if (res.error) {
      const message = this.takeErrorMessage(res.error);
      if (this.interrupted || message === "interrupted") {
        this.interrupted = true;
        throw new Error(INTERRUPT_ERROR_MESSAGE);
      }
      throw new Error(message);
    }
    res.value.dispose();
  }

  private drainJobsWithinDeadline(): void {
    while (this.rt.hasPendingJob()) {
      const jobRes = this.rt.executePendingJobs(16);
      if (jobRes.error) {
        const message = this.takeErrorMessage(jobRes.error);
        if (this.interrupted || message === "interrupted") {
          this.interrupted = true;
          throw new Error(INTERRUPT_ERROR_MESSAGE);
        }
        throw new Error(message);
      }
    }
  }

  dispose(): void {
    if (this.disposed) return;
    this.disposed = true;
    this.deadlineMs = Number.POSITIVE_INFINITY;
    for (const entry of this.timers.values()) {
      clearTimeout(entry.timerId);
      this.disposeHandles(entry.fnHandle, entry.argHandles);
    }
    this.timers.clear();
    if (this.inFlight) {
      this.disposeHandles(this.inFlight.fnHandle, this.inFlight.argHandles);
      this.inFlight = null;
    }
    try {
      this.rt.removeInterruptHandler();
    } catch {
      // The wasm instance is already dead; nothing left to unregister.
    }
    // Every handle that can still reference a live JSValue is freed above, before the runtime.
    this.ctx.dispose();
    this.rt.dispose();
  }
}

/**
 * Runs dev-only `debug eval` code in a completely separate fresh QuickJS context
 * with NO host bridge, NO timers, and a strict 100 ms interrupt deadline.
 */
export async function evalInIsolatedContext(
  code: string,
  options: { wasmUrl?: string; timeoutMs?: number; memoryBytes?: number } = {},
): Promise<{ ok: true; value: unknown } | { ok: false; error: string }> {
  const mod = await loadQuickJSModule(options.wasmUrl);
  const rt = mod.newRuntime();
  rt.setMemoryLimit(options.memoryBytes ?? WATCH_MEMORY_LIMIT);
  rt.setMaxStackSize(MAX_STACK_SIZE);
  let interrupted = false;
  const deadline = Date.now() + (options.timeoutMs ?? EXECUTION_SLICE_MS);
  rt.setInterruptHandler(() => {
    if (Date.now() > deadline) {
      interrupted = true;
      return true;
    }
    return false;
  });
  const ctx = rt.newContext();
  try {
    const res = ctx.evalCode(code, "debug-eval.js", { type: "global", strict: false });
    if (res.error) {
      // Always free the handle before the `finally` frees the runtime (QJS-PV-02): the
      // assert-enabled preview wasm aborts the whole instance on a live handle in JS_FreeRuntime.
      let dumped: unknown;
      try {
        dumped = ctx.dump(res.error);
      } finally {
        res.error.dispose();
      }
      if (interrupted) {
        return { ok: false, error: INTERRUPT_ERROR_MESSAGE };
      }
      const message =
        typeof dumped === "object" && dumped !== null && "message" in dumped
          ? String((dumped as { message: unknown }).message)
          : String(dumped);
      return { ok: false, error: message };
    }
    const rawVal = ctx.dump(res.value);
    res.value.dispose();
    // Round-trip through JSON to ensure serializable debug-result payload
    const jsonVal = rawVal === undefined ? null : JSON.parse(JSON.stringify(rawVal));
    return { ok: true, value: jsonVal };
  } catch (err) {
    if (interrupted) {
      return { ok: false, error: INTERRUPT_ERROR_MESSAGE };
    }
    return { ok: false, error: err instanceof Error ? err.message : String(err) };
  } finally {
    rt.removeInterruptHandler();
    ctx.dispose();
    rt.dispose();
  }
}
