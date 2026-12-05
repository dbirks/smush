import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";
import { createDbStore, DB_LIMITS, payloadBytes } from "../src/providers/db.js";
import { createFileStore, FILE_LIMITS } from "../src/providers/files.js";
import { createProviderRegistry, type ProviderRegistryOptions } from "../src/providers/index.js";
import {
  createQuotaAccountant,
  SHARED_BUDGET_BYTES,
  type QuotaAccountant,
} from "../src/providers/quota.js";
import { createStorageStore, STORAGE_LIMITS } from "../src/providers/storage.js";
import type { ProviderContext, ProviderResult } from "../src/providers/types.js";

/**
 * RR10-003 (K-03): preview charges ONE per-app byte budget across `db.*`, `files.*` and `storage.*`.
 * Before the shared accountant the registry built the three stores side by side, so an app could
 * fill the database and the file sandbox and the KV store in preview, then meet `QUOTA` on a device.
 * These tests pin that the budget is the registry number the providers already charge, that a write
 * can now be refused because of what a *different* surface holds, that the refusal leaves every
 * provider as it was (including inside a transaction), that each provider kept its own `QUOTA` code
 * and message, and that a delete on any surface frees budget on all of them. Sizes are measured
 * against `QuotaAccountant.used`, so the assertions are about the shared budget and not about one
 * store's private counter.
 */

const T0 = 1_700_000_000_000;
const APP = "com.example.quota";
const BUDGET = 4096; // a stand-in for the registry 20 MiB, injected through the seams
const NOTES = { id: { type: "string" }, body: { type: "string" } };

type Success = Extract<ProviderResult, { ok: true }>;

function context(appId: string, nowMs = T0): ProviderContext {
  return {
    profile: "watch",
    manifest: { appId, grants: ["storage.db", "storage.files", "storage.local"] },
    fixtures: {},
    sim: {},
    now: () => nowMs,
    addLog: () => {},
    getPermissionState: () => "granted",
    setPermissionState: () => {},
  };
}

/** A registry whose three storage surfaces share one budget, wired the way the preview host wires them. */
function makeRegistry(options: ProviderRegistryOptions = {}, appId = APP) {
  const registry = createProviderRegistry({ budgetBytes: BUDGET, ...options });
  const ctx = context(appId);
  const call = (method: string, args: Record<string, unknown> = {}): ProviderResult =>
    registry.invoke(method, 1, args, ctx);
  const used = () => registry.quota.used(appId);
  return { registry, call, used, quota: registry.quota };
}

function okResult(res: ProviderResult): Success["result"] {
  if (!res.ok) throw new Error(`expected success, got ${res.error.code}: ${res.error.message}`);
  return res.result;
}

function failure(res: ProviderResult): { code: string; message: string } {
  if (res.ok) throw new Error(`expected failure, got success ${JSON.stringify(res.result)}`);
  return { code: res.error.code, message: res.error.message };
}

function chunk(size: number, ch = "x"): string {
  return ch.repeat(Math.max(0, size));
}

/** A `db` body whose whole record prices at `want` bytes (`payloadBytes` charges the envelope too). */
function bodyForBytes(id: string, want: number): string {
  return chunk(want - payloadBytes({ id, body: "" }));
}

/** Serialized size of a KV string value: the JSON quotes. */
function kvStringBytes(size: number): number {
  return size + 2;
}

