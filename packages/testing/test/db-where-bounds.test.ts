/**
 * `dbFakes` against the preview db provider: the same three `where`-value bounds, the same registry
 * code and the same message. This table mirrors `packages/preview/test/db-where-bounds.test.ts` —
 * if either side moves, one of the two files says so.
 *
 * Why exactly these three (and no others): Android bounds every `where` value at the argument layer
 * (`clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:143` → `valueBounds`
 * `:237-259`), Apple bounds only what it binds (`clients/apple/Packages/SmushCore/Sources/SmushCore/
 * AppCollections.swift:824` `in` list, `:850` `prefix` length, `:930,953` a string compared against a
 * `string`/`datetime` column). A nesting-depth, property-count, key-length or non-text-column string
 * bound is therefore an Android-only refusal, and a `where` value whose type merely contradicts the
 * declaration is refused by nobody (Android `AppCollectionsSqlite.kt:319-341` and Apple
 * `AppCollections.swift:795,812-815,854` answer with an empty page instead).
 */

import { describe, expect, it } from "vitest";
import { call } from "@smush/runtime";
import type { BridgeRequest } from "@smush/runtime";
import { createMockHost, dbFakes, FakeError } from "../src/index.js";
import type { Fake } from "../src/index.js";

const MAX_STRING = 262_144; // registry db.query input $defs/jsonValue string maxLength
const MAX_ITEMS = 1024; // registry db.query input $defs/jsonValue array maxItems

const req = (method: string, args: Record<string, unknown>): BridgeRequest => ({
  v: 1,
  requestId: "t1",
  method,
  methodVersion: 1,
  args,
});

const COLUMNS = {
  id: { type: "string", required: true },
  title: { type: "string" },
  at: { type: "datetime" },
  score: { type: "integer" },
  meta: { type: "json" },
};

const ROWS = [
  { id: "a", title: "beta", score: 2 },
  { id: "b", title: "alpha", score: 3 },
];

function failure(fakes: Record<string, Fake>, where: unknown): { code: string; message: string } {
  const fn = fakes["db.query"];
  if (fn === undefined) throw new Error("no db.query fake");
  try {
    fn({ collection: "entries", where }, req("db.query", { collection: "entries", where }));
  } catch (err) {
    const e = err as FakeError;
    return { code: String(e.code), message: String(e.message) };
  }
  return { code: "(no error)", message: "" };
}

async function seeded(): Promise<{ fakes: Record<string, Fake>; dispose: () => void }> {
  const host = createMockHost({ now: 0 });
  const { fakes } = dbFakes();
  for (const [method, fn] of Object.entries(fakes)) host.fake(method, fn);
  await call("db.createCollection", { name: "entries", fields: COLUMNS, primaryKey: "id" });
  for (const record of ROWS) await call("db.insert", { collection: "entries", record });
  return { fakes, dispose: () => host.dispose() };
}

const long = "x".repeat(MAX_STRING + 1);

describe("dbFakes where-value bounds match the preview provider", () => {
  it("refuses an `in` list over 1024 items, prefix or text-column included, with the preview message", async () => {
    const { fakes, dispose } = await seeded();
    try {
      const vectors: Array<[unknown, string]> = [
        [[{ field: "title", op: "in", value: new Array(MAX_ITEMS + 1).fill("nothing matches this") }],
          `where op 'in' on 'title' array exceeds ${String(MAX_ITEMS)} items`],
        // The list bound is read from the schema, not hard-coded: a `json` column is refused too.
        [[{ field: "meta", op: "in", value: new Array(MAX_ITEMS + 1).fill(1) }],
          `where op 'in' on 'meta' array exceeds ${String(MAX_ITEMS)} items`],
        [[{ field: "title", op: "prefix", value: long }],
          `where op 'prefix' on 'title' string exceeds ${String(MAX_STRING)} characters`],
        // A prefix over the bound is refused even on a column it can never match.
        [[{ field: "score", op: "prefix", value: long }],
          `where op 'prefix' on 'score' string exceeds ${String(MAX_STRING)} characters`],
        [[{ field: "title", op: "=", value: long }],
          `where value for 'title' string exceeds ${String(MAX_STRING)} characters`],
        [[{ field: "title", op: "!=", value: long }],
          `where value for 'title' string exceeds ${String(MAX_STRING)} characters`],
        [[{ field: "at", op: ">=", value: long }],
          `where value for 'at' string exceeds ${String(MAX_STRING)} characters`],
        [[{ field: "title", op: "in", value: ["beta", long] }],
          `where value for 'title' string exceeds ${String(MAX_STRING)} characters`],
      ];
      for (const [where, message] of vectors) {
        const direct = failure(fakes, where);
        expect(direct.code, JSON.stringify(where).slice(0, 48)).toBe("INVALID_ARGUMENT");
        expect(direct.message, JSON.stringify(where).slice(0, 48)).toBe(message);
      }
    } finally {
      dispose();
    }
  });

  it("keeps the bounds themselves and the Android-only rules accepted", async () => {
    const { fakes, dispose } = await seeded();
    try {
      const deep: Record<string, unknown> = {};
      let node = deep;
      for (let level = 0; level < 40; level += 1) {
        const next: Record<string, unknown> = {};
        node.n = next;
        node = next;
      }
      const wide: Record<string, unknown> = {};
      for (let i = 0; i < MAX_ITEMS + 8; i += 1) wide[`k${String(i)}`] = 1;
      for (const where of [
        // Right on the bound.
        [{ field: "title", op: "in", value: new Array(MAX_ITEMS).fill("nothing matches this") }],
        [{ field: "title", op: "=", value: "x".repeat(MAX_STRING) }],
        // Android `valueBounds` refuses these; Apple's where path does not, so neither host jointly
        // refuses them: 40 levels of nesting, an object over 1024 properties, a key over 256
        // characters, an oversized string compared against a `json` / numeric column.
        [{ field: "meta", op: "=", value: deep }],
        [{ field: "meta", op: "=", value: wide }],
        [{ field: "meta", op: "=", value: { ["k".repeat(300)]: 1 } }],
        [{ field: "meta", op: "in", value: [long] }],
        [{ field: "score", op: "=", value: long }],
        // And a value whose type only contradicts the declaration.
        [{ field: "score", op: "=", value: "3" }],
        [{ field: "title", op: ">", value: { a: 1 } }],
        [{ field: "meta", op: "prefix", value: "be" }],
      ] as unknown[]) {
        expect(failure(fakes, where).code, JSON.stringify(where).slice(0, 48)).toBe("(no error)");
      }
    } finally {
      dispose();
    }
  });

  it("answers a type-contradicting filter the way the hosts do: no rows, no error", async () => {
    const { dispose } = await seeded();
    try {
      await expect(call<{ records: Array<{ id: string }> }>("db.query", {
        collection: "entries",
        where: [{ field: "title", op: "=", value: 3 }],
      })).resolves.toMatchObject({ records: [] });
      // `!=` with an incompatible scalar differs from every stored value on both hosts.
      const page = await call<{ records: Array<{ id: string }> }>("db.query", {
        collection: "entries",
        where: [{ field: "title", op: "!=", value: 3 }],
      });
      expect(page.records.map((row) => row.id)).toEqual(["a", "b"]);
    } finally {
      dispose();
    }
  });
});
