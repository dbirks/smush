/**
 * `db.query` ordering fidelity: the `@smush/testing` fake refuses the same `orderBy` clauses the
 * preview host and both native hosts refuse, with the same registry code, and still sorts on the
 * fields the collection does declare. Hosts checked (not assumed):
 *  - preview `packages/preview/src/providers/db.ts:385-404`
 *  - Android `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:148-162` plus
 *    the column check in `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt:263-286`
 *  - Apple `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1283-1313`
 *    plus `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift:279-284`
 * None of the three requires the field to be `indexed`, so neither does the fake (see the last test).
 */

import { describe, expect, it } from "vitest";
import { call } from "@smush/runtime";
import type { BridgeRequest } from "@smush/runtime";
import { capabilityRow, createMockHost, dbFakes, FakeError } from "../src/index.js";
import type { Fake } from "../src/index.js";

const req = (method: string, args: Record<string, unknown> = {}): BridgeRequest => ({
  v: 1,
  requestId: "t1",
  method,
  methodVersion: 1,
  args,
});

/** Call the fake directly, i.e. without the mock host's registry schema gate. */
function run(fakes: Record<string, Fake>, method: string, args: Record<string, unknown> = {}): unknown {
  const fn = fakes[method];
  if (fn === undefined) throw new Error(`no fake registered for ${method}`);
  return fn(args, req(method, args));
}

/** The registry code and message of the FakeError a direct fake call raised. */
function failure(fakes: Record<string, Fake>, method: string, args: Record<string, unknown> = {}): { code: string; message: string } {
  try {
    run(fakes, method, args);
  } catch (err) {
    const e = err as FakeError;
    return { code: String(e.code), message: String(e.message) };
  }
  return { code: "(no error)", message: "" };
}

/** `id` required, `body`/`score` declared but NOT indexed, `at` indexed. */
const COLUMNS = {
  id: { type: "string", required: true },
  body: { type: "string" },
  score: { type: "integer" },
  at: { type: "datetime", indexed: true },
};

const ROWS: Array<Record<string, unknown>> = [
  { id: "a", body: "beta", score: 2, at: "2026-01-02T00:00:00Z" },
  { id: "b", body: "alpha", score: 3, at: "2026-01-03T00:00:00Z" },
  { id: "c", body: "gamma", score: 1, at: "2026-01-01T00:00:00Z" },
];

/** Fake + host, collection declared and seeded; the host is always disposed. */
async function withDb(body: (fakes: Record<string, Fake>) => Promise<void>): Promise<void> {
  const host = createMockHost({ now: 0 });
  const { fakes }: { fakes: Record<string, Fake> } = dbFakes();
  for (const [method, fn] of Object.entries(fakes)) host.fake(method, fn);
  try {
    await call("db.createCollection", { name: "entries", fields: COLUMNS, primaryKey: "id" });
    for (const record of ROWS) await call("db.insert", { collection: "entries", record });
    await body(fakes);
  } finally {
    host.dispose();
  }
}

async function ids(orderBy: unknown): Promise<string[]> {
  const page = await call<{ records: Array<Record<string, unknown>> }>("db.query", { collection: "entries", orderBy });
  return page.records.map((row) => String(row.id));
}

