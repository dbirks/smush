import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";
import { createDbStore, DB_LIMITS, payloadBytes } from "../src/providers/db.js";
import { createProviderRegistry } from "../src/providers/index.js";

/**
 * Step 0 of docs/research/db-capability.md: the preview `db.*` provider claims the whole
 * registry contract, so these tests pin that contract (protocol/capabilities/db.json)
 * rather than the previous convenience shape: `CONFLICT` on a duplicate id and on a
 * redefinition, `NOT_FOUND` on unknown collections and records, idempotent `delete`,
 * `INVALID_ARGUMENT` on escaping identifiers, undeclared fields, ids that violate the
 * registry response pattern and out-of-range bounds, all-or-nothing transactions up to the
 * declared `maxOps`, `QUOTA` from the declared collection bound and from a 20 MiB per-app
 * byte budget on the four mutation surfaces that declare it (R4), and `capabilities.status`
 * that moves only with the `storage.db` grant.
 */

const DB_METHODS = [
  "db.collections",
  "db.createCollection",
  "db.query",
  "db.insert",
  "db.update",
  "db.delete",
  "db.transaction",
] as const;

const MAX_APP_BYTES = DB_LIMITS.maxAppBytes; // K-03 watch quota: 20 MiB per app
const MAX_COLLECTIONS = DB_LIMITS.maxCollections; // registry maxCollections: 64
const MAX_OPS = 200; // registry db.transaction limits.maxOps
const T0 = 1_700_000_000_000;

type HostResult = ReturnType<PreviewHost["invokeProvider"]>;
type Success = Extract<HostResult, { ok: true }>;
type Rows = { records: Array<Record<string, unknown>>; truncated: boolean; nextCursor?: string };

function makeHost(nowMs = T0, grants: string[] = ["storage.db"]) {
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
    onHapticPulse: () => {},
    now: () => nowMs,
  });
  host.configure({ profile: "watch", manifest: { grants } });
  return host;
}

function invoke(host: PreviewHost, method: string, args: Record<string, unknown> = {}): HostResult {
  return host.invokeProvider(method, args);
}

function okResult(res: HostResult): Success["result"] {
  if (!res.ok) throw new Error(`expected success, got ${res.error.code}: ${res.error.message}`);
  return res.result;
}

function errorCode(res: HostResult): string {
  if (res.ok) throw new Error(`expected failure, got success ${JSON.stringify(res.result)}`);
  return res.error.code;
}

/** Collection used by most cases: typed fields, an indexed key, one required field. */
const NOTES_FIELDS: Record<string, unknown> = {
  id: { type: "string", required: true },
  title: { type: "string", required: true },
  score: { type: "integer" },
  done: { type: "boolean" },
  at: { type: "datetime" },
  payload: { type: "json" },
};

function createNotes(host: PreviewHost): Success["result"] {
  return okResult(invoke(host, "db.createCollection", { name: "notes", fields: NOTES_FIELDS, primaryKey: "id" }));
}

function insert(host: PreviewHost, record: Record<string, unknown>): string {
  const res = invoke(host, "db.insert", { collection: "notes", record });
  if (!res.ok) throw new Error(`insert failed: ${res.error.code} ${res.error.message}`);
  return (res.result as { id: string }).id;
}

function rows(host: PreviewHost, args: Record<string, unknown> = {}): Rows {
  return okResult(invoke(host, "db.query", { collection: "notes", ...args })) as Rows;
}

function chunk(size: number, ch = "x"): string {
  return ch.repeat(size);
}

const ID_PATTERN = /^[A-Za-z0-9_.:-]{1,128}$/;

