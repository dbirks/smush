import { afterEach, describe, expect, it } from "vitest";
import { call, getInstanceId, installGuest, postMessage, SmushError, __testing } from "../src/index.js";
import type { BridgeResponse } from "../src/index.js";
import { installFakeHost, tick, type FakeHost } from "./fake-host.js";

const ok = (requestId: string, result: unknown): BridgeResponse => ({ v: 1, requestId, ok: true, result });
const err = (requestId: string, code: string, message = "nope", retryable = false): BridgeResponse => ({
  v: 1,
  requestId,
  ok: false,
  error: { code, message, retryable },
});

/** Host + guest wiring; installGuest is what makes host.deliver() work. */
function boot(opts: { instanceId?: string } = {}): FakeHost {
  const host = installFakeHost(opts);
  installGuest();
  return host;
}

function firstRequestId(host: FakeHost): string {
  const sent = host.ofType("bridge.request")[0] as unknown as { request: { requestId: string } };
  return sent.request.requestId;
}

afterEach(() => {
  __testing.resetForTests();
});

describe("bridge call (R-04, SDK-04)", () => {
  it("sends a bridge.request and resolves with the matching response", async () => {
    const host = boot({ instanceId: "seed1" });
    const p = call<{ got: number }>("device.time", { unit: "ms" }, { version: 2 });
    const sent = host.ofType("bridge.request")[0] as unknown as { request: Record<string, unknown> };
    expect(sent.request).toEqual({
      v: 1,
      requestId: "r1",
      method: "device.time",
      methodVersion: 2,
      args: { unit: "ms" },
    });
    host.deliver({ type: "bridge.response", response: ok("r1", { got: 7 }) });
    await expect(p).resolves.toEqual({ got: 7 });
  });

  it("rejects with a SmushError carrying the wire code", async () => {
    const host = boot();
    const p = call("storage.get");
    const id = firstRequestId(host);
    host.deliver({ type: "bridge.response", response: err(id, "DENIED", "not granted", false) });
    const failure = await p.then(() => null).catch((e: unknown) => e);
    expect(failure).toBeInstanceOf(SmushError);
    const se = failure as SmushError;
    expect(se.code).toBe("DENIED");
    expect(se.message).toBe("not granted");
    expect(se.retryable).toBe(false);
    expect(se.name).toBe("SmushError");
  });

  it("maps an unknown wire code to INTERNAL", async () => {
    const host = boot();
    const p = call("storage.get");
    const id = firstRequestId(host);
    host.deliver({ type: "bridge.response", response: err(id, "WEIRD_CODE", "surprise", true) });
    await expect(p).rejects.toMatchObject({ code: "INTERNAL", retryable: true });
  });

  it("rejects with TIMEOUT (retryable) when the host never answers", async () => {
    installFakeHost();
    const p = call("ai.complete", {}, { timeoutMs: 5 });
    const failure = (await p.then(() => undefined).catch((e: unknown) => e)) as SmushError;
    expect(failure).toBeInstanceOf(SmushError);
    expect(failure.code).toBe("TIMEOUT");
    expect(failure.retryable).toBe(true);
    expect(failure.details).toEqual({ timeoutMs: 5 });
    expect(__testing.pendingCount()).toBe(0);
  });

  it("rejects the 257th concurrent call with QUOTA without posting it", async () => {
    const host = installFakeHost();
    const open: Promise<unknown>[] = [];
    for (let i = 0; i < 256; i += 1) {
      open.push(call("jobs.list", { i: i }, { timeoutMs: 0 }).catch((e: unknown) => e));
    }
    expect(__testing.pendingCount()).toBe(256);
    const overflow = await call("jobs.list", {}, { timeoutMs: 0 }).then(
      () => null,
      (e: SmushError) => e,
    );
    expect(overflow).toBeInstanceOf(SmushError);
    expect((overflow as SmushError).code).toBe("QUOTA");
    expect((overflow as SmushError).retryable).toBe(true);
    expect(host.ofType("bridge.request")).toHaveLength(256);
    // Clean up: shutdown cancels everything pending so no unhandled rejections survive.
    installGuest().shutdown();
    const settled = await Promise.all(open);
    expect((settled[0] as SmushError).code).toBe("CANCELLED");
    expect(__testing.pendingCount()).toBe(0);
  });

  it("shutdown rejects pending calls with CANCELLED and refuses new calls", async () => {
    installFakeHost();
    const p = call("device.info", {}, { timeoutMs: 0 }).then(
      () => undefined,
      (e: SmushError) => e,
    );
    expect(__testing.pendingCount()).toBe(1);
    installGuest().shutdown();
    const failure = (await p) as SmushError;
    expect(failure.code).toBe("CANCELLED");
    expect(failure.retryable).toBe(false);
    await expect(call("device.info")).rejects.toMatchObject({ code: "CANCELLED" });
  });

  it("ignores late, unknown and duplicate responses", async () => {
    const host = boot();
    const p = call<string>("device.locale");
    const id = firstRequestId(host);
    host.deliver({ type: "bridge.response", response: ok(id, "first") });
    expect(await p).toBe("first");
    // duplicate for a settled request, and one for an id that never existed: both dropped, no throw.
    host.deliver({ type: "bridge.response", response: ok(id, "second") });
    host.deliver({ type: "bridge.response", response: ok("r4242", "stray") });
    host.deliver({ type: "bridge.response", response: err("r4242", "INTERNAL") });
    expect(__testing.pendingCount()).toBe(0);
    await tick(1);
    expect(host.ofType("fatal")).toEqual([]);
  });

  it("rejects invalid method names and non-object args up front", async () => {
    installFakeHost();
    await expect(call("storage")).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
    await expect(call("Storage.get")).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
    await expect(call("storage.get", null as unknown as Record<string, unknown>)).rejects.toMatchObject({
      code: "INVALID_ARGUMENT",
    });
    await expect(call("storage.get", {}, { version: 0 })).rejects.toMatchObject({
      code: "INVALID_ARGUMENT",
    });
  });

  it("settles once even when postMessage throws", async () => {
    const host = installFakeHost();
    host.post = (): never => {
      throw new Error("host channel closed");
    };
    await expect(call("device.info", { bad: 1n as unknown as number })).rejects.toBeInstanceOf(SmushError);
    expect(__testing.pendingCount()).toBe(0);
  });
});

