/**
 * `db.query` filter fidelity: the `@smush/testing` fake refuses the same `where` clauses the preview
 * host and both native hosts refuse, with the same registry code and the preview's wording, and keeps
 * accepting everything the hosts accept. Hosts checked (not assumed):
 *  - preview `packages/preview/src/providers/db.ts:378-426` (`parseWhere`)
 *  - Android `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:122-146`
 *    (`DbArgs.where`, called from `clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt:168`)
 *    plus the column check in `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt:271-275`
 *  - Apple `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1258-1281`
 *    (`parseWhereClauses`) plus `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift:249-274,820-874`
 *  - registry `protocol/capabilities/db.json`, `db.query` input `where`: `minItems` 1, `maxItems` 32,
 *    clause `required: [field, op, value]`, `additionalProperties: false`, the field identifier
 *    pattern and the eight-op enum.
 *
 * Two rules are deliberately NOT enforced here because a host accepts them: a value whose type
 * contradicts the declared field type (all three hosts answer with an empty page instead of an
 * error — Android `AppCollectionsSqlite.kt:319-341`, Apple
 * `AppCollections.swift:795,812-815,854`,
 * preview `providers/db.ts:319-341`), and the part of the registry `jsonValue` bounds only one
 * device checks (Android `AppCollections.kt:237-259` also bounds nesting depth, object properties,
 * key length and every string value; Apple's `db.query` path bounds only what it binds as text,
 * `AppCollections.swift:824,850,930,953`). Both are pinned by the last two tests so the difference
 * stays visible. What both devices DO refuse — an `in` list over 1024 items, an over-long `prefix`
 * value, and an over-long string against a text column — is enforced here and in the preview
 * (`providers/db.ts:405-421`).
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

/** `id` required, `body`/`score`/`meta` optional; `createdAt` is what no host would know. */
const COLUMNS = {
  id: { type: "string", required: true },
  body: { type: "string" },
  score: { type: "integer" },
  meta: { type: "json" },
};

