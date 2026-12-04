/**
 * Mock host for the guest↔host bridge (§6.1, SDK-04): installs
 * `globalThis.__smushHost`, captures every guest message, and answers bridge
 * requests through `globalThis.__smushGuest.receive` using @smush/runtime's
 * real `installGuest`/`receive` — the same entry points the browser preview and
 * the native hosts drive.
 */
import { __testing, installGuest, receive } from "@smush/runtime";
import type { GuestMessage } from "@smush/runtime";
import type { BridgeRequest } from "@smush/protocol";
import type { HostMessage } from "@smush/runtime";

export interface MockError {
  code: string;
  message: string;
  retryable: boolean;
  details?: Record<string, unknown>;
}

export interface MockHostOptions {
  /** Answer requests as they arrive (default true). */
  auto?: boolean;
  /** Result value per method id; unlisted methods echo `{ ok: true }`. */
  results?: Record<string, unknown>;
  /** Wire error per method id; wins over results. */
  errors?: Record<string, MockError>;
}

export interface MockHost {
  /** Guest→host messages captured, in order. */
  messages(): GuestMessage[];
  /** Bridge request payloads captured, in order. */
  requests(): BridgeRequest[];
  /** Latest bridge request (throws when nothing was posted yet). */
  lastRequest(): BridgeRequest;
  /** Number of requests actually handed to `__smushHost.post`. */
  delivered(): number;
  /** Manually answer one request with a result. */
  respond(requestId: string, result: unknown): void;
  /** Manually answer one request with a wire error. */
  respondError(requestId: string, error: MockError): void;
  /** Answer every unanswered request with the configured/default response. */
  flush(): void;
  /** Restore runtime and global state so tests stay independent. */
  dispose(): void;
}

const CLOCK_START = 1_700_000_000_000;

/** Default success result per capability id, for tests that do not care. */
export function defaultResultFor(method: string): unknown {
  switch (method) {
    case "device.info":
      return { platform: "preview", screenClass: "compact", runtimeVersion: "0.1.0", sdkVersion: "0.1.0", locale: "en-US" };
    case "device.capabilities":
      return { targets: ["watchos", "preview"], protocolVersion: 1 };
    case "capabilities.describe":
      return { id: method, version: 1, grant: null, targets: ["preview"], location: "preview", interaction: "query", offline: "works", timeoutMs: 5000, sensitive: false, idempotent: true, description: "stub", errors: [] };
    case "capabilities.status":
      return { id: method, state: "available", grant: "granted", reason: null };
    case "config.get":
      return { values: { theme: "dark" }, aliases: {} };
    case "ui.alert":
      return { index: 0, label: "OK", dismissed: false };
    case "ui.toast":
      return { shown: true };
    case "navigation.push":
    case "navigation.replace":
    case "navigation.pop":
    case "navigation.openApp":
      return { ok: true };
    case "apps.listInstalled":
      return [{ appId: "com.example.emergency", name: "Emergency", generation: 3 }];
    case "storage.get":
      return { found: true, value: { count: 3 } };
    case "storage.set":
    case "storage.delete":
      return { ok: true };
    case "storage.keys":
      return { keys: ["entries:v1"], truncated: false };
    case "storage.transaction":
      return { ok: true };
    // Registry-shaped (protocol/capabilities/db.json): `db.collections` is a top-level array,
    // createCollection answers {name,created,version}, update/delete echo the id, and
    // transaction answers {applied,count}. A mock that invents `{ok:true}` shapes lets a
    // future conformance case go green against results the hosts must reject (AC-30).
    case "db.collections":
      return [
        {
          name: "entries",
          primaryKey: "id",
          fields: [
            { name: "id", type: "string", indexed: false, required: true },
            { name: "body", type: "string", indexed: false, required: true },
          ],
          recordCount: 1,
        },
      ];
    case "db.createCollection":
      return { name: "entries", created: true, version: 1 };
    case "db.query":
      return { records: [{ id: "9a1b", body: "idea" }], truncated: false };
    case "db.insert":
      return { id: "9a1b", created: true };
    case "db.update":
      return { id: "9a1b", updated: true };
    case "db.delete":
      return { id: "9a1b", deleted: true };
    case "db.transaction":
      return { applied: true, count: 2 };
    case "files.read":
      return { path: "notes/a.txt", encoding: "utf8", data: "hello", sizeBytes: 5 };
    case "files.write":
    case "files.remove":
      return { ok: true };
    case "files.list":
      return [{ path: "notes/a.txt", kind: "file", sizeBytes: 5 }];
    case "voice.dictate":
      return { cancelled: false, text: "capture this", source: "native" };
    case "voice.record":
      return { cancelled: false, handle: "rec_7f3a91c4", durationMs: 1200, bytes: 2048 };
    case "voice.transcribe":
      return { text: "capture this" };
    case "connections.list":
      return [{ alias: "weather", name: "Weather", kind: "http" }];
    case "connections.request":
    case "backend.request":
      return { status: 200, body: { ok: true } };
    case "jobs.submit":
      return { id: "job-1", state: "queued_local" };
    case "jobs.get":
      return { id: "job-1", type: "entries.summarize", state: "running", attempts: 1, createdAt: "2026-02-03T10:00:00Z" };
    case "jobs.list":
      return { items: [{ id: "job-1", type: "entries.summarize", state: "succeeded" }] };
    case "jobs.cancel":
      return { ok: true };
    case "ai.chat":
      return { content: "sure", model: "fake-chat-1", finishReason: "stop" };
    case "ai.models":
      return [{ alias: "fast", capabilities: ["chat"] }];
    case "outbox.enqueue":
      return { id: "ob-1", state: "queued_local" };
    case "outbox.status":
      return { items: [], pending: 0 };
    case "outbox.retry":
    case "outbox.cancel":
      return { ok: true };
    case "haptics.play":
      return { ok: true };
    case "notifications.request":
      return { scheduled: true };
    case "notifications.permission":
      return { state: "granted" };
    case "permissions.status":
      return { capability: "voice", state: "granted" };
    case "permissions.request":
      return { capability: "voice", state: "granted" };
    case "log.debug":
    case "log.info":
    case "log.warn":
    case "log.error":
      return { accepted: true };
    default:
      return { ok: true };
  }
}

