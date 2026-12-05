/**
 * Coverage round 2: exports and edge paths that bridge.test.ts / guest.test.ts do not exercise
 * (constants and wire tables, SmushError shape rules, bridge argument validation and id
 * sequencing, host-message hardening, messaging limits and lifecycle flags).
 */
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  call,
  DEFAULT_CALL_TIMEOUT_MS,
  ERROR_CODES,
  getInstanceId,
  hasCommitted,
  hasPostedReady,
  installGuest,
  isBridgeDown,
  listenerCount,
  log,
  MAX_LISTENERS,
  MAX_LOG_CHARS,
  MAX_MESSAGE_BYTES,
  MAX_PENDING_CALLS,
  NODE_TYPES,
  onEvent,
  onLifecycle,
  pendingCount,
  postMessage,
  PROTOCOL_VERSION,
  receive,
  SmushError,
  UI_EVENT_TYPES,
  __testing,
} from "../src/index.js";
import { postReady } from "../src/messaging.js";
import { installFakeHost, tick, type FakeHost } from "./fake-host.js";

afterEach(() => {
  vi.useRealTimers();
  __testing.resetForTests();
});

function firstRequestId(host: FakeHost): string {
  const sent = host.ofType("bridge.request")[0] as unknown as { request: { requestId: string } };
  return sent.request.requestId;
}

function requestIds(host: FakeHost): string[] {
  return host
    .ofType("bridge.request")
    .map((m) => (m as unknown as { request: { requestId: string } }).request.requestId);
}

function deliverRawOk(host: FakeHost, requestId: string, result: unknown): void {
  host.deliver({ type: "bridge.response", response: { v: 1, requestId, ok: true, result } });
}

describe("documented budgets and wire tables (§6.1, R-01/R-04)", () => {
  it("pins the constants the contract names", () => {
    expect(PROTOCOL_VERSION).toBe(1);
    expect(MAX_PENDING_CALLS).toBe(256);
    expect(MAX_MESSAGE_BYTES).toBe(1024 * 1024);
    expect(DEFAULT_CALL_TIMEOUT_MS).toBe(30_000);
    expect(MAX_LOG_CHARS).toBe(4096);
    expect(MAX_LISTENERS).toBe(256);
  });

  it("exposes the R-03 primitive list and event/error tables in schema order", () => {
    expect(NODE_TYPES).toHaveLength(20);
    expect(NODE_TYPES[0]).toBe("Screen");
    expect(NODE_TYPES[NODE_TYPES.length - 1]).toBe("EmptyState");
    expect(new Set(NODE_TYPES).size).toBe(NODE_TYPES.length);
    expect(UI_EVENT_TYPES).toEqual(["press", "change", "submit", "toggle", "dismiss", "endReached"]);
    expect(ERROR_CODES).toHaveLength(14);
    for (const code of ["UNAVAILABLE", "DENIED", "OFFLINE", "QUOTA", "TIMEOUT", "INVALID_ARGUMENT",
      "CONFLICT", "STALE_REVISION", "INCOMPATIBLE", "INTERNAL", "UNAUTHENTICATED", "FORBIDDEN",
      "NOT_FOUND", "CANCELLED"]) {
      expect(ERROR_CODES).toContain(code);
    }
  });
});

describe("SmushError shape rules (error.v1, R-04)", () => {
  it("defaults retryable and omits absent details", () => {
    const err = new SmushError("DENIED", "no grant");
    expect(err.retryable).toBe(false);
    expect(err.details).toBeUndefined();
    expect(err.stack).toBeTypeOf("string");
    const shape = err.toShape();
    expect(Object.keys(shape).sort()).toEqual(["code", "message", "retryable"]);
    expect(shape).toEqual({ code: "DENIED", message: "no grant", retryable: false });
  });

  it("toShape round-trips through fromShape", () => {
    const err = new SmushError("QUOTA", "budget", true, { retryAfterMs: 5 });
    const back = SmushError.fromShape(err.toShape());
    expect(back).toBeInstanceOf(SmushError);
    expect(back.code).toBe("QUOTA");
    expect(back.retryable).toBe(true);
    expect(back.details).toEqual({ retryAfterMs: 5 });
  });

  it("fromShape: unknown code maps to INTERNAL, empty message gets a fallback", () => {
    const unknown = SmushError.fromShape({ code: "WAT", message: "x", retryable: true });
    expect(unknown.code).toBe("INTERNAL");
    const empty = SmushError.fromShape({ code: "DENIED", message: "", retryable: true });
    expect(empty.message).toBe("bridge error");
  });

  it("fromShape: retryable is strict === true and the message is capped at 2048", () => {
    const truthy = SmushError.fromShape({ code: "OFFLINE", message: "m", retryable: "true" as never });
    expect(truthy.retryable).toBe(false);
    const long = SmushError.fromShape({ code: "INTERNAL", message: "m".repeat(3000), retryable: false });
    expect(long.message).toHaveLength(2048);
  });
});

