/**
 * `db.query` where-value bounds (ADR-0037 rule 3). Every `where` value carries the registry
 * `$defs/jsonValue` bounds plus the depth cap, on every declared type and for `in` items and
 * `prefix` values alike: string maxLength 262144 UTF-16 code units, array maxItems 1024, object
 * maxProperties 1024, propertyNames maxLength 256, nesting depth 32 (a scalar is depth 0). These
 * are the bounds the registry states in `db.query.description` and `$defs/jsonValue.description`;
 * before ADR-0037 the preview refused only the subset both device hosts happened to share, and the
 * two hosts disagreed about the rest (Android bounded every clause value,
 * `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:143` → `:237-259`, Apple
 * only what it bound as text,
 * `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift:824,850,930,953`).
 *
 * A value whose type only *contradicts* the declaration, and a `datetime` value outside the rule 1
 * grammar, stay accepted and match nothing: neither host errors on them (Android answers with an
 * empty page, `AppCollectionsSqlite.kt:319-341`; Apple with a `0 = 1` fragment,
 * `AppCollections.swift:1033,1037,1043,1050,1093`), for every operator `!=` included, so the filter
 * here reproduces that outcome and not a refusal.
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

describe("db.query where values: the registry bounds every host refuses", () => {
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

describe("db.query where values: rule 3 bounds, and what ADR-0037 leaves accepted", () => {
  it("accepts a type-contradicting value and answers with no rows, not with an error", () => {
    const host = seeded();
    // Android `neverMatches` (AppCollectionsSqlite.kt:319-341) short-circuits the query to
    // `{records: [], truncated: false}`; Apple builds `0 = 1` (AppCollections.swift:1033,1037,1050).
    for (const clause of [
      { field: "score", op: "=", value: "3" },
      { field: "score", op: ">", value: "text" },
      { field: "score", op: "<=", value: true },
      { field: "title", op: "=", value: 3 },
      { field: "title", op: "<", value: { a: 1 } },
      { field: "title", op: "in", value: [{ deep: [1] }] },
      { field: "meta", op: "prefix", value: "be" }, // json column: Android LIKEs the canonical text, Apple says 0 = 1
      { field: "at", op: "=", value: "not-a-datetime" }, // rule 1: a malformed datetime never matches, never errors
      { field: "at", op: "<", value: "9999-99-99T99:99:99Z" }, // and the text comparison never happens either
      { field: "score", op: "!=", value: "3" }, // ADR-0037 rule 2 covers `!=` too
      { field: "title", op: "!=", value: 3 },
      { field: "title", op: "!=", value: true },
      { field: "score", op: "in", value: ["3", "4"] }, // every item wrong-typed
      { field: "meta", op: ">", value: { a: 1 } }, // an object is incomparable on a json column
    ]) {
      const res = query(host, [clause]);
      expect(res.ok, JSON.stringify(clause)).toBe(true);
      expect(records(res), JSON.stringify(clause)).toEqual([]);
    }
    // One compatible item is enough for `in`, and `!=` null keeps its SQL reading (`IS NOT NULL`).
    expect(records(query(host, [{ field: "score", op: "in", value: ["3", 2] }])).map((r) => r.id)).toEqual(["a"]);
    expect(records(query(host, [{ field: "score", op: "!=", value: null }])).map((r) => r.id)).toEqual(["a", "b"]);
  });

  it("refuses every jsonValue bound, whatever the column type", () => {
    const host = seeded();
    // ADR-0037 rule 3 moved these from "Android-only" to "every host": the depth, property-count,
    // key-length and string-length bounds are the registry's own, so they bite on a `json` or a
    // numeric column exactly as they do on a text one.
    const deep: Record<string, unknown> = {};
    let node = deep;
    for (let level = 0; level < 40; level += 1) {
      const next: Record<string, unknown> = {};
      node.n = next;
      node = next;
    }
    const wide: Record<string, unknown> = {};
    for (const i of Array.from({ length: MAX_ITEMS + 8 }, (_u, k) => k)) wide[`k${String(i)}`] = 1;
    for (const clause of [
      { field: "meta", op: "=", value: deep }, // nesting past 32 levels
      { field: "meta", op: "=", value: wide }, // > 1024 object properties
      { field: "meta", op: "in", value: [longString] }, // oversized string on a `json` column
      { field: "score", op: "=", value: longString }, // oversized string on a numeric column
      { field: "meta", op: "=", value: { ["k".repeat(300)]: 1 } }, // key over 256 characters
    ]) {
      expect(errorCode(query(host, [clause])), JSON.stringify(clause).slice(0, 60)).toBe("INVALID_ARGUMENT");
    }
    // The bounds themselves stay legal: 32 levels, 1024 properties, a 256-character key.
    const legalDepth: Record<string, unknown> = {};
    let legalNode = legalDepth;
    for (let level = 1; level < 32; level += 1) {
      const next: Record<string, unknown> = {};
      legalNode.n = next;
      legalNode = next;
    }
    legalNode.n = 1;
    const legalWide: Record<string, unknown> = {};
    for (const i of Array.from({ length: MAX_ITEMS }, (_u, k) => k)) legalWide[`k${String(i)}`] = 1;
    for (const clause of [
      { field: "meta", op: "=", value: legalDepth },
      { field: "meta", op: "=", value: legalWide },
      { field: "meta", op: "=", value: { ["k".repeat(256)]: 1 } },
    ]) {
      const res = query(host, [clause]);
      expect(res.ok, JSON.stringify(clause).slice(0, 60)).toBe(true);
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