describe("QuotaAccountant (RR10-003)", () => {
  it("takes the shared budget from the registry limit every provider already charges", () => {
    const accountant: QuotaAccountant = createQuotaAccountant();
    // The registry declares one per-app byte budget: files.write limits.maxAppBytes, 20 MiB.
    expect(SHARED_BUDGET_BYTES).toBe(20_971_520);
    expect(accountant.budgetBytes).toBe(SHARED_BUDGET_BYTES);
    expect(createProviderRegistry().quota.budgetBytes).toBe(SHARED_BUDGET_BYTES);
    // Which is the number the providers already used, not a second and looser one.
    expect(FILE_LIMITS.maxAppBytes).toBe(SHARED_BUDGET_BYTES);
    expect(DB_LIMITS.maxAppBytes).toBe(SHARED_BUDGET_BYTES);
    expect(STORAGE_LIMITS.maxAppBytes).toBe(SHARED_BUDGET_BYTES);
  });

  it("sums the registered providers per app, excludes the caller on request", () => {
    const rows = new Map<string, number>([["app.a", 1000], ["app.b", 5]]);
    const accountant = createQuotaAccountant(BUDGET);
    accountant.register("db", (appId) => rows.get(appId) ?? 0);
    accountant.register("files", (appId) => (appId === "app.a" ? 250 : 0));
    expect(accountant.providers()).toEqual(["db", "files"]);

    expect(accountant.used("app.a")).toBe(1250);
    expect(accountant.used("app.b")).toBe(5);
    expect(accountant.used("app.c")).toBe(0);
    expect(accountant.otherBytes("app.a", "db")).toBe(250);
    expect(accountant.otherBytes("app.a", "files")).toBe(1000);
    expect(accountant.otherBytes("app.a", "outbox")).toBe(1250); // an unregistered caller sees everything

    // used(appId) - ownBytes + newOwnBytes <= budget, which is the check the providers run.
    expect(accountant.fits("app.a", "files", BUDGET - 1000)).toBe(true);
    expect(accountant.fits("app.a", "files", BUDGET - 999)).toBe(false);
    expect(accountant.fits("app.b", "files", BUDGET - 5)).toBe(true);

    // Live readers: a delete on one surface shows up without extra plumbing, and re-registering
    // a name replaces its reader rather than double counting it.
    rows.set("app.a", 0);
    expect(accountant.used("app.a")).toBe(250);
    accountant.register("db", () => 7);
    expect(accountant.used("app.a")).toBe(257);
  });

  it("prices each surface the way it stores, so the ledger is the sum of the parts", () => {
    const db = createDbStore();
    const files = createFileStore();
    expect(db.createCollection("a", NOTES).ok).toBe(true);
    const declared = db.usedBytes(); // collection declarations are charged too
    expect(declared).toBeGreaterThan(0);
    expect(db.insert("a", { id: "1", body: "" }).ok).toBe(true);
    expect(db.usedBytes()).toBe(declared + payloadBytes({ id: "1", body: "" }));
    expect(files.write("a.bin", new TextEncoder().encode("hello"), "utf8")).toMatchObject({ sizeBytes: 5 });
    expect(files.usedBytes()).toBe(5);
  });

  it("is the accountant that decides, not a provider's own counter", () => {
    const quota = createQuotaAccountant(1000);
    const other = (name: string) => () => quota.otherBytes(APP, name);
    const db = createDbStore({ ...DB_LIMITS, maxAppBytes: quota.budgetBytes, otherBytes: other("db") });
    const files = createFileStore({ ...FILE_LIMITS, maxAppBytes: quota.budgetBytes, otherBytes: other("files") });
    const storage = createStorageStore({ ...STORAGE_LIMITS, maxAppBytes: quota.budgetBytes, otherBytes: other("storage") });
    quota.register("db", () => db.usedBytes());
    quota.register("files", () => files.usedBytes());
    quota.register("storage", () => storage.usedBytes());

    expect(db.createCollection("a", { id: { type: "string" }, body: { type: "string" } }).ok).toBe(true);
    const declared = quota.used(APP);
    expect(declared).toBeGreaterThan(0);
    expect(db.insert("a", { id: "1", body: bodyForBytes("1", 400) }).ok).toBe(true);
    const remaining = quota.budgetBytes - quota.used(APP);

    // The file store is empty and its per-file bound is a MiB away, so only the shared ledger
    // can refuse this write.
    expect(files.write("x.bin", new TextEncoder().encode(chunk(remaining + 1)), "utf8")).toMatchObject({ code: "QUOTA" });
    expect(files.write("x.bin", new TextEncoder().encode(chunk(remaining)), "utf8")).toMatchObject({ sizeBytes: remaining });
    expect(quota.used(APP)).toBe(quota.budgetBytes);
    expect(storage.set("k:1", "x")).toMatchObject({ ok: false, code: "QUOTA" });

    // A delete on the database surface is what lets the key/value surface store again.
    expect(db.delete("a", "1")).toMatchObject({ deleted: true });
    expect(storage.set("k:1", "x")).toMatchObject({ ok: true });
    expect(quota.used(APP)).toBe(declared + remaining + 3);
  });
});

