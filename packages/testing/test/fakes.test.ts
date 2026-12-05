import { describe, expect, it } from "vitest";
import { call } from "@smush/runtime";
import { createMockHost, fail, memoryFakes } from "../src/index.js";
import type { MemoryFakes, MemoryFakesOptions } from "../src/index.js";

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u;

/** One mock host + memory fakes per test, always disposed. */
async function withState(
  body: (host: ReturnType<typeof createMockHost>, state: MemoryFakes) => Promise<void>,
  options: MemoryFakesOptions = {},
): Promise<void> {
  const host = createMockHost({ now: 0 });
  const state = memoryFakes(host, options);
  try {
    await body(host, state);
  } finally {
    host.dispose();
  }
}

async function seedEntries(host: ReturnType<typeof createMockHost>): Promise<void> {
  void host;
  await call("db.createCollection", {
    name: "entries",
    fields: {
      id: { type: "string", required: true },
      body: { type: "string", required: true },
      score: { type: "integer" },
      tags: { type: "json" },
      at: { type: "datetime", indexed: true },
    },
    primaryKey: "id",
  });
}

describe("storage fakes", () => {
  it("round-trips values and reports absence rather than an error", async () => {
    await withState(async (_host, state) => {
      expect(await call("storage.get", { key: "missing" })).toEqual({ found: false, value: null });
      await call("storage.set", { key: "a", value: { n: 1 } });
      expect(await call("storage.get", { key: "a" })).toEqual({ found: true, value: { n: 1 } });
      await call("storage.set", { key: "a", value: 2 });
      expect(state.storage.get("a")).toBe(2);
      expect(await call("storage.delete", { key: "a" })).toEqual({ deleted: true });
      expect(await call("storage.delete", { key: "a" })).toEqual({ deleted: false });
    });
  });

  it("lists keys by prefix in ascending order with a cursor and a truncation flag", async () => {
    await withState(async (_host, _state) => {
      for (const key of ["notes:c", "notes:a", "notes:b", "other:a"]) await call("storage.set", { key, value: 1 });
      expect(await call("storage.keys", { prefix: "notes" })).toEqual({ keys: ["notes:a", "notes:b", "notes:c"], truncated: false });
      const first = await call<{ keys: string[]; truncated: boolean; cursor?: string }>("storage.keys", { prefix: "notes", limit: 2 });
      expect(first).toEqual({ keys: ["notes:a", "notes:b"], truncated: true, cursor: "c2" });
      const second = await call<{ keys: string[]; truncated: boolean }>("storage.keys", { prefix: "notes", limit: 2, cursor: first.cursor });
      expect(second).toEqual({ keys: ["notes:c"], truncated: false });
      await expect(call("storage.keys", { limit: 0 })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
    });
  });

  it("answers QUOTA when a write would pass the app byte quota, changing nothing", async () => {
    await withState(
      async (_host, state) => {
        await call("storage.set", { key: "small", value: "abc" });
        expect(state.storageQuotaBytes).toBe(64);
        const before = state.usedBytes();
        await expect(call("storage.set", { key: "big", value: "x".repeat(80) })).rejects.toMatchObject({ code: "QUOTA" });
        expect(state.usedBytes()).toBe(before);
        expect([...state.storage.keys()]).toEqual(["small"]);
        await call("storage.delete", { key: "small" });
        await expect(call("storage.set", { key: "big", value: "x".repeat(80) })).rejects.toMatchObject({ code: "QUOTA" });
        await expect(call("storage.set", { key: "fits", value: "y".repeat(20) })).resolves.toMatchObject({ applied: true });
      },
      { storageQuotaBytes: 64 },
    );
  });

  it("applies storage.transaction all-or-nothing", async () => {
    await withState(
      async (_host, state) => {
        await call("storage.set", { key: "gone", value: 1 });
        expect(
          await call("storage.transaction", {
            ops: [
              { op: "set", key: "a", value: 1 },
              { op: "delete", key: "gone" },
            ],
          }),
        ).toEqual({ applied: true, count: 2 });
        expect([...state.storage.keys()].sort()).toEqual(["a"]);
        await expect(
          call("storage.transaction", {
            ops: [
              { op: "set", key: "b", value: 2 },
              { op: "set", key: "huge", value: "y".repeat(400) },
            ],
          }),
        ).rejects.toMatchObject({ code: "QUOTA" });
        expect([...state.storage.keys()].sort()).toEqual(["a"]);
        await expect(call("storage.transaction", { ops: [{ op: "wipe", key: "a" }] })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      },
      { storageQuotaBytes: 64 },
    );
  });
});

describe("db fakes", () => {
  it("declares collections, describes them and refuses duplicates", async () => {
    await withState(async (_host, state) => {
      expect(await call("db.createCollection", { name: "notes", fields: { id: { type: "string" } } })).toEqual({
        name: "notes",
        created: true,
        version: 1,
      });
      await expect(call("db.createCollection", { name: "notes", fields: { id: { type: "string" } } })).rejects.toMatchObject({ code: "CONFLICT" });
      expect(await call("db.collections", {})).toMatchObject([{ name: "notes", primaryKey: "id", recordCount: 0 }]);
      expect(state.db.get("notes")?.fields).toHaveLength(1);
      await expect(call("db.createCollection", { name: "notes", fields: { body: { type: "string" } } })).rejects.toMatchObject({
        code: "INVALID_ARGUMENT", // the default primary key "id" must be declared
      });
    });
  });

  it("inserts, validating records against the declared schema", async () => {
    await withState(async (host) => {
      await seedEntries(host);
      expect(await call("db.insert", { collection: "entries", record: { id: "1", body: "hello" } })).toEqual({ id: "1", created: true });
      await expect(call("db.insert", { collection: "entries", record: { id: "1", body: "again" } })).rejects.toMatchObject({ code: "CONFLICT" });
      await expect(call("db.insert", { collection: "missing", record: { id: "1", body: "x" } })).rejects.toMatchObject({ code: "NOT_FOUND" });
      await expect(call("db.insert", { collection: "entries", record: { id: "2", body: 5 } })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      await expect(call("db.insert", { collection: "entries", record: { id: "3" } })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      await expect(call("db.insert", { collection: "entries", record: { id: "4", body: "x", nope: 1 } })).rejects.toMatchObject({
        code: "INVALID_ARGUMENT",
      });
      await expect(call("db.insert", { collection: "entries", record: { id: "5", body: "x", at: "not-a-time" } })).rejects.toMatchObject({
        code: "INVALID_ARGUMENT",
      });
    });
  });

  it("filters with every registry where op", async () => {
    await withState(async (host) => {
      await seedEntries(host);
      const rows: Record<string, unknown>[] = [
        { id: "a", body: "alpha", score: 1, tags: ["x"], at: "2026-01-01T00:00:00Z" },
        { id: "b", body: "beta", score: 5, tags: ["y"] },
        { id: "c", body: "alphabet", score: 9 },
      ];
      for (const row of rows) await call("db.insert", { collection: "entries", record: row });
      const where = async (clause: Record<string, unknown>): Promise<string[]> => {
        const result = await call<{ records: Record<string, unknown>[] }>("db.query", { collection: "entries", where: [clause] });
        return result.records.map((row) => String(row["id"]));
      };
      expect(await where({ field: "body", op: "=", value: "beta" })).toEqual(["b"]);
      expect(await where({ field: "at", op: "=", value: null })).toEqual(["b", "c"]); // absent == null
      expect(await where({ field: "at", op: "!=", value: "2026-01-01T00:00:00Z" })).toEqual(["b", "c"]);
      expect(await where({ field: "score", op: "<", value: 5 })).toEqual(["a"]);
      expect(await where({ field: "score", op: "<=", value: 5 })).toEqual(["a", "b"]);
      expect(await where({ field: "score", op: ">", value: 5 })).toEqual(["c"]);
      expect(await where({ field: "score", op: ">=", value: 9 })).toEqual(["c"]);
      expect(await where({ field: "body", op: "in", value: ["alpha", "alphabet"] })).toEqual(["a", "c"]);
      expect(await where({ field: "tags", op: "=", value: ["x"] })).toEqual(["a"]);
      expect(await where({ field: "body", op: "prefix", value: "alph" })).toEqual(["a", "c"]);
      // NULL never satisfies an ordering comparison (three-valued logic).
      expect(await where({ field: "at", op: ">", value: "2000-01-01T00:00:00Z" })).toEqual(["a"]);
      const both = await call<{ records: Record<string, unknown>[] }>("db.query", {
        collection: "entries",
        where: [
          { field: "body", op: "prefix", value: "a" },
          { field: "score", op: ">=", value: 9 },
        ],
      });
      expect(both.records.map((row) => row["id"])).toEqual(["c"]);
      await expect(call("db.query", { collection: "entries", where: [{ field: "body", op: "nope", value: "a" }] })).rejects.toMatchObject({
        code: "INVALID_ARGUMENT",
      });
      await expect(call("db.query", { collection: "missing", where: [{ field: "body", op: "=", value: "a" }] })).rejects.toMatchObject({
        code: "NOT_FOUND",
      });
    });
  });

  it("orders, limits and paginates with a cursor", async () => {
    await withState(async (host) => {
      await seedEntries(host);
      for (const [id, score] of [["a", 3], ["b", 1], ["c", 2], ["d", 5]] as const) {
        await call("db.insert", { collection: "entries", record: { id, body: `row ${id}`, score } });
      }
      const asc = await call<{ records: Record<string, unknown>[] }>("db.query", { collection: "entries", orderBy: [{ field: "score" }] });
      expect(asc.records.map((row) => row["id"])).toEqual(["b", "c", "a", "d"]);
      const desc = await call<{ records: Record<string, unknown>[] }>("db.query", {
        collection: "entries",
        orderBy: [{ field: "score", dir: "desc" }],
      });
      expect(desc.records.map((row) => row["id"])).toEqual(["d", "a", "c", "b"]);
      const page1 = await call<{ records: Record<string, unknown>[]; truncated: boolean; nextCursor?: string }>("db.query", {
        collection: "entries",
        orderBy: [{ field: "score" }],
        limit: 2,
      });
      expect(page1.records.map((row) => row["id"])).toEqual(["b", "c"]);
      expect(page1.truncated).toBe(true);
      expect(page1.nextCursor).toBe("2"); // canonical decimal offset (RR10-004)
      const page2 = await call<{ records: Record<string, unknown>[]; truncated: boolean; nextCursor?: string }>("db.query", {
        collection: "entries",
        orderBy: [{ field: "score" }],
        limit: 2,
        cursor: "2",
      });
      expect(page2.records.map((row) => row["id"])).toEqual(["a", "d"]);
      expect(page2.truncated).toBe(false);
      expect(page2.nextCursor).toBeUndefined();
      await expect(call("db.query", { collection: "entries", cursor: "not-a-cursor" })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      await expect(call("db.query", { collection: "entries", cursor: "c2" })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      await expect(call("db.query", { collection: "entries", limit: 900 })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
    });
  });

  it("patches and deletes by primary key with honest flags", async () => {
    await withState(async (host) => {
      await seedEntries(host);
      await call("db.insert", { collection: "entries", record: { id: "1", body: "first", score: 1 } });
      expect(await call("db.update", { collection: "entries", id: "1", patch: { body: "second" } })).toEqual({ id: "1", updated: true });
      expect(await call("db.query", { collection: "entries" })).toMatchObject({ records: [{ id: "1", body: "second", score: 1 }] });
      await expect(call("db.update", { collection: "entries", id: "nope", patch: { body: "x" } })).rejects.toMatchObject({ code: "NOT_FOUND" });
      // ADR-0037 rule 5: moving the primary key to another string is the CONFLICT the registry
      // declares for db.update (it used to answer INVALID_ARGUMENT here, one of the divergences the
      // ADR closed); a non-string key stays INVALID_ARGUMENT, and repeating the same value is a no-op.
      await expect(call("db.update", { collection: "entries", id: "1", patch: { id: "2" } })).rejects.toMatchObject({ code: "CONFLICT" });
      await expect(call("db.update", { collection: "entries", id: "1", patch: { id: 7 } })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      expect(await call("db.update", { collection: "entries", id: "1", patch: { id: "1", score: 2 } })).toEqual({ id: "1", updated: true });
      await expect(call("db.update", { collection: "entries", id: "1", patch: { body: 7 } })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      expect(await call("db.delete", { collection: "entries", id: "1" })).toEqual({ id: "1", deleted: true });
      expect(await call("db.delete", { collection: "entries", id: "1" })).toEqual({ id: "1", deleted: false });
      await expect(call("db.delete", { collection: "missing", id: "1" })).rejects.toMatchObject({ code: "NOT_FOUND" });
    });
  });

  it("rolls the whole db.transaction back when one op fails", async () => {
    await withState(async (host) => {
      await seedEntries(host);
      await call("db.insert", { collection: "entries", record: { id: "1", body: "kept" } });
      expect(
        await call("db.transaction", {
          ops: [
            { op: "insert", collection: "entries", record: { id: "2", body: "second" } },
            { op: "update", collection: "entries", id: "1", patch: { body: "edited" } },
            { op: "delete", collection: "entries", id: "2" },
          ],
        }),
      ).toEqual({ applied: true, count: 3 });
      expect(await call("db.query", { collection: "entries" })).toMatchObject({ records: [{ id: "1", body: "edited" }] });

      await expect(
        call("db.transaction", {
          ops: [
            { op: "insert", collection: "entries", record: { id: "3", body: "doomed" } },
            { op: "update", collection: "entries", id: "ghost", patch: { body: "x" } },
          ],
        }),
      ).rejects.toMatchObject({ code: "NOT_FOUND" });
      expect(await call("db.query", { collection: "entries" })).toMatchObject({ records: [{ id: "1", body: "edited" }] });

      await expect(call("db.transaction", { ops: [{ op: "insert", collection: "entries", record: { id: "1", body: "dup" } }] })).rejects.toMatchObject(
        { code: "CONFLICT" },
      );
      expect(await call("db.query", { collection: "entries" })).toMatchObject({ records: [{ id: "1", body: "edited" }] });
      // A batch `delete` of an id no row carries is the no-op the registry already promises for
      // `db.delete`, not `NOT_FOUND`: it fails no batch, and the ops around it still commit
      // (`txn-delete-absent-id-is-noop` in the shared ADR-0037 vector file; preview, Android and Apple
      // answered this way all along and this fake was the divergence).
      expect(
        await call("db.transaction", {
          ops: [
            { op: "delete", collection: "entries", id: "absent" },
            { op: "insert", collection: "entries", record: { id: "4", body: "kept" } },
          ],
        }),
      ).toEqual({ applied: true, count: 2 });
      expect(await call("db.query", { collection: "entries", orderBy: [{ field: "id" }] })).toMatchObject({
        records: [{ id: "1", body: "edited" }, { id: "4", body: "kept" }],
      });
      await expect(call("db.transaction", { ops: [{ op: "explode", collection: "entries" }] })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
      await expect(call("db.transaction", { ops: [] })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
    });
  });

  it("surfaces a throwing fake through the method's declared error list", async () => {
    await withState(async (host) => {
      host.fake("db.collections", () => fail("DENIED", "storage.db is not granted"));
      await expect(call("db.collections", {})).rejects.toMatchObject({ code: "DENIED", message: "storage.db is not granted" });
      // A code the method does not declare is downgraded to INTERNAL so an app can never trust it.
      host.fake("db.collections", () => fail("QUOTA", "collection budget exhausted"));
      await expect(call("db.collections", {})).rejects.toMatchObject({ code: "INTERNAL" });
    });
  });
});

describe("jobs fakes", () => {
  const key = (n: number) => `idem-key-${String(n).padStart(4, "0")}`;
  const submit = (n: number, input: unknown = null) => call<{ id: string; state: string; duplicate: boolean }>("jobs.submit", {
    type: "sync.notes",
    input,
    idempotencyKey: key(n),
  });

  it("submits deterministic jobs and honours idempotency keys", async () => {
    await withState(async (_host, state) => {
      const first = await submit(1, { n: 1 });
      expect(UUID.test(first.id)).toBe(true);
      expect(first).toMatchObject({ state: "queued", duplicate: false });
      expect(await submit(1, { n: 1 })).toMatchObject({ id: first.id, duplicate: true });
      expect(state.jobs).toHaveLength(1);
      await expect(
        call("jobs.submit", { type: "other.job", input: { n: 2 }, idempotencyKey: key(1) }),
      ).rejects.toMatchObject({ code: "CONFLICT" });
      const second = await submit(2);
      expect(second.id).not.toBe(first.id);
      expect(second.id.endsWith("100000000002")).toBe(true);
    });
  });

  it("gets, filters and paginates the job list", async () => {
    await withState(async (_host, state) => {
      for (let index = 1; index <= 3; index += 1) await submit(index);
      state.jobs[0]!.state = "succeeded";
      const all = await call<{ jobs: Record<string, unknown>[] }>("jobs.list", {});
      expect(all.jobs.map((job) => job["state"])).toEqual(["succeeded", "queued", "queued"]);
      expect(all.jobs[0]).toMatchObject({ attempts: 0, createdAt: "1970-01-01T00:00:00.000Z" });
      expect((await call<{ jobs: unknown[] }>("jobs.list", { state: "queued" })).jobs).toHaveLength(2);
      const page = await call<{ jobs: unknown[]; nextCursor?: string }>("jobs.list", { limit: 2 });
      expect(page.jobs).toHaveLength(2);
      expect(page.nextCursor).toBe("c2");
      const rest = await call<{ jobs: unknown[]; nextCursor?: string }>("jobs.list", { limit: 2, cursor: page.nextCursor });
      expect(rest.jobs).toHaveLength(1);
      expect(rest.nextCursor).toBeUndefined();
      expect(await call("jobs.get", { id: state.jobs[1]!.id })).toMatchObject({ state: "queued", type: "sync.notes" });
      await expect(call("jobs.get", { id: "00000000-0000-4000-8000-000000000000" })).rejects.toMatchObject({ code: "NOT_FOUND" });
    });
  });

  it("cancels queued work, is idempotent and refuses finished jobs", async () => {
    await withState(async (_host, state) => {
      const job = await submit(1);
      expect(await call("jobs.cancel", { id: job.id })).toEqual({ id: job.id, state: "cancelled" });
      expect(await call("jobs.cancel", { id: job.id })).toEqual({ id: job.id, state: "cancelled" });
      state.jobs[0]!.state = "succeeded";
      await expect(call("jobs.cancel", { id: job.id })).rejects.toMatchObject({ code: "CONFLICT" });
      await expect(call("jobs.cancel", { id: "00000000-0000-4000-8000-000000000000" })).rejects.toMatchObject({ code: "NOT_FOUND" });
    });
  });

  it("enforces the per-hour job budget with QUOTA", async () => {
    await withState(
      async (_host, state) => {
        for (let index = 1; index <= 3; index += 1) await submit(index);
        await expect(submit(4)).rejects.toMatchObject({ code: "QUOTA" });
        // An idempotent replay of a known key is still answered once the budget is spent.
        expect(await submit(1)).toMatchObject({ duplicate: true });
        state.jobs.length = 0;
        await expect(submit(5)).resolves.toMatchObject({ state: "queued" });
      },
      { jobsMaxPerHour: 3 },
    );
  });
});

describe("outbox fakes", () => {
  const key = (n: number) => `outbox-key-${String(n).padStart(3, "0")}`;
  const enqueue = (n: number, payload: unknown = null) =>
    call<{ id: string; status: string }>("outbox.enqueue", { operation: "sync.notes", payload, idempotencyKey: key(n) });

  it("enqueues once per idempotency key and counts pending items", async () => {
    await withState(async (_host, state) => {
      const first = await call<{ id: string; status: string }>("outbox.enqueue", {
        operation: "sync.notes",
        payload: { n: 1 },
        idempotencyKey: key(1),
        target: "https://example.invalid/sync",
      });
      expect(first.status).toBe("queued_local");
      expect(UUID.test(first.id)).toBe(true);
      expect(await enqueue(1, { n: 1 })).toMatchObject({ id: first.id });
      expect(state.outbox).toHaveLength(1);
      await expect(enqueue(1, { n: 2 })).rejects.toMatchObject({ code: "CONFLICT" });
      expect(await call("outbox.status", {})).toMatchObject({ pending: 1 });
      expect(state.outbox[0]).toMatchObject({ target: "https://example.invalid/sync" });
    });
  });

  it("reports one item by id or NOT_FOUND", async () => {
    await withState(async (_host, _state) => {
      const item = await enqueue(1);
      const status = await call<{ items: Record<string, unknown>[]; pending: number }>("outbox.status", { id: item.id });
      expect(status.items).toHaveLength(1);
      expect(status.items[0]).toMatchObject({ id: item.id, operation: "sync.notes", attempts: 0 });
      expect(status.pending).toBe(1);
      await expect(call("outbox.status", { id: "00000000-0000-4000-8000-000000000000" })).rejects.toMatchObject({ code: "NOT_FOUND" });
    });
  });

  it("retries, settles and cancels items", async () => {
    await withState(async (_host, state) => {
      const item = await enqueue(1);
      expect(await call("outbox.retry", { id: item.id })).toEqual({ id: item.id, status: "sending" });
      state.outbox[0]!.status = "failed";
      state.outbox[0]!.error = "connection reset";
      expect(await call("outbox.retry", { id: item.id })).toEqual({ id: item.id, status: "sending" });
      expect(state.outbox[0]).toMatchObject({ attempts: 2 });
      state.outbox[0]!.status = "delivered";
      expect(await call("outbox.status", {})).toMatchObject({ pending: 0 });
      await expect(call("outbox.retry", { id: item.id })).rejects.toMatchObject({ code: "CONFLICT" });
      await expect(call("outbox.cancel", { id: item.id })).rejects.toMatchObject({ code: "CONFLICT" });
      await expect(call("outbox.retry", { id: "00000000-0000-4000-8000-000000000000" })).rejects.toMatchObject({ code: "NOT_FOUND" });
    });
  });

  it("cancels pending work, is idempotent and enforces the queue capacity", async () => {
    await withState(
      async (_host, state) => {
        const item = await enqueue(1);
        expect(await call("outbox.cancel", { id: item.id })).toEqual({ id: item.id, status: "cancelled" });
        expect(await call("outbox.cancel", { id: item.id })).toEqual({ id: item.id, status: "cancelled" });
        expect(await call("outbox.status", {})).toMatchObject({ pending: 0 });
        await expect(enqueue(2)).rejects.toMatchObject({ code: "QUOTA" });
        expect(state.outbox).toHaveLength(1);
      },
      { outboxMaxItems: 1 },
    );
  });
});

describe("voice fakes", () => {
  it("plays back a dictation script, including cancellations and errors", async () => {
    await withState(
      async (_host, state) => {
        expect(await call("voice.dictate", {})).toEqual({ cancelled: false, text: "first", source: "typed" });
        expect(await call("voice.dictate", { mode: "short" })).toEqual({ cancelled: false, text: "second", source: "native" });
        expect(await call("voice.dictate", {})).toEqual({ cancelled: true, source: "typed" });
        await expect(call("voice.dictate", {})).rejects.toMatchObject({ code: "DENIED", message: "no microphone access" });
        expect(await call("voice.dictate", {})).toEqual({ cancelled: true, source: "typed" }); // exhausted script
        expect(state.dictation).toHaveLength(0);
      },
      {
        dictation: ["first", { text: "second", source: "native" }, { cancelled: true }, { error: { code: "DENIED", message: "no microphone access" } }],
      },
    );
  });

  it("rejects an out-of-range maxSeconds before the fake runs", async () => {
    await withState(async (_host) => {
      await expect(call("voice.dictate", { maxSeconds: 900 })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
    });
  });

  it("records and transcribes from the script", async () => {
    await withState(
      async (_host, state) => {
        const record = await call<{ cancelled: boolean; handle: string; durationMs: number; bytes: number }>("voice.record", {});
        expect(record).toMatchObject({ cancelled: false, durationMs: 1500, bytes: 2048 });
        expect(await call("voice.transcribe", { handle: record.handle })).toEqual({ text: "transcribed", durationMs: 1500 });
        expect(await call("voice.record", {})).toEqual({ cancelled: true });
        expect(state.recordings).toHaveLength(1);
        await expect(call("voice.transcribe", { handle: "missinghandle" })).rejects.toMatchObject({ code: "NOT_FOUND" });
      },
      { recordings: [{ text: "transcribed", durationMs: 1500, bytes: 2048 }, { cancelled: true }] },
    );
  });
});
