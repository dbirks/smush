import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { validateBridgeRequest, validateBridgeResponse, validateEvent, validateTree } from "@smush/protocol";
import { MAX_PENDING_CALLS, call, onEvent, postMessage } from "@smush/runtime";
import { createMockHost } from "./host.js";
import { memoryFakes } from "./index.js";
import { validateEnvelope } from "./envelope.js";
import type { BridgeResponse, UiEvent, UiTree } from "@smush/runtime";

export interface ConformanceResult {
  id: string;
  passed: boolean;
  detail: string;
}

/** Every scenario reports `mock` evidence: none of this ran on hardware or a simulator (SDK-07). */
const MOCK = "mock";

function assert(condition: unknown, message: string): void {
  if (!condition) throw new Error(message);
}

async function expectCode(promise: Promise<unknown>, code: string, contains?: string): Promise<void> {
  try {
    await promise;
  } catch (err) {
    const e = err as { code?: string; message?: string; details?: Record<string, unknown> };
    assert(e.code === code, `expected ${code}, got ${String(e.code)} (${e.message})`);
    if (contains !== undefined) {
      const haystack = JSON.stringify({ message: e.message, details: e.details });
      assert(haystack.includes(contains), `expected the ${code} error to mention ${contains}, got ${haystack}`);
    }
    return;
  }
  throw new Error(`expected ${code}, but the call resolved`);
}

function counterTree(instanceId: string, revision: number): UiTree {
  return {
    protocol: 1,
    instanceId,
    revision,
    root: {
      id: "n1",
      type: "Button",
      props: { testId: "button", onPress: "h1" },
      children: [],
    },
  };
}

function pressEvent(instanceId: string, revision: number): UiEvent {
  return { instanceId, revision, nodeId: "n1", eventType: "press", handlerId: "h1" };
}

/** The error the mock host answered for `method` with `code`, if any. */
function errorFor(
  host: { responses(): BridgeResponse[] },
  code: string,
  method: string,
): { code: string; message: string; retryable: boolean; details?: Record<string, unknown> } | undefined {
  for (const response of host.responses()) {
    if (response.ok === false && response.error.code === code && response.error.details?.["method"] === method) {
      return response.error;
    }
  }
  return undefined;
}

async function scenario(id: string, fn: () => Promise<void>): Promise<ConformanceResult> {
  try {
    await fn();
    return { id, passed: true, detail: MOCK };
  } catch (err) {
    return { id, passed: false, detail: err instanceof Error ? err.message : String(err) };
  }
}

/** Validate every golden fixture in `fixturesDir`/ui and /bridge against the shared schemas (§6.1). */
async function fixtureResults(fixturesDir: string): Promise<ConformanceResult[]> {
  const results: ConformanceResult[] = [];
  for (const dir of ["ui", "bridge"]) {
    let names: string[];
    try {
      names = (await readdir(join(fixturesDir, dir))).filter((name) => name.endsWith(".json")).sort();
    } catch (err) {
      results.push({ id: `${dir}/(directory)`, passed: false, detail: String(err) });
      continue;
    }
    for (const name of names) {
      const id = `${dir}/${name}`;
      try {
        const data = JSON.parse(await readFile(join(fixturesDir, dir, name), "utf8")) as Record<string, unknown>;
        const verdict =
          dir === "ui"
            ? validateTree(data, "watch")
            : "type" in data
              ? validateEnvelope(data)
              : "eventType" in data
                ? validateEvent(data)
                : "method" in data
                  ? validateBridgeRequest(data)
                  : validateBridgeResponse(data);
        const expected = !name.startsWith("invalid-");
        results.push({
          id,
          passed: verdict.ok === expected,
          detail: `expected ${expected ? "valid" : "invalid"}, got ${verdict.ok ? "valid" : "invalid"}`,
        });
      } catch (err) {
        results.push({ id, passed: false, detail: String(err) });
      }
    }
  }
  return results;
}

// ------------------------------------------------------------------ scenarios

