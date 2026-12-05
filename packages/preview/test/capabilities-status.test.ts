/**
 * RR35-002: `capabilities.status` must tell the two "no" answers apart the way both native hosts do
 * (`clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt` `capabilitiesStatusResult`
 * and `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift` `handleCapabilities`):
 * a well-formed method id with **no registry record** is the protocol error `NOT_FOUND`, while a
 * registered method this host does not implement is an ordinary availability report
 * (`supported:false`, `reason:"not_supported"`, per the hosts' own contract suite
 * `CapabilityContractTest.statusAdvertisesExactlyTheMethodsThisHostSupports`). The preview's catalog
 * equals the registry, so the second branch is only reachable with a catalog the unit is handed;
 * these are unit tests of `createCapabilitiesMethods` rather than `PreviewHost.invokeProvider` calls.
 */

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { createCapabilitiesMethods } from "../src/providers/capabilities.js";
import { createProviderRegistry } from "../src/providers/index.js";
import { PREVIEW_REGISTRY_ROWS } from "../src/providers/registry-rows.js";
import type { MethodMetadata, ProviderContext, ProviderResult } from "../src/providers/types.js";

const statusErrors: string[] = (
  JSON.parse(
    readFileSync(new URL("../../../protocol/capabilities/capabilities.json", import.meta.url), "utf8"),
  ) as { methods: Array<{ id: string; errors?: string[] }> }
).methods.find((m) => m.id === "capabilities.status")!.errors!;

function statusHandler(catalog: MethodMetadata[]) {
  const methods = new Map(createCapabilitiesMethods(() => catalog).map((m) => [m.id, m] as const));
  return methods.get("capabilities.status")!.handler;
}

const ctx: ProviderContext = {
  profile: "watch",
  manifest: { appId: "com.example.status", grants: [] },
  fixtures: {},
  sim: {},
  now: () => 1_700_000_000_000,
  addLog: () => {},
  getPermissionState: () => "denied",
  setPermissionState: () => {},
};

/** The preview's own registered catalog (what PreviewHost hands the provider). */
function previewCatalog(): MethodMetadata[] {
  return createProviderRegistry().listMethods();
}

describe("capabilities.status distinguishes an unregistered method from an unsupported one (RR35-002)", () => {
  it("answers NOT_FOUND for a well-formed id with no registry record, like both hosts", () => {
    const handler = statusHandler(previewCatalog());
    for (const id of ["zz.no", "db.noSuchMethod", "nope.nope"]) {
      const answer: ProviderResult = handler({ method: id }, ctx);
      expect(answer, id).toMatchObject({
        ok: false,
        error: { code: "NOT_FOUND", message: `Unknown capability method: ${id}` },
      });
    }
    // The message mirrors Android's `"Unknown capability method: $method"` and Apple's
    // `"Unknown capability method: \(method)"`; NOT_FOUND is a declared error of the method.
    expect(statusErrors).toContain("NOT_FOUND");
  });

  it("keeps answering ok/supported:false for a registry method the host does not implement", () => {
    // Every canonical row is in the preview's real catalog, so drop one from a copy of it: that is
    // the input both hosts report as `supported:false`/`reason:"not_supported"`.
    const row = PREVIEW_REGISTRY_ROWS.find((r) => r.id === "notifications.permission")!;
    const catalog = previewCatalog().filter((m) => m.id !== row.id);
    expect(catalog.length).toBe(previewCatalog().length - 1);

    const answer = statusHandler(catalog)({ method: row.id }, ctx);
    expect(answer).toEqual({
      ok: true,
      result: {
        supported: false,
        configured: false,
        granted: false,
        online: true,
        available: false,
        reason: "not_supported",
      },
    });
  });

  it("still rejects malformed or extra arguments before looking anything up", () => {
    const handler = statusHandler(previewCatalog());
    for (const args of [
      {},
      { method: "" },
      { method: "DB.info" },
      { method: "a.b.c" },
      { method: 7 },
      { method: "db.query", extra: 1 },
    ]) {
      expect(handler(args, ctx), JSON.stringify(args)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }
  });
});