describe("bridge call validation and sequencing (SDK-04)", () => {
  it("accepts minimal two-segment lowercase method names up to 1000 version", async () => {
    const host = installFakeHost();
    installGuest();
    const p = call("a.b", {}, { version: 1000, timeoutMs: 0 });
    const sent = host.ofType("bridge.request")[0] as unknown as { request: Record<string, unknown> };
    expect(sent.request.method).toBe("a.b");
    expect(sent.request.methodVersion).toBe(1000);
    deliverRawOk(host, firstRequestId(host), 1);
    await expect(p).resolves.toBe(1);
  });

  it("rejects malformed method names, array args and out-of-range options up front", async () => {
    const host = installFakeHost();
    installGuest();
    const cases: Promise<unknown>[] = [
      call("storage.get.extra"), // three segments
      call("Storage.get"), // uppercase first segment
      call("1storage.get"), // leading digit
      call("storage_get"), // no dot
      call(42 as unknown as string), // not a string
      call("storage.get", ["array"] as unknown as Record<string, unknown>),
      call("storage.get", {}, { version: 2.5 }),
      call("storage.get", {}, { version: 1001 }),
      call("storage.get", {}, { version: Number.NaN }),
      call("storage.get", {}, { timeoutMs: -1 }),
      call("storage.get", {}, { timeoutMs: Number.NaN }),
    ];
    for (const p of cases) {
      const err = (await p.then(() => null, (e: unknown) => e)) as SmushError;
      expect(err).toBeInstanceOf(SmushError);
      expect(err.code).toBe("INVALID_ARGUMENT");
    }
    expect(host.ofType("bridge.request")).toHaveLength(0);
  });

  it("defaults version to 1 and args to an empty object", async () => {
    const host = installFakeHost();
    installGuest();
    __testing.resetRequestSeq();
    const p = call("device.info", undefined, { timeoutMs: 0 });
    const sent = host.ofType("bridge.request")[0] as unknown as { request: Record<string, unknown> };
    expect(sent.request).toEqual({ v: 1, requestId: "r1", method: "device.info", methodVersion: 1, args: {} });
    deliverRawOk(host, "r1", {});
    await p;
  });

  it("increments requestId per call and resetRequestSeq restarts at r1", async () => {
    const host = installFakeHost();
    installGuest();
    __testing.resetRequestSeq();
    const a = call("device.info", {}, { timeoutMs: 0 });
    const b = call("device.info", {}, { timeoutMs: 0 });
    expect(requestIds(host)).toEqual(["r1", "r2"]);
    deliverRawOk(host, "r1", 1);
    deliverRawOk(host, "r2", 2);
    await Promise.all([a, b]);
    __testing.resetRequestSeq();
    const c = call("device.info", {}, { timeoutMs: 0 });
    expect(requestIds(host).at(-1)).toBe("r1");
    deliverRawOk(host, "r1", 3);
    await c;
  });

  it("uses DEFAULT_CALL_TIMEOUT_MS when no timeout is given", async () => {
    installFakeHost();
    installGuest();
    vi.useFakeTimers();
    try {
      const p = call("device.info").then(() => null, (e: unknown) => e);
      await vi.advanceTimersByTimeAsync(DEFAULT_CALL_TIMEOUT_MS - 1);
      expect(pendingCount()).toBe(1);
      await vi.advanceTimersByTimeAsync(1);
      const err = (await p) as SmushError;
      expect(err.code).toBe("TIMEOUT");
      expect(err.retryable).toBe(true);
      expect(err.details).toEqual({ timeoutMs: DEFAULT_CALL_TIMEOUT_MS });
    } finally {
      vi.useRealTimers();
    }
  });

  it("timeoutMs 0 disables the deadline entirely", async () => {
    installFakeHost();
    installGuest();
    vi.useFakeTimers();
    try {
      const p = call("device.info", {}, { timeoutMs: 0 }).then(() => null, (e: unknown) => e);
      await vi.advanceTimersByTimeAsync(24 * 60 * 60 * 1000);
      expect(pendingCount()).toBe(1);
      installGuest().shutdown();
      expect(((await p) as SmushError).code).toBe("CANCELLED");
    } finally {
      vi.useRealTimers();
    }
  });

  it("releases the per-method quota bookkeeping as requests settle", async () => {
    const host = installFakeHost();
    installGuest();
    const swallow = (e: unknown): unknown => e;
    const open: Promise<unknown>[] = [];
    for (let i = 0; i < MAX_PENDING_CALLS; i += 1) {
      open.push(call("jobs.list", { i }, { timeoutMs: 0 }).catch(swallow));
    }
    expect(pendingCount()).toBe(MAX_PENDING_CALLS);
    await expect(call("jobs.list", {}, { timeoutMs: 0 })).rejects.toMatchObject({ code: "QUOTA" });
    const first256 = requestIds(host); // exactly MAX_PENDING_CALLS requests hit the host
    // settle the first two; two new slots must open up again
    for (const id of first256.slice(0, 2)) deliverRawOk(host, id, null);
    await tick(1);
    const p1 = call("jobs.list", {}, { timeoutMs: 0 }).catch(swallow);
    const p2 = call("jobs.list", {}, { timeoutMs: 0 }).catch(swallow);
    expect(pendingCount()).toBe(MAX_PENDING_CALLS);
    const reopened = requestIds(host).slice(first256.length); // r257, r258
    for (const id of [...first256.slice(2), ...reopened]) deliverRawOk(host, id, null);
    await Promise.all([p1, p2, ...open]);
    expect(pendingCount()).toBe(0);
  });

  it("isBridgeDown reflects shutdown and resetBridge revives the bridge", async () => {
    const host = installFakeHost();
    installGuest();
    expect(isBridgeDown()).toBe(false);
    const p = call("device.info", {}, { timeoutMs: 0 }).catch((e: unknown) => e);
    installGuest().shutdown();
    expect(isBridgeDown()).toBe(true);
    expect(((await p) as SmushError).code).toBe("CANCELLED");
    await expect(call("device.info")).rejects.toMatchObject({ code: "CANCELLED" });
    __testing.resetBridge();
    expect(isBridgeDown()).toBe(false);
    const revived = call("device.info", {}, { timeoutMs: 0 });
    expect(pendingCount()).toBe(1);
    deliverRawOk(host, requestIds(host).at(-1)!, {});
    await expect(revived).resolves.toEqual({});
  });

  it("resetBridge drops pending bookkeeping without settling them", async () => {
    installFakeHost();
    installGuest();
    const p = call("device.info", {}, { timeoutMs: 0 });
    p.catch(() => undefined); // intentionally never settles (reset contract)
    expect(pendingCount()).toBe(1);
    __testing.resetBridge();
    expect(pendingCount()).toBe(0);
    expect(isBridgeDown()).toBe(false);
  });

  it("shutdown is idempotent and keeps the bridge closed", async () => {
    installFakeHost();
    installGuest();
    installGuest().shutdown();
    installGuest().shutdown();
    expect(isBridgeDown()).toBe(true);
    await expect(call("device.info")).rejects.toBeInstanceOf(SmushError);
  });
});