const ROWS: Array<Record<string, unknown>> = [
  { id: "a", body: "beta", score: 2 },
  { id: "b", body: "alpha", score: 3 },
  { id: "c", body: "gamma" },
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

async function ids(where: unknown): Promise<string[]> {
  const page = await call<{ records: Array<Record<string, unknown>> }>("db.query", { collection: "entries", where });
  return page.records.map((row) => String(row.id));
}

async function reject(where: unknown): Promise<void> {
  await expect(call("db.query", { collection: "entries", where })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
}

/** Every row, in insertion order: the accepted way to ask for no filter is to omit `where`. */
async function allIds(): Promise<string[]> {
  const page = await call<{ records: Array<Record<string, unknown>> }>("db.query", { collection: "entries" });
  return page.records.map((row) => String(row.id));
}

/** Registry `db.query.input.where.maxItems`, read the way the fake reads it. */
function maxItems(): number {
  const input = capabilityRow("db.query")?.input as { properties?: { where?: { maxItems?: number } } } | undefined;
  return input?.properties?.where?.maxItems ?? 32;
}

const LIST_MESSAGE = `where must be an array of 1..${String(maxItems())} clauses`;
const SHAPE_MESSAGE = "where clause must be an object with field, op and value";

describe("db.query where matches the hosts (clause list shape)", () => {
  it("refuses an empty clause list, which every host refuses", async () => {
    await withDb(async (fakes) => {
      // The exact laxness this file removes: `[]` used to mean "no filter" here, while the preview
      // (`providers/db.ts:381`), Android (`AppCollections.kt:126`), Apple
      // (`CapabilityBroker.swift:1260-1265`) and the registry (`where.minItems: 1`) all refuse it.
      const direct = failure(fakes, "db.query", { collection: "entries", where: [] });
      expect(direct.code).toBe("INVALID_ARGUMENT");
      expect(direct.message).toBe(LIST_MESSAGE);
      await reject([]);
      // An omitted `where` is the accepted way to ask for every row.
      expect(await allIds()).toEqual(["a", "b", "c"]);
    });
  });

  it("refuses a list that is not an array at all, or is too long", async () => {
    await withDb(async (fakes) => {
      const tooMany = Array.from({ length: maxItems() + 1 }, (_u, i) => ({ field: i === 0 ? "score" : "body", op: "=", value: 3 }));
      const vectors: Array<[string, unknown]> = [
        ["string", "body"],
        ["number", 7],
        ["object", {}],
        ["null", null],
        ["true", true],
        ["too many clauses", tooMany],
      ];
      for (const [label, where] of vectors) {
        const direct = failure(fakes, "db.query", { collection: "entries", where });
        expect(direct.code, label).toBe("INVALID_ARGUMENT");
        expect(direct.message, label).toBe(LIST_MESSAGE);
        await reject(where);
      }
      // The bound itself is still fine, and it is the registry's bound, not a local constant.
      const atTheLimit = Array.from({ length: maxItems() }, (_u, i) => ({
        field: "body",
        op: "=",
        value: i === 0 ? "beta" : "no row has this body",
      }));
      expect(await ids(atTheLimit)).toEqual([]);
    });
  });
});

describe("db.query where matches the hosts (clause contents)", () => {
  it("refuses a clause that is not an object with only field, op and value", async () => {
    await withDb(async (fakes) => {
      const vectors: Array<[string, unknown]> = [
        ["array clause", [[]]],
        ["string clause", ["body"]],
        ["null clause", [null]],
        ["number clause", [7]],
        ["extra key", [{ field: "body", op: "=", value: "beta", collate: "nocase" }]],
        ["renamed key", [{ name: "body", op: "=", value: "beta" }]],
      ];
      for (const [label, where] of vectors) {
        const direct = failure(fakes, "db.query", { collection: "entries", where });
        expect(direct.code, label).toBe("INVALID_ARGUMENT");
        expect(direct.message, label).toBe(SHAPE_MESSAGE);
        await reject(where);
      }
    });
  });

  it("refuses an undeclared filter field, like every host", async () => {
    await withDb(async (fakes) => {
      const direct = failure(fakes, "db.query", { collection: "entries", where: [{ field: "createdAt", op: "=", value: 1 }] });
      expect(direct.code).toBe("INVALID_ARGUMENT");
      // The preview's wording (`providers/db.ts:393`); Android says `unknown field 'createdAt' in
      // collection 'entries'` (AppCollectionsSqlite.kt:273), Apple
      // `Unknown or invalid field in where clause: createdAt` (AppCollections.swift:272).
      expect(direct.message).toBe("entries: where field 'createdAt' is not declared");
      await reject([{ field: "createdAt", op: "=", value: 1 }]);
      await reject([{ field: "body", op: "=", value: "beta" }, { field: "missing", op: "=", value: 1 }]); // a later clause too
      // The declared-field check runs before the op check, exactly where the preview runs it.
      expect(failure(fakes, "db.query", { collection: "entries", where: [{ field: "nope", op: "~", value: 1 }] }).message).toBe(
        "entries: where field 'nope' is not declared",
      );
    });
  });

  it("refuses a field name that is not a registry identifier", async () => {
    await withDb(async (fakes) => {
      const vectors: Array<[string, unknown, string]> = [
        ["missing field", [{ op: "=", value: 1 }], "where field name must be a lowercase identifier, got 'undefined'"],
        ["null field", [{ field: null, op: "=", value: 1 }], "where field name must be a lowercase identifier, got 'null'"],
        ["number field", [{ field: 7, op: "=", value: 1 }], "where field name must be a lowercase identifier, got '7'"],
        ["upper camel", [{ field: "Body", op: "=", value: 1 }], "where field name must be a lowercase identifier, got 'Body'"],
        ["leading digit", [{ field: "1body", op: "=", value: 1 }], "where field name must be a lowercase identifier, got '1body'"],
        ["empty name", [{ field: "", op: "=", value: 1 }], "where field name must be a lowercase identifier, got ''"],
        ["injection", [{ field: "body; DROP TABLE c_entries", op: "=", value: 1 }], "where field name must be a lowercase identifier, got 'body; DROP TABLE c_entries'"],
        ["too long", [{ field: "b".repeat(65), op: "=", value: 1 }], `where field name must be a lowercase identifier, got '${"b".repeat(65)}'`],
      ];
      for (const [label, where, message] of vectors) {
        const direct = failure(fakes, "db.query", { collection: "entries", where });
        expect(direct.code, label).toBe("INVALID_ARGUMENT");
        expect(direct.message, label).toBe(message);
        await reject(where);
      }
    });
  });

  it("refuses an op outside the registry enum", async () => {
    await withDb(async (fakes) => {
      const vectors: Array<[string, unknown]> = [
        ["tilde", [{ field: "body", op: "~", value: "beta" }]],
        ["uppercase IN", [{ field: "body", op: "IN", value: ["beta"] }]],
        ["like", [{ field: "body", op: "like", value: "beta" }]],
        ["empty", [{ field: "body", op: "", value: "beta" }]],
        ["missing op", [{ field: "body", value: "beta" }]],
        ["null op", [{ field: "body", op: null, value: "beta" }]],
        ["number op", [{ field: "body", op: 61, value: "beta" }]],
        ["array op", [{ field: "body", op: ["="], value: "beta" }]],
      ];
      for (const [label, where] of vectors) {
        const op = (where as Array<Record<string, unknown>>)[0]?.["op"];
        const direct = failure(fakes, "db.query", { collection: "entries", where });
        expect(direct.code, label).toBe("INVALID_ARGUMENT");
        // The preview's wording (`providers/db.ts:394`); Android uses the same sentence
        // (`AppCollections.kt:137`), Apple `Unsupported query operator: ~` (AppCollections.swift:874).
        expect(direct.message, label).toBe(`unsupported where op '${String(op)}'`);
        await reject(where);
      }
    });
  });

  it("refuses a clause without a value, but not a null value", async () => {
    await withDb(async (fakes) => {
      for (const [label, where] of [
        ["no value key", [{ field: "body", op: "=" }]],
        ["no value key, in", [{ field: "body", op: "in" }]],
      ] as Array<[string, unknown]>) {
        const direct = failure(fakes, "db.query", { collection: "entries", where });
        expect(direct.code, label).toBe("INVALID_ARGUMENT");
        // Preview `providers/db.ts:396`; Android `where clause requires 'value'`
        // (AppCollections.kt:138); Apple `Invalid where clause` (CapabilityBroker.swift:1276).
        expect(direct.message, label).toBe("where clause for 'body' is missing a value");
        await reject(where);
      }
      // `value: null` is a SQL NULL comparison on all three hosts, so it stays legal.
      expect(failure(fakes, "db.query", { collection: "entries", where: [{ field: "score", op: "=", value: null }] }).code).toBe("(no error)");
      expect(await ids([{ field: "score", op: "=", value: null }])).toEqual(["c"]);
      expect(await ids([{ field: "score", op: "!=", value: null }])).toEqual(["a", "b"]);
    });
  });

  it("refuses 'in' without an array and 'prefix' without a string", async () => {
    await withDb(async (fakes) => {
      const vectors: Array<[string, unknown, string]> = [
        ["in string", [{ field: "body", op: "in", value: "beta" }], "where op 'in' on 'body' needs an array value"],
        ["in null", [{ field: "body", op: "in", value: null }], "where op 'in' on 'body' needs an array value"],
        ["in object", [{ field: "meta", op: "in", value: { a: 1 } }], "where op 'in' on 'meta' needs an array value"],
        ["in number", [{ field: "score", op: "in", value: 3 }], "where op 'in' on 'score' needs an array value"],
        ["prefix number", [{ field: "body", op: "prefix", value: 3 }], "where op 'prefix' on 'body' needs a string value"],
        ["prefix null", [{ field: "body", op: "prefix", value: null }], "where op 'prefix' on 'body' needs a string value"],
        ["prefix array", [{ field: "body", op: "prefix", value: ["a"] }], "where op 'prefix' on 'body' needs a string value"],
        ["prefix object", [{ field: "body", op: "prefix", value: {} }], "where op 'prefix' on 'body' needs a string value"],
      ];
      for (const [label, where, message] of vectors) {
        const direct = failure(fakes, "db.query", { collection: "entries", where });
        expect(direct.code, label).toBe("INVALID_ARGUMENT");
        expect(direct.message, label).toBe(message); // preview `:399`/`:401`
        await reject(where);
      }
      // An empty `in` array is well-formed and matches nothing (Android returns an empty page at
      // AppCollectionsSqlite.kt:313-317, Apple a `0 = 1` fragment at AppCollections.swift:836-838).
      expect(await ids([{ field: "body", op: "in", value: [] }])).toEqual([]);
      expect(await ids([{ field: "body", op: "prefix", value: "" }])).toEqual(["a", "b", "c"]);
    });
  });
});

describe("db.query where still accepts what the hosts accept", () => {
  it("filters on every declared field, including the primary key", async () => {
    await withDb(async () => {
      expect(await ids([{ field: "body", op: "=", value: "beta" }])).toEqual(["a"]);
      expect(await ids([{ field: "id", op: "in", value: ["a", "c"] }])).toEqual(["a", "c"]); // the primary key filters too
      expect(await ids([{ field: "score", op: ">=", value: 3 }])).toEqual(["b"]);
      expect(await ids([{ field: "body", op: "prefix", value: "a" }])).toEqual(["b"]);
      expect(await ids([{ field: "meta", op: "!=", value: null }])).toEqual([]);
      expect(await ids([{ field: "body", op: "=", value: "beta" }, { field: "score", op: "=", value: 2 }])).toEqual(["a"]);
    });
  });

  it("keeps a type-mismatched value as an empty page, because no host makes it an error", async () => {
    await withDb(async (fakes) => {
      // Android answers with `emptyPage()` from `neverMatches` (AppCollectionsSqlite.kt:281-282,
      // 319-341), Apple with a `0 = 1` fragment (AppCollections.swift:795,812-815), the preview with a
      // filter that simply never matches (providers/db.ts:319-341). None of them throws.
      const mismatched: unknown[] = [
        [{ field: "score", op: "=", value: "3" }],
        [{ field: "score", op: ">", value: "text" }],
        [{ field: "body", op: "=", value: 3 }],
        [{ field: "body", op: "<", value: { a: 1 } }],
        [{ field: "meta", op: "prefix", value: "x" }], // json field: no host errors, none matches
      ];
      for (const where of mismatched) {
        expect(failure(fakes, "db.query", { collection: "entries", where }).code, JSON.stringify(where)).toBe("(no error)");
        expect(await ids(where), JSON.stringify(where)).toEqual([]);
      }
      // `!=` against an incompatible scalar still differs from every stored value (Android says so
      // literally at AppCollectionsSqlite.kt:333), so the page is not empty there.
      expect(await ids([{ field: "body", op: "!=", value: 3 }])).toEqual(["a", "b", "c"]);
    });
  });

  it("enforces the jsonValue bounds both device hosts enforce, and only those", async () => {
    await withDb(async (fakes) => {
      // Refused on both devices, so refused here: Android `value array exceeds 1024 items` /
      // `value string exceeds 262144 characters` (AppCollections.kt:143 -> :241,:255); Apple
      // `'in' array exceeds 1024 items` (AppCollections.swift:825), `prefix exceeds 262144
      // characters` (:851) and `Query string value exceeds 262144 characters` for a text column
      // (:931). The preview refuses the same three cases, so the fake must not be looser.
      const bigArray = new Array(1025).fill("nothing matches this");
      for (const [where, message] of [
        [[{ field: "body", op: "in", value: bigArray }], "where op 'in' on 'body' array exceeds 1024 items"],
        [
          [{ field: "body", op: "=", value: "x".repeat(300_000) }],
          "where value for 'body' string exceeds 262144 characters",
        ],
        [
          [{ field: "body", op: "prefix", value: "x".repeat(300_000) }],
          "where op 'prefix' on 'body' string exceeds 262144 characters",
        ],
      ] as Array<[unknown, string]>) {
        const direct = failure(fakes, "db.query", { collection: "entries", where });
        expect(direct.code, JSON.stringify(where).slice(0, 40)).toBe("INVALID_ARGUMENT");
        expect(direct.message, JSON.stringify(where).slice(0, 40)).toBe(message);
        await reject(where);
      }
      // Android-only bounds stay open: Apple never looks at them, so neither the preview nor this
      // fake may refuse them. Depth, width, key length and an oversized string on a non-text column
      // are accepted, and they match nothing.
      const deep: Record<string, unknown> = {};
      let node = deep;
      for (let level = 0; level < 40; level += 1) {
        const next: Record<string, unknown> = {};
        node.n = next;
        node = next;
      }
      const wide: Record<string, unknown> = {};
      for (let i = 0; i < 1032; i += 1) wide[`k${String(i)}`] = 1;
      for (const where of [
        [{ field: "meta", op: "=", value: deep }],
        [{ field: "meta", op: "=", value: wide }],
        [{ field: "meta", op: "=", value: { ["k".repeat(300)]: 1 } }],
        [{ field: "meta", op: "in", value: ["x".repeat(300_000)] }],
        [{ field: "score", op: "=", value: "x".repeat(300_000) }],
      ]) {
        // Direct fake call only: the mock host's own registry gate (src/host.ts validateInput)
        // checks the whole `jsonValue` schema, so it refuses width/depth/key length on every path
        // even though Apple's host does not; that gate is not the fakes' behaviour.
        expect(failure(fakes, "db.query", { collection: "entries", where }).code, JSON.stringify(where).slice(0, 40)).toBe("(no error)");
      }
      // The bounds themselves stay legal.
      expect(await ids([{ field: "body", op: "in", value: new Array(1024).fill("nothing matches this") }])).toEqual([]);
      expect(await ids([{ field: "body", op: "=", value: "x".repeat(262_144) }])).toEqual([]);
    });
  });

  it("keeps NOT_FOUND for an unknown collection ahead of the where checks", async () => {
    await withDb(async (fakes) => {
      expect(failure(fakes, "db.query", { collection: "ghost", where: [{ field: "nope", op: "=", value: 1 }] }).code).toBe("NOT_FOUND");
      // Through the host the same precedence holds for a clause the registry schema accepts; a bare
      // `where: []` never reaches the fake, because the host's own schema gate refuses it first.
      await expect(call("db.query", { collection: "ghost", where: [{ field: "nope", op: "=", value: 1 }] })).rejects.toMatchObject({
        code: "NOT_FOUND",
      });
      await expect(call("db.query", { collection: "ghost", where: [] })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
    });
  });
});
