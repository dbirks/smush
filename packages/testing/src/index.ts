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
    if (!fake) { queueMicrotask(() => send({ type: "bridge.response", response: { v: 1, requestId: req.requestId, ok: false, error: { code: "UNAVAILABLE", message: `${req.method} unavailable in mock`, retryable: false } } })); return; }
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
    shutdown: () => guest.shutdown(),
    dispose() { guest.shutdown(); __testing.resetForTests(); globals.setTimeout = oldSet; globals.clearTimeout = oldClear; },
  };
}
export function memoryFakes(host: ReturnType<typeof createMockHost>, dictation: string[] = []) {
  const storage = new Map<string, unknown>(); const db = new Map<string, unknown>(); const jobs: unknown[] = []; const outbox: unknown[] = [];
  host.fake("storage.get", ({ key }) => ({ found: storage.has(String(key)), value: storage.get(String(key)) ?? null }))
    .fake("storage.set", ({ key, value }) => { storage.set(String(key), value); return { applied: true }; })
    .fake("storage.delete", ({ key }) => ({ deleted: storage.delete(String(key)) }))
    .fake("storage.keys", ({ prefix = "" }) => ({ keys: [...storage.keys()].filter(key => key.startsWith(String(prefix))), truncated: false }))
    .fake("db.get", ({ key }) => ({ found: db.has(String(key)), value: db.get(String(key)) ?? null }))
    .fake("db.set", ({ key, value }) => { db.set(String(key), value); return {}; })
    .fake("db.delete", ({ key }) => { db.delete(String(key)); return {}; })
    .fake("jobs.submit", args => { jobs.push(args); return { id: `mock-job-${jobs.length}`, state: "queued_local" }; })
    .fake("outbox.enqueue", args => { outbox.push(args); return { id: `mock-outbox-${outbox.length}`, status: "queued_local" }; })
    .fake("voice.dictate", () => ({ cancelled: false, text: dictation.shift() ?? "", source: "typed" }));
  return { storage, db, jobs, outbox };
}
export { runConformance } from "./conformance.js";
