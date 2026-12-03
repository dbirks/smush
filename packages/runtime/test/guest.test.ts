import { afterEach, describe, expect, it } from "vitest";
import {
  getInstanceId,
  installGuest,
  log,
  onEvent,
  onLifecycle,
  postMessage,
  setReactMounter,
  __testing,
} from "../src/index.js";
import type { UiEvent } from "../src/index.js";
import { fakeTree, installFakeHost, tick } from "./fake-host.js";

afterEach(() => {
  __testing.resetForTests();
});

function scriptApp(main: () => unknown): void {
  (globalThis as { __smushApp?: unknown }).__smushApp = { kind: "script", default: main };
}

describe("installGuest (R-01 guest side, §6.1)", () => {
  it("is idempotent and installs the receive entry point", () => {
    installFakeHost({ instanceId: "boot" });
    const a = installGuest();
    const b = installGuest();
    expect(a).toBe(b);
    expect(typeof (globalThis as { __smushGuest?: unknown }).__smushGuest).toBe("object");
  });

  it("routes console.* to log messages and truncates to 4096 chars", () => {
    const host = installFakeHost();
    installGuest();
    console.log("hello", { a: 1 });
    console.warn("careful");
    console.error("bad", new Error("boom"));
    console.log("x".repeat(5000));
    const logs = host.ofType("log") as { level: string; message: string }[];
    expect(logs.map((l) => l.level)).toEqual(["info", "warn", "error", "info"]);
    expect(logs[0]?.message).toBe('hello {"a":1}');
    expect(logs[2]?.message).toBe("bad Error: boom");
    expect(logs[3]?.message).toHaveLength(4096);
    log("debug", "typed call");
    expect((host.ofType("log").at(-1) as { level: string }).level).toBe("debug");
  });

  it("restores the engine console on reset", () => {
    installFakeHost();
    installGuest();
    const patched = console.log;
    __testing.resetForTests();
    expect(console.log).not.toBe(patched);
  });

  it("posts ready for a script app and posts it only once", async () => {
    const host = installFakeHost();
    scriptApp(async () => {
      await Promise.resolve();
    });
    await installGuest().start();
    await installGuest().start();
    const ready = host.ofType("ready");
    expect(ready).toEqual([{ type: "ready", entryKind: "script" }]);
  });

  it("posts ready on the first ui.commit even while main is still running", async () => {
    const host = installFakeHost();
    let release = (): void => undefined;
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    scriptApp(async () => {
      postMessage({ type: "ui.commit", tree: fakeTree(0) as never });
      await gate;
    });
    const started = installGuest().start();
    await tick(3);
    expect(host.ofType("ready")).toHaveLength(1);
    release();
    await started;
    expect(host.ofType("ready")).toHaveLength(1);
  });

  it("posts fatal when the script main throws and keeps start() resolved", async () => {
    const host = installFakeHost();
    scriptApp(async () => {
      throw new Error("kaput");
    });
    await expect(installGuest().start()).resolves.toBeUndefined();
    const fatal = host.ofType("fatal")[0] as { message: string; stack: string };
    expect(fatal.message).toBe("kaput");
    expect(fatal.stack).toContain("kaput");
    expect(host.ofType("ready")).toEqual([]);
  });

  it("posts fatal when no app entry is present", async () => {
    const host = installFakeHost();
    await installGuest().start();
    const fatal = host.ofType("fatal")[0] as { message: string };
    expect(fatal.message).toMatch(/__smushApp/);
  });

  it("mounts a react app through the registered mounter", async () => {
    const host = installFakeHost();
    const component = { name: "App" };
    const seen: unknown[] = [];
    setReactMounter((c) => seen.push(c));
    (globalThis as { __smushApp?: unknown }).__smushApp = { kind: "react", default: component };
    await installGuest().start();
    expect(seen).toEqual([component]);
    expect(host.ofType("ready")).toEqual([{ type: "ready", entryKind: "react" }]);
  });

  it("posts fatal for a react app with no mounter", async () => {
    const host = installFakeHost();
    (globalThis as { __smushApp?: unknown }).__smushApp = { kind: "react", default: () => undefined };
    await installGuest().start();
    expect((host.ofType("fatal")[0] as { message: string }).message).toMatch(/setReactMounter/);
  });

  it("reports undecodable host messages as fatal", () => {
    const host = installFakeHost();
    installGuest();
    host.deliverRaw("{not json");
    expect((host.ofType("fatal")[0] as { message: string }).message).toMatch(/undecodable host message/);
    host.deliver({ type: "nonsense" } as never);
    expect(host.ofType("fatal")).toHaveLength(1);
  });
});

describe("event pump (R-04)", () => {
  function pressEvent(handlerId = "h1"): UiEvent {
    return {
      instanceId: getInstanceId(),
      revision: 0,
      nodeId: "n0",
      eventType: "press",
      handlerId,
    };
  }

  it("delivers ui.event to subscribers and honours unsubscribe", () => {
    const host = installFakeHost({ instanceId: "pump" });
    installGuest();
    const seen: UiEvent[] = [];
    const off = onEvent((e) => seen.push(e));
    host.deliver({ type: "ui.event", event: pressEvent() });
    expect(seen).toHaveLength(1);
    expect(getInstanceId()).toBe("ipump");
    off();
    host.deliver({ type: "ui.event", event: pressEvent("h2") });
    expect(seen).toHaveLength(1);
  });

  it("logs a listener that throws instead of killing the pump", () => {
    const host = installFakeHost();
    installGuest();
    onEvent(() => {
      throw new Error("listener broke");
    });
    let reached = 0;
    onEvent(() => {
      reached += 1;
    });
    host.deliver({ type: "ui.event", event: pressEvent() });
    expect(reached).toBe(1);
    expect((host.ofType("log").at(-1) as { level: string; message: string }).message).toMatch(/listener broke/);
  });

  it("forwards lifecycle phases and stops after shutdown", () => {
    const host = installFakeHost();
    installGuest();
    const phases: string[] = [];
    onLifecycle((p) => phases.push(p));
    host.deliver({ type: "lifecycle", phase: "start" });
    host.deliver({ type: "lifecycle", phase: "resume" });
    host.deliver({ type: "lifecycle", phase: "suspend" });
    host.deliver({ type: "lifecycle", phase: "stop" });
    expect(phases).toEqual(["start", "resume", "suspend", "stop"]);
    installGuest().shutdown();
    host.deliver({ type: "lifecycle", phase: "resume" });
    expect(phases).toEqual(["start", "resume", "suspend", "stop"]);
  });

  it("validates listeners and bounds the subscription count", () => {
    installFakeHost();
    installGuest();
    expect(() => onEvent(undefined as unknown as () => void)).toThrow(/listener function/);
    const offs: (() => void)[] = [];
    for (let i = 0; i < 256; i += 1) offs.push(onEvent(() => undefined));
    expect(__testing.listenerCount().events).toBe(256);
    expect(() => onEvent(() => undefined)).toThrow(/too many event listeners/);
    offs[0]?.();
    expect(() => onEvent(() => undefined)).not.toThrow();
  });
});