describe("host message hardening (§6.1)", () => {
  it("postMessage accepts payloads up to exactly 1 MiB and refuses one char more", () => {
    const host = installFakeHost();
    installGuest();
    log("info", "");
    const overhead = host.raw.at(-1)!.length; // envelope with an empty message
    const fitted = "a".repeat(MAX_MESSAGE_BYTES - overhead);
    expect(() => postMessage({ type: "log", level: "info", message: fitted })).not.toThrow();
    expect(() =>
      postMessage({ type: "log", level: "info", message: fitted + "a" }),
    ).toThrow(/exceeds the 1 MiB limit/);
  });

  it("marks the commit flag before posting, so a throwing host still counts as committed", () => {
    const host = installFakeHost();
    installGuest();
    expect(hasCommitted()).toBe(false);
    host.post = (): never => {
      throw new Error("channel closed");
    };
    expect(() =>
      postMessage({
        type: "ui.commit",
        tree: { protocol: 1, instanceId: "i1", revision: 1, root: { id: "n", type: "Text", props: {}, children: [] } },
      }),
    ).toThrow(/channel closed/);
    expect(hasCommitted()).toBe(true);
  });

  it("postReady posts once and flips hasPostedReady", () => {
    const host = installFakeHost();
    installGuest();
    expect(hasPostedReady()).toBe(false);
    postReady("script");
    postReady("react");
    expect(hasPostedReady()).toBe(true);
    expect(host.ofType("ready")).toEqual([{ type: "ready", entryKind: "script" }]);
  });

  it("treats a malformed bridge.response defensively", async () => {
    const host = installFakeHost();
    installGuest();
    const p = call("device.info", {}, { timeoutMs: 0 }).then(() => null, (e: unknown) => e);
    const id = firstRequestId(host);
    // ok is the string "yes", not true: falls into the error branch, error missing → INTERNAL
    host.deliverRaw(
      JSON.stringify({ type: "bridge.response", response: { v: 1, requestId: id, ok: "yes", result: 1 } }),
    );
    const err = (await p) as SmushError;
    expect(err.code).toBe("INTERNAL");
    expect(err.message).toMatch(/missing error/);
    expect(err.retryable).toBe(false);
    // non-object responses and numeric request ids are dropped, not fatal
    const junk: unknown[] = [null, 42, "text", { v: 1, requestId: 7, ok: true, result: 1 }];
    for (const response of junk) {
      host.deliver({ type: "bridge.response", response: response as never });
    }
    await tick(1);
    expect(host.ofType("fatal")).toEqual([]);
    expect(pendingCount()).toBe(0);
  });

  it("receive ignores JSON that is not an envelope object and drops unknown types", () => {
    const host = installFakeHost();
    installGuest();
    receive("null");
    receive('"a string"');
    receive("[]");
    receive(JSON.stringify({ type: "ui.event" })); // no listeners yet — nothing to throw
    receive(JSON.stringify({ type: "time-travel" }));
    expect(host.ofType("fatal")).toEqual([]);
  });

  it("drops unknown lifecycle phases without touching listeners or posting fatal", () => {
    const host = installFakeHost();
    installGuest();
    const seen: string[] = [];
    onLifecycle((phase) => seen.push(phase));
    host.deliver({ type: "lifecycle", phase: "restart" as never });
    host.deliver({ type: "lifecycle", phase: null as never });
    expect(seen).toEqual([]);
    expect(host.ofType("fatal")).toEqual([]);
  });

  it("caps the instance id at 64 characters and rejects an empty host seed", () => {
    installFakeHost({ instanceId: "z".repeat(100) });
    expect(getInstanceId()).toBe(`i${"z".repeat(63)}`);
    expect(getInstanceId()).toHaveLength(64);
    __testing.resetForTests();
    installFakeHost({ instanceId: "" });
    expect(getInstanceId()).toBe("i1"); // empty seed falls back to the counter
  });
});