async function staleInstance(): Promise<void> {
  const host = createMockHost({ instanceId: "conf" });
  try {
    const seen: UiEvent[] = [];
    const off = onEvent((event) => seen.push(event));
    postMessage({ type: "ui.commit", tree: counterTree("iconf", 2) });
    assert(host.tap("button"), "a fresh event for the current instance must be delivered");
    assert(!host.deliver(pressEvent("iother-instance", 2)), "an event for another instance must be dropped");
    const dropped = host.ignored();
    assert(dropped.length === 1 && dropped[0]?.reason === "stale-instance", `expected one stale-instance drop, got ${JSON.stringify(dropped)}`);
    assert(seen.length === 1, `the app must see exactly one event, saw ${String(seen.length)}`);
    off();
  } finally {
    host.dispose();
  }
}

async function staleRevision(): Promise<void> {
  const host = createMockHost({ instanceId: "conf" });
  try {
    const seen: UiEvent[] = [];
    const off = onEvent((event) => seen.push(event));
    postMessage({ type: "ui.commit", tree: counterTree("iconf", 5) });
    assert(!host.deliver(pressEvent("iconf", 3)), "an event for an old revision must be dropped");
    assert(host.deliver(pressEvent("iconf", 5)), "an event for the committed revision must be delivered");
    postMessage({ type: "ui.commit", tree: counterTree("iconf", 6) });
    assert(host.deliver(pressEvent("iconf", 5)), "the previous revision is still deliverable");
    assert(!host.deliver(pressEvent("iconf", 7)), "an event from the future must be dropped");
    assert(!host.deliver({ ...pressEvent("iconf", 6), handlerId: "h9" }), "an unknown handler must be dropped");
    const reasons = host.ignored().map((entry) => entry.reason);
    assert(JSON.stringify(reasons) === '["stale-revision","future-revision","unknown-handler"]', `unexpected drops: ${JSON.stringify(reasons)}`);
    assert(seen.length === 2, `the app must see two events, saw ${String(seen.length)}`);
    off();
  } finally {
    host.dispose();
  }
}

async function timeout(): Promise<void> {
  const host = createMockHost();
  try {
    host.fake("storage.get", () => new Promise<never>(() => undefined));
    const pending = call("storage.get", { key: "k" }, { timeoutMs: 1 });
    host.advance(1);
    await expectCode(pending, "TIMEOUT");
  } finally {
    host.dispose();
  }
}

async function cancellation(): Promise<void> {
  const host = createMockHost();
  try {
    host.fake("storage.get", () => new Promise<never>(() => undefined));
    const pending = call("storage.get", { key: "k" }, { timeoutMs: 0 });
    host.shutdown();
    await expectCode(pending, "CANCELLED");
    await expectCode(call("storage.get", { key: "k" }), "CANCELLED");
  } finally {
    host.dispose();
  }
}

async function quota(): Promise<void> {
  const host = createMockHost();
  try {
    host.fake("storage.get", () => new Promise<never>(() => undefined));
    const inflight = Array.from({ length: MAX_PENDING_CALLS }, () => call("storage.get", { key: "k" }, { timeoutMs: 0 }).catch(() => undefined));
    assert(host.requests().length === MAX_PENDING_CALLS, "the host must see every accepted request");
    await expectCode(call("storage.get", { key: "k" }, { timeoutMs: 0 }), "QUOTA");
    host.shutdown();
    await Promise.all(inflight);
  } finally {
    host.dispose();
  }
}

