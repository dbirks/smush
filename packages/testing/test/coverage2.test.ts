/**
 * Coverage round 2 for @smush/testing: the helpers the first test files never call directly
 * (`formatErrors`, envelope branches, standalone fake groups), the registry budgets the fakes
 * budget against, and the validation edges of `db.*`/`storage.*`/`jobs.*`/`outbox.*`/`voice.*`
 * (SDK-03, SDK-07, AC-27, AC-30). Mock evidence only — none of this stands in for a device.
 */

import { describe, expect, it } from "vitest";
import { call } from "@smush/runtime";
import type { BridgeRequest } from "@smush/runtime";
import {
  FakeError, capabilityLimit, capabilityRow, createMockHost, dbFakes, describeCollection, fail, fakeUuid,
  filesFakes, jobsFakes, jsonBytes, memoryFakes, outboxFakes, storageFakes, validateInput, validateOutput, voiceFakes,
} from "../src/index.js";
import type { CapabilityRow, DictationEntry, Fake, MemoryFakes, MockFileEntry, Recording } from "../src/index.js";
import type { VoiceOptions } from "../src/fakes.js";
import { formatErrors } from "../src/registry.js";
import { validateEnvelope } from "../src/envelope.js";

const req = (method: string, args: Record<string, unknown> = {}): BridgeRequest => ({ v: 1, requestId: "t1", method, methodVersion: 1, args });

/** Call a fake straight through its own argument checks (no host schema gate). */
function run(fakes: Record<string, Fake>, method: string, args: Record<string, unknown> = {}): unknown {
  const fn = fakes[method];
  if (fn === undefined) throw new Error(`no fake registered for ${method}`);
  return fn(args, req(method, args));
}

/** The registry code of the FakeError a direct fake call raised. */
function codeOfFake(fakes: Record<string, Fake>, method: string, args: Record<string, unknown> = {}): string {
  try {
    run(fakes, method, args);
  } catch (err) {
    return String((err as FakeError).code);
  }
  return "(no error)";
}

/** One host + memory fakes per test, always disposed. */
async function withHost(
  body: (host: ReturnType<typeof createMockHost>, state: MemoryFakes) => Promise<void>,
  options: Parameters<typeof memoryFakes>[1] = {},
): Promise<void> {
  const host = createMockHost({ now: 0 });
  const state = memoryFakes(host, options);
  try {
    await body(host, state);
  } finally {
    host.dispose();
  }
}

const MAX_VALUE_BYTES = capabilityLimit("storage.set", "maxValueBytes", 262144); // 256 KiB
const MAX_PAYLOAD_BYTES = capabilityLimit("outbox.enqueue", "maxPayloadBytes", 262144);
const MAX_DICTATION_CHARS = 32768; // registry voice.dictate limits.maxTextChars

describe("registry helpers (SDK-03)", () => {
  it("formats validation errors for the bridge message, capped and joined", () => {
    expect(formatErrors([])).toBe("");
    const errors = [0, 1, 2, 3, 4, 5, 6].map((n) => ({ path: `$.a[${String(n)}]`, message: `bad ${String(n)}` }));
    expect(formatErrors(errors)).toBe("$.a[0]: bad 0; $.a[1]: bad 1; $.a[2]: bad 2; $.a[3]: bad 3; $.a[4]: bad 4");
    expect(formatErrors(errors, 2)).toBe("$.a[0]: bad 0; $.a[1]: bad 1");
    expect(formatErrors(errors, 0)).toBe("");
    expect(formatErrors(errors, 99)).toContain("bad 6");
    // The host caps the details array at 8 and the message at 5, so both views are bounded.
    const row = capabilityRow("storage.set")!;
    const many = validateInput(row, { nope: 1 });
    expect(many.length).toBeGreaterThan(0);
    expect(formatErrors(many).split("; ").length).toBeLessThanOrEqual(5);
  });

  it("carries only the code it was given when the registry knows it, and its details verbatim", () => {
    for (const code of ["QUOTA", "CANCELLED", "NOT_A_CODE", "", "quota", "internal"]) {
      const known = code === "QUOTA" || code === "CANCELLED";
      expect(new FakeError(code, "m").code).toBe(known ? code : "INTERNAL");
    }
    expect(new FakeError("DENIED", "no", { grant: "storage.local" }).details).toEqual({ grant: "storage.local" });
    expect(new FakeError("DENIED", "no").details).toBeUndefined();
    expect(new FakeError("QUOTA", "m").name).toBe("FakeError");
    expect(() => fail("TIMEOUT", "gone")).toThrow(FakeError);
    try {
      fail("QUOTA", "full", { limit: 1 });
    } catch (err) {
      expect((err as FakeError).message).toBe("full");
      expect((err as FakeError).details).toEqual({ limit: 1 });
    }
  });

  it("treats a missing schema as 'nothing to validate' and null args as an empty object", () => {
    const bare = { id: "x.y", version: 1, namespace: "x", grant: "g", location: "device", interaction: "query", offline: "works", timeoutMs: 1, errors: [], idempotent: true, sensitive: false } as CapabilityRow;
    expect(validateInput(bare, { anything: 1 })).toEqual([]);
    expect(validateOutput(bare, "nonsense")).toEqual([]);
    const row = capabilityRow("storage.set")!;
    expect(validateInput(row, undefined).length).toBeGreaterThan(0); // `key`/`value` are required
    expect(validateInput(row, null).length).toBeGreaterThan(0);
    expect(validateInput(row, []) .length).toBeGreaterThan(0);
    expect(validateOutput(row, null).length).toBeGreaterThan(0);
    expect(capabilityLimit("config.get", "maxValues", 0)).toBe(128); // limits are read from the registry
    expect(capabilityLimit("storage.get", "noSuchLimit", -1)).toBe(-1);
    expect(capabilityRow("storage.get")?.limits).toBeUndefined();
  });
});