describe("event pump edges (R-04)", () => {
  it("dedupes identical listeners and tolerates double unsubscribe", () => {
    installFakeHost();
    installGuest();
    const listener = (): void => undefined;
    const off1 = onEvent(listener);
    const off2 = onEvent(listener);
    expect(listenerCount()).toEqual({ events: 1, lifecycle: 0 });
    off1();
    off2();
    off2();
    expect(listenerCount().events).toBe(0);
  });

  it("rejects non-callable and over-quota lifecycle listeners", () => {
    installFakeHost();
    installGuest();
    expect(() => onLifecycle("nope" as unknown as () => void)).toThrow(/listener function/);
    expect(() => onLifecycle(null as unknown as () => void)).toThrow(/listener function/);
    const offs: (() => void)[] = [];
    for (let i = 0; i < MAX_LISTENERS; i += 1) offs.push(onLifecycle(() => undefined));
    expect(listenerCount().lifecycle).toBe(MAX_LISTENERS);
    const extra = (): void => undefined;
    expect(() => onLifecycle(extra)).toThrow(/too many lifecycle listeners/);
    offs[0]!();
    expect(() => onLifecycle(extra)).not.toThrow(); // freed one slot
  });

  it("an already-subscribed listener may re-subscribe at the quota cap", () => {
    installFakeHost();
    installGuest();
    const keepers: (() => void)[] = [];
    const shared = (): void => undefined;
    keepers.push(onEvent(shared));
    for (let i = 0; i < MAX_LISTENERS - 1; i += 1) keepers.push(onEvent(() => undefined));
    expect(listenerCount().events).toBe(MAX_LISTENERS);
    expect(() => onEvent(shared)).not.toThrow(); // same Set entry, count unchanged
    expect(listenerCount().events).toBe(MAX_LISTENERS);
  });
});

