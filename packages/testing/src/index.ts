import { capabilityRegistry } from "@smush/protocol";
import { installGuest, __testing } from "@smush/runtime";
import type { UiNode, UiTree } from "@smush/runtime";

/** Mock results are not native hardware or simulator evidence. */
export const EVIDENCE_LEVEL = "mock" as const;
/** Build systems must reject bundles containing this marker. */
export const __smushTestingMarker = "__smushTestingMarker";
export type Fake = (args: Record<string, unknown>) => unknown | Promise<unknown>;
export interface MockOptions { now?: number; instanceId?: string; }
export function createMockHost(opts: MockOptions = {}) {
  __testing.resetForTests();
  const globals = globalThis as unknown as { __smushHost?: { post(json: string): void; now(): number; instanceId?: string }; __smushGuest?: { receive(json: string): void }; setTimeout: typeof setTimeout; clearTimeout: typeof clearTimeout };
  const oldSet = globals.setTimeout; const oldClear = globals.clearTimeout;
  let now = opts.now ?? 0; let seq = 0;
  const timers = new Map<number, { at: number; fn: () => void }>();
  const knownMethods = new Set<string>(capabilityRegistry.map(entry => entry.id));
  const fakes = new Map<string, Fake>(); const messages: Record<string, unknown>[] = [];
  let tree: UiTree | undefined;
  const send = (message: unknown): void => globals.__smushGuest?.receive(JSON.stringify(message));
  globals.setTimeout = ((fn: () => void, ms: number) => { const id = ++seq; timers.set(id, { at: now + ms, fn }); return id; }) as unknown as typeof setTimeout;
  globals.clearTimeout = ((id: number) => { timers.delete(id); }) as unknown as typeof clearTimeout;
  globals.__smushHost = { now: () => now, instanceId: opts.instanceId, post(raw) {
    const message = JSON.parse(raw) as Record<string, unknown>; messages.push(message);
    if (message["type"] === "ui.commit") tree = message["tree"] as UiTree;
    if (message["type"] !== "bridge.request") return;
    const req = message["request"] as { requestId: string; method: string; args: Record<string, unknown> };
    const fake = fakes.get(req.method);
    if (!fake) { queueMicrotask(() => send({ type: "bridge.response", response: { v: 1, requestId: req.requestId, ok: false, error: { code: "UNAVAILABLE", message: `${req.method} ${knownMethods.has(req.method) ? "unavailable in mock" : "not in capability registry"}`, retryable: false } } })); return; }
    Promise.resolve().then(() => fake(req.args)).then(result => send({ type: "bridge.response", response: { v: 1, requestId: req.requestId, ok: true, result: result ?? null } }), (err: unknown) => { const e = err as { code?: string; message?: string }; send({ type: "bridge.response", response: { v: 1, requestId: req.requestId, ok: false, error: { code: e.code ?? "INTERNAL", message: e.message ?? String(err), retryable: false } } }); });
  } };
  const guest = installGuest();
  function findNode(node: UiNode | undefined, key: string): UiNode | undefined {
    if (!node) return undefined;
    if (node.id === key || node.props["testId"] === key) return node;
    for (const child of node.children) { const match = findNode(child, key); if (match) return match; }
    return undefined;
  }
  return {
    fake(method: string, fn: Fake) { fakes.set(method, fn); return this; },
    tree: () => tree,
    find: (key: string) => findNode(tree?.root, key),
    logs: () => messages.filter(m => m["type"] === "log"),
    messages: () => messages.slice(),
    tap(key: string) { const node = findNode(tree?.root, key); const handlerId = node?.props["onPress"]; if (!node || typeof handlerId !== "string" || !tree) throw new Error(`No press handler for ${key}`); send({ type: "ui.event", event: { instanceId: tree.instanceId, revision: tree.revision, nodeId: node.id, eventType: "press", handlerId } }); },
    advance(ms: number) { const target = now + ms; for (;;) { const next = [...timers.entries()].filter(([, t]) => t.at <= target).sort((a, b) => a[1].at - b[1].at)[0]; if (!next) break; now = next[1].at; timers.delete(next[0]); next[1].fn(); } now = target; },
    send,
    shutdown: () => guest.shutdown(),
    dispose() { guest.shutdown(); __testing.resetForTests(); globals.setTimeout = oldSet; globals.clearTimeout = oldClear; },
  };
}
export function memoryFakes(host: ReturnType<typeof createMockHost>, dictation: string[] = []) {
  const storage = new Map<string, unknown>(); const db = new Map<string, unknown>(); const jobs: Record<string, unknown>[] = []; const outbox: Record<string, unknown>[] = [];
  const collections = new Map<string, Map<string, Record<string, unknown>>>();
  const getItem = (items: Record<string, unknown>[], id: unknown) => { const found = items.find(item => item["id"] === id); if (!found) throw Object.assign(new Error("not found"), { code: "NOT_FOUND" }); return found; };
  host.fake("storage.get", ({ key }) => ({ found: storage.has(String(key)), value: storage.get(String(key)) ?? null }))
    .fake("storage.set", ({ key, value }) => { storage.set(String(key), value); return { applied: true }; })
    .fake("storage.delete", ({ key }) => ({ deleted: storage.delete(String(key)) }))
    .fake("storage.keys", ({ prefix = "" }) => ({ keys: [...storage.keys()].filter(key => key.startsWith(String(prefix))), truncated: false }))
    .fake("db.get", ({ key }) => ({ found: db.has(String(key)), value: db.get(String(key)) ?? null }))
    .fake("db.set", ({ key, value }) => { db.set(String(key), value); return {}; })
    .fake("db.delete", ({ key, collection, id }) => { if (collection !== undefined) return { id, deleted: collections.get(String(collection))?.delete(String(id)) ?? false }; db.delete(String(key)); return {}; })
    .fake("db.createCollection", ({ name }) => { const key = String(name); const created = !collections.has(key); if (created) collections.set(key, new Map()); return { name: key, created, version: 1 }; })
    .fake("db.collections", () => [...collections].map(([name, rows]) => ({ name, primaryKey: "id", fields: [], recordCount: rows.size })))
    .fake("db.insert", ({ collection, record }) => { const row = record as Record<string, unknown>; const id = String(row["id"]); const rows = collections.get(String(collection)); if (!rows) throw Object.assign(new Error("collection not found"), { code: "NOT_FOUND" }); rows.set(id, { ...row }); return { id, created: true }; })
    .fake("db.query", ({ collection }) => ({ records: [...(collections.get(String(collection))?.values() ?? [])], truncated: false }))
    .fake("db.update", ({ collection, id, patch }) => { const rows = collections.get(String(collection)); const row = rows?.get(String(id)); if (row) Object.assign(row, patch); return { id, updated: !!row }; })
    .fake("jobs.submit", args => { const id = `mock-job-${jobs.length + 1}`; jobs.push({ ...args, id, state: "queued", attempts: 0, createdAt: new Date(0).toISOString(), updatedAt: new Date(0).toISOString() }); return { id, state: "queued" }; })
    .fake("jobs.get", ({ id }) => getItem(jobs, id))
    .fake("jobs.list", ({ state }) => ({ jobs: jobs.filter(job => state === undefined || job["state"] === state) }))
    .fake("jobs.cancel", ({ id }) => { getItem(jobs, id)["state"] = "cancelled"; return { id, state: "cancelled" }; })
    .fake("outbox.enqueue", args => { const id = `mock-outbox-${outbox.length + 1}`; outbox.push({ ...args, id, status: "queued_local", attempts: 0, capturedAt: new Date(0).toISOString() }); return { id, status: "queued_local" }; })
    .fake("outbox.status", () => ({ items: outbox, pending: outbox.filter(item => item["status"] === "queued_local").length }))
    .fake("outbox.retry", ({ id }) => { getItem(outbox, id)["status"] = "sending"; return { id, status: "sending" }; })
    .fake("outbox.cancel", ({ id }) => { getItem(outbox, id)["status"] = "cancelled"; return { id, status: "cancelled" }; })
    .fake("voice.dictate", () => ({ cancelled: false, text: dictation.shift() ?? "", source: "typed" }));
  return { storage, db, jobs, outbox };
}
export { runConformance } from "./conformance.js";