/** Install the mock host; `dispose()` (or __testing.resetForTests) unwinds it. */
export function createMockHost(options: MockHostOptions = {}): MockHost {
  const auto = options.auto ?? true;
  const captured: GuestMessage[] = [];
  const answered = new Set<string>();
  let delivered = 0;

  installGuest();
  (globalThis as Record<string, unknown>).__smushHost = {
    post(raw: string): void {
      delivered += 1;
      const message = JSON.parse(raw) as GuestMessage;
      captured.push(message);
      if (message.type !== "bridge.request") return;
      const request = message.request;
      if (answered.has(request.requestId)) return;
      const error = options.errors?.[request.method];
      if (error) {
        send({ v: 1, requestId: request.requestId, ok: false, error });
        answered.add(request.requestId);
        return;
      }
      if (!auto) return;
      const result = options.results && request.method in options.results ? options.results[request.method] : defaultResultFor(request.method);
      send({ v: 1, requestId: request.requestId, ok: true, result });
      answered.add(request.requestId);
    },
    now(): number {
      return CLOCK_START;
    },
  };

  function send(response: unknown): void {
    const message: HostMessage = { type: "bridge.response", response: response as never };
    receive(JSON.stringify(message));
  }

  function requestAt(index?: number): BridgeRequest {
    const requests = captured
      .filter((m) => m.type === "bridge.request")
      .map((m) => (m as { request: BridgeRequest }).request);
    if (requests.length === 0) throw new Error("mockHost: no bridge request was posted");
    return index === undefined ? requests[requests.length - 1]! : requests[index]!;
  }

  return {
    messages: () => captured.slice(),
    requests: () =>
      captured
        .filter((m) => m.type === "bridge.request")
        .map((m) => (m as { request: BridgeRequest }).request),
    lastRequest: () => requestAt(),
    delivered: () => delivered,
    respond(requestId, result) {
      send({ v: 1, requestId, ok: true, result });
      answered.add(requestId);
    },
    respondError(requestId, error) {
      send({ v: 1, requestId, ok: false, error });
      answered.add(requestId);
    },
    flush() {
      for (const request of requestList()) {
        if (answered.has(request.requestId)) continue;
        const error = options.errors?.[request.method];
        if (error) send({ v: 1, requestId: request.requestId, ok: false, error });
        else send({ v: 1, requestId: request.requestId, ok: true, result: defaultResultFor(request.method) });
        answered.add(request.requestId);
      }
    },
    dispose() {
      __testing.resetForTests();
      delete (globalThis as Record<string, unknown>).__smushHost;
    },
  };

  function requestList(): BridgeRequest[] {
    return captured
      .filter((m) => m.type === "bridge.request")
      .map((m) => (m as { request: BridgeRequest }).request);
  }
}

/** Flush the microtask queue so an awaited invoke() has actually posted. */
export async function settled(times = 8): Promise<void> {
  for (let i = 0; i < times; i += 1) await Promise.resolve();
}
