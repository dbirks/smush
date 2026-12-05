/**
 * `dbFakes` against the preview db provider: the same `where`-value bounds, the same registry code
 * and the same message. This table mirrors `packages/preview/test/db-where-bounds.test.ts` — if
 * either side moves, one of the two files says so.
 *
 * Since ADR-0037 the bound set is the registry's own (`db.query.description`,
 * `$defs/jsonValue.description` in `protocol/capabilities/db.json`) rather than the intersection of
 * what two hosts happened to share: every clause value carries the `jsonValue` limits plus the depth
 * cap of rule 3, on every declared type, so an over-long `in` list, an over-long `prefix`, an
 * over-long string on a numeric or `json` column, an object over 1024 properties, a key over 256
 * characters and a value nested past 32 levels are all `INVALID_ARGUMENT`. What stays accepted is
 * what rules 1-2 say is never an error: a value whose type merely contradicts the declaration, and a
 * `datetime` outside the grammar — both answer with a page that matches nothing, `!=` included.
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

/** Ids of the page a filter returns, in the order the fake returns them. */
async function queryIds(where: unknown): Promise<string[]> {
  const page = await call<{ records: Array<{ id: string }> }>("db.query", { collection: "entries", where });
  return page.records.map((row) => row.id);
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

  it("refuses every registry bound and keeps the bounds themselves legal", async () => {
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
      // The bound itself stays legal: exactly 1024 items and exactly 262144 characters.
      for (const where of [
        [{ field: "title", op: "in", value: new Array(MAX_ITEMS).fill("nothing matches this") }],
        [{ field: "title", op: "=", value: "x".repeat(MAX_STRING) }],
      ] as unknown[]) {
        expect(failure(fakes, where).code, JSON.stringify(where).slice(0, 48)).toBe("(no error)");
      }
      for (const where of [
        // One past each bound, on a text column.
        [{ field: "title", op: "in", value: new Array(MAX_ITEMS + 1).fill("nothing matches this") }],
        [{ field: "title", op: "=", value: "x".repeat(MAX_STRING + 1) }],
        // ADR-0037 rule 3 moved these from "Android-only" to the shared contract: depth, width, key
        // length and an oversized string on a non-text column are refused on every host now.
        [{ field: "meta", op: "=", value: deep }],
        [{ field: "meta", op: "=", value: wide }],
        [{ field: "meta", op: "=", value: { ["k".repeat(300)]: 1 } }],
        [{ field: "meta", op: "in", value: [long] }],
        [{ field: "score", op: "=", value: long }],
      ] as unknown[]) {
        expect(failure(fakes, where).code, JSON.stringify(where).slice(0, 48)).toBe("INVALID_ARGUMENT");
      }
      // A value whose type merely contradicts the declaration is still not an error (rules 1-2).
      for (const where of [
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
      // `!=` with an incompatible scalar never matches either (ADR-0037 rule 2, `neverMatches` in
      // AppCollectionsSqlite.kt:319-341): the page is empty, the row is not "different from it".
      const page = await call<{ records: Array<{ id: string }> }>("db.query", {
        collection: "entries",
        where: [{ field: "title", op: "!=", value: 3 }],
      });
      expect(page.records.map((row) => row.id)).toEqual([]);
      // Same table for `in`, `prefix`, and for the one case that is *not* in the never-match set.
      await expect(queryIds([{ field: "score", op: "in", value: ["3", "4"] }])).resolves.toEqual([]);
      await expect(queryIds([{ field: "score", op: "in", value: ["3", 3] }])).resolves.toEqual(["b"]);
      await expect(queryIds([{ field: "score", op: "prefix", value: "3" }])).resolves.toEqual([]);
      await expect(queryIds([{ field: "at", op: "prefix", value: "2026" }])).resolves.toEqual([]);
      await expect(queryIds([{ field: "score", op: "!=", value: null }])).resolves.toEqual(["a", "b"]);
    } finally {
      dispose();
    }
  });
});
