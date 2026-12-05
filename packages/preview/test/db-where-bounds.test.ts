/**
 * `db.query` where-value bounds. The preview provider refuses exactly the where values **both**
 * device hosts refuse, and keeps accepting everything they disagree on. Read the registry
 * `db.query` input `where.items.value` (`$defs/jsonValue`: string maxLength 262144, array
 * maxItems 1024, object maxProperties 1024, propertyNames maxLength 256) against:
 *
 *  - Android `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:124-146`:
 *    every clause value goes through `valueBounds` (`:142` → `:235-259`) before the storage layer
 *    ever sees it, so an over-long string, an over-long `in` list, an object over 1024 properties,
 *    a key over 256 characters or a value nested deeper than 32 levels is `INVALID_ARGUMENT`.
 *  - Apple `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1258-1281`
 *    has no value-bounds pass; the bounds live in
 *    `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift:824` (`in` max 1024
 *    items), `:850` (`prefix` max 262144 characters), `:930,953` (a string bound as text for a
 *    `string`/`datetime` column). Apple therefore accepts a where value that is merely *deep*,
 *    merely *wide*, or an oversized string on a `json`/numeric column.
 *
 * Both hosts refuse: (1) an `in` list over 1024 items, whatever the column type; (2) a `prefix`
 * value over 262144 characters, whatever the column type (Apple checks the length at `:850`, before
 * the column-type check at `:853`); (3) a string value over 262144 characters for a field declared
 * `string` or `datetime`. Those three are refused here. A value whose type only *contradicts* the
 * declaration stays accepted, because neither host errors on it: Android answers with an empty page
 * (`AppCollectionsSqlite.kt:319-341` `neverMatches`) and Apple with a `0 = 1` / `1 = 1` fragment
 * (`AppCollections.swift:795,805,812-815,854`) — the preview filter below has to reproduce that
 * outcome, not a refusal.
 */

import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";

const T0 = 1_700_000_000_000;
const MAX_STRING = 262_144; // registry $defs/jsonValue string maxLength
const MAX_ITEMS = 1024; // registry $defs/jsonValue array maxItems

type HostResult = ReturnType<PreviewHost["invokeProvider"]>;

function makeHost(): PreviewHost {
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
    now: () => T0,
  });
  host.configure({ profile: "watch", manifest: { grants: ["storage.db"] } });
  return host;
}

function invoke(host: PreviewHost, method: string, args: Record<string, unknown> = {}): HostResult {
  return host.invokeProvider(method, args);
}

function errorCode(res: HostResult): string {
  if (res.ok) throw new Error(`expected failure, got success ${JSON.stringify(res.result)}`);
  return res.error.code;
}

function errorMessage(res: HostResult): string {
  if (res.ok) throw new Error(`expected failure, got success ${JSON.stringify(res.result)}`);
  return res.error.message;
}

function records(res: HostResult): Array<Record<string, unknown>> {
  if (!res.ok) throw new Error(`expected success, got ${res.error.code}: ${res.error.message}`);
  return (res.result as { records: Array<Record<string, unknown>> }).records;
}

const FIELDS: Record<string, unknown> = {
  id: { type: "string", required: true },
  title: { type: "string" },
  at: { type: "datetime" },
  score: { type: "integer" },
  meta: { type: "json" },
};

/** `notes` declared, three rows seeded by id/title/score; `at` and `meta` left absent. */
function seeded(): PreviewHost {
  const host = makeHost();
  expect(invoke(host, "db.createCollection", { name: "notes", fields: FIELDS, primaryKey: "id" }).ok).toBe(true);
  for (const [id, title, score] of [
    ["a", "beta", 2],
    ["b", "alpha", 3],
    ["c", "gamma", undefined],
  ] as Array<[string, string, number | undefined]>) {
    const res = invoke(host, "db.insert", { collection: "notes", record: { id, title, ...(score === undefined ? {} : { score }) } });
    expect(res.ok, id).toBe(true);
  }
  return host;
}

function query(host: PreviewHost, where: unknown): HostResult {
  return invoke(host, "db.query", { collection: "notes", where });
}

const longString = "x".repeat(MAX_STRING + 1);