describe("envelope validation (§6.1)", () => {
  it("names every violation instead of a bare false, and stays silent for the documented shapes", () => {
    for (const msg of [{ type: "ui.commit", tree: { protocol: 1, revision: 1 } }, { type: "bridge.response", response: { v: 1 } }, { type: "bridge.request", request: { v: 1 } }, { type: "log", level: "debug", message: "" }, { type: "fatal", message: "" }]) {
      expect(validateEnvelope(msg), JSON.stringify(msg)).toEqual({ ok: true, errors: [] });
    }
    expect(validateEnvelope({ type: "ui.commit" }).errors).toEqual(["ui.commit.tree must be an object"]);
    expect(validateEnvelope({ type: "ui.commit", tree: [], extra: 1 }).errors).toEqual([
      "ui.commit carries unknown properties",
      "ui.commit.tree must be an object",
    ]);
    expect(validateEnvelope({ type: "bridge.request", request: null }).errors).toEqual(["bridge.request.request must be an object"]);
    expect(validateEnvelope({ type: "bridge.response", response: [] }).errors).toEqual(["bridge.response.response must be an object"]);
    expect(validateEnvelope({ type: "fatal", message: "m", stack: 7 }).errors).toEqual(["stack must be a string"]);
    expect(validateEnvelope({ type: "log" }).errors.sort()).toEqual(["level must be one of debug, info, warn, error", "message must be a string"]);
    expect(validateEnvelope([]).errors).toEqual(["message must be an object"]);
    expect(validateEnvelope(undefined).errors).toEqual(["message must be an object"]);
    expect(validateEnvelope({ type: "ui-event" }).errors).toEqual(["unknown message type ui-event"]);
    expect(validateEnvelope({}).errors).toEqual(["unknown message type undefined"]);
  });

  it("keeps the closed vocabulary: every log level, phase and entry kind", () => {
    for (const level of ["debug", "info", "warn", "error"]) expect(validateEnvelope({ type: "log", level, message: "x" }).ok).toBe(true);
    for (const phase of ["start", "resume", "suspend", "stop"]) expect(validateEnvelope({ type: "lifecycle", phase }).ok).toBe(true);
    for (const kind of ["script", "react"]) expect(validateEnvelope({ type: "ready", entryKind: kind }).ok).toBe(true);
    for (const junk of ["DEBUG", "fatal", "", "trace", "note"]) expect(validateEnvelope({ type: "log", level: junk, message: "x" }).ok, junk).toBe(false);
    for (const junk of ["START", "", "pause", "restart"]) expect(validateEnvelope({ type: "lifecycle", phase: junk }).ok, junk).toBe(false);
  });
});

describe("measuring helpers", () => {
  it("counts UTF-8 bytes of the JSON form, not characters", () => {
    for (const [value, bytes] of [["é", 4], ["😊", 6], [{ a: "日" }, 11], [null, 4], [true, 4], [0, 1], [[], 2], [{}, 2]] as const) {
      expect(jsonBytes(value), JSON.stringify(value)).toBe(bytes);
    }
    // Values JSON cannot represent measure 0 rather than throwing; NaN stringifies as null.
    for (const [value, bytes] of [[undefined, 0], [() => 1, 0], [Symbol("s"), 0], [Number.NaN, 4]] as const) {
      expect(jsonBytes(value), String(value)).toBe(bytes);
    }
  });

  it("builds schema-shaped ids from (kind, sequence) alone", () => {
    const seen = new Set<string>();
    for (const kind of ["1", "2"]) for (const n of [1, 2, 10, 255, 4096]) {
      const id = fakeUuid(kind, n);
      expect(id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/u);
      expect(id.slice(0, 18)).toBe("00000000-0000-4000");
      seen.add(id);
    }
    expect(seen.size).toBe(10);
    expect(fakeUuid("1", 1)).toBe(fakeUuid("1", 1));
    expect(fakeUuid("1", 16)).toBe("00000000-0000-4000-8000-100000000010");
  });
});

