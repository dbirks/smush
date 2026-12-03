// Compile-time proof that the generated types are usable, plus drift checks
// between the generated data and the constants in this package.

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  NODE_TYPES,
  capabilityRegistry,
  schemas,
  validateTree,
  type CapabilityId,
  type CapabilityMap,
} from "../src/index.js";

// --- the task's example: CapabilityMap["storage.get"] must exist and be usable ---
type StorageGet = CapabilityMap["storage.get"];
const storageArgs: StorageGet["args"] = { key: "counter" };
const storageResult: StorageGet["result"] = { found: true, value: 7 };
const storageId: CapabilityId = "storage.get";

type FirstArgKey<K extends CapabilityId> = keyof CapabilityMap[K]["args"];
const _typeCompiles: FirstArgKey<"storage.get"> = "key";

describe("generated capability types", () => {
  it("exposes typed args and results", () => {
    expect(storageArgs).toEqual({ key: "counter" });
    expect(storageResult).toEqual({ found: true, value: 7 });
    expect(storageId).toBe("storage.get");
    expect(_typeCompiles).toBe("key");
  });

  it("registry is sorted, unique and matches the ids", () => {
    const ids = capabilityRegistry.map((method) => method.id);
    expect(ids).toEqual([...ids].sort());
    expect(new Set(ids).size).toBe(ids.length);
    const known: CapabilityId[] = [...ids] as CapabilityId[];
    expect(known.length).toBeGreaterThan(0);
    for (const id of known) expect(id).toMatch(/^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$/u);
  });

  it("every registry entry carries the wire metadata", () => {
    for (const method of capabilityRegistry) {
      expect(typeof method.namespace).toBe("string");
      expect(typeof method.version).toBe("number");
      expect(Array.isArray(method.targets)).toBe(true);
      expect(["device", "server", "preview"]).toContain(method.location);
      expect(["query", "mutation", "user-initiated"]).toContain(method.interaction);
      expect(typeof method.sensitive).toBe("boolean");
      expect(typeof method.description).toBe("string");
    }
  });

  it("catalog.json lists the same methods as the registry", () => {
    const catalog = JSON.parse(
      readFileSync(new URL("../../../protocol/capabilities/catalog.json", import.meta.url), "utf8"),
    ) as { id: string; version: number }[];
    expect(catalog.map((row) => row.id)).toEqual(capabilityRegistry.map((method) => method.id));
  });
});

describe("generated schemas", () => {
  it("exports the raw schema documents", () => {
    for (const id of ["bridge-request.v1", "bridge-response.v1", "error.v1", "ui-event.v1", "ui-tree.v1"]) {
      expect(Object.keys(schemas), id).toContain(id);
    }
    expect(schemas["ui-tree.v1"].title).toBe("UiTree");
    expect(schemas["bridge-request.v1"].properties?.v?.const).toBe(1);
  });

  it("node prop allowlists are derived for every node type", () => {
    for (const type of NODE_TYPES) {
      const result = validateTree(
        {
          protocol: 1,
          instanceId: "inst_drift",
          revision: 1,
          root: { id: "root", type, props: { definitelyNotAProp: 1 }, children: [] },
        },
        "watch",
      );
      expect(result.ok, `${type} must reject unknown props`).toBe(false);
      if (!result.ok) {
        expect(result.errors.some((error) => error.message.includes("definitelyNotAProp")), type).toBe(true);
      }
    }
  });
});