async function deniedVsUnavailable(): Promise<void> {
  const host = createMockHost();
  try {
    memoryFakes(host);
    host.fake("storage.delete", () => {
      throw Object.assign(new Error("the user denied this app"), { code: "DENIED" });
    });
    await expectCode(call("storage.delete", { key: "k" }), "DENIED");
    // `storage.delete` has a fake; `navigation.openApp` is registered but has none; `bogus.method` is not registered.
    await expectCode(call("navigation.openApp", { appId: "other" }), "UNAVAILABLE", "navigation.openApp");
    await expectCode(call("bogus.method", {}), "UNAVAILABLE", "not in the capability registry");
    const denial = errorFor(host, "DENIED", "storage.delete");
    const unavailable = errorFor(host, "UNAVAILABLE", "navigation.openApp");
    assert(denial !== undefined && unavailable !== undefined, "DENIED and UNAVAILABLE must be reported distinctly");
    if (denial === undefined || unavailable === undefined) return;
    assert(denial.message !== unavailable.message, "the two errors must not share a message");
    assert(denial.details?.["reason"] === undefined || denial.details?.["reason"] === "not-faked", "denial carries its own details");
  } finally {
    host.dispose();
  }
}

async function argumentValidation(): Promise<void> {
  const host = createMockHost();
  try {
    memoryFakes(host);
    await expectCode(call("storage.set", { value: 1 }), "INVALID_ARGUMENT"); // key missing
    await expectCode(call("db.query", { collection: "notes", where: [{ field: "body", op: "?", value: "x" }] }), "INVALID_ARGUMENT");
    await expectCode(call("jobs.submit", { type: "sync", input: null, idempotencyKey: "short" }), "INVALID_ARGUMENT");
  } finally {
    host.dispose();
  }
}

async function memoryCapabilities(): Promise<void> {
  const host = createMockHost({ now: 0 });
  try {
    const state = memoryFakes(host, ["idea: bridge retry"]);
    assert((await call<{ applied: boolean }>("storage.set", { key: "a", value: { n: 1 } })).applied === true, "storage.set must apply");
    assert(
      JSON.stringify(await call("storage.get", { key: "a" })) === '{"found":true,"value":{"n":1}}',
      "storage.get must round-trip",
    );
    await call("db.createCollection", { name: "entries", fields: { id: { type: "string", required: true }, body: { type: "string", required: true } } });
    await call("db.insert", { collection: "entries", record: { id: "1", body: "idea: bridge retry" } });
    const query = await call<{ records: Record<string, unknown>[]; truncated: boolean }>("db.query", {
      collection: "entries",
      where: [{ field: "body", op: "prefix", value: "idea" }],
    });
    assert(query.records.length === 1, "the prefix filter must match the inserted record");
    const submitted = await call<{ id: string }>("jobs.submit", { type: "sync.notes", input: null, idempotencyKey: "conf-key-1" });
    const again = await call<{ duplicate: boolean }>("jobs.submit", { type: "sync.notes", input: null, idempotencyKey: "conf-key-1" });
    assert(again.duplicate === true, "jobs.submit must be idempotent per idempotencyKey");
    assert((await call<{ state: string }>("jobs.cancel", { id: submitted.id })).state === "cancelled", "jobs.cancel must cancel");
    const enqueued = await call<{ id: string }>("outbox.enqueue", { operation: "sync.notes", payload: null, idempotencyKey: "conf-key-1" });
    assert((await call<{ pending: number }>("outbox.status", {})).pending === 1, "one item must be pending");
    assert((await call<{ status: string }>("outbox.retry", { id: enqueued.id })).status === "sending", "retry must resend");
    assert((await call<{ status: string }>("outbox.cancel", { id: enqueued.id })).status === "cancelled", "cancel must cancel");
    assert((await call<{ text?: string }>("voice.dictate", {})).text === "idea: bridge retry", "dictation must follow the script");
    assert((await call<{ cancelled?: boolean }>("voice.dictate", {})).cancelled === true, "an exhausted dictation script reports cancellation");
    assert(
      JSON.stringify(await call("files.write", { path: "notes/2026-02.txt", data: "idea: bridge retry" })) ===
        '{"path":"notes/2026-02.txt","sizeBytes":18,"created":true}',
      "files.write must answer the registry result shape",
    );
    assert((await call<{ data?: string }>("files.read", { path: "notes/2026-02.txt" })).data === "idea: bridge retry", "files.read must round-trip");
    assert(
      JSON.stringify(await call<{ path: string; kind: string }[]>("files.list", { dir: "notes" })) ===
        '[{"path":"notes/2026-02.txt","kind":"file","sizeBytes":18,"modifiedAt":"1970-01-01T00:00:00.000Z"}]',
      "files.list must list the sandbox deterministically",
    );
    assert((await call<{ deleted?: boolean }>("files.remove", { path: "notes/2026-02.txt" })).deleted === true, "files.remove must delete");
    assert((await call<{ deleted?: boolean }>("files.remove", { path: "notes/2026-02.txt" })).deleted === false, "files.remove must be idempotent");
    assert(state.storage.get("a") !== undefined, "the mock storage map must be observable");
    assert(state.files.size === 0, "the mock file sandbox must be observable");
  } finally {
    host.dispose();
  }
}

