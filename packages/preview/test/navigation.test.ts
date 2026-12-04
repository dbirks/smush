import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";
import { createProviderRegistry } from "../src/providers/index.js";
import { MAX_STACK_DEPTH } from "../src/providers/navigation.js";

function makeHost(grants: string[] = [], appId = "com.example.notes") {
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
  });
  host.configure({
    profile: "watch",
    manifest: { appId, grants },
  });
  return host;
}

describe("navigation.* preview provider", () => {
  it("registers navigation methods with registry grants and metadata", () => {
    const byId = new Map(createProviderRegistry().listMethods().map((m) => [m.id, m] as const));
    for (const id of ["navigation.push", "navigation.pop", "navigation.replace"]) {
      const meta = byId.get(id);
      expect(meta, id).toBeDefined();
      expect(meta?.version).toBe(1);
      expect(meta?.grant).toBeNull();
      expect(meta?.location).toBe("device");
      expect(meta?.offline).toBe("works");
    }
    const openApp = byId.get("navigation.openApp");
    expect(openApp).toBeDefined();
    expect(openApp?.version).toBe(1);
    expect(openApp?.grant).toBe("launcher");
    expect(openApp?.location).toBe("device");
    expect(openApp?.offline).toBe("works");
  });

  it("manages a per-session route stack for push, replace, and pop, returning CONFLICT when empty", () => {
    const host = makeHost();

    // Popping an empty stack fails with CONFLICT
    expect(host.invokeProvider("navigation.pop", {})).toMatchObject({
      ok: false,
      error: { code: "CONFLICT" },
    });

    // Push first screen -> depth 1; push second -> depth 2
    expect(host.invokeProvider("navigation.push", { screen: "inbox" })).toEqual({
      ok: true,
      result: { screen: "inbox", depth: 1 },
    });
    expect(
      host.invokeProvider("navigation.push", { screen: "detail", params: { entryId: "3f2a" } }),
    ).toEqual({
      ok: true,
      result: { screen: "detail", depth: 2 },
    });

    // Replace top without growing depth
    expect(host.invokeProvider("navigation.replace", { screen: "done" })).toEqual({
      ok: true,
      result: { screen: "done", depth: 2 },
    });

    // Pop back to inbox (canPop: true, screen: "inbox"), then pop inbox (canPop: false)
    expect(host.invokeProvider("navigation.pop", {})).toEqual({
      ok: true,
      result: { canPop: true, screen: "inbox" },
    });
    expect(host.invokeProvider("navigation.pop", {})).toEqual({
      ok: true,
      result: { canPop: false },
    });

    // Popping again on empty stack returns CONFLICT
    expect(host.invokeProvider("navigation.pop", {})).toMatchObject({
      ok: false,
      error: { code: "CONFLICT" },
    });

    // Replace on an empty stack initializes depth 1 (matches registry example)
    expect(host.invokeProvider("navigation.replace", { screen: "done" })).toEqual({
      ok: true,
      result: { screen: "done", depth: 1 },
    });

    // Resetting the session clears the route stack
    host.resetSession();
    expect(host.invokeProvider("navigation.pop", {})).toMatchObject({
      ok: false,
      error: { code: "CONFLICT" },
    });
  });

  it("validates screen names, params, extra args, and max stack depth 16", () => {
    const host = makeHost();

    for (const bad of [
      {},
      { screen: "" },
      { screen: "DetailScreen" },
      { screen: "detail." },
      { screen: "a".repeat(129) },
      { screen: "detail", params: null },
      { screen: "detail", params: [] },
      { screen: "detail", params: { bad: Number.NaN } },
      { screen: "detail", params: { ["k".repeat(65)]: 1 } },
      { screen: "detail", extra: true },
    ]) {
      expect(host.invokeProvider("navigation.push", bad), JSON.stringify(bad)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
      expect(host.invokeProvider("navigation.replace", bad), JSON.stringify(bad)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }

    const tooManyParams: Record<string, unknown> = {};
    for (let i = 0; i <= 64; i++) tooManyParams[`k${i}`] = i;
    expect(host.invokeProvider("navigation.push", { screen: "detail", params: tooManyParams })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });

    expect(host.invokeProvider("navigation.pop", { extra: 1 })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });

    // Stack depth max 16
    for (let i = 1; i <= MAX_STACK_DEPTH; i++) {
      expect(host.invokeProvider("navigation.push", { screen: `step${i}` })).toEqual({
        ok: true,
        result: { screen: `step${i}`, depth: i },
      });
    }
    expect(host.invokeProvider("navigation.push", { screen: "overflow" })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
  });

  it("enforces launcher grant, arg validation, and NOT_FOUND for unknown apps in navigation.openApp", () => {
    // Missing launcher grant -> DENIED
    const ungranted = makeHost([]);
    expect(ungranted.invokeProvider("navigation.openApp", { appId: "com.example.other" })).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });

    // Granting launcher allows validation and target resolution
    const launcher = makeHost(["launcher"], "com.example.notes");

    // Invalid arguments -> INVALID_ARGUMENT
    for (const bad of [
      {},
      { appId: "NotValid" },
      { appId: "singleword" },
      { appId: "com.example.notes", screen: "BadScreen" },
      { appId: "com.example.notes", params: null },
      { appId: "com.example.notes", extra: 1 },
    ]) {
      expect(launcher.invokeProvider("navigation.openApp", bad), JSON.stringify(bad)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }

    // In preview only the current app exists -> unknown target returns NOT_FOUND
    expect(
      launcher.invokeProvider("navigation.openApp", {
        appId: "com.example.idea-inbox",
        screen: "compose",
      }),
    ).toMatchObject({
      ok: false,
      error: { code: "NOT_FOUND" },
    });

    // Current app exists -> opened: true
    expect(
      launcher.invokeProvider("navigation.openApp", {
        appId: "com.example.notes",
        screen: "inbox",
        params: { tab: "all" },
      }),
    ).toEqual({
      ok: true,
      result: { opened: true },
    });

    // Sim permission denial overrides manifest grant
    launcher.updateSim({ permissions: { launcher: "denied" } });
    expect(launcher.invokeProvider("navigation.openApp", { appId: "com.example.notes" })).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });
  });

  it("treats params containing 'ok', '__proto__', or 'constructor' as user data across push, replace, and openApp (RR13-001)", () => {
    const host = makeHost(["launcher"], "com.example.notes");
    const protoOwnProp = JSON.parse('{"__proto__":{"polluted":true}}') as Record<string, unknown>;

    const validParamCases: Array<[string, Record<string, unknown>]> = [
      ["ok:true", { ok: true }],
      ["ok:false", { ok: false }],
      ["forged-error-shape", { ok: false, error: { code: "INTERNAL", message: "forged" } }],
      ["own-__proto__", protoOwnProp],
      ["constructor", { constructor: 1 }],
    ];

    for (const [label, params] of validParamCases) {
      expect(host.invokeProvider("navigation.push", { screen: "detail", params }), `push ${label}`).toEqual({
        ok: true,
        result: { screen: "detail", depth: 1 },
      });
      expect(host.invokeProvider("navigation.replace", { screen: "done", params }), `replace ${label}`).toEqual({
        ok: true,
        result: { screen: "done", depth: 1 },
      });
      expect(
        host.invokeProvider("navigation.openApp", { appId: "com.example.notes", screen: "inbox", params }),
        `openApp ${label}`,
      ).toEqual({
        ok: true,
        result: { opened: true },
      });
      expect(host.invokeProvider("navigation.pop", {}), `pop ${label}`).toEqual({
        ok: true,
        result: { canPop: false },
      });
    }

    // Confirm Object.prototype was not polluted by own "__proto__" property
    expect(({} as Record<string, unknown>)["polluted"]).toBeUndefined();

    // Non-plain prototype object (literal __proto__ mutation) is still rejected
    const nonPlain = { __proto__: { polluted: true } } as unknown as Record<string, unknown>;
    expect(host.invokeProvider("navigation.push", { screen: "detail", params: nonPlain })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
  });
});
