// Engine-containment regressions for the self-built QuickJS-NG 0.18.0 preview wasm
// (docs/reviews/qjs-preview-switch-review.md QJS-PV-02, QJS-PV-04, QJS-PV-07).
//
// All three live in one file on purpose: the wasm module is cached per process, so a single
// `Aborted(...)` anywhere in this file poisons every case here and the suite fails loudly.
import { describe, expect, it } from "vitest";
import {
  ENGINE_ABORT_ERROR_MESSAGE,
  INTERRUPT_ERROR_MESSAGE,
  SmushVm,
  isEngineAbort,
  type VmLimits,
} from "../src/vm.js";

const WATCH_MEMORY_FATAL = "Script exceeded memory limit (16 MiB)";

function collect() {
  const fatals: string[] = [];
  return {
    fatals,
    callbacks: {
      onPost: () => {},
      onLog: () => {},
      onFatal: (m: string) => {
        fatals.push(m);
      },
    },
  };
}

describe("SmushVm engine containment (QJS-PV-02/04/07)", () => {
  // QJS-PV-02. The vendored wasm is built with C asserts enabled: JS_FreeRuntime aborts the whole
  // WebAssembly instance (`Aborted(Assertion failed: list_empty(&rt->gc_obj_list) ...)`) if a
  // JSValue handle is still live when the runtime is freed. A guest OOM lands in exactly that
  // moment, so the OOM path must free every handle it owns before freeing the runtime. One leaked
  // handle would turn a guest OOM into a dead preview worker, so this drives the OOM path over and
  // over on fresh VMs and requires one clean fatal each time.
  const OBJECT_FILL = `
    var arr = [];
    for (var i = 0; i < 600000; i++) {
      arr.push({ i: i, s: "payload-" + i + "-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx" });
    }`;
  const STRING_FILL = `
    var arr = [];
    for (var i = 0; i < 200000; i++) {
      arr.push("str-" + i + "-" + "y".repeat(200));
    }`;

  it("disposes cleanly through 12 guest OOMs, with no wasm abort", async () => {
    for (let round = 0; round < 12; round++) {
      const { fatals, callbacks } = collect();
      const vm = await SmushVm.create("watch", callbacks, {
        // The OOM must not race the time slice: this case is about dispose safety.
        limits: { evalSliceMs: 30_000 },
      });
      const ok = vm.evalBundle(round % 2 === 0 ? OBJECT_FILL : STRING_FILL);
      expect(ok, `round ${round} must fail`).toBe(false);
      expect(vm.isDisposed, `round ${round} must be disposed`).toBe(true);
      // Exactly one fatal, and not an abort: a second fatal here means dispose() itself aborted.
      expect(fatals, `round ${round} fatals`).toEqual([WATCH_MEMORY_FATAL]);
      // A disposed VM stays inert instead of re-reporting fatals off the dead runtime.
      expect(vm.evalBundle("1")).toBe(false);
      expect(vm.start()).toBe(false);
      expect(vm.deliver("{}")).toBe(false);
      expect(fatals, `round ${round} stayed inert`).toEqual([WATCH_MEMORY_FATAL]);
    }
  }, 240_000);

  it("still runs a fresh VM after the OOM storm (the wasm instance did not abort)", async () => {
    const posts: string[] = [];
    const { fatals, callbacks } = collect();
    const vm = await SmushVm.create("watch", {
      ...callbacks,
      onPost: (json: string) => {
        posts.push(json);
      },
    });
    expect(vm.evalBundle('__smushHost.post(JSON.stringify({ type: "alive" }))')).toBe(true);
    expect(fatals).toEqual([]);
    expect(posts).toEqual([JSON.stringify({ type: "alive" })]);
    vm.dispose();
  }, 60_000);

  // QJS-PV-04. Preview parity with the native engine leans on QuickJS-NG honouring the interrupt
  // while an Array.prototype method is running, so an array-heavy guest cannot outrun its slice.
  // This drives Array.prototype.sort over 500k live strings with a guest comparator under a 60 ms
  // slice: the same workload finishes in ~1.5 s with a generous slice (the control below), so the
  // fatal must be the deadline, and it must arrive promptly. 500k strings fit the phone cap.
  const ARRAY_BUNDLE = `
    var dict = [];
    for (var j = 0; j < 4096; j++) dict.push("k" + String.fromCharCode(65 + (j % 26)) + j);
    var a = new Array(500000);
    for (var i = 0; i < a.length; i++) a[i] = dict[(i * 2654435761) % 4096];
    globalThis.__smushGuest = {
      receive: function () {
        a.sort(function (x, y) { return x < y ? -1 : x > y ? 1 : 0; });
        return 1;
      }
    };
  `;
  const arrayLimits: Partial<VmLimits> = { evalSliceMs: 30_000, sliceMs: 60 };

  it("interrupts Array.prototype.sort inside the time slice and disposes the VM", async () => {
    const { fatals, callbacks } = collect();
    const vm = await SmushVm.create("iphone", callbacks, { limits: arrayLimits });
    expect(vm.evalBundle(ARRAY_BUNDLE)).toBe(true);
    expect(fatals).toEqual([]);

    const started = Date.now();
    const ok = vm.deliver(JSON.stringify({ type: "lifecycle", phase: "start" }));
    const elapsed = Date.now() - started;

    expect(ok).toBe(false);
    expect(fatals).toEqual([INTERRUPT_ERROR_MESSAGE]);
    expect(vm.isDisposed).toBe(true);
    // The slice is 60 ms and the interrupt is polled per guest opcode; anything past 10 s means
    // the deadline was not honoured inside the builtin.
    expect(elapsed).toBeLessThan(10_000);
  }, 120_000);

  it("runs the same array workload to completion when the slice is generous", async () => {
    // Control for the case above: the bundle works, so the interrupt fatal is the deadline and not
    // a crash or an OOM.
    const { fatals, callbacks } = collect();
    const vm = await SmushVm.create("iphone", callbacks, {
      limits: { ...arrayLimits, sliceMs: 30_000 },
    });
    expect(vm.evalBundle(ARRAY_BUNDLE)).toBe(true);
    expect(vm.deliver("{}")).toBe(true);
    expect(fatals).toEqual([]);
    vm.dispose();
  }, 120_000);

  // QJS-PV-07. An emscripten abort raised by the engine itself surfaces as an Error whose message
  // starts with `Aborted(` (a wasm trap as WebAssembly.RuntimeError): neither is opaque and neither
  // says "out of memory", so before the fix it reported a fatal WITHOUT disposing, and every later
  // call re-threw into another fatal. The wasm instance is unusable after an abort, so the VM goes.
  it("recognises engine aborts", () => {
    expect(
      isEngineAbort(
        new Error("Aborted(Assertion failed: x)"),
        "Aborted(Assertion failed: x)",
      ),
    ).toBe(true);
    expect(isEngineAbort(new Error("Aborted(build)"), "Error: Aborted(build)")).toBe(true);
    expect(isEngineAbort(new WebAssembly.RuntimeError("trap"), "out of bounds memory access")).toBe(true);
    expect(isEngineAbort(new Error("nope"), "nope")).toBe(false);
    // A guest message that merely mentions Aborted( is not an abort.
    expect(isEngineAbort(new Error("x"), "thrown: Aborted( inside")).toBe(false);
  });

  it("disposes the VM when the engine aborts during eval", async () => {
    // No guest can trigger a real C assert on this build (that is QJS-PV-02's point), so the abort
    // is injected where the engine call happens.
    const { fatals, callbacks } = collect();
    const vm = await SmushVm.create("watch", callbacks);
    const internals = vm as unknown as {
      ctx: { evalCode: (code: string, file: string, opts: unknown) => never };
    };
    internals.ctx.evalCode = () => {
      throw new Error(
        "Aborted(Assertion failed: list_empty(&rt->gc_obj_list), at: quickjs-amalgam.c:13608, JS_FreeRuntime)",
      );
    };

    expect(vm.evalBundle("1")).toBe(false);
    expect(fatals).toEqual([ENGINE_ABORT_ERROR_MESSAGE]);
    expect(vm.isDisposed).toBe(true);

    // The VM stays inert: no cascade of fatals off the dead runtime.
    expect(vm.evalBundle("1")).toBe(false);
    expect(vm.deliver("{}")).toBe(false);
    expect(vm.start()).toBe(false);
    expect(fatals).toEqual([ENGINE_ABORT_ERROR_MESSAGE]);
  });

  it("classifies an Aborted( exception travelling out through the engine", async () => {
    // The real path an in-engine abort takes on the way out: the exception crosses a host callback
    // boundary and the engine re-raises it, so the message (not the Error class) survives.
    const { fatals, callbacks } = collect();
    const vm = await SmushVm.create("watch", {
      ...callbacks,
      onPost: () => {
        throw new Error("Aborted(Assertion failed: list_empty(&rt->gc_obj_list), at: quickjs-amalgam.c:13608)");
      },
    });
    expect(vm.evalBundle('__smushHost.post("boom")')).toBe(false);
    expect(fatals).toEqual([ENGINE_ABORT_ERROR_MESSAGE]);
    expect(vm.isDisposed).toBe(true);
  });
});
