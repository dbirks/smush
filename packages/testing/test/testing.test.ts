import { describe, it, expect, vi } from "vitest";
import { call, onEvent, postMessage, log } from "@smush/runtime";
import { createMockHost, memoryFakes, EVIDENCE_LEVEL } from "../src/index.js";
describe("mock host", () => {
  it("captures commits, finds and taps nodes, and records logs", () => {
    const h = createMockHost({ instanceId: "instance" }); try {
      const listener = vi.fn(); onEvent(listener);
      postMessage({ type: "ui.commit", tree: { protocol: 1, instanceId: "instance", revision: 2, root: { id: "n1", type: "Button", props: { testId: "button", onPress: "h1" }, children: [] } } });
      expect(h.find("button")?.id).toBe("n1"); expect(h.tree()?.revision).toBe(2); h.tap("n1");
      expect(listener).toHaveBeenCalledWith(expect.objectContaining({ nodeId: "n1", handlerId: "h1", revision: 2 }));
      expect(() => h.tap("missing")).toThrow(); log("info", "hello"); expect(h.logs()).toHaveLength(1);
    } finally { h.dispose(); }
  });
  it("supplies deterministic storage, db, jobs, outbox, voice and clock", async () => {
    const h = createMockHost({ now: 100 }); try {
      const state = memoryFakes(h, ["first", "second"]); expect(EVIDENCE_LEVEL).toBe("mock");
      await call("storage.set", { key: "a", value: 3 }); expect(await call("storage.get", { key: "a" })).toEqual({ found: true, value: 3 }); expect(await call("storage.keys", {})).toMatchObject({ keys: ["a"] }); await call("storage.delete", { key: "a" });
      await call("db.set", { key: "k", value: 5 }); expect(await call("db.get", { key: "k" })).toMatchObject({ value: 5 }); await call("db.delete", { key: "k" }); expect(state.db.size).toBe(0);
      expect(await call("jobs.submit", { type: "test" })).toMatchObject({ id: "mock-job-1" }); expect(await call("outbox.enqueue", { operation: "test" })).toMatchObject({ id: "mock-outbox-1" }); expect(await call("voice.dictate")).toMatchObject({ text: "first", source: "typed" }); expect(await call("voice.dictate")).toMatchObject({ text: "second" });
      const fn = vi.fn(); setTimeout(fn, 10); h.advance(9); expect(fn).not.toHaveBeenCalled(); h.advance(1); expect(fn).toHaveBeenCalledOnce();
      await expect(call("device.info")).rejects.toMatchObject({ code: "UNAVAILABLE" });
    } finally { h.dispose(); }
  });
});

describe("additional capability fakes", () => {
  it("supports collection and queue lifecycle", async () => {
    const h = createMockHost(); try {
      memoryFakes(h);
      expect(await call("db.createCollection", { name: "notes", primaryKey: "id", fields: {} })).toMatchObject({ created: true });
      await call("db.insert", { collection: "notes", record: { id: "1", text: "a" } });
      await call("db.update", { collection: "notes", id: "1", patch: { text: "b" } });
      expect(await call("db.query", { collection: "notes" })).toMatchObject({ records: [{ id: "1", text: "b" }] });
      expect(await call("db.delete", { collection: "notes", id: "1" })).toMatchObject({ deleted: true });
      await call("jobs.submit", { type: "test" }); expect(await call("jobs.get", { id: "mock-job-1" })).toMatchObject({ state: "queued" }); expect(await call("jobs.list")).toMatchObject({ jobs: [{ id: "mock-job-1" }] }); expect(await call("jobs.cancel", { id: "mock-job-1" })).toMatchObject({ state: "cancelled" });
      await call("outbox.enqueue", { operation: "test" }); expect(await call("outbox.status")).toMatchObject({ pending: 1 }); expect(await call("outbox.retry", { id: "mock-outbox-1" })).toMatchObject({ status: "sending" }); expect(await call("outbox.cancel", { id: "mock-outbox-1" })).toMatchObject({ status: "cancelled" });
    } finally { h.dispose(); }
  });
});
