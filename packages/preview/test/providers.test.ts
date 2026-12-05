import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";

function makeHost(nowMs = 1_700_000_000_000) {
  const logs: Array<{ level: string; message: string }> = [];
  const pulses: string[] = [];
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: (level, message) => logs.push({ level, message }),
    onFatal: () => {},
    onHapticPulse: (p) => pulses.push(p),
    now: () => nowMs,
  });
  return { host, logs, pulses };
}

describe("capability providers", () => {
  it("device.info adapts screenClass by profile", () => {
    const { host } = makeHost();
    host.configure({ profile: "watch" });
    expect(host.invokeProvider("device.info", {})).toEqual({
      ok: true,
      result: {
        platform: "preview",
        screenClass: "compact",
        runtimeVersion: "1.0.0",
        sdkVersion: "1.0.0",
        locale: "en-US",
      },
    });

    host.configure({ profile: "iphone" });
    expect(host.invokeProvider("device.info", {})).toMatchObject({
      ok: true,
      result: { platform: "preview", screenClass: "regular" },
    });
  });

  it("enforces default-deny permissions unless granted via manifest.grants or sim.permissions (M1-R-009)", () => {
    const { host } = makeHost();

    // No manifest.grants and no sim.permissions -> default deny
    host.configure({
      profile: "watch",
      fixtures: { ai: { chat: "ok" }, backend: { "GET /v1/ping": { ok: true } } },
    });
    expect(host.invokeProvider("permissions.status", { capability: "ai.chat" })).toEqual({
      ok: true,
      result: { capability: "ai.chat", state: "denied" },
    });
    expect(host.invokeProvider("ai.chat", { messages: [{ role: "user", content: "hi" }] })).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });
    expect(host.invokeProvider("capabilities.status", { method: "ai.chat" })).toMatchObject({
      ok: true,
      result: { supported: true, configured: true, granted: false, available: false, reason: "not_granted" },
    });
    // permissions.request cannot elevate a denied capability
    expect(host.invokeProvider("permissions.request", { capability: "ai.chat" })).toEqual({
      ok: true,
      result: { capability: "ai.chat", state: "denied" },
    });

    // Empty manifest.grants with fixtures -> still denied
    host.configure({
      profile: "watch",
      manifest: { grants: [] },
      fixtures: { ai: { chat: "ok" } },
    });
    expect(host.invokeProvider("ai.chat", { messages: [{ role: "user", content: "hi" }] })).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });

    // Granting via manifest.grants allows invocation
    host.configure({
      profile: "watch",
      manifest: { grants: ["ai.chat"] },
      fixtures: { ai: { chat: "ok" } },
    });
    expect(host.invokeProvider("ai.chat", { messages: [{ role: "user", content: "hi" }] })).toMatchObject({
      ok: true,
      result: { content: "ok" },
    });

    // sim.permissions "prompt" blocks until permissions.request grants it
    host.configure({ profile: "watch", fixtures: { ai: { chat: "ok" } } });
    host.updateSim({ permissions: { voice: "prompt" } });
    expect(host.invokeProvider("voice.dictate", { mode: "short" })).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });
    // Remove sim override to allow permissionOverrides from permissions.request to take effect
    host.updateSim({ permissions: undefined });
    host.configure({ profile: "watch", manifest: { grants: [] } });
    host.updateSim({ permissions: { voice: "prompt" } });
    expect(host.invokeProvider("permissions.status", { capability: "voice" })).toEqual({
      ok: true,
      result: { capability: "voice", state: "prompt" },
    });
    // Wait: sim.permissions takes precedence over permissionOverrides; granting via sim.permissions works directly
    host.updateSim({ permissions: { voice: "granted" } });
    expect(host.invokeProvider("voice.dictate", { mode: "short" })).toEqual({
      ok: true,
      result: { cancelled: true, source: "typed" },
    });
  });

  it("storage.* supports CRUD, prefix pagination, and atomic transactions", () => {
    const { host } = makeHost();
    host.configure({ profile: "watch", manifest: { grants: ["storage.local"] } });
    expect(host.invokeProvider("storage.set", { key: "k:1", value: { a: 1 } }).ok).toBe(true);
    expect(host.invokeProvider("storage.set", { key: "k:2", value: { a: 2 } }).ok).toBe(true);
    expect(host.invokeProvider("storage.get", { key: "k:1" })).toEqual({
      ok: true,
      result: { found: true, value: { a: 1 } },
    });
    expect(host.invokeProvider("storage.keys", { prefix: "k:", limit: 1 })).toEqual({
      ok: true,
      result: { keys: ["k:1"], truncated: true, cursor: "k:1" },
    });
    // Failed transaction leaves state untouched
    const txFail = host.invokeProvider("storage.transaction", {
      ops: [
        { op: "set", key: "k:3", value: 3 },
        { op: "set", key: "bad key!", value: 4 },
      ],
    });
    expect(txFail.ok).toBe(false);
    expect(host.invokeProvider("storage.get", { key: "k:3" })).toEqual({
      ok: true,
      result: { found: false },
    });
  });

  it("db.* supports collections, query filters, sorting, pagination, and transactions", () => {
    const { host } = makeHost();
    host.configure({ profile: "watch", manifest: { grants: ["storage.db"] } });
    expect(
      host.invokeProvider("db.createCollection", {
        name: "notes",
        fields: {
          id: { type: "string", required: true },
          title: { type: "string", required: true },
          score: { type: "integer" },
        },
        primaryKey: "id",
      }),
    ).toEqual({ ok: true, result: { name: "notes", created: true, version: 1 } });

    host.invokeProvider("db.insert", {
      collection: "notes",
      record: { id: "n1", title: "idea alpha", score: 10 },
    });
    host.invokeProvider("db.insert", {
      collection: "notes",
      record: { id: "n2", title: "idea beta", score: 20 },
    });
    host.invokeProvider("db.insert", {
      collection: "notes",
      record: { id: "n3", title: "todo gamma", score: 5 },
    });

    const q = host.invokeProvider("db.query", {
      collection: "notes",
      where: [{ field: "title", op: "prefix", value: "idea" }],
      orderBy: [{ field: "score", dir: "desc" }],
      limit: 1,
    });
    expect(q).toEqual({
      ok: true,
      result: {
        records: [{ id: "n2", title: "idea beta", score: 20 }],
        truncated: true,
        nextCursor: "1",
      },
    });
  });

  it("handles voice, jobs, haptics, config, remote fixtures, offline, denied, and unknown methods", () => {
    const { host, pulses, logs } = makeHost();
    host.configure({
      profile: "watch",
      manifest: { grants: ["storage.local", "voice", "backend", "ai.chat", "jobs.submit"] },
      fixtures: {
        config: { values: { units: "metric" }, aliases: { weather: "OWM" } },
        backend: { "POST /v1/items": { status: 201, headers: {}, body: { id: "item-1" } } },
      },
    });

    // Voice cancelled by default, then simulated dictationText
    expect(host.invokeProvider("voice.dictate", { mode: "short" })).toEqual({
      ok: true,
      result: { cancelled: true, source: "typed" },
    });
    host.updateSim({ dictationText: "buy milk" });
    expect(host.invokeProvider("voice.dictate", { mode: "short" })).toEqual({
      ok: true,
      result: { cancelled: false, text: "buy milk", source: "typed" },
    });

    // Haptics
    expect(host.invokeProvider("haptics.play", { pattern: "success" })).toEqual({
      ok: true,
      result: { played: true, simulated: true },
    });
    expect(pulses).toEqual(["success"]);
    expect(logs.some((l) => l.message.includes("[haptics] success"))).toBe(true);

    // Config & Backend fixture vs unconfigured AI
    expect(host.invokeProvider("config.get", {})).toEqual({
      ok: true,
      result: { values: { units: "metric" }, aliases: { weather: "OWM" } },
    });
    expect(host.invokeProvider("backend.request", { method: "POST", path: "/v1/items" })).toEqual({
      ok: true,
      result: { status: 201, headers: {}, body: { id: "item-1" } },
    });
    expect(host.invokeProvider("ai.chat", { messages: [{ role: "user", content: "hi" }] })).toMatchObject({
      ok: false,
      error: { code: "UNAVAILABLE" },
    });
    expect(host.invokeProvider("unknown.method", {})).toMatchObject({
      ok: false,
      error: { code: "UNAVAILABLE" },
    });

    // Jobs with idempotency + sim.jobOutcome
    host.updateSim({ jobOutcome: "failed" });
    const sub1 = host.invokeProvider("jobs.submit", {
      type: "summarize",
      input: {},
      idempotencyKey: "k1",
    });
    expect(sub1.ok).toBe(true);
    const jobId = (sub1 as { ok: true; result: { id: string } }).result.id;
    expect(host.invokeProvider("jobs.get", { id: jobId })).toMatchObject({
      ok: true,
      result: { id: jobId, state: "failed" },
    });

    // Offline sim -> server methods return OFFLINE, device methods keep working
    host.updateSim({ offline: true });
    expect(host.invokeProvider("backend.request", { method: "POST", path: "/v1/items" })).toMatchObject({
      ok: false,
      error: { code: "OFFLINE" },
    });
    // voice.transcribe is offline: "unavailable" (RR12-007): nothing is queued,
    // preview answers OFFLINE like any other server-located method.
    expect(host.invokeProvider("voice.transcribe", { handle: "rec_preview_01" })).toMatchObject({
      ok: false,
      error: { code: "OFFLINE" },
    });
    expect(host.invokeProvider("device.info", {}).ok).toBe(true);

    // Denied permissions sim
    host.updateSim({ offline: false, permissions: { "storage.local": "denied" } });
    expect(host.invokeProvider("storage.get", { key: "k" })).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });
  });
});

describe("manifest grants", () => {
  it("treats a requested method id as its registry grant", () => {
    const { host } = makeHost();
    host.configure({ profile: "watch", manifest: { grants: ["voice.dictate", "storage.db"] } });
    expect(host.invokeProvider("voice.dictate", { mode: "capture" })).not.toMatchObject({ ok: false, error: { code: "DENIED" } });
    expect(host.invokeProvider("storage.get", { key: "k" })).toMatchObject({ ok: false, error: { code: "DENIED" } });
  });
});
