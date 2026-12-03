import { describe, expect, it } from "vitest";
import { INTERRUPT_ERROR_MESSAGE, SmushVm } from "../src/vm.js";

describe("SmushVm (QuickJS-NG)", () => {
  it("installs only the §6.1 host globals and runs guest receive + timers", async () => {
    const posts: string[] = [];
    const logs: Array<{ level: string; message: string }> = [];
    const fatals: string[] = [];

    const vm = await SmushVm.create(
      "watch",
      {
        onPost: (j) => posts.push(j),
        onLog: (level, message) => logs.push({ level, message }),
        onFatal: (m) => fatals.push(m),
        now: () => 1234567890,
      },
    );

    const ok = vm.evalBundle(`
      var globalsCheck = {
        hasPost: typeof __smushHost.post,
        now: __smushHost.now(),
        hasFetch: typeof fetch,
        hasWindow: typeof window,
        hasProcess: typeof process,
        hasRequire: typeof require
      };
      console.log("globals", globalsCheck.now);
      __smushHost.post(JSON.stringify({ type: "ready", entryKind: "script" }));
      globalThis.__smushGuest = {
        receive: function(raw) {
          var msg = JSON.parse(raw);
          __smushHost.post(JSON.stringify({ type: "log", level: "info", message: "got:" + msg.type + ":" + globalsCheck.hasFetch + ":" + globalsCheck.hasWindow }));
        }
      };
      var t1 = setTimeout(function() { console.warn("should-not-fire"); }, 50);
      clearTimeout(t1);
      setTimeout(function(x) { console.info("timer:" + x); }, 5, 42);
    `);

    expect(ok).toBe(true);
    expect(fatals).toEqual([]);
    expect(posts).toContain(JSON.stringify({ type: "ready", entryKind: "script" }));

    vm.deliver(JSON.stringify({ type: "lifecycle", phase: "start" }));
    expect(posts).toContain(
      JSON.stringify({ type: "log", level: "info", message: "got:lifecycle:undefined:undefined" }),
    );

    await new Promise((r) => setTimeout(r, 30));
    expect(logs.some((l) => l.message === "timer:42")).toBe(true);
    expect(logs.some((l) => l.message === "should-not-fire")).toBe(false);
    vm.dispose();
  });

  it("interrupts infinite loops and disposes the VM", async () => {
    const fatals: string[] = [];
    const vm = await SmushVm.create(
      "watch",
      {
        onPost: () => {},
        onLog: () => {},
        onFatal: (m) => fatals.push(m),
      },
      { limits: { evalSliceMs: 60 } },
    );

    const ok = vm.evalBundle("while (true) {}");
    expect(ok).toBe(false);
    expect(vm.isDisposed).toBe(true);
    expect(fatals).toEqual([INTERRUPT_ERROR_MESSAGE]);
  });

  it("enforces watch 16 MiB memory limit", async () => {
    const fatals: string[] = [];
    // This case asserts the heap cap, not the time slice: a generous eval slice keeps a loaded CI machine from
    // tripping the 2 s interrupt before the 16 MiB watch limit (the slice has its own test above).
    const vm = await SmushVm.create("watch", {
      onPost: () => {},
      onLog: () => {},
      onFatal: (m) => fatals.push(m),
    }, { limits: { evalSliceMs: 30_000 } });

    const ok = vm.evalBundle(`
      var arr = [];
      for (var i = 0; i < 600000; i++) {
        arr.push({ i: i, s: "payload-" + i + "-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" });
      }
    `);
    expect(ok).toBe(false);
    expect(fatals[0]).toContain("memory limit");
    expect(vm.isDisposed).toBe(true);
  });

  it("enforces max 256 pending timers", async () => {
    const fatals: string[] = [];
    const vm = await SmushVm.create("watch", {
      onPost: () => {},
      onLog: () => {},
      onFatal: (m) => fatals.push(m),
    });

    const ok = vm.evalBundle(`
      for (var i = 0; i < 260; i++) {
        setTimeout(function() {}, 10000);
      }
    `);
    expect(ok).toBe(false);
    expect(fatals[0]).toContain("Pending timer quota exceeded");
    vm.dispose();
  });
});