describe("shared preview budget across providers (RR10-003)", () => {
  it("registers db, files and storage against one accountant, keyed by the invoked app", () => {
    const { registry, call, used } = makeRegistry();
    expect(registry.quota.providers()).toEqual(["db", "files", "storage"]);
    expect(used()).toBe(0);
    okResult(call("db.createCollection", { name: "notes", fields: NOTES }));
    expect(used()).toBeGreaterThan(0);
    // Preview serves one app per session; the ledger belongs to the manifest appId of the call in
    // flight, so another app is not charged this session's rows.
    expect(registry.quota.used("com.example.other")).toBe(0);
    expect(registry.quota.otherBytes("com.example.other", "db")).toBe(0);
  });

  it("refuses a files write that fits the file sandbox but not the app", () => {
    const { call, used } = makeRegistry();
    okResult(call("db.createCollection", { name: "notes", fields: NOTES }));
    const spare = 100;
    okResult(
      call("db.insert", {
        collection: "notes",
        record: { id: "d1", body: bodyForBytes("d1", BUDGET - used() - spare) },
      }),
    );
    expect(used()).toBe(BUDGET - spare);

    // Files alone would take 101 bytes happily; the app has 100 left.
    expect(failure(call("files.write", { path: "a.bin", data: chunk(spare + 1) }))).toEqual({
      code: "QUOTA",
      message: `app storage budget of ${BUDGET} bytes exceeded`,
    });
    // The refusal left every provider as it was — nothing half-written, nothing accounted twice.
    expect(okResult(call("files.list", { dir: "" }))).toEqual([]);
    expect(used()).toBe(BUDGET - spare);
    expect(call("files.write", { path: "a.bin", data: chunk(spare) }).ok).toBe(true);
    expect(used()).toBe(BUDGET);
  });

  it("refuses a db insert that fits the database but not the app, after KV filled the budget", () => {
    const { call, used } = makeRegistry();
    okResult(call("db.createCollection", { name: "notes", fields: NOTES }));
    const declared = used();
    const spare = 40;
    okResult(call("storage.set", { key: "k:1", value: chunk(BUDGET - declared - spare - 2) }));
    expect(used()).toBe(BUDGET - spare);

    expect(failure(call("db.insert", { collection: "notes", record: { id: "d1", body: bodyForBytes("d1", spare + 20) } }))).toEqual({
      code: "QUOTA",
      message: `app budget of ${BUDGET} bytes exceeded`,
    });
    // Nothing half-stored: the row is absent, and only the KV surface plus the declaration counts.
    expect(okResult(call("db.query", { collection: "notes" }))).toMatchObject({ records: [], truncated: false });
    expect(used()).toBe(BUDGET - spare);

    // Freeing the surface that held the budget is what unblocks the surface that was refused.
    expect(okResult(call("storage.delete", { key: "k:1" }))).toEqual({ deleted: true });
    expect(used()).toBe(declared);
    expect(call("db.insert", { collection: "notes", record: { id: "d1", body: bodyForBytes("d1", spare + 20) } }).ok).toBe(true);
  });

  it("keeps the previous file content when an overwrite breaches the shared budget", () => {
    const { call, used } = makeRegistry();
    okResult(call("files.write", { path: "keep.bin", data: chunk(1000) }));
    okResult(call("storage.set", { key: "k:1", value: chunk(1000) }));
    const before = used();
    expect(before).toBe(1000 + kvStringBytes(1000));

    expect(failure(call("files.write", { path: "keep.bin", data: chunk(3100) }))).toEqual({
      code: "QUOTA",
      message: `app storage budget of ${BUDGET} bytes exceeded`,
    });
    expect(okResult(call("files.read", { path: "keep.bin" }))).toMatchObject({ sizeBytes: 1000 });
    expect(used()).toBe(before);
  });

  it("commits no partial records when a db transaction breaches the shared budget", () => {
    const { call, used } = makeRegistry();
    okResult(call("db.createCollection", { name: "notes", fields: NOTES }));
    const spare = 1500;
    okResult(call("storage.set", { key: "k:1", value: chunk(BUDGET - used() - spare - 2) }));
    const before = used();
    const slack = BUDGET - before;

    // op 1 fits the remaining budget on its own, op 2 does not fit after it.
    expect(
      failure(
        call("db.transaction", {
          ops: [
            { op: "insert", collection: "notes", record: { id: "d1", body: bodyForBytes("d1", slack - 100) } },
            { op: "insert", collection: "notes", record: { id: "d2", body: bodyForBytes("d2", slack) } },
          ],
        }),
      ),
    ).toEqual({ code: "QUOTA", message: `app budget of ${BUDGET} bytes exceeded` });

    expect(okResult(call("db.query", { collection: "notes" }))).toMatchObject({ records: [], truncated: false });
    expect(okResult(call("db.collections", {}))).toMatchObject([{ name: "notes", recordCount: 0 }]);
    expect(used()).toBe(before); // the KV surface the batch never touched is unchanged too
  });

  it("commits no partial keys when a storage transaction breaches the shared budget", () => {
    const { call, used } = makeRegistry();
    okResult(call("db.createCollection", { name: "notes", fields: NOTES }));
    okResult(call("db.insert", { collection: "notes", record: { id: "d1", body: bodyForBytes("d1", 1000) } }));
    const before = used();
    const slack = BUDGET - before;

    expect(
      failure(
        call("storage.transaction", {
          ops: [
            { op: "set", key: "k:1", value: chunk(slack - 102) },
            { op: "set", key: "k:2", value: chunk(slack) },
          ],
        }),
      ),
    ).toEqual({ code: "QUOTA", message: "storage quota exceeded" });

    expect(okResult(call("storage.keys", {}))).toMatchObject({ keys: [], truncated: false });
    expect(used()).toBe(before);
  });

  it("keeps each provider's own QUOTA code and message at the shared limit", () => {
    const { call, used } = makeRegistry();
    okResult(call("db.createCollection", { name: "notes", fields: NOTES }));
    okResult(call("files.write", { path: "full.bin", data: chunk(BUDGET - used()) }));
    expect(used()).toBe(BUDGET);

    expect(failure(call("db.insert", { collection: "notes", record: { id: "d1", body: "x" } }))).toEqual({
      code: "QUOTA",
      message: `app budget of ${BUDGET} bytes exceeded`,
    });
    expect(failure(call("storage.set", { key: "k:1", value: "x" }))).toEqual({
      code: "QUOTA",
      message: "storage quota exceeded",
    });
    expect(failure(call("files.write", { path: "b.bin", data: "x" }))).toEqual({
      code: "QUOTA",
      message: `app storage budget of ${BUDGET} bytes exceeded`,
    });
    // The read and shrink surfaces keep answering, quota-free (research R4).
    expect(okResult(call("db.collections", {}))).toMatchObject([{ name: "notes", recordCount: 0 }]);
    expect(okResult(call("db.query", { collection: "notes", limit: 1 }))).toMatchObject({ records: [], truncated: false });
    expect(okResult(call("db.delete", { collection: "notes", id: "absent" }))).toMatchObject({ deleted: false });
  });

  it("frees budget on every surface from a delete on any one of them", () => {
    const { call, used } = makeRegistry();
    okResult(call("db.createCollection", { name: "notes", fields: NOTES }));
    // Fill each surface with an equal third of what the declaration left, keeping a little slack.
    const third = Math.floor((BUDGET - used() - 40) / 3);
    okResult(call("db.insert", { collection: "notes", record: { id: "d1", body: bodyForBytes("d1", third) } }));
    okResult(call("files.write", { path: "a.bin", data: chunk(third) }));
    okResult(call("storage.set", { key: "k:1", value: chunk(third - 2) }));
    const slack = BUDGET - used();
    expect(slack).toBeGreaterThan(0);
    expect(slack).toBeLessThan(third);

    expect(failure(call("files.write", { path: "b.bin", data: chunk(third) })).code).toBe("QUOTA");
    expect(
      failure(call("db.insert", { collection: "notes", record: { id: "d2", body: bodyForBytes("d2", third) } })).code,
    ).toBe("QUOTA");
    // Deleting on the KV surface alone lets the file in...
    expect(okResult(call("storage.delete", { key: "k:1" }))).toEqual({ deleted: true });
    expect(call("files.write", { path: "b.bin", data: chunk(third) }).ok).toBe(true);
    expect(
      failure(call("db.insert", { collection: "notes", record: { id: "d2", body: bodyForBytes("d2", third) } })).code,
    ).toBe("QUOTA");
    // ...and only after a file is removed does the record fit.
    expect(okResult(call("files.remove", { path: "a.bin" }))).toMatchObject({ deleted: true });
    expect(call("db.insert", { collection: "notes", record: { id: "d2", body: bodyForBytes("d2", third) } }).ok).toBe(true);
    expect(used()).toBeLessThanOrEqual(BUDGET);
  });

  it("keeps a surface's own bound when it is tighter than the shared budget", () => {
    // The KV cap is a preview-only bound and files keep the registry per-file bound; both still
    // answer QUOTA before the (roomier) shared budget does.
    const { call } = makeRegistry({ budgetBytes: 8 * 1024 * 1024, maxKvBytes: 1024, maxFileBytes: 64 });
    expect(failure(call("storage.set", { key: "k:1", value: chunk(2000) }))).toEqual({
      code: "QUOTA",
      message: "storage quota exceeded",
    });
    expect(failure(call("files.write", { path: "big.bin", data: chunk(65) }))).toEqual({
      code: "QUOTA",
      message: "file exceeds max 64 bytes",
    });
    expect(call("storage.set", { key: "k:1", value: chunk(100) }).ok).toBe(true);
    expect(call("files.write", { path: "big.bin", data: chunk(64) }).ok).toBe(true);
  });

  it("charges the app of the call in flight, not another app's bytes", () => {
    const registry = createProviderRegistry({ budgetBytes: BUDGET });
    okResult(registry.invoke("files.write", 1, { path: "a.bin", data: chunk(BUDGET) }, context("app.first")));
    expect(registry.quota.used("app.first")).toBe(BUDGET);
    expect(registry.quota.otherBytes("app.second", "files")).toBe(0);
    expect(registry.quota.otherBytes("app.first", "files")).toBe(0); // only one surface holds bytes
    registry.reset();
    expect(registry.quota.used("app.first")).toBe(0);
  });
});