describe("db fakes: argument validation (INVALID_ARGUMENT vectors)", () => {
  const columns = { id: { type: "string", required: true }, body: { type: "string" }, score: { type: "integer" }, at: { type: "datetime" }, meta: { type: "json" } };

  function seeded(): ReturnType<typeof dbFakes> {
    const db = dbFakes();
    run(db.fakes, "db.createCollection", { name: "notes", fields: columns, primaryKey: "id" });
    return db;
  }

  it("accepts registry-shaped names and refuses everything else", () => {
    const db = dbFakes();
    for (const name of ["n", "notes2", "a_b", "z".repeat(64)]) expect(run(db.fakes, "db.createCollection", { name, fields: { id: { type: "string" } } }), name).toEqual({ name, created: true, version: 1 });
    for (const name of ["", "1abc", "_lead", "Notes2", "UPPER", "a-b", "a.b", "ünicode", "x".repeat(65), " notes", "notes ", "note/s"]) {
      expect(codeOfFake(db.fakes, "db.createCollection", { name, fields: { id: { type: "string" } } }), JSON.stringify(name)).toBe("INVALID_ARGUMENT");
    }
    for (const field of ["", "1f", "a b", "F", "x".repeat(65), "a-b"]) expect(codeOfFake(db.fakes, "db.createCollection", { name: "ok", fields: { [field]: { type: "string" } } }), field).toBe("INVALID_ARGUMENT");
    for (const type of ["text", "TEXT", "array", "int", "", null, 7, undefined]) expect(codeOfFake(db.fakes, "db.createCollection", { name: "ok2", fields: { id: { type } } }), String(type)).toBe("INVALID_ARGUMENT");
    // A primary key must be a declared field, and a legal identifier.
    expect(codeOfFake(db.fakes, "db.createCollection", { name: "ok3", fields: { id: { type: "string" } }, primaryKey: "key" })).toBe("INVALID_ARGUMENT");
    expect(run(db.fakes, "db.createCollection", { name: "ok3", fields: { key: { type: "string" } }, primaryKey: "key" })).toMatchObject({ created: true });
    expect(codeOfFake(db.fakes, "db.createCollection", { name: "ok4", fields: { id: { type: "string" } }, primaryKey: "1bad" })).toBe("INVALID_ARGUMENT");
  });

  it("enforces maxFields and maxCollections from the registry, not from a local constant", () => {
    const maxFields = capabilityLimit("db.createCollection", "maxFields", 64);
    const at = { id: { type: "string" }, ...Object.fromEntries(Array.from({ length: maxFields - 1 }, (_u, i) => [`f${String(i)}`, { type: "string" }])) };
    const over = { ...at, [`f${String(maxFields)}`]: { type: "string" } };
    const db = dbFakes();
    expect(run(db.fakes, "db.createCollection", { name: "atbudget", fields: at })).toMatchObject({ created: true });
    expect(codeOfFake(db.fakes, "db.createCollection", { name: "over", fields: over })).toBe("INVALID_ARGUMENT");

    const full = dbFakes();
    const maxCollections = capabilityLimit("db.createCollection", "maxCollections", 64);
    for (let i = 0; i < maxCollections; i += 1) run(full.fakes, "db.createCollection", { name: `c${String(i)}`, fields: { id: { type: "string" } } });
    expect(full.state.collections.size).toBe(maxCollections);
    expect(codeOfFake(full.fakes, "db.createCollection", { name: "oneTooMany", fields: { id: { type: "string" } } })).toBe("QUOTA");
    // The budget is checked before the duplicate check, so a full registry answers QUOTA either way.
    expect(codeOfFake(full.fakes, "db.createCollection", { name: "c0", fields: { id: { type: "string" } } })).toBe("QUOTA");
  });

  it("validates record shape, declared types and the id pattern on insert", () => {
    const db = seeded();
    const insert = (record: unknown): string => codeOfFake(db.fakes, "db.insert", { collection: "notes", record });
    expect(insert({ id: "a" })).toBe("(no error)"); // optional fields may be absent entirely
    expect(insert(null)).toBe("INVALID_ARGUMENT");
    expect(insert([])).toBe("INVALID_ARGUMENT");
    expect(insert("id")).toBe("INVALID_ARGUMENT");
    expect(insert(7)).toBe("INVALID_ARGUMENT");
    expect(insert({ id: "b", undeclared: 1 })).toBe("INVALID_ARGUMENT");
    expect(insert({ id: "c", body: 5 })).toBe("INVALID_ARGUMENT");
    expect(insert({ id: "d", score: 1.5 })).toBe("INVALID_ARGUMENT");
    expect(insert({ id: "e", score: "1" })).toBe("INVALID_ARGUMENT");
    expect(insert({ id: "f", at: "2026-01-01T00:00:00+02:00" })).toBe("(no error)"); // ADR-0037 rule 1: an explicit offset is the grammar
    expect(insert({ id: "f2", at: "2026-01-01T00:00:00" })).toBe("INVALID_ARGUMENT"); // a missing offset is not
    expect(insert({ id: "f3", at: "2026-02-30T00:00:00Z" })).toBe("INVALID_ARGUMENT"); // nor is a day that does not exist
    expect(insert({ id: "g", at: "2026-01-01T00:00:00.123456Z" })).toBe("(no error)"); // microsecond precision is
    expect(insert({ id: "h", at: null, body: null, meta: null })).toBe("(no error)"); // explicit nulls are legal
    expect(insert({ id: "i", meta: "not-json" })).toBe("(no error)"); // ADR-0037 rule 2: a json field takes any jsonValue, a string included
    expect(insert({ id: "j", meta: { nested: [1, { deep: true }] } })).toBe("(no error)");
    for (const bad of ["", "a b", "a/b", "a?b", "ünï", "x".repeat(129), "a%b"]) expect(codeOfFake(db.fakes, "db.insert", { collection: "notes", record: { id: bad } }), JSON.stringify(bad)).toBe("INVALID_ARGUMENT");
    expect(insert({ id: "ok.chars-1_2:3" })).toBe("(no error)");
    expect(codeOfFake(db.fakes, "db.insert", { collection: "ghost", record: { id: "x" } })).toBe("NOT_FOUND");
  });

  it("rejects malformed where and orderBy clauses before touching the rows", () => {
    const db = seeded();
    run(db.fakes, "db.insert", { collection: "notes", record: { id: "a", body: "text", score: 1 } });
    const query = (args: Record<string, unknown>): string => codeOfFake(db.fakes, "db.query", { collection: "notes", ...args });
    // An empty clause list is a refusal on every host (see db-where.test.ts), not "no filter".
    expect(query({ where: [] })).toBe("INVALID_ARGUMENT");
    for (const where of ["nope", {}, 7, null, [{ op: "=", value: 1 }], [{ field: "1bad", op: "=", value: 1 }], [{ field: "createdAt", op: "=", value: 1 }], [{ field: "id", op: "=", value: 1, extra: 1 }], [{ field: "id", op: "~", value: 1 }], [{ field: "id", op: "IN", value: [] }], [{ field: "id", op: "=" }], [{ field: "id" }], [[]]]) expect(query({ where }), JSON.stringify(where)).toBe("INVALID_ARGUMENT");
    // `in` needs an array value and `prefix` a string value; both hosts-refused shapes.
    expect(query({ where: [{ field: "id", op: "in", value: "a" }] })).toBe("INVALID_ARGUMENT");
    expect(query({ where: [{ field: "id", op: "in", value: [] }] })).toBe("(no error)");
    expect(query({ where: [{ field: "body", op: "prefix", value: 3 }] })).toBe("INVALID_ARGUMENT");
    // A value whose type contradicts the declaration is still not a schema error: like the hosts,
    // the fake answers with an empty page (db-where.test.ts pins the host behaviour).
    expect(query({ where: [{ field: "body", op: "=", value: 3 }] })).toBe("(no error)");
    for (const orderBy of ["nope", 7, [{ field: "1bad" }], [{ field: "id", dir: "DESC" }], [{ field: "id", dir: "sideways" }], [{}]]) expect(query({ orderBy }), JSON.stringify(orderBy)).toBe("INVALID_ARGUMENT");
    expect(query({ orderBy: [{ field: "id", dir: "asc" }] })).toBe("(no error)");
    expect(query({ where: {}, orderBy: [] })).toBe("INVALID_ARGUMENT"); // `{}` is not an array of clauses
  });

  it("orders nulls first (SQLite semantics) and falls back to the primary key for incomparable values", () => {
    const db = seeded();
    const rows: Record<string, unknown>[] = [
      { id: "a", body: "x", score: 2, at: "2026-01-01T00:00:00Z", meta: { k: 1 } },
      { id: "b", body: "x" },
      { id: "c", body: "x", score: 1 },
      { id: "d", body: "x", at: "2025-01-01T00:00:00Z", meta: { k: 2 } },
    ];
    for (const row of rows) run(db.fakes, "db.insert", { collection: "notes", record: row });
    const ids = (args: Record<string, unknown>): unknown =>
      (run(db.fakes, "db.query", { collection: "notes", ...args }) as { records: Record<string, unknown>[] }).records.map((r) => r["id"]);
    expect(ids({})).toEqual(["a", "b", "c", "d"]); // no orderBy ⇒ insertion order
    expect(ids({ orderBy: [{ field: "score" }] })).toEqual(["b", "d", "c", "a"]); // absent sorts first, ties by id
    expect(ids({ orderBy: [{ field: "score", dir: "desc" }] })).toEqual(["a", "c", "b", "d"]);
    expect(ids({ orderBy: [{ field: "at" }] })).toEqual(["b", "c", "d", "a"]);
    expect(ids({ orderBy: [{ field: "meta" }] })).toEqual(["b", "c", "a", "d"]); // absent first, then the canonical json TEXT ({"k":1} before {"k":2}), which is id order here
    expect(ids({ orderBy: [{ field: "body" }, { field: "score" }] })).toEqual(["b", "d", "c", "a"]); // an equal first clause falls through to the second
  });

  it("answers an empty page past the end without a cursor and keeps three-valued logic", () => {
    const db = seeded();
    run(db.fakes, "db.insert", { collection: "notes", record: { id: "a", body: "b", score: 1 } }); // score absent elsewhere
    expect(run(db.fakes, "db.query", { collection: "notes", cursor: "99" })).toEqual({ records: [], truncated: false });
    const nulls = (op: string): unknown =>
      (run(db.fakes, "db.query", { collection: "notes", where: [{ field: "score", op, value: null }] }) as { records: Record<string, unknown>[] }).records.map((r) => r["id"]);
    expect(nulls("=")).toEqual([]); // NULL = NULL is unknown, so nothing matches
    expect(nulls("!=")).toEqual(["a"]); // 1 is not equal to NULL, which is not the same as "known different"
    expect(nulls(">")).toEqual([]);
    expect(nulls("<")).toEqual([]);
    expect(nulls(">=")).toEqual([]);
    const missing = (op: string): number =>
      (run(db.fakes, "db.query", { collection: "notes", where: [{ field: "score", op, value: 1 }] }) as { records: unknown[] }).records.length;
    expect(missing("=")).toBe(1);
    expect(missing("!=")).toBe(0);
  });

  it("rolls every op back, including deep json values, and honours maxOps", () => {
    const db = seeded();
    run(db.fakes, "db.insert", { collection: "notes", record: { id: "keep", body: "first", meta: { list: [1, 2] } } });
    const boom = () => run(db.fakes, "db.transaction", { ops: [
      { op: "delete", collection: "notes", id: "keep" },
      { op: "insert", collection: "notes", record: { id: "doomed", body: "x" } },
      { op: "update", collection: "notes", id: "keep", patch: { meta: { list: [9] } } },
      { op: "insert", collection: "ghost", record: { id: "x" } },
    ] });
    expect(boom).toThrow(/not declared/);
    const after = run(db.fakes, "db.query", { collection: "notes" }) as { records: Record<string, unknown>[] };
    expect(after.records).toEqual([{ id: "keep", body: "first", meta: { list: [1, 2] } }]); // deep-restored, no `doomed`
    expect(codeOfFake(db.fakes, "db.transaction", { ops: [{ op: "nope", collection: "notes" }] })).toBe("INVALID_ARGUMENT");
    expect(codeOfFake(db.fakes, "db.transaction", { ops: "not-an-array" })).toBe("INVALID_ARGUMENT");
    const maxOps = capabilityLimit("db.transaction", "maxOps", 200);
    const many = Array.from({ length: maxOps + 1 }, () => ({ op: "delete", collection: "notes", id: "keep" }));
    expect(codeOfFake(db.fakes, "db.transaction", { ops: many })).toBe("INVALID_ARGUMENT");
    // An update may restate the primary key, only change it never.
    expect(codeOfFake(db.fakes, "db.transaction", { ops: [{ op: "update", collection: "notes", id: "keep", patch: { id: "other", body: "y" } }] })).toBe("CONFLICT");
    expect((db.state.collections.get("notes")?.rows.get("keep")?.["body"] as string) ?? "").toBe("first");
  });

  it("describes collections without exposing the live field array and reports honest counts", () => {
    const db = dbFakes();
    run(db.fakes, "db.createCollection", { name: "notes", fields: columns, primaryKey: "id" });
    const described = describeCollection(db.state.collections.get("notes")!);
    expect(described.fields.map((f) => [f.name, f.type, f.required])).toEqual([["id", "string", true], ["body", "string", undefined], ["score", "integer", undefined], ["at", "datetime", undefined], ["meta", "json", undefined]]);
    expect(described).toMatchObject({ name: "notes", primaryKey: "id", recordCount: 0 });
    described.fields[0]!.name = "tampered"; // the returned description is a copy, not the live schema
    expect(db.state.collections.get("notes")!.fields[0]!.name).toBe("id");
    expect((run(db.fakes, "db.collections") as { name: string }[]).map((c) => c.name)).toEqual(["notes"]);
  });
});

