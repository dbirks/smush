import { afterEach, describe, expect, it } from "vitest";
import { capabilityRegistry } from "@smush/protocol";
import { SmushError } from "@smush/runtime";
import { callFacade, facadeForMethod, namespaces } from "../src/facades.ts";
import { capability, invoke } from "../src/invoke.ts";
import { defaultResultFor, type MockHost } from "./mockHost.ts";
import { setup, exampleArgs } from "./helper.ts";

let host: MockHost | undefined;
afterEach(() => {
  host?.dispose();
  host = undefined;
});

describe("facade covers the registry (SDK-03, AC-27)", () => {
  it("has exactly one facade entry per registry method", () => {
    const ids = capabilityRegistry.map((row) => row.id).sort();
    expect(ids.length).toBe(53);
    expect(Object.keys(facadeForMethod).sort()).toEqual(ids);
  });

  it("points every registry method at an existing facade function", () => {
    for (const [id, target] of Object.entries(facadeForMethod)) {
      const ns = (namespaces as Record<string, Record<string, unknown>>)[target.namespace];
      expect(ns, `namespace for ${id}`).toBeDefined();
      expect(typeof ns?.[target.fn], `fn for ${id}`).toBe("function");
    }
  });

  it("sends the registry method id, methodVersion and args for every method", async () => {
    host = setup();
    for (const row of capabilityRegistry) {
      const args = exampleArgs(row.id);
      const result = await callFacade(row.id, structuredClone(args));
      const req = host.lastRequest();
      expect(req.method, row.id).toBe(row.id);
      expect(req.methodVersion, row.id).toBe(row.version);
      expect(req.v, row.id).toBe(1);
      expect(req.requestId, row.id).toMatch(/^r[0-9]{1,15}$/);
      // the facade must post the registry args unchanged (modulo arg-ordering)
      expect(req.args, row.id).toEqual(args);
      expect(result, row.id).toEqual(expected(row.id, defaultResultFor(row.id)));
    }
    expect(host.requests()).toHaveLength(capabilityRegistry.length);
  });

  it("rejects unknown capabilities before posting anything", async () => {
    host = setup();
    const err = (await invoke("storage.nope" as never, {} as never).catch((e: unknown) => e)) as SmushError;
    expect(err).toBeInstanceOf(SmushError);
    expect(err.code).toBe("INCOMPATIBLE");
    expect(host.requests()).toHaveLength(0);
    expect(() => capability("no.suchmethod")).toThrow(/unknown capability/);
  });

  it("uses the registry row's own version and timeout", () => {
    expect(capability("ui.alert").version).toBe(1);
    expect(capability("ui.alert").timeoutMs).toBe(130_000);
    expect(capability("storage.get").timeoutMs).toBe(5_000);
  });
});

/** Facades unwrap a couple of registry results (documented per function). */
function expected(id: string, wire: unknown): unknown {
  if (id === "storage.get") return (wire as { value?: unknown }).value;
  if (id === "db.insert") return (wire as { id: string }).id;
  if (id.startsWith("log.")) return undefined;
  return wire;
}

