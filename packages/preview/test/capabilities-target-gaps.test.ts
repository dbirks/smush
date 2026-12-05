/**
 * RR36-008: `capabilities.status` must not advertise a method that both native hosts deliberately
 * do not implement. The preview registers all 53 registry rows, so without consulting the recorded
 * gaps (`protocol/target-gaps.json`) it answers `supported:true` for `ai.models` while Android
 * (`clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt` `SUPPORTED`, 52 of 53)
 * and Apple (`clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift`
 * `implementedMethods`, 52 of 53) both answer `supported:false` / `reason:"not_supported"`. An agent
 * that feature-detects the method in preview would ship a call a watch refuses with `UNAVAILABLE`.
 *
 * The answer is sourced from the gap file itself (`providers/capabilities.ts` imports it with a vite
 * `?raw` import, the same way `web/src/pages/Sdk.tsx` does), never from a copied list, and only where
 * BOTH host families recorded the gap: a one-host gap must not dim the preview.
 */

import { readFileSync } from "node:fs";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createCapabilitiesMethods } from "../src/providers/capabilities.js";
import { createProviderRegistry } from "../src/providers/index.js";
import type { MethodMetadata, ProviderContext, ProviderResult } from "../src/providers/types.js";
import type { PreviewProfile } from "../src/protocol/types.js";

const GAPS_IMPORT = "../../../protocol/target-gaps.json?raw"; // resolved against this test file; same module as the src import
type GapMap = { [method: string]: { [target: string]: string | undefined } };

function readGapFile(): GapMap {
  return JSON.parse(
    readFileSync(new URL("../../../protocol/target-gaps.json", import.meta.url), "utf8"),
  ) as GapMap;
}

function ctx(profile: PreviewProfile, over: Partial<ProviderContext> = {}): ProviderContext {
  return {
    profile,
    manifest: { appId: "com.example.gaps", grants: ["ai.chat", "storage.db"] },
    fixtures: { ai: { models: [{ alias: "default", capabilities: ["chat"] }] } },
    sim: {},
    now: () => 1_700_000_000_000,
    addLog: () => {},
    getPermissionState: () => "granted",
    setPermissionState: () => {},
    ...over,
  };
}

/** The catalog the real preview host hands the provider (every registered row). */
function catalog(): MethodMetadata[] {
  return createProviderRegistry().listMethods();
}

function status(method: string, at: ProviderContext): ProviderResult {
  const methods = new Map(createCapabilitiesMethods(catalog).map((m) => [m.id, m] as const));
  return methods.get("capabilities.status")!.handler({ method }, at);
}

const NOT_SUPPORTED = {
  ok: true,
  result: {
    supported: false,
    configured: false,
    granted: false,
    online: true,
    available: false,
    reason: "not_supported",
  },
};

/** Reload `providers/capabilities.ts` against a synthetic gap file (same trick web/src/pages/Sdk.test.tsx uses). */
async function statusWithGaps(gapJson: string, method: string, profile: PreviewProfile = "watch") {
  vi.resetModules();
  vi.doMock(GAPS_IMPORT, () => ({ default: gapJson }));
  const { createCapabilitiesMethods: make } = await import("../src/providers/capabilities.js");
  const methods = new Map(make(catalog).map((m) => [m.id, m] as const));
  const answer = methods.get("capabilities.status")!.handler({ method }, ctx(profile));
  vi.doUnmock(GAPS_IMPORT);
  vi.resetModules();
  return answer;
}

afterEach(() => {
  vi.doUnmock(GAPS_IMPORT);
  vi.resetModules();
});

const PROFILES: PreviewProfile[] = ["watch", "iphone", "android"];

describe("capabilities.status honours the recorded target gaps (RR36-008)", () => {
  it("answers supported:false / not_supported for ai.models, the method both hosts skip", () => {
    for (const profile of PROFILES) {
      expect(status("ai.models", ctx(profile)), profile).toEqual(NOT_SUPPORTED);
    }
  });

  it("is data-driven: every method gapped on watchOS, iOS and Android is unsupported in preview", () => {
    const gaps = readGapFile();
    // A gap only counts where both host families agree: Apple (watchos or ios) and Android.
    const gapped = Object.entries(gaps)
      .filter(([, byTarget]) => byTarget["android"] && (byTarget["watchos"] || byTarget["ios"]))
      .map(([method]) => method);
    expect(gapped, "expected at least one all-native gap in protocol/target-gaps.json").toContain("ai.models");
    for (const method of gapped) {
      expect(status(method, ctx("watch")), method).toEqual(NOT_SUPPORTED);
    }
  });

  it("keeps answering supported:true for a method with no recorded gap", () => {
    const gaps = readGapFile();
    expect(gaps["config.get"]).toBeUndefined();
    const answer = status("config.get", ctx("watch"));
    expect(answer).toMatchObject({ ok: true, result: { supported: true, available: true } });
    // And the ai fixture/grant path is untouched for an ungapped ai method.
    expect(status("ai.chat", ctx("watch"))).toMatchObject({
      ok: true,
      result: { supported: true, configured: true, granted: true },
    });
  });

  it("does not dim the preview for a gap only ONE host family recorded", async () => {
    const answer = await statusWithGaps(
      JSON.stringify({ "config.get": { watchos: "Deferred on watchOS only (test-fixture)" } }),
      "config.get",
      "watch",
    );
    expect(answer).toMatchObject({ ok: true, result: { supported: true } });
  });

  it("does dim the preview when the file records a preview gap of its own", async () => {
    const answer = await statusWithGaps(
      JSON.stringify({ "config.get": { preview: "Preview provider not implemented (test-fixture)" } }),
      "config.get",
      "watch",
    );
    expect(answer).toEqual(NOT_SUPPORTED);
  });

  it("still reports the online flag honestly while a method is gapped", () => {
    const offline = ctx("watch", { sim: { offline: true } });
    expect(status("ai.models", offline)).toMatchObject({ ok: true, result: { online: false } });
  });

  it("short-circuits the gap before grant or configuration state", () => {
    const denied = ctx("watch", { getPermissionState: () => "denied" });
    expect(status("ai.models", denied)).toEqual(NOT_SUPPORTED);
    expect(status("ai.models", ctx("watch", { fixtures: {} }))).toEqual(NOT_SUPPORTED);
  });

  it("changes the availability answer only: the preview provider still serves ai.models", () => {
    const registry = createProviderRegistry();
    expect(registry.invoke("ai.models", 1, {}, ctx("watch", { manifest: { appId: "com.example.gaps", grants: ["ai.chat"] } }))).toEqual({
      ok: true,
      result: [{ alias: "default", capabilities: ["chat"] }],
    });
  });

  it("leaves the two RR35-002 answers alone: unknown id is NOT_FOUND, malformed id is INVALID_ARGUMENT", () => {
    expect(status("zz.nothing", ctx("watch"))).toMatchObject({
      ok: false,
      error: { code: "NOT_FOUND" },
    });
    expect(status("AI.MODELS", ctx("watch"))).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
  });

  it("survives an unparseable gap file by falling back to no gaps", async () => {
    const answer = await statusWithGaps("{ not json", "config.get", "watch");
    expect(answer).toMatchObject({ ok: true, result: { supported: true } });
  });
});