describe("storage fakes: budgets and listing", () => {
  it("refuses a single value over the registry per-value limit even with room left", () => {
    const s = storageFakes();
    expect(s.state.quotaBytes).toBe(1024 * 1024);
    const fits = "x".repeat(MAX_VALUE_BYTES - 2); // JSON adds two quote bytes
    expect(run(s.fakes, "storage.set", { key: "big", value: fits })).toEqual({ applied: true, sizeBytes: MAX_VALUE_BYTES });
    expect(codeOfFake(s.fakes, "storage.set", { key: "big", value: "x".repeat(MAX_VALUE_BYTES) })).toBe("QUOTA");
    // The per-value ceiling is stricter than the quota, so the error names the value limit.
    const small = storageFakes({ quotaBytes: 64 });
    expect(() => run(small.fakes, "storage.set", { key: "k", value: "x".repeat(70) })).toThrow(/exceed the app quota/);
    expect(small.state.usedBytes()).toBe(0); // rejected writes never land
    expect(small.state.values.size).toBe(0);
  });

  it("recomputes usage on replace and delete, counting utf-8 bytes", () => {
    const s = storageFakes({ quotaBytes: 64 });
    run(s.fakes, "storage.set", { key: "a", value: "é😊" });
    expect(s.state.usedBytes()).toBe(8); // "é😊" is 6 bytes inside 8 with quotes
    run(s.fakes, "storage.set", { key: "a", value: "abcde" });
    expect(s.state.usedBytes()).toBe(7);
    expect(s.state.values.get("a")).toBe("abcde");
    run(s.fakes, "storage.set", { key: "a", value: "ab" });
    expect(s.state.usedBytes()).toBe(4);
    expect(run(s.fakes, "storage.delete", { key: "a" })).toEqual({ deleted: true });
    expect(s.state.usedBytes()).toBe(0);
  });

  it("caps storage.transaction at maxOps and refuses junk steps", () => {
    const s = storageFakes();
    const maxOps = capabilityLimit("storage.transaction", "maxOps", 100);
    const at = Array.from({ length: maxOps }, (_u, i) => ({ op: "set", key: `k${String(i)}`, value: 1 }));
    expect(run(s.fakes, "storage.transaction", { ops: at })).toEqual({ applied: true, count: maxOps });
    expect(codeOfFake(s.fakes, "storage.transaction", { ops: [...at, { op: "set", key: "overflow", value: 1 }] })).toBe("INVALID_ARGUMENT");
    for (const ops of [[], "nope", null, {}, [{ op: "wipe", key: "a" }], [{ op: "set" }], [{ op: "set", key: "bad key", value: 1 }], [{ key: "a" }]]) expect(codeOfFake(s.fakes, "storage.transaction", { ops }), JSON.stringify(ops)).toBe("INVALID_ARGUMENT");
    expect(s.state.values.size).toBe(maxOps); // nothing of the rejected batches applied
  });

  it("lists keys with a limit, a cursor and prefix filtering only (empty prefix has its own case below)", () => {
    const s = storageFakes();
    for (const key of ["notes:a", "notes:b", "notes:c", "zoo"]) run(s.fakes, "storage.set", { key, value: 1 });
    expect(run(s.fakes, "storage.keys", { prefix: "notes" })).toEqual({ keys: ["notes:a", "notes:b", "notes:c"], truncated: false });
    expect(run(s.fakes, "storage.keys", { prefix: "nothing-matches" })).toEqual({ keys: [], truncated: false });
    expect(run(s.fakes, "storage.keys", { prefix: "notes", limit: 2 })).toEqual({ keys: ["notes:a", "notes:b"], truncated: true, cursor: "c2" });
    expect(run(s.fakes, "storage.keys", { prefix: "notes", limit: 2, cursor: "c2" })).toEqual({ keys: ["notes:c"], truncated: false });
    for (const cursor of ["2", "c", "c-1", "c1.5", "cc1", ""]) expect(codeOfFake(s.fakes, "storage.keys", { prefix: "notes", cursor }), cursor).toBe("INVALID_ARGUMENT");
    for (const limit of [0, -1, 1001, 1.5, null]) expect(codeOfFake(s.fakes, "storage.keys", { prefix: "notes", limit }), String(limit)).toBe("INVALID_ARGUMENT");
    for (const prefix of ["bad key", "bad/key", "ünï"]) expect(codeOfFake(s.fakes, "storage.keys", { prefix }), prefix).toBe("INVALID_ARGUMENT");
  });
});