describe("shared preview budget at the registry limit", () => {
  it("refuses a 1 MiB file once the database filled the real 20 MiB budget, then frees it", () => {
    const host = new PreviewHost({
      deliverToGuest: () => {},
      onTree: () => {},
      onInvalidTree: () => {},
      onLog: () => {},
      onFatal: () => {},
      onHapticPulse: () => {},
      now: () => T0,
    });
    host.configure({ profile: "watch", manifest: { appId: APP, grants: ["storage.db", "storage.files"] } });
    // ADR-0037 rule 3 caps one string at 262144 characters, so the budget is filled through a `json`
    // field: four 250 000-character items are a hair over 1 MiB per record.
    const fillRecord = () => ({ id: "f000", body: "t", payload: [chunk(250_000), chunk(250_000), chunk(250_000), chunk(250_000)] });
    const fillBytes = payloadBytes(fillRecord());
    okResult(
      host.invokeProvider("db.createCollection", {
        name: "notes",
        fields: { id: { type: "string" }, body: { type: "string" }, payload: { type: "json" } },
      }),
    );
    const fit = Math.floor(SHARED_BUDGET_BYTES / fillBytes); // 19 fills; the next must be refused
    for (let i = 0; i < fit; i++) {
      const id = `f${String(i).padStart(3, "0")}`;
      const record = { ...fillRecord(), id };
      expect(host.invokeProvider("db.insert", { collection: "notes", record }).ok, id).toBe(true);
    }
    expect(host.invokeProvider("files.list", { dir: "" })).toMatchObject({ ok: true, result: [] });
    expect(failure(host.invokeProvider("files.write", { path: "big.bin", data: chunk(1_048_576) })).code).toBe("QUOTA");

    // A delete on the other surface frees the budget for the refused file write.
    expect(host.invokeProvider("db.delete", { collection: "notes", id: "f000" }).ok).toBe(true);
    expect(host.invokeProvider("files.write", { path: "big.bin", data: chunk(1_048_576) }).ok).toBe(true);
    host.resetSession();
    expect(failure(host.invokeProvider("db.query", { collection: "notes" })).code).toBe("NOT_FOUND");
  });
});
