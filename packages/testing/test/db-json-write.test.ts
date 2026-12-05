/**
 * ADR-0037 rule 2 on the `@smush/testing` write path: a `json` field takes any `jsonValue`, so a
 * string, number, boolean, array or object may all be written to one on insert and on update, while
 * rule 3 still bounds the value and rule 4 still turns a `null` into an absent property. The verdict
 * is the one every other host's write check gives — preview
 * `packages/preview/src/providers/db.ts` (`VALUE_CHECKS.json: () => true`), Android
 * `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt`
 * (`DbValues.matchesFieldType`, `"json" -> true`) and Apple
 * `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift`
 * (`matchesFieldType`, `.json: return true`) — and the shared
 * `protocol/fixtures/db-value-vectors.json` pins it across all four with the `json-*` vectors.
 */

import { describe, expect, it } from "vitest";
import type { BridgeRequest } from "@smush/runtime";
import { dbFakes } from "../src/index.js";
import type { Fake } from "../src/index.js";

/** `notes.meta` is an optional `json` field; `strict.meta` is the same field declared required. */
const FIELDS = {
  id: { type: "string", required: true },
  body: { type: "string" },
  meta: { type: "json" },
};
const STRICT_FIELDS = { ...FIELDS, meta: { type: "json", required: true } };

const request = (method: string, args: Record<string, unknown>): BridgeRequest => ({
  v: 1, requestId: "t", method, methodVersion: 1, args,
});

/** Call the fake directly (no registry schema gate) and report the outcome as a code plus a result. */
function outcome(fakes: Record<string, Fake>, method: string, args: Record<string, unknown>): { code: string; result: unknown } {
  try {
    const result = (fakes[method] as Fake)(args, request(method, args));
    return { code: "(no error)", result };
  } catch (err) {
    return { code: String((err as { code?: unknown }).code), result: undefined };
  }
}

function seeded(strict = false): Record<string, Fake> {
  const { fakes } = dbFakes();
  const fields = strict ? STRICT_FIELDS : FIELDS;
  for (const name of ["notes", "strict"]) {
    outcome(fakes, "db.createCollection", { name, fields, primaryKey: "id" });
  }
  return fakes;
}

const insert = (fakes: Record<string, Fake>, record: Record<string, unknown>, collection = "notes") =>
  outcome(fakes, "db.insert", { collection, record });

const patch = (fakes: Record<string, Fake>, id: string, value: Record<string, unknown>, collection = "notes") =>
  outcome(fakes, "db.update", { collection, id, patch: value });

/** The stored record of `id` (rule 4: never an explicit null), or null when it holds no rows. */
function stored(fakes: Record<string, Fake>, id: string, collection = "notes"): Record<string, unknown> | undefined {
  const { result } = outcome(fakes, "db.query", {
    collection,
    where: [{ field: "id", op: "=", value: id }],
  });
  return (result as { records: Record<string, unknown>[] }).records[0];
}

/** Every `jsonValue` shape a rule 3 bound does not refuse. */
const VALUES: Array<[string, unknown]> = [
  ["string", "not-json"],
  ["number", 7],
  ["boolean", true],
  ["array", [1, 2]],
  ["object", { nested: [1, { deep: true }] }],
];

describe("db write path: a json field takes any jsonValue (ADR-0037 rule 2)", () => {
  it.each(VALUES)("inserts a %s into a json field and reads it back unchanged", (_kind, value) => {
    const fakes = seeded();
    expect(insert(fakes, { id: "a", meta: value }).code).toBe("(no error)");
    expect(stored(fakes, "a")).toEqual({ id: "a", meta: value });
  });

  it.each(VALUES)("updates a json field to a %s", (_kind, value) => {
    const fakes = seeded();
    expect(insert(fakes, { id: "a", meta: { replaced: true } }).code).toBe("(no error)");
    expect(patch(fakes, "a", { meta: value }).code).toBe("(no error)");
    expect(stored(fakes, "a")).toEqual({ id: "a", meta: value });
  });

  it("keeps rule 3 bounds on a json value that rule 2 accepts", () => {
    const fakes = seeded();
    expect(insert(fakes, { id: "a" }).code).toBe("(no error)");
    expect(insert(fakes, { id: "b", meta: "x".repeat(262_145) }).code).toBe("INVALID_ARGUMENT");
    expect(insert(fakes, { id: "b", meta: Array.from({ length: 1025 }, () => 1) }).code).toBe("INVALID_ARGUMENT");
    expect(insert(fakes, { id: "b", meta: { ["k".repeat(257)]: 1 } }).code).toBe("INVALID_ARGUMENT");
    let deep: unknown = 1;
    for (let level = 0; level < 33; level += 1) deep = { k: deep };
    expect(insert(fakes, { id: "b", meta: deep }).code).toBe("INVALID_ARGUMENT");
    expect(patch(fakes, "a", { meta: deep }).code).toBe("INVALID_ARGUMENT");
    let fits: unknown = 1;
    for (let level = 0; level < 32; level += 1) fits = { k: fits };
    expect(insert(fakes, { id: "b", meta: fits }).code).toBe("(no error)"); // a scalar is depth 0
  });

  it("keeps rule 4 null semantics on a json field", () => {
    const fakes = seeded();
    expect(insert(fakes, { id: "a", meta: null }).code).toBe("(no error)");
    expect(stored(fakes, "a")).toEqual({ id: "a" }); // no explicit null is stored
    expect(patch(fakes, "a", { meta: 1 }).code).toBe("(no error)");
    expect(patch(fakes, "a", { meta: null }).code).toBe("(no error)");
    expect(stored(fakes, "a")).toEqual({ id: "a" });
    const strict = seeded(true);
    expect(insert(strict, { id: "a", meta: null }, "strict").code).toBe("INVALID_ARGUMENT");
    expect(insert(strict, { id: "a", meta: [1] }, "strict").code).toBe("(no error)");
    expect(patch(strict, "a", { meta: null }, "strict").code).toBe("INVALID_ARGUMENT");
  });

  it("still refuses a value that contradicts a non-json declaration", () => {
    const fakes = seeded();
    expect(insert(fakes, { id: "a", body: 5 }).code).toBe("INVALID_ARGUMENT");
    expect(insert(fakes, { id: "a", body: true }).code).toBe("INVALID_ARGUMENT");
    expect(insert(fakes, { id: "a", undeclared: 1 }).code).toBe("INVALID_ARGUMENT");
  });
});