describe("jobs fakes: the sliding hour and the list surface", () => {
  it("frees the per-hour budget again once submissions age out", () => {
    let now = 0;
    const j = jobsFakes(() => now, { maxPerHour: 2 });
    const submit = (n: number) => run(j.fakes, "jobs.submit", { type: "sync.notes", input: null, idempotencyKey: `k${String(n)}` });
    expect(submit(1)).toMatchObject({ state: "queued", duplicate: false });
    submit(2);
    const overBudget = { type: "sync.notes", input: null, idempotencyKey: "k3" };
    expect(codeOfFake(j.fakes, "jobs.submit", overBudget)).toBe("QUOTA");
    expect(submit(1)).toMatchObject({ duplicate: true }); // a replay is not new work, budget spent or not
    now = 3_599_999; // still inside the hour
    expect(codeOfFake(j.fakes, "jobs.submit", overBudget)).toBe("QUOTA");
    now = 3_600_001; // the first two jobs have aged out of the sliding window
    expect(submit(4)).toMatchObject({ duplicate: false });
    expect(j.state.jobs).toHaveLength(3);
    expect(submit(1)).toMatchObject({ id: j.state.jobs[0]!.id, duplicate: true }); // keys are remembered forever
  });

  it("compares type and payload before calling a replay a conflict", () => {
    const now = 0;
    const j = jobsFakes(() => now);
    run(j.fakes, "jobs.submit", { type: "sync.notes", input: { a: 1 }, idempotencyKey: "same" });
    expect(run(j.fakes, "jobs.submit", { type: "sync.notes", input: { a: 1 }, idempotencyKey: "same" })).toMatchObject({ duplicate: true });
    expect(codeOfFake(j.fakes, "jobs.submit", { type: "sync.notes", input: { a: 2 }, idempotencyKey: "same" })).toBe("CONFLICT");
    expect(codeOfFake(j.fakes, "jobs.submit", { type: "sync.other", input: { a: 1 }, idempotencyKey: "same" })).toBe("CONFLICT");
    expect(codeOfFake(j.fakes, "jobs.submit", { type: "sync.notes", idempotencyKey: "same" })).toBe("CONFLICT"); // omitted input ≠ { a: 1 }
    const k = jobsFakes(() => now);
    run(k.fakes, "jobs.submit", { type: "t", input: null, idempotencyKey: "n" });
    expect(run(k.fakes, "jobs.submit", { type: "t", idempotencyKey: "n" })).toMatchObject({ duplicate: true }); // null ≡ absent
  });

  it("projects only the documented job fields and accepts every declared state filter", async () => {
    await withHost(async (_host, state) => {
      const submitted = await call<{ id: string }>("jobs.submit", { type: "sync.notes", input: { a: 1 }, idempotencyKey: "coverage-1" });
      expect(await call("jobs.get", { id: submitted.id })).toEqual({
        id: submitted.id,
        type: "sync.notes",
        state: "queued",
        attempts: 0,
        createdAt: "1970-01-01T00:00:00.000Z",
        updatedAt: "1970-01-01T00:00:00.000Z",
      });
      const states = ["queued", "queued_local", "running", "succeeded", "failed", "cancelled", "blocked"] as const;
      for (const stateName of states) {
        await expect(call("jobs.list", { state: stateName })).resolves.toBeInstanceOf(Object);
      }
      await expect(call("jobs.list", { state: "queued,running" })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      for (const limit of [0, 201, 1.5, "2", null]) {
        await expect(call("jobs.list", { limit }), String(limit)).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      }
      // Cancellation works from any non-terminal state and is idempotent.
      for (const from of ["queued_local", "running", "blocked", "cancelled"] as const) {
        state.jobs[0]!.state = from;
        expect(await call("jobs.cancel", { id: submitted.id })).toMatchObject({ id: submitted.id });
        expect(state.jobs[0]!.error).toBeUndefined();
      }
      for (const terminal of ["succeeded", "failed"] as const) {
        state.jobs[0]!.state = terminal;
        await expect(call("jobs.cancel", { id: submitted.id }), terminal).rejects.toMatchObject({ code: "CONFLICT" });
      }
      await expect(call("jobs.cancel", { id: "00000000-0000-4000-8000-1000000000ff" })).rejects.toMatchObject({ code: "NOT_FOUND" });
    });
  });
});

describe("outbox fakes: payload budget and pending accounting", () => {
  it("refuses an oversized payload before the idempotency check or the queue", () => {
    const now = 0;
    const o = outboxFakes(() => now, { maxItems: 1 });
    const big = { blob: "x".repeat(MAX_PAYLOAD_BYTES) };
    expect(codeOfFake(o.fakes, "outbox.enqueue", { operation: "sync.notes", payload: big, idempotencyKey: "coverage-big" })).toBe("QUOTA");
    expect(o.state.items).toEqual([]); // the refused payload never entered the queue
    // The ceiling is checked before the idempotency lookup, so the same key is refused again.
    expect(codeOfFake(o.fakes, "outbox.enqueue", { operation: "sync.notes", payload: big, idempotencyKey: "coverage-big" })).toBe("QUOTA");
    expect(run(o.fakes, "outbox.enqueue", { operation: "sync.notes", payload: { small: true }, idempotencyKey: "coverage-big" })).toMatchObject({ status: "queued_local" });
  });

  it("counts pending items and projects target/error only when present", async () => {
    await withHost(async (_host, state) => {
      const a = await call<{ id: string }>("outbox.enqueue", { operation: "sync.notes", payload: { n: 1 }, idempotencyKey: "coverage-a" });
      const b = await call<{ id: string }>("outbox.enqueue", { operation: "sync.notes", payload: null, idempotencyKey: "coverage-b" });
      expect(await call("outbox.status", { id: a.id })).toEqual({
        items: [{ id: a.id, operation: "sync.notes", status: "queued_local", attempts: 0, capturedAt: "1970-01-01T00:00:00.000Z" }],
        pending: 2,
      });
      expect(await call("outbox.status", { id: b.id })).toMatchObject({ pending: 2 });
      // target appears only when it was given, error only after a failure was recorded.
      state.outbox[0]!.target = "https://example.invalid/sync";
      state.outbox[1]!.status = "failed";
      state.outbox[1]!.error = "connection reset";
      const all = await call<{ items: Record<string, unknown>[]; pending: number }>("outbox.status", {});
      expect(all.items[0]).toMatchObject({ target: "https://example.invalid/sync" });
      expect(all.items[0]).not.toHaveProperty("error");
      expect(all.items[1]).toMatchObject({ error: "connection reset" });
      expect(all.items[1]).not.toHaveProperty("target");
      expect(all.pending).toBe(1); // failed is not pending, matching the hosts
      state.outbox[0]!.status = "delivered";
      state.outbox[1]!.status = "cancelled";
      expect(await call("outbox.status", {})).toMatchObject({ pending: 0 });
      // retry clears the recorded error and bumps attempts; it is refused only once settled.
      state.outbox[1]!.status = "blocked";
      expect(await call("outbox.retry", { id: b.id })).toEqual({ id: b.id, status: "sending" });
      expect(state.outbox[1]!.attempts).toBe(1);
      expect(state.outbox[1]!.error).toBeUndefined(); // retry drops the recorded failure
      state.outbox[1]!.status = "queued";
      expect(await call("outbox.retry", { id: b.id })).toMatchObject({ status: "sending" });
      expect(state.outbox[1]!.attempts).toBe(2);
      await expect(call("outbox.status", { id: "00000000-0000-4000-8000-2000000000ee" })).rejects.toMatchObject({ code: "NOT_FOUND" });
    });
  });

  it("keeps enqueue idempotency sensitive to the operation as well as the payload", () => {
    let now = 0;
    const o = outboxFakes(() => now);
    const first = run(o.fakes, "outbox.enqueue", { operation: "sync.notes", payload: { n: 1 }, idempotencyKey: "k1" }) as { id: string };
    expect(run(o.fakes, "outbox.enqueue", { operation: "sync.notes", payload: { n: 1 }, idempotencyKey: "k1" })).toEqual({ id: first.id, status: "queued_local" });
    expect(codeOfFake(o.fakes, "outbox.enqueue", { operation: "sync.other", payload: { n: 1 }, idempotencyKey: "k1" })).toBe("CONFLICT");
    expect(codeOfFake(o.fakes, "outbox.enqueue", { operation: "sync.notes", payload: { n: 2 }, idempotencyKey: "k1" })).toBe("CONFLICT");
    const tiny = outboxFakes(() => now, { maxItems: 1 }); // a replay is not a new item, so capacity is checked after
    const only = run(tiny.fakes, "outbox.enqueue", { operation: "o", payload: null, idempotencyKey: "cap" }) as { id: string };
    expect(run(tiny.fakes, "outbox.enqueue", { operation: "o", payload: null, idempotencyKey: "cap" })).toMatchObject({ id: only.id });
    expect(codeOfFake(tiny.fakes, "outbox.enqueue", { operation: "o", payload: null, idempotencyKey: "next" })).toBe("QUOTA");
    now = 1_000; // the clock moving on must not rewrite the original stamp
    expect((run(tiny.fakes, "outbox.status", {}) as { items: { capturedAt: string }[] }).items[0]!.capturedAt).toBe("1970-01-01T00:00:00.000Z");
  });
});

describe("voice fakes: scripted boundaries", () => {
  it("walks the script in order, shrinks the visible queue and defaults every optional field", () => {
    const voice = memoryVoice(["plain", { text: "with-source", source: "remote" }, { cancelled: true, source: "native" }]);
    expect(voice.state.dictationScript).toHaveLength(3);
    expect(run(voice.fakes, "voice.dictate", {})).toEqual({ cancelled: false, text: "plain", source: "typed" });
    expect(voice.state.dictationScript).toHaveLength(2); // the script is the live state
    expect(run(voice.fakes, "voice.dictate", { maxSeconds: 120 })).toEqual({ cancelled: false, text: "with-source", source: "remote" });
    expect(run(voice.fakes, "voice.dictate", {})).toEqual({ cancelled: true, source: "native" });
    for (const args of [{}, { maxSeconds: 1 }, { maxSeconds: 120 }]) expect(run(voice.fakes, "voice.dictate", args)).toEqual({ cancelled: true, source: "typed" });
    for (const maxSeconds of [0, -1, 121, "10", null, true]) expect(codeOfFake(voice.fakes, "voice.dictate", { maxSeconds }), String(maxSeconds)).toBe("INVALID_ARGUMENT");
    expect(MAX_DICTATION_CHARS).toBe(capabilityLimit("voice.dictate", "maxTextChars", MAX_DICTATION_CHARS));
    expect(MAX_DICTATION_CHARS).toBe(capabilityLimit("voice.dictate", "maxTextChars", MAX_DICTATION_CHARS));
    const huge = "x".repeat(MAX_DICTATION_CHARS);
    const ok = memoryVoice([huge]);
    expect((run(ok.fakes, "voice.dictate", {}) as { text: string }).text).toHaveLength(MAX_DICTATION_CHARS);
    const over = memoryVoice(["x".repeat(MAX_DICTATION_CHARS + 1)]);
    expect(codeOfFake(over.fakes, "voice.dictate", {})).toBe("INVALID_ARGUMENT");
    const overObject = memoryVoice([{ text: "x".repeat(MAX_DICTATION_CHARS + 1), source: "typed" }]);
    expect(codeOfFake(overObject.fakes, "voice.dictate", {})).toBe("INVALID_ARGUMENT");
    const errors = memoryVoice([{ error: { code: "OFFLINE", message: "no engine" } }, { error: { code: "NOT_A_CODE", message: "x" } }]);
    expect(codeOfFake(errors.fakes, "voice.dictate", {})).toBe("OFFLINE");
    expect(codeOfFake(errors.fakes, "voice.dictate", {})).toBe("INTERNAL"); // a bogus code is normalized at construction
  });

  it("numbers recordings mockrec0001… and keeps durationMs/bytes/text defaults", () => {
    const voice = memoryVoice([], [{}, { text: "hi", durationMs: 250 }, { cancelled: true }, {}]);
    const first = run(voice.fakes, "voice.record", {}) as { handle: string; durationMs: number; bytes: number };
    expect(first).toEqual({ cancelled: false, handle: "mockrec0001", durationMs: 1000, bytes: 1024 });
    expect(run(voice.fakes, "voice.record", {})).toMatchObject({ handle: "mockrec0002", durationMs: 250, bytes: 1024 });
    expect(run(voice.fakes, "voice.record", {})).toEqual({ cancelled: true });
    expect(voice.state.recordings).toHaveLength(2);
    expect(run(voice.fakes, "voice.transcribe", { handle: "mockrec0001" })).toEqual({ text: "", durationMs: 1000 });
    expect(run(voice.fakes, "voice.transcribe", { handle: "mockrec0002" })).toEqual({ text: "hi", durationMs: 250 });
    expect(codeOfFake(voice.fakes, "voice.transcribe", { handle: "mockrec0003" })).toBe("NOT_FOUND");
    expect(codeOfFake(voice.fakes, "voice.transcribe", {})).toBe("NOT_FOUND");
    // The 4th scripted entry replays after the 3rd was consumed as a cancellation.
    expect(run(voice.fakes, "voice.record", {})).toMatchObject({ cancelled: false, handle: "mockrec0003" });
  });
});

describe("files fakes: state surface and registry ceilings", () => {
  it("exposes names(), usedBytes() and reset() over the same sandbox the fakes write to", () => {
    let now = 1_700_000_000_000;
    const f = filesFakes({ now: () => now });
    expect(f.state.grants).toEqual([capabilityRow("files.read")?.grant]);
    expect(f.state.maxFileBytes).toBe(1024 * 1024);
    expect(f.state.maxAppBytes).toBe(20 * 1024 * 1024);
    expect(f.state.names()).toEqual([]);
    run(f.fakes, "files.write", { path: "a/b.txt", data: "hello" });
    run(f.fakes, "files.write", { path: "a/c/d.txt", data: "eHh4eA==", encoding: "base64" }); // "xxxx"
    now += 5;
    run(f.fakes, "files.write", { path: "top.txt", data: "abc" });
    expect(f.state.names()).toEqual(["a/b.txt", "a/c/d.txt", "top.txt"]);
    expect(f.state.usedBytes()).toBe(5 + 4 + 3); // raw byte lengths, not character counts
    const entry = f.state.files.get("a/b.txt") as MockFileEntry;
    expect(entry.bytes).toBeInstanceOf(Uint8Array);
    expect(entry.mtimeMs).toBe(1_700_000_000_000);
    expect((f.state.files.get("top.txt") as MockFileEntry).mtimeMs).toBe(1_700_000_000_005);
    expect(f.fakes["files.remove"] && run(f.fakes, "files.remove", { path: "top.txt" })).toEqual({ path: "top.txt", deleted: true });
    expect(f.state.usedBytes()).toBe(9);
    f.state.reset();
    expect(f.state.usedBytes()).toBe(0);
    expect(f.state.names()).toEqual([]);
    expect(f.state.files.size).toBe(0);
  });

  it("applies the constructor overrides, refuses oversized data strings and honours missing grants first", () => {
    const small = filesFakes({ maxFileBytes: 64, maxAppBytes: 96, grants: [] });
    expect(codeOfFake(small.fakes, "files.write", { path: "x.txt", data: "hello" })).toBe("DENIED"); // before path/size checks
    expect(codeOfFake(small.fakes, "files.read", { path: "../escape" })).toBe("DENIED");
    expect(codeOfFake(small.fakes, "files.list", { dir: "notes" })).toBe("DENIED");
    expect(codeOfFake(small.fakes, "files.remove", { path: "x.txt" })).toBe("DENIED");
    const granted = filesFakes({ maxFileBytes: 64, maxAppBytes: 96, grants: ["storage.files"] });
    expect(codeOfFake(granted.fakes, "files.write", { path: "x.txt", data: "x".repeat(65) })).toBe("QUOTA");
    expect(run(granted.fakes, "files.write", { path: "x.txt", data: "x".repeat(64) })).toMatchObject({ sizeBytes: 64, created: true });
    expect(codeOfFake(granted.fakes, "files.write", { path: "y.txt", data: "x".repeat(40) })).toBe("QUOTA"); // per-app budget
    expect(codeOfFake(granted.fakes, "files.write", { path: "x.txt", data: "x".repeat(1_400_001) })).toBe("INVALID_ARGUMENT");
    expect(codeOfFake(granted.fakes, "files.write", { path: "x.txt", data: 12345 })).toBe("INVALID_ARGUMENT");
    expect(codeOfFake(granted.fakes, "files.write", { path: "x.txt", data: "aGVsbG8", encoding: "base64" })).toBe("INVALID_ARGUMENT");
    expect(codeOfFake(granted.fakes, "files.write", { path: "x.txt", data: "aGVsbG8f", encoding: "base64" })).toBe("(no error)");
  });

  it("reports the overridden limits through memoryFakes so tests can assert the budget they asked for", async () => {
    await withHost(
      async (_host, state) => {
        expect(state.filesLimits).toEqual({ maxFileBytes: 128, maxAppBytes: 256 }); // overrides reach the surface
        await expect(call("files.write", { path: "a.txt", data: "x".repeat(129) })).rejects.toMatchObject({ code: "QUOTA" });
        expect(state.filesUsedBytes()).toBe(0);
        await expect(call("files.write", { path: "a.txt", data: "hello" })).resolves.toMatchObject({ created: true });
        expect(state.filesUsedBytes()).toBe(5);
      },
      { filesMaxFileBytes: 128, filesMaxAppBytes: 256 },
    );
  });
});

describe("memoryFakes wiring", () => {
  it("accepts a bare dictation array as well as an options object", async () => {
    await withHost(async (_host, state) => {
      expect(await call("voice.dictate", {})).toMatchObject({ text: "scripted" });
      expect(state.dictation).toEqual([]); // the array is the live script, now drained
    }, ["scripted"]);
    await withHost(async (_host, state) => {
      expect(state.filesLimits.maxFileBytes).toBe(1024 * 1024);
      expect(state.storageQuotaBytes).toBe(1024 * 1024);
    }, {});
  });

  it("answers DENIED for every files method without the grant, distinctly from UNAVAILABLE (AC-27)", async () => {
    await withHost(async (host) => {
      const perMethod: Record<string, Record<string, unknown>> = {
        "files.read": { path: "a.txt" }, "files.write": { path: "a.txt", data: "x" },
        "files.list": { dir: "a" }, "files.remove": { path: "a.txt" },
      };
      for (const [method, args] of Object.entries(perMethod)) {
        await expect(call(method, args)).rejects.toMatchObject({ code: "DENIED", details: { reason: "missing-grant" } });
      }
      host.unfake("files.write"); // no fake at all is UNAVAILABLE, never DENIED (AC-27)
      await expect(call("files.write", { path: "a.txt", data: "x" })).rejects.toMatchObject({ code: "UNAVAILABLE" });
    }, { filesGrants: [] });
  });
});

describe("known bugs found while adding coverage", () => {
  it("BUG: packages/testing/src/fakes.ts:86 storage.keys with an omitted/empty prefix always fails INVALID_ARGUMENT", () => {
    // The registry types `prefix` as an optional string matching ^[A-Za-z0-9_.:-]{0,256}$ (empty is
    // legal), and the preview provider (packages/preview/src/providers/storage.ts:219) and both native
    // hosts treat an absent prefix as "". The fake re-uses KEY_PATTERN, which requires 1..256 characters,
    // so `storage.keys()` — exactly what `storage.keys()` from @smush/sdk sends — can never succeed on
    // the mock host. Expected: { keys: [...all keys sorted...], truncated: false }.
    const s = storageFakes();
    for (const key of ["b", "a"]) run(s.fakes, "storage.set", { key, value: 1 });
    expect(run(s.fakes, "storage.keys", {})).toEqual({ keys: ["a", "b"], truncated: false });
    expect(run(s.fakes, "storage.keys", { prefix: "" })).toEqual({ keys: ["a", "b"], truncated: false });
  });

  it("BUG: packages/testing/src/fakes.ts:87 storage.keys/jobs.list coerce a non-number limit instead of rejecting it", () => {
    // `Number(limit)` before the integer check accepts `true` (→ 1), `"5"` and `[3]`, while the preview
    // provider (storage.ts:224) and db.query (db.ts:375) reject any non-number. A mock therefore passes
    // argument shapes the real hosts reject, which hides bugs from app tests (AC-30).
    const s = storageFakes();
    run(s.fakes, "storage.set", { key: "k", value: 1 });
    expect(() => run(s.fakes, "storage.keys", { prefix: "k", limit: true })).toThrow(FakeError);
    // RR34-006: `files.list` had the same coercion (`Number(limit)` in front of its integer test),
    // so the whole class now shares `checkLimit` from fakes.ts. The registry types `limit` as an
    // integer 1..2000 and packages/preview/src/providers/files.ts:356 refuses any non-number, so the
    // mock must refuse it too rather than accept what a real host rejects (AC-30).
    const f = filesFakes({ grants: ["storage.files"] });
    for (const limit of [true, false, "5", "", [3], {}, 0, -1, 1.5, 2001, null]) {
      expect(codeOfFake(f.fakes, "files.list", { limit }), JSON.stringify(limit)).toBe("INVALID_ARGUMENT");
    }
    // A number in range still works, and an omitted limit still means the registry maximum.
    run(f.fakes, "files.write", { path: "a.txt", data: "x" });
    expect(run(f.fakes, "files.list", { limit: 1 })).toHaveLength(1);
    expect(run(f.fakes, "files.list", { limit: 2000 })).toHaveLength(1);
    expect(run(f.fakes, "files.list", {})).toHaveLength(1);
    // The refusal names the method and the same bound the registry declares.
    expect(() => run(f.fakes, "files.list", { limit: "5" })).toThrow(/files\.list: limit must be an integer 1\.\.2000/);
    // An out-of-range but integral limit is refused before the directory lookup.
    expect(codeOfFake(f.fakes, "files.list", { dir: "missing", limit: 0 })).toBe("INVALID_ARGUMENT");
  });
});

// ------------------------------------------------------------------ helpers

/** A voice fake group built outside any host, so its argument checks can be driven directly. */
function memoryVoice(dictation: DictationEntry[], recordings: NonNullable<VoiceOptions["recordings"]> = []): {
  fakes: Record<string, Fake>;
  state: { recordings: Recording[]; dictationScript: DictationEntry[] };
} {
  return voiceFakes({ dictation, recordings });
}