describe("db.query where values: the bounds both device hosts refuse", () => {
  it("refuses an `in` list longer than the registry 1024 items, on any field type", () => {
    const host = seeded();
    for (const field of ["title", "id", "score", "meta"]) {
      const items = field === "score" ? Array.from({ length: MAX_ITEMS + 1 }, (_u, i) => i) : new Array(MAX_ITEMS + 1).fill("no row has this");
      const res = query(host, [{ field, op: "in", value: items }]);
      expect(errorCode(res), field).toBe("INVALID_ARGUMENT");
      // Closest of Android `value array exceeds 1024 items` (AppCollections.kt:241) and Apple
      // `'in' array exceeds 1024 items` (AppCollections.swift:825).
      expect(errorMessage(res), field).toBe(`where op 'in' on '${field}' array exceeds ${MAX_ITEMS} items`);
    }
    // The bound itself is accepted: 1024 items is legal, and it matches nothing.
    expect(records(query(host, [{ field: "title", op: "in", value: new Array(MAX_ITEMS).fill("no row has this") }]))).toEqual([]);
  });

  it("refuses an over-long `prefix` value even on a column that is not text", () => {
    const host = seeded();
    for (const field of ["title", "score", "meta"]) {
      const res = query(host, [{ field, op: "prefix", value: longString }]);
      expect(errorCode(res), field).toBe("INVALID_ARGUMENT");
      // Android `value string exceeds 262144 characters` (AppCollections.kt:255), Apple
      // `prefix exceeds 262144 characters` (AppCollections.swift:851) — the length is checked
      // before the column type on both.
      expect(errorMessage(res), field).toBe(`where op 'prefix' on '${field}' string exceeds ${MAX_STRING} characters`);
    }
    // 262144 characters is still fine.
    expect(records(query(host, [{ field: "title", op: "prefix", value: "x".repeat(MAX_STRING) }]))).toEqual([]);
  });

  it("refuses an over-long string value on a `string` or `datetime` field for every op", () => {
    const host = seeded();
    for (const field of ["title", "at"]) {
      for (const op of ["=", "!=", "<", "<=", ">", ">="]) {
        const res = query(host, [{ field, op, value: longString }]);
        expect(errorCode(res), `${field} ${op}`).toBe("INVALID_ARGUMENT");
        // Android `value string exceeds 262144 characters` (AppCollections.kt:255); Apple
        // `Query string value exceeds 262144 characters` (AppCollections.swift:931 / :954).
        expect(errorMessage(res), `${field} ${op}`).toBe(`where value for '${field}' string exceeds ${MAX_STRING} characters`);
      }
      const inList = query(host, [{ field, op: "in", value: ["beta", longString] }]);
      expect(errorCode(inList), `${field} in`).toBe("INVALID_ARGUMENT");
      expect(errorMessage(inList), `${field} in`).toBe(`where value for '${field}' string exceeds ${MAX_STRING} characters`);
    }
  });
});

describe("db.query where values: what the hosts disagree on stays accepted", () => {
  it("accepts a type-contradicting value and answers like the hosts, not with an error", () => {
    const host = seeded();
    // Android `neverMatches` (AppCollectionsSqlite.kt:281-282,319-341) short-circuits the query to
    // `{records: [], truncated: false}`; Apple builds `0 = 1` (AppCollections.swift:795,815,838).
    for (const clause of [
      { field: "score", op: "=", value: "3" },
      { field: "score", op: ">", value: "text" },
      { field: "score", op: "<=", value: true },
      { field: "title", op: "=", value: 3 },
      { field: "title", op: "<", value: { a: 1 } },
      { field: "title", op: "in", value: [{ deep: [1] }] },
      { field: "meta", op: "prefix", value: "be" }, // json column: Android LIKEs the canonical text, Apple says 0 = 1
      { field: "at", op: "=", value: "not-a-datetime" }, // no host checks the where value's datetime format
    ]) {
      const res = query(host, [clause]);
      expect(res.ok, JSON.stringify(clause)).toBe(true);
      expect(records(res), JSON.stringify(clause)).toEqual([]);
    }
    // `!=` with an incompatible scalar differs from every stored value on both hosts (Android omits
    // the predicate at AppCollectionsSqlite.kt:392-395, Apple emits `1 = 1` at AppCollections.swift:805).
    expect(records(query(host, [{ field: "title", op: "!=", value: 3 }])).map((r) => r.id)).toEqual(["a", "b", "c"]);
  });

  it("accepts the jsonValue bounds only Android enforces", () => {
    const host = seeded();
    // Android `valueBounds` (AppCollections.kt:237-259) refuses these; Apple's where path never
    // looks at them (CapabilityBroker.swift:1258-1281, AppCollections.swift:781-866), so preview
    // must not refuse them either.
    const deep: Record<string, unknown> = {};
    let node = deep;
    for (let level = 0; level < 40; level += 1) {
      const next: Record<string, unknown> = {};
      node.n = next;
      node = next;
    }
    const wide: Record<string, unknown> = {};
    for (let i = 0; i < MAX_ITEMS + 8; i += 1) wide[`k${String(i)}`] = 1;
    for (const clause of [
      { field: "meta", op: "=", value: deep }, // nesting past 32 levels: Android-only refusal
      { field: "meta", op: "=", value: wide }, // > 1024 object properties: Android-only refusal
      { field: "meta", op: "in", value: [longString] }, // oversized string on a `json` column
      { field: "score", op: "=", value: longString }, // oversized string on a numeric column
      { field: "meta", op: "=", value: { ["k".repeat(300)]: 1 } }, // key over 256 characters
    ]) {
      const res = query(host, [clause]);
      expect(res.ok, JSON.stringify(clause).slice(0, 80)).toBe(true);
      expect(records(res)).toEqual([]);
    }
  });

  it("keeps every structural refusal it already had", () => {
    const host = seeded();
    for (const clause of [
      { field: "nope", op: "=", value: 1 },
      { field: "Title", op: "=", value: 1 },
      { field: "title", op: "~", value: "x" },
      { field: "title", op: "in" },
      { field: "title", op: "in", value: "beta" },
      { field: "title", op: "prefix", value: 5 },
      { field: "title", op: "=", value: 1, extra: true },
    ]) {
      expect(errorCode(query(host, [clause])), JSON.stringify(clause)).toBe("INVALID_ARGUMENT");
    }
    expect(errorCode(query(host, []))).toBe("INVALID_ARGUMENT");
  });
});