describe("db.* preview providers (Step 0 of docs/research/db-capability.md)", () => {
  it("registers all seven methods with the storage.db grant and device metadata", () => {
    const registry = createProviderRegistry();
    const byId = new Map(registry.listMethods().map((m) => [m.id, m] as const));
    for (const id of DB_METHODS) {
      const meta = byId.get(id);
      expect(meta, id).toBeDefined();
      expect(meta?.version, id).toBe(1);
      expect(meta?.grant, id).toBe("storage.db");
      expect(meta?.location, id).toBe("device");
      expect(meta?.offline, id).toBe("works");
    }
  });

  it("refuses every method without storage.db and only flips status with that grant", () => {
    const host = makeHost(T0, []);
    for (const id of DB_METHODS) {
      expect(errorCode(invoke(host, id, { name: "notes", collection: "notes", fields: NOTES_FIELDS })), id).toBe("DENIED");
    }
    expect(invoke(host, "capabilities.status", { method: "db.query" })).toMatchObject({
      ok: true,
      result: { supported: true, granted: false, available: false, reason: "not_granted" },
    });

    host.configure({ profile: "watch", manifest: { grants: ["storage.db"] } });
    expect(invoke(host, "capabilities.status", { method: "db.query" })).toMatchObject({
      ok: true,
      result: { supported: true, granted: true, available: true },
    });
    // Now it is the contract that answers, not the grant.
    expect(errorCode(invoke(host, "db.query", { collection: "notes" }))).toBe("NOT_FOUND");

    // A per-method deny in the sim overrides the manifest grant for that method only.
    host.updateSim({ permissions: { "db.insert": "denied" } });
    expect(errorCode(invoke(host, "db.insert", { collection: "notes", record: { id: "a", title: "t" } }))).toBe("DENIED");
    expect(errorCode(invoke(host, "db.update", { collection: "notes", id: "a", patch: { title: "t" } }))).toBe("NOT_FOUND");
  });

  it("createCollection reports created once and replays an identical declaration", () => {
    const host = makeHost();
    expect(createNotes(host)).toEqual({ name: "notes", created: true, version: 1 });
    insert(host, { id: "n1", title: "keep me", score: 1 });

    // Same declaration written differently (order, explicit false flags) is a replay.
    expect(
      okResult(
        invoke(host, "db.createCollection", {
          name: "notes",
          primaryKey: "id",
          fields: {
            payload: { type: "json" },
            at: { type: "datetime" },
            done: { type: "boolean", indexed: false },
            score: { type: "integer" },
            title: { type: "string", required: true },
            id: { type: "string", required: true, indexed: false },
          },
        }),
      ),
    ).toEqual({ name: "notes", created: false, version: 1 });

    // The replay was inert: the stored declaration keeps its order and the row survives.
    expect(okResult(invoke(host, "db.collections", {}))).toEqual([
      {
        name: "notes",
        primaryKey: "id",
        fields: [
          { name: "id", type: "string", indexed: false, required: true },
          { name: "title", type: "string", indexed: false, required: true },
          { name: "score", type: "integer", indexed: false, required: false },
          { name: "done", type: "boolean", indexed: false, required: false },
          { name: "at", type: "datetime", indexed: false, required: false },
          { name: "payload", type: "json", indexed: false, required: false },
        ],
        recordCount: 1,
      },
    ]);
    expect(rows(host).records).toEqual([{ id: "n1", title: "keep me", score: 1 }]);
  });

  it("treats a different definition as CONFLICT and never alters the collection", () => {
    const host = makeHost();
    createNotes(host);
    insert(host, { id: "n1", title: "original" });

    const redefinitions: Array<Record<string, unknown>> = [
      { name: "notes", fields: NOTES_FIELDS, primaryKey: "title" }, // different primary key
      { name: "notes", fields: { ...NOTES_FIELDS, extra: { type: "string" } } }, // added field
      { name: "notes", fields: { id: { type: "string", required: true } } }, // dropped fields
      { name: "notes", fields: { ...NOTES_FIELDS, score: { type: "string" } } }, // changed type
      { name: "notes", fields: { ...NOTES_FIELDS, title: { type: "string" } } }, // dropped required
    ];
    for (const def of redefinitions) {
      expect(errorCode(invoke(host, "db.createCollection", def)), JSON.stringify(def["fields"])).toBe("CONFLICT");
    }
    // The old schema still governs (so `extra` is unknown) and the row is untouched.
    expect(errorCode(invoke(host, "db.insert", { collection: "notes", record: { id: "n2", extra: "x" } }))).toBe(
      "INVALID_ARGUMENT",
    );
    expect(rows(host)).toEqual({ records: [{ id: "n1", title: "original" }], truncated: false });
  });

  it("rejects escaping identifiers on every surface and stores nothing", () => {
    const host = makeHost();
    const badNames = ["Notes", "notes;drop", "notes--", "notes/injection", "9notes", "_notes", "", `n${chunk(64)}`, " notes"];
    for (const name of badNames) {
      expect(errorCode(invoke(host, "db.createCollection", { name, fields: { id: { type: "string" } } })), name).toBe(
        "INVALID_ARGUMENT",
      );
      expect(errorCode(invoke(host, "db.query", { collection: name })), name).toBe("INVALID_ARGUMENT");
      expect(errorCode(invoke(host, "db.insert", { collection: name, record: { id: "a" } })), name).toBe(
        "INVALID_ARGUMENT",
      );
      expect(errorCode(invoke(host, "db.delete", { collection: name, id: "a" })), name).toBe("INVALID_ARGUMENT");
      expect(errorCode(invoke(host, "db.transaction", { ops: [{ op: "delete", collection: name, id: "a" }] })), name).toBe(
        "INVALID_ARGUMENT",
      );
    }
    expect(okResult(invoke(host, "db.collections", {}))).toEqual([]);
  });

  it("validates field declarations and record values", () => {
    const host = makeHost();
    createNotes(host);

    const wide: Record<string, unknown> = {};
    for (let i = 0; i < 65; i++) wide[`f${i}`] = { type: "string" };
    const badDeclarations: Array<Record<string, unknown>> = [
      { name: "ok1", fields: {} }, // minProperties 1
      { name: "ok2", fields: wide }, // maxFields 64
      { name: "ok3", fields: { Id: { type: "string" } } }, // uppercase field name
      { name: "ok4", fields: { body: { type: "text" } } }, // unknown type
      { name: "ok5", fields: { body: { type: "string", defalt: true } } }, // unknown option
      { name: "ok6", fields: { body: { type: "string", required: "yes" } } }, // non-boolean flag
      { name: "ok7", fields: { body: "string" } }, // not a definition object
      { name: "ok8", fields: { body: { type: "string" } }, primaryKey: "Key" }, // bad primaryKey
    ];
    for (const def of badDeclarations) {
      expect(errorCode(invoke(host, "db.createCollection", def)), String(def["name"])).toBe("INVALID_ARGUMENT");
    }

    const badRecords: Array<Record<string, unknown>> = [
      {}, // minProperties 1
      { id: "r1", title: "t", nope: "x" }, // undeclared field
      { id: "r2", title: 5 }, // wrong type
      { id: "r3" }, // required 'title' missing
      { id: "r4", title: "t", score: 1.5 }, // integer field, fractional value
      { id: "r5", title: "t", done: "yes" }, // boolean field, string value
      { id: "r6", title: "t", at: "2026-02-04" }, // datetime must be RFC 3339 UTC
      { id: "r7", title: "t", score: "5" }, // integer field, string value
      { id: "r8", title: null }, // required field, null
    ];
    for (const record of badRecords) {
      expect(errorCode(invoke(host, "db.insert", { collection: "notes", record })), JSON.stringify(record)).toBe(
        "INVALID_ARGUMENT",
      );
    }
    // Nothing was stored by the refused calls.
    expect(rows(host).records).toEqual([]);

    // The same validation guards db.update: patches are checked against the declaration,
    // and a refused patch leaves the stored row alone.
    insert(host, { id: "seed", title: "seed row", score: 1 });
    const badPatches: Array<Record<string, unknown>> = [];
    for (const record of badRecords) {
      const { id: _pk, ...rest } = record;
      if (Object.keys(rest).length > 0) badPatches.push(rest);
    }
    badPatches.push({ nope: "x", title: "ok" }); // one undeclared key alongside a good one
    for (const patch of badPatches) {
      expect(errorCode(invoke(host, "db.update", { collection: "notes", id: "seed", patch })), JSON.stringify(patch)).toBe(
        "INVALID_ARGUMENT",
      );
    }
    expect(rows(host, { where: [{ field: "id", op: "=", value: "seed" }] }).records).toEqual([
      { id: "seed", title: "seed row", score: 1 },
    ]);
    // Patching the primary key to another value is CONFLICT, never a silent re-key.
    expect(errorCode(invoke(host, "db.update", { collection: "notes", id: "seed", patch: { id: "other" } }))).toBe("CONFLICT");
    expect(invoke(host, "db.delete", { collection: "notes", id: "seed" }).ok).toBe(true);
    expect(rows(host).records).toEqual([]);
    // A json field accepts nested structures and null.
    expect(invoke(host, "db.insert", { collection: "notes", record: { id: "j1", title: "t", payload: { a: [1, 2] } } }).ok).toBe(true);
    expect(invoke(host, "db.insert", { collection: "notes", record: { id: "j2", title: "t", payload: null } }).ok).toBe(true);
  });

  it("refuses ids outside the registry response pattern and generates conformant ones", () => {
    const host = makeHost();
    createNotes(host);
    const badIds = ["bad id", "slash/es", "ünïcode", "", "x".repeat(129), "semi;colon", "quote'"];
    for (const id of badIds) {
      expect(errorCode(invoke(host, "db.insert", { collection: "notes", record: { id, title: "t" } })), id).toBe(
        "INVALID_ARGUMENT",
      );
      expect(errorCode(invoke(host, "db.update", { collection: "notes", id, patch: { title: "t" } })), id).toBe(
        "INVALID_ARGUMENT",
      );
      expect(errorCode(invoke(host, "db.delete", { collection: "notes", id })), id).toBe("INVALID_ARGUMENT");
    }
    // A non-string primary key cannot be echoed as the `{id}` the output schema demands.
    expect(errorCode(invoke(host, "db.insert", { collection: "notes", record: { id: 42, title: "t" } }))).toBe(
      "INVALID_ARGUMENT",
    );
    // An integer-valued primary key is unaddressable through the string `id` args, so the
    // record is refused rather than stored with an id the response pattern forbids.
    expect(
      okResult(
        invoke(host, "db.createCollection", {
          name: "plain",
          fields: { ref: { type: "integer" }, body: { type: "string" } },
          primaryKey: "ref",
        }),
      ),
    ).toEqual({ name: "plain", created: true, version: 1 });
    expect(
      errorCode(invoke(host, "db.insert", { collection: "plain", record: { ref: 7, body: "b" } })),
    ).toBe("INVALID_ARGUMENT");

    // Absent primary keys are host-generated, conformant, and distinct.
    const first = insert(host, { title: "generated 1" });
    const second = insert(host, { title: "generated 2" });
    expect(first).toMatch(ID_PATTERN);
    expect(second).toMatch(ID_PATTERN);
    expect(second).not.toBe(first);
    const infos = okResult(invoke(host, "db.collections", {})) as Array<Record<string, unknown>>;
    expect(infos.find((info) => info["name"] === "notes")).toMatchObject({ name: "notes", recordCount: 2 });
    // The generated key round-trips through update and delete.
    expect(invoke(host, "db.update", { collection: "notes", id: first, patch: { done: true } }).ok).toBe(true);
    expect(invoke(host, "db.delete", { collection: "notes", id: second })).toMatchObject({
      ok: true,
      result: { deleted: true },
    });
  });

  it("reports NOT_FOUND for unknown collections and unknown records", () => {
    const host = makeHost();
    expect(errorCode(invoke(host, "db.query", { collection: "missing" }))).toBe("NOT_FOUND");
    expect(errorCode(invoke(host, "db.update", { collection: "missing", id: "a", patch: { x: 1 } }))).toBe("NOT_FOUND");
    expect(errorCode(invoke(host, "db.delete", { collection: "missing", id: "a" }))).toBe("NOT_FOUND");
    expect(errorCode(invoke(host, "db.transaction", { ops: [{ op: "delete", collection: "missing", id: "a" }] }))).toBe(
      "NOT_FOUND",
    );
    createNotes(host);
    expect(errorCode(invoke(host, "db.update", { collection: "notes", id: "nope", patch: { title: "t" } }))).toBe("NOT_FOUND");
    expect(errorCode(invoke(host, "db.transaction", { ops: [{ op: "update", collection: "notes", id: "nope", patch: { title: "t" } }] }))).toBe(
      "NOT_FOUND",
    );
    // Deleting an absent record is idempotent success (registry idempotent: true).
    expect(invoke(host, "db.delete", { collection: "notes", id: "nope" })).toEqual({
      ok: true,
      result: { id: "nope", deleted: false },
    });
  });

  it("inserts, updates, queries and deletes with registry-shaped results", () => {
    const host = makeHost();
    createNotes(host);
    expect(invoke(host, "db.insert", { collection: "notes", record: { id: "n1", title: "idea alpha", score: 10 } })).toEqual({
      ok: true,
      result: { id: "n1", created: true },
    });
    insert(host, { id: "n2", title: "idea beta", score: 20, done: true });
    insert(host, { id: "n3", title: "todo gamma", score: 5 });

    // A duplicate id is CONFLICT and does not overwrite the stored row.
    expect(errorCode(invoke(host, "db.insert", { collection: "notes", record: { id: "n1", title: "clobber" } }))).toBe(
      "CONFLICT",
    );
    expect(rows(host, { where: [{ field: "id", op: "=", value: "n1" }] }).records[0]).toMatchObject({ title: "idea alpha" });

    expect(invoke(host, "db.update", { collection: "notes", id: "n3", patch: { title: "todo delta", score: 6 } })).toEqual({
      ok: true,
      result: { id: "n3", updated: true },
    });
    expect(rows(host, { orderBy: [{ field: "score" }] }).records.map((r) => r.id)).toEqual(["n3", "n1", "n2"]);
    expect(rows(host, { where: [{ field: "id", op: "=", value: "n3" }] }).records[0]).toEqual({
      id: "n3",
      title: "todo delta",
      score: 6,
    });

    // The primary key is immutable; repeating it with the same value is a no-op patch.
    expect(errorCode(invoke(host, "db.update", { collection: "notes", id: "n2", patch: { id: "n9" } }))).toBe("CONFLICT");
    expect(invoke(host, "db.update", { collection: "notes", id: "n2", patch: { id: "n2", score: 21 } }).ok).toBe(true);

    // delete is idempotent: the second call reports deleted false and stays successful.
    expect(invoke(host, "db.delete", { collection: "notes", id: "n1" })).toEqual({
      ok: true,
      result: { id: "n1", deleted: true },
    });
    expect(invoke(host, "db.delete", { collection: "notes", id: "n1" })).toEqual({
      ok: true,
      result: { id: "n1", deleted: false },
    });
    expect(okResult(invoke(host, "db.collections", {}))).toMatchObject([{ recordCount: 2 }]);
  });

  it("filters, orders and paginates inside the registry bounds", () => {
    const host = makeHost();
    createNotes(host);
    const seed: Array<[string, string, number, boolean]> = [
      ["a1", "idea alpha", 30, true],
      ["a2", "idea beta", 20, false],
      ["a3", "todo gamma", 20, true],
      ["a4", "idea delta", 10, false],
    ];
    for (const [id, title, score, done] of seed) insert(host, { id, title, score, done });

    const all = rows(host);
    expect(all.records).toHaveLength(4);
    expect(all.truncated).toBe(false);
    expect("nextCursor" in all).toBe(false);

    expect(
      rows(host, {
        where: [
          { field: "title", op: "prefix", value: "idea" },
          { field: "score", op: ">=", value: 20 },
        ],
        orderBy: [{ field: "score", dir: "desc" }, { field: "id" }],
      }).records.map((r) => r.id),
    ).toEqual(["a1", "a2"]);

    const byId = () => rows(host, { where: [{ field: "id", op: "in", value: ["a1", "a2", "a3", "a4"] }], orderBy: [{ field: "id" }] });
    expect(byId().records.map((r) => r.id)).toEqual(["a1", "a2", "a3", "a4"]);
    for (const [op, value, expected] of [
      ["=", 20, ["a2", "a3"]],
      ["!=", 20, ["a1", "a4"]],
      ["<", 20, ["a4"]],
      ["<=", 20, ["a2", "a3", "a4"]],
      [">", 20, ["a1"]],
      [">=", 30, ["a1"]],
      ["in", [30, 10], ["a1", "a4"]],
    ] as const) {
      const res = rows(host, { where: [{ field: "score", op, value }], orderBy: [{ field: "id" }] });
      expect(res.records.map((r) => r.id), `${op} ${JSON.stringify(value)}`).toEqual([...expected].sort());
    }
    // Absent values compare as SQL NULL: `=` null matches them, ordering comparisons do not.
    expect(rows(host, { where: [{ field: "payload", op: "=", value: null }] }).records).toHaveLength(4);
    expect(rows(host, { where: [{ field: "payload", op: ">", value: 1 }] }).records).toEqual([]);

    // truncated only when rows remain, and the cursor resumes exactly there.
    const page1 = rows(host, { orderBy: [{ field: "id" }], limit: 2 });
    expect(page1.records.map((r) => r.id)).toEqual(["a1", "a2"]);
    expect(page1.truncated).toBe(true);
    const page2 = rows(host, { orderBy: [{ field: "id" }], limit: 2, cursor: page1.nextCursor });
    expect(page2.records.map((r) => r.id)).toEqual(["a3", "a4"]);
    expect(page2.truncated).toBe(false);
    expect(page2.nextCursor).toBeUndefined();
    // A cursor past the end is an empty final page, not a loop.
    expect(rows(host, { limit: 2, cursor: "99" })).toEqual({ records: [], truncated: false });

    expect(invoke(host, "db.query", { collection: "notes", limit: 500 }).ok).toBe(true); // registry maximum
    for (const bad of [0, 501, 1.5, "20", null, true]) {
      expect(errorCode(invoke(host, "db.query", { collection: "notes", limit: bad })), String(bad)).toBe("INVALID_ARGUMENT");
    }
    for (const badCursor of ["abc", "-1", "01", "", "c1"]) {
      expect(errorCode(invoke(host, "db.query", { collection: "notes", cursor: badCursor })), badCursor).toBe(
        "INVALID_ARGUMENT",
      );
    }
    expect(errorCode(invoke(host, "db.query", { collection: "notes", where: [] }))).toBe("INVALID_ARGUMENT");
    expect(
      errorCode(
        invoke(host, "db.query", {
          collection: "notes",
          where: Array.from({ length: 33 }, () => ({ field: "score", op: ">", value: 0 })),
        }),
      ),
    ).toBe("INVALID_ARGUMENT");
    expect(
      errorCode(
        invoke(host, "db.query", { collection: "notes", orderBy: Array.from({ length: 9 }, () => ({ field: "score" })) }),
      ),
    ).toBe("INVALID_ARGUMENT");

    // Malformed clauses are argument errors, never silently-empty result sets.
    for (const clause of [
      { field: "nope", op: "=", value: 1 }, // undeclared field
      { field: "Notes", op: "=", value: 1 }, // not an identifier
      { field: "score", op: "~", value: 1 }, // unsupported op
      { field: "score", op: "in" }, // missing value
      { field: "score", op: "in", value: 5 }, // 'in' needs an array
      { field: "title", op: "prefix", value: 5 }, // 'prefix' needs a string
      { field: "score", op: ">", value: 1, extra: true }, // unknown key
    ]) {
      expect(errorCode(invoke(host, "db.query", { collection: "notes", where: [clause] })), JSON.stringify(clause)).toBe(
        "INVALID_ARGUMENT",
      );
    }
    for (const clause of [{ field: "nope" }, { field: "score", dir: "up" }, { field: "score", dir: null }]) {
      expect(
        errorCode(invoke(host, "db.query", { collection: "notes", orderBy: [clause] })),
        JSON.stringify(clause),
      ).toBe("INVALID_ARGUMENT");
    }
    expect(errorCode(invoke(host, "db.query", { collection: "notes", nope: 1 }))).toBe("INVALID_ARGUMENT");
  });

  // RR10-004: the canonical pagination contract of the native hosts, shared verbatim with the
  // @smush/testing fake (same DEFAULT_CANONICAL_LIMIT / CURSOR_VECTORS in
  // packages/testing/test/db-pagination.test.ts). Hosts: Android AppCollections.kt:164-173 +
  // AppCollectionsSqlite.kt:309,734; Apple CapabilityBroker.swift:1092-1104,1307-1318 +
  // AppCollections.swift:323.
  it("paginates like the native hosts: omitted limit means 500 and the cursor is a decimal offset", () => {
    const host = makeHost();
    createNotes(host);
    for (let i = 0; i < 501; i += 1) insert(host, { id: `p${String(i).padStart(4, "0")}`, title: "row", score: i });

    const page1 = rows(host);
    expect(page1.records).toHaveLength(500); // canonical default page size, not 100
    expect(page1.truncated).toBe(true);
    expect(page1.nextCursor).toBe("500"); // plain decimal offset
    // An explicit limit at the registry maximum is the same page.
    expect(rows(host, { limit: 500 })).toEqual(page1);

    const page2 = rows(host, { cursor: page1.nextCursor });
    expect(page2.records).toHaveLength(1);
    expect(page2.records[0]?.id).toBe("p0500");
    expect(page2.truncated).toBe(false);
    expect("nextCursor" in page2).toBe(false);

    // Cursors are interchangeable with the @smush/testing fake only in the canonical format.
    const CURSOR_VECTORS: Array<[string, "accept" | "reject"]> = [
      ["0", "accept"],
      ["2", "accept"],
      ["500", "accept"],
      ["999999999999999999", "accept"], // 18 digits, past every end: an empty page
      ["c2", "reject"], // the old @smush/testing format
      ["01", "reject"],
      ["-1", "reject"],
      ["", "reject"],
      ["abc", "reject"],
      ["1234567890123456789", "reject"], // 19 digits, rejected by Android's CURSOR regex
    ] as const;
    for (const [cursor, verdict] of CURSOR_VECTORS) {
      const res = invoke(host, "db.query", { collection: "notes", cursor });
      if (verdict === "accept") {
        expect(res.ok, cursor).toBe(true);
      } else {
        expect(errorCode(res), cursor).toBe("INVALID_ARGUMENT");
      }
    }
    expect(rows(host, { cursor: "0" }).records).toEqual(page1.records);
  });

  it("applies db.transaction atomically and accepts the declared 1..200 ops", () => {
    const host = makeHost();
    createNotes(host);
    insert(host, { id: "n1", title: "one", score: 1 });

    expect(
      invoke(host, "db.transaction", {
        ops: [
          { op: "insert", collection: "notes", record: { id: "n2", title: "two", score: 2 } },
          { op: "update", collection: "notes", id: "n1", patch: { title: "one updated" } },
          { op: "delete", collection: "notes", id: "n2" },
        ],
      }),
    ).toEqual({ ok: true, result: { applied: true, count: 3 } });
    expect(rows(host).records).toEqual([{ id: "n1", title: "one updated", score: 1 }]);

    // Op 2 conflicts, so op 1 must be invisible and op 3's effect never happened either.
    expect(
      errorCode(
        invoke(host, "db.transaction", {
          ops: [
            { op: "insert", collection: "notes", record: { id: "n9", title: "ghost" } },
            { op: "insert", collection: "notes", record: { id: "n1", title: "dup" } },
            { op: "delete", collection: "notes", id: "n1" },
          ],
        }),
      ),
    ).toBe("CONFLICT");
    expect(rows(host).records).toEqual([{ id: "n1", title: "one updated", score: 1 }]);

    // A mid-batch NOT_FOUND (update of an absent record) rolls the batch back too.
    expect(
      errorCode(
        invoke(host, "db.transaction", {
          ops: [
            { op: "update", collection: "notes", id: "n1", patch: { title: "rolled back" } },
            { op: "update", collection: "notes", id: "absent", patch: { title: "x" } },
          ],
        }),
      ),
    ).toBe("NOT_FOUND");
    expect(rows(host).records).toEqual([{ id: "n1", title: "one updated", score: 1 }]);

    // maxOps is 200: the bound itself must be accepted, one more refused.
    const many = Array.from({ length: MAX_OPS }, (_, i) => ({
      op: "insert" as const,
      collection: "notes",
      record: { id: `t${String(i).padStart(3, "0")}`, title: `row ${i}`, score: i },
    }));
    expect(invoke(host, "db.transaction", { ops: many })).toEqual({ ok: true, result: { applied: true, count: MAX_OPS } });
    expect(okResult(invoke(host, "db.collections", {}))).toMatchObject([{ name: "notes", recordCount: 1 + MAX_OPS }]);
    expect(errorCode(invoke(host, "db.transaction", { ops: [...many, many[0]!] }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "db.transaction", { ops: [] }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "db.transaction", { ops: "not-an-array" }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(invoke(host, "db.transaction", {}))).toBe("INVALID_ARGUMENT");
    for (const ops of [
      [{ op: "set", collection: "notes", id: "n1" }], // unsupported verb
      [{ op: "insert", collection: "notes" }], // missing record
      [{ op: "insert", collection: "notes", record: [] }], // record not an object
      [{ op: "update", collection: "notes", record: { title: "t" } }], // missing id
      [{ op: "update", collection: "notes", id: "n1" }], // missing patch
      [{ op: "delete", collection: "notes" }], // missing id
      [{ op: "delete", collection: "notes", id: "bad id" }], // id pattern
      [{ op: "insert", collection: "notes", record: { id: "x1", title: "t" }, extra: 1 }], // unknown key
    ]) {
      expect(errorCode(invoke(host, "db.transaction", { ops })), JSON.stringify(ops)).toBe("INVALID_ARGUMENT");
    }
    // A batch refused for argument reasons changed nothing.
    expect(okResult(invoke(host, "db.collections", {}))).toMatchObject([{ recordCount: 1 + MAX_OPS }]);
  });

  it("reports QUOTA at the declared 64-collection bound, reads still work", () => {
    const host = makeHost();
    for (let i = 0; i < MAX_COLLECTIONS; i++) {
      const name = `c${String(i).padStart(3, "0")}`;
      expect(okResult(invoke(host, "db.createCollection", { name, fields: { id: { type: "string" } } }))).toEqual({
        name,
        created: true,
        version: 1,
      });
    }
    expect(errorCode(invoke(host, "db.createCollection", { name: "overflow", fields: { id: { type: "string" } } }))).toBe("QUOTA");
    // An identical re-declaration is inert, not a quota failure.
    expect(invoke(host, "db.createCollection", { name: "c000", fields: { id: { type: "string" } } })).toEqual({
      ok: true,
      result: { name: "c000", created: false, version: 1 },
    });
    // R4: the read/shrink surfaces have no QUOTA code, so they must keep answering.
    expect(okResult(invoke(host, "db.collections", {}))).toHaveLength(MAX_COLLECTIONS);
    expect(invoke(host, "db.query", { collection: "c000" }).ok).toBe(true);
    expect(invoke(host, "db.delete", { collection: "c000", id: "absent" }).ok).toBe(true);
  });

  it("reports QUOTA from the 20 MiB per-app budget on mutations only", () => {
    const host = makeHost();
    createNotes(host);
    // ADR-0037 rule 3 caps a single string at 262144 characters, so the budget is filled through a
    // `json` field: a 1024-item array of 2 KB strings is a little over 2 MiB per record.
    const blob = Array.from({ length: 1024 }, () => chunk(2_000));
    const recordBytes = payloadBytes({ id: "f000", title: "t", payload: blob });
    // The budget is not a multiple of the record size, so `fit` records land and the next is refused.
    const fit = Math.floor(MAX_APP_BYTES / recordBytes);
    for (let i = 0; i < fit; i++) {
      const id = `f${String(i).padStart(3, "0")}`;
      expect(invoke(host, "db.insert", { collection: "notes", record: { id, title: "t", payload: blob } }).ok, id).toBe(true);
    }
    const overflow = { id: "overflow", title: "t", payload: blob };
    expect(errorCode(invoke(host, "db.insert", { collection: "notes", record: overflow }))).toBe("QUOTA");
    // The refusal left prior content intact and readable (AC-09 "full disk reported").
    const first = rows(host, { limit: 1 }).records[0]!;
    expect(first["payload"]).toHaveLength(1024);
    // Growing a record past the budget is QUOTA and keeps the old value.
    const bigBlob = Array.from({ length: 1024 }, () => chunk(3_000));
    expect(
      errorCode(invoke(host, "db.update", { collection: "notes", id: "f000", patch: { payload: bigBlob } })),
    ).toBe("QUOTA");
    expect(rows(host, { where: [{ field: "id", op: "=", value: "f000" }] }).records[0]!["payload"]).toHaveLength(1024);
    expect(String(rows(host, { where: [{ field: "id", op: "=", value: "f000" }] }).records[0]!["title"])).toBe("t");
    // A transaction that would overflow commits nothing (the shrink in op 1 is rolled back).
    const smallBlob = Array.from({ length: 400 }, () => chunk(2_000));
    const hugeBlob = Array.from({ length: 1024 }, () => chunk(2_400));
    expect(
      errorCode(
        invoke(host, "db.transaction", {
          ops: [
            { op: "update", collection: "notes", id: "f001", patch: { payload: smallBlob } },
            { op: "insert", collection: "notes", record: { id: "huge", title: "t", payload: hugeBlob } },
          ],
        }),
      ),
    ).toBe("QUOTA");
    expect(rows(host, { where: [{ field: "id", op: "=", value: "f001" }] }).records[0]!["payload"]).toHaveLength(1024);
    // Reads and shrinks keep working with the budget exhausted (R4: no QUOTA there).
    expect(invoke(host, "db.query", { collection: "notes", limit: 1 }).ok).toBe(true);
    expect(invoke(host, "db.collections", {}).ok).toBe(true);
    expect(invoke(host, "db.delete", { collection: "notes", id: "f000" }).ok).toBe(true);
    // Deleting frees budget for a new insert.
    expect(invoke(host, "db.insert", { collection: "notes", record: { id: "f000", title: "t", payload: blob } }).ok).toBe(true);
  });

  it("reads the bounds from injected limits and shares the budget with other surfaces", () => {
    const fields = { id: { type: "string" }, body: { type: "string" } };
    const probe = createDbStore();
    expect(probe.createCollection("a", fields)).toEqual({ ok: true, created: true, version: 1 });
    const definitionBytes = probe.usedBytes(); // declarations are charged too
    expect(definitionBytes).toBeGreaterThan(0);

    // A KV/files projection that leaves 5 spare bytes: one declaration still fits.
    const otherBytes = () => 4096 - definitionBytes - 5;
    const tight = createDbStore({ maxCollections: 8, maxFields: 64, maxAppBytes: 4096, otherBytes });
    expect(tight.createCollection("a", fields)).toEqual({ ok: true, created: true, version: 1 });
    // The KV/files projection already fills the budget: nothing more can be stored...
    expect(tight.insert("a", { id: "1", body: "x" })).toMatchObject({ ok: false, code: "QUOTA" });
    expect(tight.createCollection("b", fields)).toMatchObject({ ok: false, code: "QUOTA" });
    expect(tight.transaction([{ op: "insert", collection: "a", record: { id: "1", body: "x" } }])).toMatchObject({
      ok: false,
      code: "QUOTA",
    });
    // ...while the read/shrink surfaces stay usable and never say QUOTA (research R4).
    expect(tight.collections()).toHaveLength(1);
    expect(tight.query({ collection: "a" })).toMatchObject({ ok: true, records: [], truncated: false });
    expect(tight.delete("a", "1")).toMatchObject({ ok: true, deleted: false });
    expect(tight.update("a", "1", { body: "y" })).toMatchObject({ ok: false, code: "NOT_FOUND" });

    // A budget sized for exactly two declarations refuses the third.
    const declared = createDbStore({ maxCollections: 8, maxFields: 64, maxAppBytes: definitionBytes * 2 + 5 });
    expect(declared.createCollection("one", fields)).toMatchObject({ ok: true, created: true });
    expect(declared.createCollection("two", fields)).toMatchObject({ ok: true, created: true });
    expect(declared.createCollection("three", fields)).toMatchObject({ ok: false, code: "QUOTA" });
    expect(declared.createCollection("one", fields)).toMatchObject({ ok: true, created: false });

    // A rolled-back transaction restores the byte accounting, not just the rows.
    const store = createDbStore({ maxCollections: 8, maxFields: 64, maxAppBytes: 4096 });
    store.createCollection("a", fields);
    store.insert("a", { id: "keep", body: "small" });
    expect(store.insert("a", { id: "x1", body: chunk(200) })).toMatchObject({ ok: true });
    const beforeBatch = store.usedBytes();
    expect(beforeBatch).toBeGreaterThan(store.collections().length);
    expect(
      store.transaction([
        { op: "insert", collection: "a", record: { id: "x2", body: chunk(1200) } },
        { op: "delete", collection: "a", id: "keep" },
        { op: "insert", collection: "a", record: { id: "x3", body: chunk(3000) } },
      ]),
    ).toMatchObject({ ok: false, code: "QUOTA" });
    // Rows and byte accounting both came back as they were before the failed batch.
    expect(store.usedBytes()).toBe(beforeBatch);
    expect(store.collections()[0]!.recordCount).toBe(2);
    expect(store.query({ collection: "a", orderBy: [{ field: "id" }] })).toMatchObject({
      ok: true,
      records: [{ id: "keep", body: "small" }, { id: "x1", body: chunk(200) }],
      truncated: false,
    });
  });
});
