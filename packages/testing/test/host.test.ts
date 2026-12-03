import { describe, expect, it, vi } from "vitest";
import { call, log, onEvent, postMessage } from "@smush/runtime";
import { EVIDENCE_LEVEL, FakeError, __smushTestingMarker, capabilityRow, createMockHost, fail } from "../src/index.js";
import type { UiEvent } from "@smush/runtime";

function tree(instanceId: string, revision: number, handler = "h1") {
  return {
    protocol: 1 as const,
    instanceId,
    revision,
    root: { id: "n1", type: "Button" as const, props: { testId: "button", onPress: handler }, children: [] },
  };
}

function event(overrides: Partial<UiEvent> = {}): UiEvent {
  return { instanceId: "imock", revision: 3, nodeId: "n1", eventType: "press", handlerId: "h1", ...overrides };
}

describe("mock host plumbing", () => {
  it("reports itself as mock evidence only", () => {
    expect(EVIDENCE_LEVEL).toBe("mock");
    expect(__smushTestingMarker).toBe("__smushTestingMarker");
    const host = createMockHost();
    try {
      expect(host.evidence).toBe("mock");
      expect(host.capabilities().some((row) => row.id === "storage.get")).toBe(true);
    } finally {
      host.dispose();
    }
  });

  it("captures ui commits, finds nodes by id or testId and records logs", () => {
    const host = createMockHost({ instanceId: "mock" });
    try {
      postMessage({ type: "ui.commit", tree: tree("imock", 3) });
      expect(host.tree()?.revision).toBe(3);
      expect(host.find("button")?.id).toBe("n1");
      expect(host.find("n1")?.props["onPress"]).toBe("h1");
      expect(host.find("missing")).toBeUndefined();
      log("info", "hello");
      log("verbose" as Parameters<typeof log>[0], "coerced to info");
      expect(host.logs()).toEqual([
        { level: "info", message: "hello" },
        { level: "info", message: "coerced to info" },
      ]);
      expect(host.messages().map((m) => m["type"])).toEqual(["ready", "ui.commit", "log", "log"]);
    } finally {
      host.dispose();
    }
  });

  it("runs a virtual clock for timers", () => {
    const host = createMockHost({ now: 1000 });
    try {
      const fn = vi.fn();
      setTimeout(fn, 10);
      expect(host.now()).toBe(1000);
      host.advance(9);
      expect(fn).not.toHaveBeenCalled();
      host.advance(1);
      expect(fn).toHaveBeenCalledOnce();
      expect(host.now()).toBe(1010);
      const later = vi.fn();
      setTimeout(later, 5);
      host.advance(5);
      expect(later).toHaveBeenCalledOnce();
      expect(() => host.advance(-1)).toThrow(RangeError);
    } finally {
      host.dispose();
    }
  });

  it("routes timers registered together in deadline order and clears them", () => {
    const host = createMockHost();
    try {
      const order: string[] = [];
      const first = setTimeout(() => order.push("first"), 5);
      setTimeout(() => order.push("second"), 20);
      setTimeout(() => order.push("third"), 5);
      clearTimeout(first);
      host.advance(100);
      expect(order).toEqual(["third", "second"]);
      expect(host.pendingTimers()).toBe(0);
    } finally {
      host.dispose();
    }
  });
});