async function storageQuota(): Promise<void> {
  const host = createMockHost();
  try {
    memoryFakes(host, { storageQuotaBytes: 256 });
    const storage = await call<{ applied?: boolean; sizeBytes?: number }>("storage.set", { key: "big", value: "x".repeat(200) });
    assert(storage.applied === true, "the first write must land inside the quota");
    await expectCode(call("storage.set", { key: "more", value: "y".repeat(200) }), "QUOTA");
    const rolled = call("storage.transaction", {
      ops: [
        { op: "set", key: "small", value: "ok" },
        { op: "set", key: "big2", value: "z".repeat(400) },
      ],
    });
    await expectCode(rolled, "QUOTA");
    assert((await call<{ found: boolean }>("storage.get", { key: "small" })).found === false, "a rolled-back transaction must leave no trace");
  } finally {
    host.dispose();
  }
}

async function dbTransactionRollback(): Promise<void> {
  const host = createMockHost();
  try {
    memoryFakes(host);
    await call("db.createCollection", { name: "entries", fields: { id: { type: "string", required: true }, body: { type: "string", required: true } } });
    await call("db.insert", { collection: "entries", record: { id: "1", body: "first" } });
    await expectCode(
      call("db.transaction", {
        ops: [
          { op: "insert", collection: "entries", record: { id: "2", body: "second" } },
          { op: "update", collection: "entries", id: "missing", patch: { body: "nope" } },
        ],
      }),
      "NOT_FOUND",
    );
    const query = await call<{ records: Record<string, unknown>[] }>("db.query", { collection: "entries" });
    assert(query.records.length === 1, `the batch must roll back, found ${String(query.records.length)} records`);
  } finally {
    host.dispose();
  }
}

/**
 * Run the shared fixtures plus the mock-host bridge scenarios (AC-30, SDK-07).
 * Results are mock evidence only.
 */
export async function runConformance(fixturesDir: string): Promise<ConformanceResult[]> {
  const results = await fixtureResults(fixturesDir);
  results.push(
    await scenario("mock/stale-instance-event-ignored", staleInstance),
    await scenario("mock/stale-revision-events-ignored", staleRevision),
    await scenario("mock/timeout", timeout),
    await scenario("mock/cancellation-on-shutdown", cancellation),
    await scenario(`mock/quota-at-${String(MAX_PENDING_CALLS + 1)}-pending`, quota),
    await scenario("mock/denied-vs-unavailable", deniedVsUnavailable),
    await scenario("mock/argument-validation", argumentValidation),
    await scenario("mock/memory-capabilities", memoryCapabilities),
    await scenario("mock/storage-quota", storageQuota),
    await scenario("mock/db-transaction-rollback", dbTransactionRollback),
  );
  return results;
}

export function formatConformance(results: ConformanceResult[]): string {
  const lines = results.map((result) => `${result.passed ? "PASS" : "FAIL"}\t${result.id}\t${result.detail}`);
  const passed = results.filter((result) => result.passed).length;
  lines.push(`Summary: ${String(passed)}/${String(results.length)} passed (mock evidence)`);
  return lines.join("\n");
}
