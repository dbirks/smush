import { afterEach, describe, expect, it, vi } from "vitest";
import { haptics, log, storage } from "../src/index.ts";
import { capability } from "../src/invoke.ts";
import { type MockHost } from "./mockHost.ts";
import { settled, setup } from "./helper.ts";

let host: MockHost | undefined;
afterEach(() => {
  host?.dispose();
  vi.useRealTimers();
  host = undefined;
});

describe("bridge envelope (SDK-04)", () => {
  it("posts one bridge.request with exactly the five envelope fields", async () => {
    host = setup();
    await storage.set("counter", [1, 2]);
    const messages = host.messages();
    expect(messages).toHaveLength(1);
    expect(messages[0]?.type).toBe("bridge.request");
    const request = host.lastRequest() as unknown as Record<string, unknown>;
    expect(Object.keys(request).sort()).toEqual(["args", "method", "methodVersion", "requestId", "v"]);
    expect(request.v).toBe(1);
    expect(String(request.requestId)).toMatch(/^r[0-9]{1,15}$/);
    expect(request.method).toBe("storage.set");
    expect(request.methodVersion).toBe(capability("storage.set").version);
    expect(request.args).toEqual({ key: "counter", value: [1, 2] });
  });

  it("settles with TIMEOUT when the host never answers, using the registry timeout", async () => {
    host = setup({ auto: false });
    vi.useFakeTimers();
    try {
      const pending = haptics.play("success").catch((e: unknown) => e);
      await settled();
      await vi.advanceTimersByTimeAsync(capability("haptics.play").timeoutMs + 1);
      const err = (await pending) as { code?: string; retryable?: boolean };
      expect(err.code).toBe("TIMEOUT");
      expect(err.retryable).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it("settles once: duplicate responses are ignored", async () => {
    host = setup({ auto: false });
    const p = storage.get("counter");
    await settled();
    const id = host.lastRequest().requestId;
    host.respond(id, { found: true, value: "first" });
    host.respond(id, { found: true, value: "second" });
    await expect(p).resolves.toBe("first");
  });

  it("log namespaces post their methods and never reject", async () => {
    host = setup({ errors: { "log.error": { code: "UNAVAILABLE", message: "log ring disabled", retryable: false } } });
    await expect(log.info("app started", { version: 1 })).resolves.toBeUndefined();
    expect(host.lastRequest()).toMatchObject({ method: "log.info", args: { message: "app started", data: { version: 1 } } });
    await expect(log.error("boom")).resolves.toBeUndefined();
    expect(host.requests()).toHaveLength(2);
  });
});