async function reject(orderBy: unknown): Promise<void> {
  await expect(call("db.query", { collection: "entries", orderBy })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
}

/** Registry `db.query.input.orderBy.maxItems`, read the way the fake reads it. */
function maxItems(): number {
  const input = capabilityRow("db.query")?.input as { properties?: { orderBy?: { maxItems?: number } } } | undefined;
  return input?.properties?.orderBy?.maxItems ?? 8;
}

describe("db.query orderBy matches the hosts (undeclared field)", () => {
  it("refuses an orderBy field the collection does not declare, like every host", async () => {
    await withDb(async (fakes) => {
      // The exact bug: `createdAt` is a well-formed name that happens not to exist on `entries`.
      const direct = failure(fakes, "db.query", { collection: "entries", orderBy: [{ field: "createdAt" }] });
      expect(direct.code).toBe("INVALID_ARGUMENT");
      // Same message shape as the preview fake (`providers/db.ts:400`); Android and Apple say the
      // same thing in their own words.
      expect(direct.message).toBe("entries: orderBy field 'createdAt' is not declared");
      await reject([{ field: "createdAt" }]);
      await reject([{ field: "body" }, { field: "missing" }]); // a later clause is checked too
      await reject([{ field: "score", dir: "desc" }, { field: "Todo" }]); // undeclared beats casing
    });
  });

  it("refuses every other rule the three hosts enforce in common", async () => {
    await withDb(async (fakes) => {
      const vectors: Array<[string, unknown, string]> = [
        ["invalid dir (upper)", [{ field: "score", dir: "DESC" }], "orderBy dir must be 'asc' or 'desc'"],
        ["invalid dir (word)", [{ field: "score", dir: "sideways" }], "orderBy dir must be 'asc' or 'desc'"],
        ["invalid dir (null)", [{ field: "score", dir: null }], "orderBy dir must be 'asc' or 'desc'"],
        ["invalid dir (number)", [{ field: "score", dir: 1 }], "orderBy dir must be 'asc' or 'desc'"],
        ["undeclared + invalid dir", [{ field: "nope", dir: "up" }], "entries: orderBy field 'nope' is not declared"],
        ["clause is not an object", ["score"], "orderBy clause must be an object with field and optional dir"],
        ["clause has an extra key", [{ field: "score", collate: "nocase" }], "orderBy clause must be an object with field and optional dir"],
        ["clause without field", [{ dir: "asc" }], "orderBy field name must be a lowercase identifier, got 'undefined'"],
        ["field not an identifier", [{ field: "Score" }], "orderBy field name must be a lowercase identifier, got 'Score'"],
        ["empty clause list", [], `orderBy must be an array of 1..${String(maxItems())} clauses`],
        ["clause list too long", Array.from({ length: maxItems() + 1 }, (_u, i) => ({ field: i === 0 ? "score" : "body" })), `orderBy must be an array of 1..${String(maxItems())} clauses`],
        ["not an array", "score", `orderBy must be an array of 1..${String(maxItems())} clauses`],
        ["null", null, `orderBy must be an array of 1..${String(maxItems())} clauses`],
        ["array of arrays", [[]], "orderBy clause must be an object with field and optional dir"],
      ];
      for (const [label, orderBy, message] of vectors) {
        const direct = failure(fakes, "db.query", { collection: "entries", orderBy });
        expect(direct.code, label).toBe("INVALID_ARGUMENT");
        expect(direct.message, label).toBe(message);
        await reject(orderBy); // and through the host, with the registry code
      }
    });
  });

  it("keeps NOT_FOUND for an unknown collection ahead of the ordering checks", async () => {
    await withDb(async (fakes) => {
      expect(failure(fakes, "db.query", { collection: "ghost", orderBy: [{ field: "nope" }] }).code).toBe("NOT_FOUND");
      await expect(call("db.query", { collection: "ghost", orderBy: [{ field: "nope" }] })).rejects.toMatchObject({
        code: "NOT_FOUND",
      });
    });
  });
});

describe("db.query orderBy still sorts declared fields", () => {
  it("orders asc and desc on a declared field, ties broken by the primary key", async () => {
    await withDb(async () => {
      expect(await ids([{ field: "score" }])).toEqual(["c", "a", "b"]);
      expect(await ids([{ field: "score", dir: "asc" }])).toEqual(["c", "a", "b"]);
      expect(await ids([{ field: "score", dir: "desc" }])).toEqual(["b", "a", "c"]);
      expect(await ids([{ field: "body" }])).toEqual(["b", "a", "c"]); // alpha, beta, gamma
      expect(await ids([{ field: "at", dir: "desc" }])).toEqual(["b", "a", "c"]);
      expect(await ids([{ field: "id" }])).toEqual(["a", "b", "c"]); // the primary key orders too
      expect(await ids([{ field: "body", dir: "desc" }, { field: "score" }])).toEqual(["c", "a", "b"]);
      expect(await ids([{ field: "score", dir: "desc" }])).toEqual(["b", "a", "c"]);
      // An omitted orderBy is untouched storage order; the refusal above never degrades to it.
      const unordered = await call<{ records: Array<Record<string, unknown>> }>("db.query", { collection: "entries" });
      expect(unordered.records.map((row) => String(row.id))).toEqual(ROWS.map((row) => String(row.id)));
    });
  });

  it("orders on a declared field that is not indexed, because no host demands an index", async () => {
    await withDb(async () => {
      // `score`/`body` are declared without `indexed: true`; Android checks `def.columns`, Apple
      // `schema.fieldMap`, the preview the declared keys — none of them the index flag.
      expect(await ids([{ field: "score", dir: "desc" }])).toEqual(["b", "a", "c"]);
      expect(await ids([{ field: "body" }])).toEqual(["b", "a", "c"]);
    });
  });
});
