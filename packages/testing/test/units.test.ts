import { describe, expect, it } from "vitest";
import type { BridgeRequest } from "@smush/runtime";
import {
  FakeError,
  allCapabilityRows,
  capabilityLimit,
  capabilityRow,
  createMockHost,
  dbFakes,
  describeCollection,
  fail,
  fakeUuid,
  formatConformance,
  jsonBytes,
  memoryFakes,
  storageFakes,
  validateInput,
  validateOutput,
} from "../src/index.js";

describe("registry helpers", () => {
  it("exposes the registry rows and the limits the fakes budget against", () => {
    const rows = allCapabilityRows();
    expect(rows.length).toBeGreaterThan(40);
    expect(rows.map((row) => row.id)).toEqual([...rows.map((row) => row.id)].sort());
    expect(capabilityRow("db.query")?.limits).toEqual({ maxLimit: 500 });
    expect(capabilityRow("nope.nope")).toBeUndefined();
    expect(capabilityLimit("jobs.submit", "maxPerHour", 7)).toBe(200);
    expect(capabilityLimit("jobs.submit", "notARealLimit", 7)).toBe(7);
  });

  it("validates args and results against the registry schemas", () => {
    const row = capabilityRow("storage.set")!;
    expect(validateInput(row, { key: "a", value: { n: 1 } })).toEqual([]);
    expect(validateInput(row, { key: "a" })).toHaveLength(1); // value missing
    expect(validateOutput(row, { applied: true, sizeBytes: 3 })).toEqual([]);
    expect(validateOutput(row, { applied: "yes" }).length).toBeGreaterThan(0);
    expect(validateOutput(capabilityRow("db.collections")!, [])).toEqual([]);
  });

  it("carries a registry error code, or falls back to INTERNAL", () => {
    expect(new FakeError("QUOTA", "full").code).toBe("QUOTA");
    expect(new FakeError("NOT_A_CODE", "hmm").code).toBe("INTERNAL");
    expect(new FakeError("DENIED", "no", { grant: "storage.local" }).details).toEqual({ grant: "storage.local" });
    expect(() => fail("OFFLINE", "no route")).toThrow(FakeError);
    expect(() => fail("OFFLINE", "no route")).toThrow(/no route/);
  });
});

/** Minimal bridge request so a fake can be called directly, without a host. */
const request = (method: string, args: Record<string, unknown>): BridgeRequest => ({
  v: 1,
  requestId: "t1",
  method,
  methodVersion: 1,
  args,
});

describe("fake building blocks", () => {
  it("builds schema-shaped ids and measures JSON bytes", () => {
    expect(fakeUuid("1", 1)).toBe("00000000-0000-4000-8000-100000000001");
    expect(fakeUuid("2", 255)).toBe("00000000-0000-4000-8000-2000000000ff");
    expect(jsonBytes("abc")).toBe(5);
    expect(jsonBytes({ a: 1 })).toBe(7);
    expect(jsonBytes(undefined)).toBe(0);
  });

  it("installs standalone db and storage fakes without the mock host", async () => {
    const db = dbFakes();
    expect(Object.keys(db.fakes).sort()).toEqual([
      "db.collections",
      "db.createCollection",
      "db.delete",
      "db.insert",
      "db.query",
      "db.transaction",
      "db.update",
    ]);
    expect(db.fakes["db.createCollection"]?.({ name: "notes", fields: { id: { type: "string" } } }, request("db.createCollection", {}))).toEqual({
      name: "notes",
      created: true,
      version: 1,
    });
    db.fakes["db.insert"]?.({ collection: "notes", record: { id: "1" } }, request("db.insert", {}));
    expect(describeCollection(db.state.collections.get("notes")!)).toMatchObject({ name: "notes", recordCount: 1 });
    expect(db.fakes["db.query"]?.({ collection: "notes" }, request("db.query", {}))).toEqual({ records: [{ id: "1" }], truncated: false });

    const storage = storageFakes({ quotaBytes: 16 });
    storage.fakes["storage.set"]?.({ key: "a", value: "12345" }, request("storage.set", {}));
    expect(storage.state.usedBytes()).toBe(7);
    expect(() => storage.fakes["storage.set"]?.({ key: "b", value: "1234567890" }, request("storage.set", {}))).toThrow(/quota/i);
    expect([...storage.state.values.keys()]).toEqual(["a"]);
  });

  it("wires every fake group onto a host through memoryFakes", () => {
    const host = createMockHost();
    try {
      const state = memoryFakes(host);
      // memoryFakes only registers methods the registry knows, otherwise host.fake would throw.
      for (const method of ["storage.get", "db.collections", "jobs.list", "outbox.status", "voice.dictate"]) {
        expect(capabilityRow(method)?.id).toBe(method);
      }
      expect(host.requests()).toEqual([]);
      expect(state.storage.size).toBe(0);
      expect(state.db.size).toBe(0);
      expect(state.jobs).toEqual([]);
      expect(state.outbox).toEqual([]);
      expect(state.recordings).toEqual([]);
      expect(state.storageQuotaBytes).toBe(1024 * 1024);
      expect(state.usedBytes()).toBe(0);
    } finally {
      host.dispose();
    }
  });

  it("formats the conformance report as tab-separated lines", () => {
    const text = formatConformance([{ id: "a/b", passed: true, detail: "mock" }]);
    expect(text).toBe("PASS\ta/b\tmock\nSummary: 1/1 passed (mock evidence)");
  });
});