describe("messaging edges (§6.1 log/ready/fatal)", () => {
  it("log maps unknown levels to info and stringifies non-string messages", () => {
    const host = installFakeHost();
    installGuest();
    log("verbose" as never, "mapped");
    log("info", { a: 1 } as unknown as string);
    log("info", null as unknown as string);
    log("info", 42 as unknown as string);
    log("info", new Error("bad thing") as unknown as string);
    const cyclic: Record<string, unknown> = {};
    cyclic.self = cyclic;
    log("info", cyclic as unknown as string);
    log("warn", "x".repeat(MAX_LOG_CHARS + 10));
    const logs = host.ofType("log") as { level: string; message: string }[];
    expect(logs.map((l) => l.level)).toEqual(["info", "info", "info", "info", "info", "info", "warn"]);
    expect(logs.map((l) => l.message)).toEqual([
      "mapped",
      '{"a":1}',
      "null",
      "42",
      "Error: bad thing",
      "[object Object]",
      "x".repeat(MAX_LOG_CHARS),
    ]);
  });

  it("caps fatal message and stack (R-04 host-visible surface)", async () => {
    const host = installFakeHost();
    (globalThis as { __smushApp?: unknown }).__smushApp = {
      kind: "script",
      default: () => {
        const err = new Error("m".repeat(3000));
        err.stack = "s".repeat(9000);
        throw err;
      },
    };
    await installGuest().start();
    const fatal = host.ofType("fatal")[0] as { message: string; stack: string };
    expect(fatal.message).toHaveLength(2048);
    expect(fatal.stack).toHaveLength(8192);
  });

  it("falls back to the console when the host channel is broken", () => {
    const origError = console.error;
    let fallback = "";
    console.error = (...args: unknown[]): void => {
      fallback += args.map(String).join(" ");
    };
    try {
      const host = installFakeHost();
      installGuest();
      host.post = (): never => {
        throw new Error("gone");
      };
      expect(() => host.deliverRaw("{not json")).not.toThrow();
      expect(fallback).toMatch(/smush fatal:.*undecodable/);
    } finally {
      __testing.resetForTests();
      console.error = origError;
    }
  });
});

describe("guest bootstrap edges (R-01)", () => {
  it("hosts may drive the entry through globalThis.__smushGuest.start", async () => {
    const host = installFakeHost();
    (globalThis as { __smushApp?: unknown }).__smushApp = { kind: "script", default: () => 1 };
    installGuest();
    const guest = (globalThis as { __smushGuest?: { start?(): Promise<void> } }).__smushGuest;
    expect(typeof guest?.start).toBe("function");
    await guest!.start!();
    await guest!.start!();
    expect(host.ofType("ready")).toEqual([{ type: "ready", entryKind: "script" }]);
  });

  it("receive without an installed host still reports fatal at most once per message", () => {
    const host = installFakeHost();
    installGuest();
    receive(123 as unknown as string);
    receive("");
    const fatal = host.ofType("fatal");
    expect(fatal).toHaveLength(2);
    for (const m of fatal) {
      expect((m as { message: string }).message).toMatch(/undecodable host message/);
    }
  });
});