describe("postMessage safety (SDK-04)", () => {
  it("throws on cyclic payloads instead of sending them", () => {
    installFakeHost();
    const cyclic: Record<string, unknown> = { a: 1 };
    cyclic.self = cyclic;
    expect(() =>
      postMessage({ type: "ui.commit", tree: { protocol: 1, instanceId: "i1", revision: 0, root: cyclic as never } }),
    ).toThrow(/not serializable|cycle/i);
  });

  it("throws on NaN/Infinity and bigint", () => {
    installFakeHost();
    expect(() =>
      postMessage({
        type: "ui.commit",
        tree: {
          protocol: 1,
          instanceId: "i1",
          revision: 0,
          root: { id: "n0", type: "Slider", props: { value: Number.NaN }, children: [] },
        },
      }),
    ).toThrow(/non-finite/);
    expect(() =>
      postMessage({
        type: "ui.commit",
        tree: {
          protocol: 1,
          instanceId: "i1",
          revision: 0,
          root: { id: "n0", type: "Slider", props: { value: 1n as unknown as number }, children: [] },
        },
      }),
    ).toThrow(/bigint/);
  });

  it("refuses to post when no host is installed", () => {
    expect(() => postMessage({ type: "log", level: "info", message: "x" })).toThrow(/no host bridge/);
  });
});

describe("instance id", () => {
  it("uses the host seed and stays stable", () => {
    installFakeHost({ instanceId: "seed9" });
    const a = getInstanceId();
    expect(a).toBe("iseed9");
    expect(getInstanceId()).toBe(a);
  });

  it("falls back to a runtime counter", () => {
    installFakeHost();
    expect(getInstanceId()).toBe("i1");
    __testing.resetInstanceId();
    expect(getInstanceId()).toBe("i2");
  });
});