describe("registry-driven defaults (SDK-03)", () => {
  it("answers a method that is not in the registry with UNAVAILABLE", async () => {
    const host = createMockHost();
    try {
      const err = await call("frobnicate.now", {}).then(() => null, (e: unknown) => e as { code: string; message: string; details: Record<string, unknown> });
      expect(err?.code).toBe("UNAVAILABLE");
      expect(err?.message).toContain("not in the capability registry");
      expect(err?.details).toMatchObject({ method: "frobnicate.now", reason: "unknown-method" });
    } finally {
      host.dispose();
    }
  });

  it("answers a registered but unfaked method with UNAVAILABLE carrying the method in details", async () => {
    const host = createMockHost();
    try {
      const err = await call("files.list", {}).then(() => null, (e: unknown) => e as { code: string; details: Record<string, unknown> });
      expect(err?.code).toBe("UNAVAILABLE");
      expect(err?.details).toMatchObject({ method: "files.list", namespace: "files", reason: "not-faked" });
      expect(capabilityRow("files.list")?.id).toBe("files.list");
    } finally {
      host.dispose();
    }
  });

  it("refuses to fake a method the registry does not know", () => {
    const host = createMockHost();
    try {
      expect(() => host.fake("db.getSneaky", () => ({}))).toThrow(/not in the capability registry/);
    } finally {
      host.dispose();
    }
  });

  it("rejects an unsupported methodVersion with INCOMPATIBLE", async () => {
    const host = createMockHost();
    try {
      host.fakeResult("storage.get", { found: false, value: null });
      const err = await call("storage.get", { key: "k" }, { version: 2 }).then(() => null, (e: unknown) => e as { code: string; details: Record<string, unknown> });
      expect(err?.code).toBe("INCOMPATIBLE");
      expect(err?.details).toMatchObject({ method: "storage.get", requested: 2, supported: 1 });
    } finally {
      host.dispose();
    }
  });

  it("validates arguments against the registry input schema before the fake runs", async () => {
    const host = createMockHost();
    const seen: unknown[] = [];
    try {
      host.fake("storage.set", (args) => {
        seen.push(args);
        return { applied: true };
      });
      await expect(call("storage.set", { value: 1 })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" }); // missing key
      await expect(call("storage.set", { key: "bad key!", value: 1 })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      await expect(call("storage.set", { key: "ok", value: 1, extra: true })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      expect(seen).toEqual([]);
      await expect(call("storage.set", { key: "ok", value: 1 })).resolves.toEqual({ applied: true });
      expect(seen).toEqual([{ key: "ok", value: 1 }]);
    } finally {
      host.dispose();
    }
  });

  it("reports a fake result that violates the registry output schema as INTERNAL", async () => {
    const host = createMockHost();
    try {
      host.fake("storage.get", () => ({ found: "yes" }));
      const err = await call("storage.get", { key: "k" }).then(() => null, (e: unknown) => e as { code: string; message: string });
      expect(err?.code).toBe("INTERNAL");
      expect(err?.message).toContain("output schema");
    } finally {
      host.dispose();
    }
  });

  it("maps thrown codes, downgrading ones the method does not declare", async () => {
    const host = createMockHost();
    try {
      host.fakeError("storage.get", "DENIED", "user said no");
      await expect(call("storage.get", { key: "k" })).rejects.toMatchObject({ code: "DENIED", message: "user said no" });
      host.fake("storage.keys", () => fail("CONFLICT", "storage.keys does not declare CONFLICT"));
      const err = await call("storage.keys", {}).then(() => null, (e: unknown) => e as { code: string; details?: Record<string, unknown> });
      expect(err?.code).toBe("INTERNAL");
      expect(err?.details?.["method"]).toBe("storage.keys");
      expect(new FakeError("NOT_A_CODE", "x").code).toBe("INTERNAL");
    } finally {
      host.dispose();
    }
  });

  it("stops every call with CANCELLED after shutdown and restores globals on dispose", async () => {
    const setTimeoutBefore = globalThis.setTimeout;
    const host = createMockHost();
    expect(globalThis.setTimeout).not.toBe(setTimeoutBefore);
    try {
      host.fake("storage.get", () => new Promise<never>(() => undefined));
      const pending = call("storage.get", { key: "k" }, { timeoutMs: 0 });
      host.shutdown();
      await expect(pending).rejects.toMatchObject({ code: "CANCELLED" });
      await expect(call("storage.get", { key: "k" })).rejects.toMatchObject({ code: "CANCELLED" });
      expect(host.requests()).toHaveLength(1);
    } finally {
      host.dispose();
    }
    expect(globalThis.setTimeout).toBe(setTimeoutBefore);
  });
});

describe("host event dispatch and staleness (AC-30)", () => {
  it("delivers a fresh tap to the app", () => {
    const host = createMockHost({ instanceId: "mock" });
    try {
      const listener = vi.fn();
      const off = onEvent(listener);
      postMessage({ type: "ui.commit", tree: tree("imock", 3) });
      expect(host.tap("button")).toBe(true);
      expect(listener).toHaveBeenCalledWith(expect.objectContaining({ nodeId: "n1", handlerId: "h1", revision: 3 }));
      off();
    } finally {
      host.dispose();
    }
  });

  it("ignores events addressed to another instance", () => {
    const host = createMockHost({ instanceId: "mock" });
    try {
      const listener = vi.fn();
      onEvent(listener);
      postMessage({ type: "ui.commit", tree: tree("imock", 3) });
      expect(host.deliver(event({ instanceId: "iother" }))).toBe(false);
      expect(listener).not.toHaveBeenCalled();
      expect(host.ignored()).toEqual([{ event: expect.objectContaining({ instanceId: "iother" }), reason: "stale-instance" }]);
    } finally {
      host.dispose();
    }
  });

  it("ignores stale and future revisions, tolerating the previous commit", () => {
    const host = createMockHost({ instanceId: "mock" });
    try {
      const listener = vi.fn();
      onEvent(listener);
      postMessage({ type: "ui.commit", tree: tree("imock", 3) });
      expect(host.deliver(event({ revision: 1 }))).toBe(false);
      expect(host.deliver(event({ revision: 4 }))).toBe(false);
      expect(host.deliver(event({ revision: 2 }))).toBe(true);
      expect(host.deliver(event({ revision: 3 }))).toBe(true);
      expect(listener).toHaveBeenCalledTimes(2);
      expect(host.ignored().map((entry) => entry.reason)).toEqual(["stale-revision", "future-revision"]);
    } finally {
      host.dispose();
    }
  });

  it("ignores events whose handler is not in the committed tree or before any commit", () => {
    const host = createMockHost({ instanceId: "mock" });
    try {
      const listener = vi.fn();
      onEvent(listener);
      expect(host.deliver(event())).toBe(false);
      expect(host.ignored()[0]?.reason).toBe("no-tree");
      postMessage({ type: "ui.commit", tree: tree("imock", 3) });
      expect(host.deliver(event({ handlerId: "h9" }))).toBe(false);
      expect(host.ignored().map((entry) => entry.reason)).toEqual(["no-tree", "unknown-handler"]);
      expect(listener).not.toHaveBeenCalled();
      expect(() => host.tap("nonexistent")).toThrow(/No press handler/);
    } finally {
      host.dispose();
    }
  });

  it("counts bridge requests and responses for assertions", async () => {
    const host = createMockHost();
    try {
      host.fake("storage.get", ({ key }) => ({ found: key === "here", value: key === "here" ? 1 : null }));
      await call("storage.get", { key: "here" });
      await call("storage.get", { key: "gone" });
      expect(host.requests().map((request) => request.args)).toEqual([{ key: "here" }, { key: "gone" }]);
      expect(host.responses().filter((response) => response.ok)).toHaveLength(2);
    } finally {
      host.dispose();
    }
  });
});
