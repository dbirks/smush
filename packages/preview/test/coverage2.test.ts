/**
 * Coverage round 2 for @smush/preview. The first round (test/*.test.ts) drives the capability
 * providers through `PreviewHost.invokeProvider` and the frame through jsdom/Playwright; the
 * modules below are reached only *through* those paths and are untested as units:
 * `host.ts` bridge framing and the log ring, `providers/{log,jobs,navigation,outbox,quota}`
 * internals, `render/chrome.ts`, `isSafeImageUri`, `embed.ts` URL/error helpers and `vm.ts`
 * per-profile budgets. Registry bounds are read from `protocol/capabilities/*.json`, the same way
 * test/outbox.test.ts and test/log.test.ts do it. Unit tests only: nothing here touches
 * `vendor/` or the `e2e/` Playwright specs (W-02, W-03, J-01, J-02, K-03, M1-R-009).
 */

import { readdirSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { JSDOM } from "jsdom";
import { MAX_LOG_RING, PreviewHost } from "../src/host.js";
import { createProviderRegistry } from "../src/providers/index.js";
import {
  assertJsonSafeAndSized,
  isPlainObject as msgIsPlainObject,
  parseGuestToHostMessage,
  validateSimSettings,
  validateUiEvent,
} from "../src/protocol/messages.js";
import {
  MAX_LOG_DATA_BYTES,
  MAX_LOG_MESSAGE_BYTES,
  MAX_LOGS_PER_MINUTE,
  createLogLimiter,
  isPlainObject,
  rejectUnexpectedKeys,
  validateJsonValue,
} from "../src/providers/log.js";
import { createJobQueue } from "../src/providers/jobs.js";
import { MAX_STACK_DEPTH, createNavigationStack } from "../src/providers/navigation.js";
import { createOutboxStore, type OutboxRecord } from "../src/providers/outbox.js";
import { SHARED_BUDGET_BYTES, createQuotaAccountant } from "../src/providers/quota.js";
import {
  BANNER_ACCESSIBLE_NAME,
  BANNER_TEXT,
  BANNER_TEXT_WATCH,
  WATCH_CHROME_MAX_HEIGHT_PX,
  applyBannerProfile,
  createBanner,
} from "../src/render/chrome.js";
import { isSafeImageUri } from "../src/render/renderer.js";
import { PreviewDebugError, buildPreviewUrl } from "../src/embed.js";
import {
  ENGINE_ABORT_ERROR_MESSAGE,
  EVAL_SLICE_MS,
  EXECUTION_SLICE_MS,
  INTERRUPT_ERROR_MESSAGE,
  MAX_PENDING_TIMERS,
  MAX_STACK_SIZE,
  PHONE_MEMORY_LIMIT,
  WATCH_MEMORY_LIMIT,
  defaultLimitsForProfile,
  isEngineAbort,
} from "../src/vm.js";
import type { HostToGuestMessage, LogLevel } from "../src/protocol/types.js";
import type { BannerAnchors } from "../src/render/chrome.js";

const registryLimits = (file: string, methodId: string): Record<string, number> => {
  const doc = JSON.parse(
    readFileSync(new URL(`../../../protocol/capabilities/${file}`, import.meta.url), "utf8"),
  ) as { methods: Array<{ id: string; limits?: Record<string, number> }> };
  const meta = doc.methods.find((m) => m.id === methodId);
  if (!meta?.["limits"]) throw new Error(`no limits on ${methodId}`);
  return meta["limits"];
};

function makeHost(startMs = 1_700_000_000_000) {
  let nowMs = startMs;
  const delivered: string[] = [];
  const logs: Array<{ level: LogLevel; message: string }> = [];
  const invalid: string[] = [];
  const trees: unknown[] = [];
  const fatals: string[] = [];
  const host = new PreviewHost({
    deliverToGuest: (json) => delivered.push(json),
    onTree: (tree) => trees.push(tree),
    onInvalidTree: (err) => invalid.push(err),
    onLog: (level, message) => logs.push({ level, message }),
    onFatal: (message) => fatals.push(message),
    now: () => nowMs,
  });
  host.configure({ profile: "watch" });
  return {
    host,
    delivered,
    logs,
    invalid,
    trees,
    fatals,
    advance: (ms: number) => {
      nowMs += ms;
    },
  };
}

const screenNode = (props: Record<string, unknown> = {}, children: unknown[] = []) => ({
  id: "scr",
  type: "Screen",
  props,
  children,
});

function commitWatchTree(host: PreviewHost, instanceId = "inst-c2", revision = 1, root = screenNode()): void {
  host.handleGuestMessage(
    JSON.stringify({ type: "ui.commit", protocol: 1, instanceId, revision, root }),
  );
}

describe("PreviewHost bridge framing (host.ts, §6.1 wire)", () => {
  it("wraps every provider answer in a bridge.response with the body duplicated under `response`", () => {
    const { host, delivered } = makeHost();
    host.handleGuestMessage(
      JSON.stringify({
        type: "bridge.request",
        v: 1,
        requestId: "r1",
        method: "device.info",
        methodVersion: 1,
        args: {},
      }),
    );
    expect(delivered).toHaveLength(1);
    const msg = JSON.parse(delivered[0]!) as Record<string, unknown>;
    const body = msg["response"] as Record<string, unknown>;
    expect(msg["type"]).toBe("bridge.response");
    // The same body is flattened onto the envelope and nested under `response` (host.ts).
    for (const key of ["v", "requestId", "ok", "result"]) {
      expect(msg[key]).toEqual(body[key]);
    }
    expect(body["result"]).toMatchObject({ platform: "preview", screenClass: "compact" });
  });

  it("accepts the nested `request` envelope and answers errors in the same frame", () => {
    const { host, delivered } = makeHost();
    const request = (over: Record<string, unknown>) =>
      host.handleGuestMessage(
        JSON.stringify({ type: "bridge.request", request: { v: 1, requestId: "r2", methodVersion: 1, args: {}, ...over } }),
      );
    request({ method: "nope.nope" });
    request({ method: "device.info", methodVersion: 2 });
    request({ method: "storage.get", args: { key: "k" } });
    const bodies = delivered.map((j) => JSON.parse(j) as Record<string, unknown>);
    expect(bodies[0]).toMatchObject({ ok: false, error: { code: "UNAVAILABLE", retryable: false } });
    expect(bodies[1]).toMatchObject({ ok: false, error: { code: "INCOMPATIBLE" } });
    expect(bodies[1]?.["error"]).toMatchObject({ message: "Method 'device.info' requires version 1, got 2" });
    // storage.get is grant-gated: an ungranted session answers DENIED, never a result.
    expect(bodies[2]).toMatchObject({ ok: false, error: { code: "DENIED" } });
    for (const body of bodies) expect(body["requestId"]).toBe("r2");
  });

  it("rejects undecodable or malformed guest messages with an error log and no provider call", () => {
    const { host, trees, invalid } = makeHost();
    const junk: unknown[] = ["{not json", "[1,2]", '"a string"', 42, { type: "nope" }, { type: "log", level: "verbose", message: "x" }];
    for (const value of junk) host.handleGuestMessage(JSON.stringify(value) as string);
    expect(trees).toEqual([]);
    expect(invalid).toEqual([]);
    const ring = host.getLogs();
    expect(ring).toHaveLength(junk.length);
    for (const entry of ring) {
      expect(entry.level).toBe("error");
      expect(entry.message.startsWith("Invalid guest message: ")).toBe(true);
    }
    // The oversized message is rejected on the byte count before parsing.
    const big = JSON.stringify({ type: "log", level: "info", message: "x".repeat(1024 * 1024 + 32) });
    host.handleGuestMessage(big);
    expect(host.getLogs(1)[0]?.message).toContain("exceeds limit");
  });

  it("keeps guest log lines: level coerced, data appended, whole line cut at 8192 chars", () => {
    const { host, logs } = makeHost();
    host.handleGuestMessage(JSON.stringify({ type: "log", level: "warn", message: "careful" }));
    expect(logs.at(-1)).toEqual({ level: "warn", message: "careful" });
    host.handleGuestMessage(JSON.stringify({ type: "log", level: "info", message: "state", data: { a: 1 } }));
    expect(host.getLogs(1)[0]?.message).toBe('state {"a":1}');

    host.handleGuestMessage(
      JSON.stringify({ type: "log", level: "error", message: "m".repeat(9000), data: { keep: "me" } }),
    );
    const cut = host.getLogs(1)[0]!;
    expect(cut.message).toHaveLength(8192);
    expect(cut.message).toBe("m".repeat(8192)); // the data suffix is what gets lost
    expect(cut.level).toBe("error");
  });

  it("logs a fatal with its stack but hands onFatal only the message", () => {
    const { host, fatals, logs } = makeHost();
    host.handleGuestMessage(JSON.stringify({ type: "fatal", message: "boom", stack: "at a\nat b" }));
    expect(fatals).toEqual(["boom"]);
    expect(logs.at(-1)).toEqual({ level: "error", message: "boom\nat a\nat b" });
    host.handleGuestMessage(JSON.stringify({ type: "fatal", message: "no stack" }));
    expect(logs.at(-1)?.message).toBe("no stack");
    host.handleGuestMessage(JSON.stringify({ type: "ready", entryKind: "react" }));
    expect(logs.at(-1)).toEqual({ level: "info", message: "Guest ready (react)" });
    host.handleGuestMessage(JSON.stringify({ type: "ready" }));
    expect(logs.at(-1)?.message).toBe("Guest ready (script)");
  });

  it("numbers log entries monotonically, stamps them from the host clock and rings at 500", () => {
    const { host, advance } = makeHost(1_700_000_000_000);
    host.addLog("debug", "first");
    advance(1_000);
    host.addLog("error", "second");
    const ring = host.getLogs();
    expect(ring.map((e) => e.seq)).toEqual([1, 2]);
    expect(ring.map((e) => e.ts)).toEqual(["2023-11-14T22:13:20.000Z", "2023-11-14T22:13:21.000Z"]);
    // seq keeps counting past the eviction point.
    for (let i = 0; i < MAX_LOG_RING + 5; i += 1) host.addLog("info", `n${i}`);
    const bounded = host.getLogs();
    expect(bounded).toHaveLength(MAX_LOG_RING);
    expect(bounded[0]?.message).toBe("n5");
    expect(bounded.at(-1)?.seq).toBe(MAX_LOG_RING + 7);
  });

  it("clamps getLogs() limits: 0, negative and over-cap all stay inside the ring", () => {
    const { host } = makeHost();
    host.addLog("info", "a");
    host.addLog("info", "b");
    host.addLog("info", "c");
    expect(host.getLogs(0)).toEqual([]);
    expect(host.getLogs(-3)).toEqual([]);
    expect(host.getLogs(1).map((e) => e.message)).toEqual(["c"]);
    expect(host.getLogs(2).map((e) => e.message)).toEqual(["b", "c"]);
    expect(host.getLogs(10_000)).toHaveLength(3);
    // The default is the full ring, and the callback sees the same entries.
    expect(host.getLogs().map((e) => e.message)).toEqual(["a", "b", "c"]);
  });

  it("tracks the session's instance and revision, rejecting older, equal and foreign commits", () => {
    const { host, trees, invalid } = makeHost();
    commitWatchTree(host, "inst-a", 1);
    expect(trees).toHaveLength(1);
    commitWatchTree(host, "inst-a", 1); // equal revision
    commitWatchTree(host, "inst-a", 0); // older revision
    commitWatchTree(host, "inst-b", 9); // foreign instance
    expect(trees).toHaveLength(1);
    expect(invalid).toEqual([]);
    expect(host.getLogs().map((e) => e.message)).toEqual([
      "Rejected stale or foreign UI commit",
      "Rejected stale or foreign UI commit",
      "Rejected stale or foreign UI commit",
    ]);
    // A higher revision from the same instance is accepted.
    commitWatchTree(host, "inst-a", 2);
    expect(trees).toHaveLength(2);
    expect(host.getCurrentTree()?.revision).toBe(2);
  });

  it("reports an invalid tree to onInvalidTree with its validation code and keeps no tree", () => {
    const { host, trees, invalid, logs } = makeHost();
    host.handleGuestMessage(
      JSON.stringify({ type: "ui.commit", protocol: 1, instanceId: "i", revision: 1, root: screenNode({}, [{ id: "x", type: "Nope", props: {}, children: [] }]) }),
    );
    expect(trees).toEqual([]);
    expect(invalid).toHaveLength(1);
    expect(invalid[0]).toContain("UNKNOWN_NODE_TYPE");
    expect(logs.at(-1)).toEqual({ level: "error", message: invalid[0] });
    // The profile's own bound is what refuses the second commit: 100 x 4 KiB of text is
    // well inside the node budget but over the watch tree's 256 KiB size limit.
    const fat = screenNode({ title: "x" }, [
      {
        id: "kids",
        type: "VStack",
        props: {},
        children: Array.from({ length: 100 }, (_, i) => ({
          id: `t${String(i)}`,
          type: "Text",
          props: { text: "y".repeat(4000) },
          children: [],
        })),
      },
    ]);
    host.handleGuestMessage(JSON.stringify({ type: "ui.commit", protocol: 1, instanceId: "i", revision: 2, root: fat }));
    expect(invalid).toHaveLength(2);
    expect(invalid[1]).toContain("PAYLOAD_TOO_LARGE");
    expect(host.getCurrentTree()).toBeNull();
    // The same tree is fine on the phone profile, so the refusal is the profile bound.
    host.configure({ profile: "iphone" });
    host.handleGuestMessage(JSON.stringify({ type: "ui.commit", protocol: 1, instanceId: "i", revision: 1, root: fat }));
    expect(trees).toHaveLength(1);
  });

  it("drops the instance binding and provider state on reconfigure and resetSession", () => {
    const { host, trees } = makeHost();
    host.configure({ profile: "watch", manifest: { grants: ["storage.local"] } });
    expect(host.invokeProvider("storage.set", { key: "k", value: 1 }).ok).toBe(true);
    // The same session may now commit from a different instance id at revision 1.
    commitWatchTree(host, "inst-new", 1);
    expect(trees).toHaveLength(1);

    host.resetSession();
    commitWatchTree(host, "inst-new", 1);
    expect(trees).toHaveLength(2);

    host.configure({ profile: "watch", manifest: { grants: [] } });
    expect(host.invokeProvider("storage.get", { key: "k" })).toMatchObject({ ok: false, error: { code: "DENIED" } });
  });

  it("dispatches ui events and lifecycle phases in the host->guest shapes", () => {
    const { host, delivered } = makeHost();
    host.dispatchUiEvent({ instanceId: "i1", revision: 3, nodeId: "n", eventType: "toggle", handlerId: "h7", payload: { value: true } });
    host.dispatchLifecycle("suspend");
    const event = JSON.parse(delivered[0]!) as HostToGuestMessage & Record<string, unknown>;
    expect(event["type"]).toBe("ui.event");
    expect(event["event"]).toEqual({
      instanceId: "i1",
      revision: 3,
      nodeId: "n",
      eventType: "toggle",
      handlerId: "h7",
      payload: { value: true },
    });
    // Flattened beside the nested copy so a host that reads either shape works.
    expect(event["nodeId"]).toBe("n");
    expect(JSON.parse(delivered[1]!)).toEqual({ type: "lifecycle", phase: "suspend" });
  });
});

describe("frame message validators (protocol/messages.ts, M1-R-004 wire guards)", () => {
  const event = (over: Record<string, unknown> = {}) => ({
    instanceId: "inst-1",
    revision: 1,
    nodeId: "n1",
    eventType: "press",
    handlerId: "h12",
    ...over,
  });

  it("validateUiEvent accepts the six event types and the opaque handler token shape only", () => {
    for (const eventType of ["press", "change", "submit", "toggle", "dismiss", "endReached"]) {
      expect(validateUiEvent(event({ eventType })), eventType).toBe(true);
    }
    expect(validateUiEvent(event({ eventType: "click" }))).toBe(false);
    expect(validateUiEvent(event({ eventType: "Press" }))).toBe(false);
    for (const handlerId of ["h1", "h0", "h999999999999999"]) {
      expect(validateUiEvent(event({ handlerId })), handlerId).toBe(true);
    }
    // 15 digits is the budget; more, or any other shape, is not a token.
    expect(validateUiEvent(event({ handlerId: "h1234567890123456" }))).toBe(false);
    expect(validateUiEvent(event({ handlerId: "h12345678901234567890123456789" }))).toBe(false);
    for (const handlerId of ["h", "", "1", "H1", "hx", "h 1", "h1x", "h-1", "h1.2"]) {
      expect(validateUiEvent(event({ handlerId })), handlerId).toBe(false);
    }
  });

  it("validateUiEvent bounds ids, revision and the payload", () => {
    expect(validateUiEvent(event({ instanceId: "x".repeat(64) }))).toBe(true);
    expect(validateUiEvent(event({ instanceId: "x".repeat(65) }))).toBe(false);
    expect(validateUiEvent(event({ instanceId: "" }))).toBe(false);
    expect(validateUiEvent(event({ instanceId: 1 }))).toBe(false);
    expect(validateUiEvent(event({ nodeId: "x".repeat(64) }))).toBe(true);
    expect(validateUiEvent(event({ nodeId: "" }))).toBe(false);
    expect(validateUiEvent(event({ revision: 0 }))).toBe(true);
    expect(validateUiEvent(event({ revision: 9_007_199_254_740_993 }))).toBe(true); // no safety check
    expect(validateUiEvent(event({ revision: -1 }))).toBe(false);
    expect(validateUiEvent(event({ revision: 1.5 }))).toBe(false);
    expect(validateUiEvent(event({ revision: "1" }))).toBe(false);
    expect(validateUiEvent({ ...event(), extra: 1 })).toBe(false);
    expect(validateUiEvent(event({ payload: { value: "s" } }))).toBe(true);
    expect(validateUiEvent(event({ payload: { value: "x".repeat(4096) } }))).toBe(true);
    expect(validateUiEvent(event({ payload: { value: "x".repeat(4097) } }))).toBe(false);
    expect(validateUiEvent(event({ payload: { value: 1.5 } }))).toBe(true);
    expect(validateUiEvent(event({ payload: { value: Number.NaN } }))).toBe(false);
    expect(validateUiEvent(event({ payload: { value: true } }))).toBe(true);
    // Payload carries `value` alone: no extra key, no nested object, no null.
    expect(validateUiEvent(event({ payload: { value: 1, extra: 2 } }))).toBe(false);
    expect(validateUiEvent(event({ payload: { text: "x" } }))).toBe(false);
    expect(validateUiEvent(event({ payload: { value: { a: 1 } } }))).toBe(false);
    expect(validateUiEvent(event({ payload: { value: null } }))).toBe(false);
    expect(validateUiEvent(event({ payload: "x" }))).toBe(false);
    // An explicit undefined value is the same as no payload at all.
    expect(validateUiEvent(event({ payload: { value: undefined } }))).toBe(true);
    expect(validateUiEvent("x")).toBe(false);
    expect(validateUiEvent(null)).toBe(false);
    expect(validateUiEvent([])).toBe(false);
  });

  it("validateSimSettings is the shape the preview sim menu posts", () => {
    expect(validateSimSettings({})).toBe(true);
    expect(validateSimSettings({ offline: true })).toBe(true);
    expect(validateSimSettings({ offline: false })).toBe(true);
    expect(validateSimSettings({ offline: "true" })).toBe(false);
    expect(validateSimSettings({ dictationText: "buy milk" })).toBe(true);
    expect(validateSimSettings({ dictationText: null })).toBe(true);
    expect(validateSimSettings({ dictationText: 1 })).toBe(false);
    for (const outcome of ["succeeded", "failed", "running", "queued"]) {
      expect(validateSimSettings({ jobOutcome: outcome }), outcome).toBe(true);
    }
    expect(validateSimSettings({ jobOutcome: "cancelled" })).toBe(false);
    expect(validateSimSettings({ jobOutcome: null })).toBe(false);
    for (const state of ["granted", "denied", "prompt"]) {
      expect(validateSimSettings({ permissions: state }), state).toBe(true);
      expect(validateSimSettings({ permissions: { voice: state } }), state).toBe(true);
    }
    expect(validateSimSettings({ permissions: "sometimes" })).toBe(false);
    expect(validateSimSettings({ permissions: { voice: "sometimes" } })).toBe(false);
    expect(validateSimSettings({ permissions: { voice: null } })).toBe(false);
    expect(validateSimSettings({ permissions: ["voice"] })).toBe(false);
    expect(validateSimSettings({ extra: 1 })).toBe(false);
    expect(validateSimSettings([])).toBe(false);
  });

  it("parseGuestToHostMessage enforces the bridge.request input schema and the byte cap", () => {
    const okRequest = { type: "bridge.request", v: 1, requestId: "r7", method: "db.query", methodVersion: 1, args: {} };
    expect(parseGuestToHostMessage(JSON.stringify(okRequest))).toEqual({ ok: true, message: okRequest });
    // The same request may arrive wrapped in `request` (the runtime's outgoing shape).
    const wrapped = parseGuestToHostMessage(JSON.stringify({ type: "bridge.request", request: okRequest }));
    expect(wrapped.ok).toBe(true);

    const bad = (over: Record<string, unknown>) =>
      parseGuestToHostMessage(JSON.stringify({ ...okRequest, ...over }));
    expect(bad({ v: 2 }).ok).toBe(false);
    expect(bad({ requestId: "x7" }).ok).toBe(false);
    expect(bad({ requestId: "r" }).ok).toBe(false);
    expect(bad({ requestId: "r1234567890123456" }).ok).toBe(false);
    expect(bad({ method: "db.query.all" }).ok).toBe(false);
    expect(bad({ method: "DB.query" }).ok).toBe(false);
    expect(bad({ method: "db.q" }).ok).toBe(true);
    expect(bad({ method: "db.query_" }).ok).toBe(false);
    expect(bad({ method: "x".repeat(65) }).ok).toBe(false);
    expect(bad({ methodVersion: 0 }).ok).toBe(false);
    expect(bad({ methodVersion: 1001 }).ok).toBe(false);
    expect(bad({ methodVersion: 1.5 }).ok).toBe(false);
    expect(bad({ args: [] }).ok).toBe(false);
    expect(bad({ args: null }).ok).toBe(false);
    expect(bad({ args: "x" }).ok).toBe(false);
    expect(parseGuestToHostMessage("not json").ok).toBe(false);
    expect(parseGuestToHostMessage("null").ok).toBe(false);
    expect(parseGuestToHostMessage('[]').ok).toBe(false);
    expect(parseGuestToHostMessage('{"type":"nonsense"}')).toMatchObject({
      ok: false,
      error: "Unknown guest message type: 'nonsense'",
    });
    // Cap is UTF-8 bytes: 1 MiB of astral characters is over the 1 MiB char count.
    const astral = { type: "log", level: "info", message: "\u{1F600}".repeat(300_000) };
    expect(parseGuestToHostMessage(JSON.stringify(astral)).ok).toBe(false);
    const under = { type: "log", level: "info", message: "\u{1F600}".repeat(200_000) };
    expect(parseGuestToHostMessage(JSON.stringify(under)).ok).toBe(true);
    // A non-string input is refused without throwing.
    expect(parseGuestToHostMessage(42 as unknown as string)).toMatchObject({
      ok: false,
      error: "Guest message must be a JSON string",
    });
  });

  it("assertJsonSafeAndSized counts UTF-8 bytes, not code units, and refuses unsafe values", () => {
    const ascii = { t: "log", message: "a".repeat(1000) };
    const measured = assertJsonSafeAndSized(ascii, 2000);
    expect(measured.ok).toBe(true);
    if (measured.ok) expect(measured.bytes).toBe(new TextEncoder().encode(measured.json).byteLength);
    if (measured.ok) expect(measured.bytes).toBeLessThan(1100);
    const emoji = { t: "log", message: "\u{1F600}".repeat(4) };
    const sized = assertJsonSafeAndSized(emoji, 40);
    expect(sized.ok).toBe(true);
    // 24 bytes of JSON scaffolding plus 4 bytes for each astral character.
    if (sized.ok) expect(sized.bytes).toBe(24 + 4 * 4);
    expect(assertJsonSafeAndSized(emoji, 30).ok).toBe(false);
    expect(assertJsonSafeAndSized({ n: 1, f: () => 1 }).ok).toBe(false);
    expect(assertJsonSafeAndSized({ n: 1, s: Symbol("s") }).ok).toBe(false);
    expect(assertJsonSafeAndSized({ list: [undefined] }).ok).toBe(false);
    // undefined object members are legal (JSON drops them), and the json string agrees.
    const dropped = assertJsonSafeAndSized({ a: 1, b: undefined });
    expect(dropped.ok).toBe(true);
    if (dropped.ok) expect(dropped.json).toBe('{"a":1}');
    expect(assertJsonSafeAndSized(undefined).ok).toBe(true); // JSON.stringify(undefined) === undefined
    const shared = { v: 1 };
    expect(assertJsonSafeAndSized({ x: shared, y: shared }).ok).toBe(true); // a DAG is not a cycle
    const cycle: Record<string, unknown> = {};
    cycle["self"] = cycle;
    expect(assertJsonSafeAndSized(cycle)).toMatchObject({ ok: false, error: "Cyclic reference is not allowed" });
    // isPlainObject here is structural, unlike providers/log.ts's prototype-checked twin.
    expect(msgIsPlainObject({})).toBe(true);
    expect(msgIsPlainObject(Object.create(null))).toBe(true);
    expect(msgIsPlainObject(new Date())).toBe(true);
    expect(msgIsPlainObject([])).toBe(false);
    expect(msgIsPlainObject(null)).toBe(false);
    expect(msgIsPlainObject("x")).toBe(false);
  });
});

describe("log.* provider internals (providers/log.ts)", () => {
  it("charges the same budgets the registry declares for log.*", () => {
    const limits = registryLimits("log.json", "log.info");
    expect(MAX_LOG_MESSAGE_BYTES).toBe(limits["maxMessageBytes"]);
    expect(MAX_LOG_DATA_BYTES).toBe(limits["maxDataBytes"]);
    expect(MAX_LOGS_PER_MINUTE).toBe(limits["maxPerMinute"]);
  });

  it("isPlainObject accepts only object-literal and prototype-less shapes", () => {
    expect(isPlainObject({})).toBe(true);
    expect(isPlainObject(Object.create(null))).toBe(true);
    expect(isPlainObject(JSON.parse('{"a":1}'))).toBe(true);
    expect(isPlainObject([])).toBe(false);
    expect(isPlainObject(null)).toBe(false);
    expect(isPlainObject(new Date())).toBe(false);
    expect(isPlainObject(new (class Tag {})())).toBe(false);
    expect(isPlainObject("x")).toBe(false);
  });

  it("rejectUnexpectedKeys names the method and the first offending key only", () => {
    const allowed = new Set(["message"]);
    expect(rejectUnexpectedKeys({ message: "m" }, allowed, "log.info")).toBeNull();
    expect(rejectUnexpectedKeys({}, allowed, "log.info")).toBeNull();
    const bad = rejectUnexpectedKeys({ extra: 1, message: "m" }, allowed, "log.info");
    expect(bad).toMatchObject({ ok: false, error: { code: "INVALID_ARGUMENT", message: "log.info received unexpected argument 'extra'" } });
  });

  it("validateJsonValue mirrors the registry jsonValue $defs and reports the failing path", () => {
    expect(validateJsonValue(null)).toBeNull();
    expect(validateJsonValue(true)).toBeNull();
    expect(validateJsonValue(0)).toBeNull();
    expect(validateJsonValue("str")).toBeNull();
    expect(validateJsonValue([])).toBeNull();
    expect(validateJsonValue({ "ok": true, nested: [1, [2, { deep: null }]] })).toBeNull();
    expect(validateJsonValue(Object.create(null))).toBeNull();

    expect(validateJsonValue(Number.NaN)).toBe("$ must be a finite number");
    expect(validateJsonValue(-Infinity)).toBe("$ must be a finite number");
    expect(validateJsonValue(new Date())).toBe("$ must be a JSON value");
    expect(validateJsonValue(() => 1)).toBe("$ must be a JSON value");
    expect(validateJsonValue(Symbol("s"))).toBe("$ must be a JSON value");
    expect(validateJsonValue([undefined])).toBe("$[0] must be a JSON value");
    expect(validateJsonValue([1, 2, Number.NaN])).toBe("$[2] must be a finite number");
    expect(validateJsonValue({ a: { b: "x".repeat(262_145) } })).toBe(
      "$.a.b exceeds max string length of 262144",
    );
    expect(validateJsonValue({ ["k".repeat(257)]: 1 })).toContain("exceeds 256 chars");
    expect(validateJsonValue(Array.from({ length: 1025 }, (_, i) => i))).toBe("$ exceeds max array items of 1024");
    const wideObject: Record<string, number> = {};
    for (let i = 0; i < 1025; i += 1) wideObject[`k${String(i)}`] = 1;
    expect(validateJsonValue(wideObject)).toBe("$ exceeds max object properties of 1024");

    // A cycle is caught with the path it closed on; a repeated (non-cyclic) reference is not.
    const cyclic: Record<string, unknown> = { a: {} };
    cyclic["a"] = cyclic;
    expect(validateJsonValue(cyclic)).toBe("$.a contains a circular reference");
    const shared = { v: 1 };
    expect(validateJsonValue({ x: shared, y: shared })).toBeNull();
  });

  it("createLogLimiter slides a 60s window and can be reset early", () => {
    const limiter = createLogLimiter(3);
    expect([limiter.tryAcquire(0), limiter.tryAcquire(1), limiter.tryAcquire(2)]).toEqual([true, true, true]);
    expect(limiter.tryAcquire(30_000)).toBe(false);
    // Still inside the window at 59_999, admitted once the entry at t=0 ages out.
    expect(limiter.tryAcquire(59_999)).toBe(false);
    expect(limiter.tryAcquire(60_000)).toBe(true);
    limiter.reset();
    expect([limiter.tryAcquire(60_000), limiter.tryAcquire(60_000), limiter.tryAcquire(60_000)]).toEqual([
      true,
      true,
      true,
    ]);
    expect(limiter.tryAcquire(60_000)).toBe(false);
    // The default limit is the registry's maxPerMinute.
    const shared = createLogLimiter();
    for (let i = 0; i < MAX_LOGS_PER_MINUTE; i += 1) expect(shared.tryAcquire(0)).toBe(true);
    expect(shared.tryAcquire(0)).toBe(false);
  });
});

describe("jobs queue (providers/jobs.ts, J-01 preview half)", () => {
  it("assigns deterministic sequential ids and reuses them from the start after reset", () => {
    const queue = createJobQueue();
    const first = queue.submit("research", { a: 1 }, "key-one", 1_700_000_000_000);
    expect(first).toEqual({ id: "3f2a1b6c-0d0e-4a5b-8c9d-000000000001", state: "queued" });
    const second = queue.submit("research", {}, "key-two", 1_700_000_000_000);
    expect(second.id).toBe("3f2a1b6c-0d0e-4a5b-8c9d-000000000002");
    queue.reset();
    expect(queue.submit("research", {}, "key-three", 1_700_000_000_000).id).toBe(first.id);
    expect(queue.get(second.id)).toBeUndefined();
  });

  it("replays an idempotency key instead of queueing twice, reporting the stored state", () => {
    const queue = createJobQueue();
    const a = queue.submit("research", null, "same-key", 1_700_000_000_000, "failed");
    const b = queue.submit("other", { different: true }, "same-key", 1_700_000_000_000);
    expect(b.id).toBe(a.id);
    expect(b.duplicate).toBe(true);
    // The replay carries the *stored* state, not the newly requested outcome.
    expect(b.state).toBe("failed");
    expect(queue.list()).toHaveLength(1);
    // A cancelled job's key is replayed as cancelled.
    queue.cancel(a.id, 1_700_000_000_000);
    expect(queue.submit("research", null, "same-key", 1_700_000_000_000)).toEqual({
      id: a.id,
      state: "cancelled",
      duplicate: true,
    });
  });

  it("reports `queued` from submit while the record already carries the simulated outcome", () => {
    const queue = createJobQueue();
    const ts = 1_700_000_000_000;
    const succeeded = queue.submit("r", null, "key-succ", ts, "succeeded");
    expect(succeeded.state).toBe("queued");
    expect(queue.get(succeeded.id)?.state).toBe("succeeded");
    expect(queue.get(succeeded.id)?.attempts).toBe(1);

    const failed = queue.submit("r", null, "key-fail", ts, "failed");
    expect(queue.get(failed.id)?.state).toBe("failed");
    expect(queue.get(failed.id)?.error).toEqual({
      code: "INTERNAL",
      message: "Simulated job failure",
      retryable: true,
    });

    const running = queue.submit("r", null, "key-run", ts, "running");
    expect(queue.get(running.id)?.state).toBe("running");

    const pending = queue.submit("r", null, "key-queue", ts, "queued");
    expect(queue.get(pending.id)?.state).toBe("queued");
    expect(queue.get(pending.id)?.attempts).toBe(0);
  });

  it("stamps createdAt/updatedAt as UTC RFC 3339 from the supplied clock", () => {
    const queue = createJobQueue();
    const job = queue.submit("r", { x: 1 }, "key-stamp", 1_700_000_500_000);
    const rec = queue.get(job.id)!;
    expect(rec.createdAt).toBe("2023-11-14T22:21:40.000Z");
    expect(rec.updatedAt).toBe(rec.createdAt);
    expect(queue.cancel(job.id, 1_700_000_900_000)?.updatedAt).toBe(new Date(1_700_000_900_000).toISOString());
    expect(queue.cancel("no-such-id", 1)).toBeUndefined();
  });

  it("list() filters by state and defaults to 50 rows", () => {
    const queue = createJobQueue();
    const ts = 1_700_000_000_000;
    for (let i = 0; i < 3; i += 1) queue.submit("r", null, `key-aa-${i}`, ts, "succeeded");
    for (let i = 0; i < 60; i += 1) queue.submit("r", null, `key-bb-${i}`, ts, "queued");
    expect(queue.list()).toHaveLength(50);
    expect(queue.list(undefined, 70)).toHaveLength(63);
    expect(queue.list("succeeded")).toHaveLength(3);
    expect(queue.list("succeeded", 1)).toHaveLength(1);
    expect(queue.list("cancelled")).toEqual([]);
    // A state string the store has never seen yields nothing rather than everything.
    expect(queue.list("blocked")).toEqual([]);
  });
});

describe("navigation stack (providers/navigation.ts, W-03 stack bounds)", () => {
  it("push reports the new depth and keeps params only when supplied", () => {
    const stack = createNavigationStack();
    expect(stack.routes()).toEqual([]);
    expect(stack.current()).toBeUndefined();
    expect(stack.push("inbox")).toEqual({ ok: true, result: { screen: "inbox", depth: 1 } });
    expect(stack.routes()[0]).toEqual({ screen: "inbox" });
    expect(stack.push("detail", { entryId: "3f2a" })).toEqual({
      ok: true,
      result: { screen: "detail", depth: 2 },
    });
    expect(stack.routes()[1]).toEqual({ screen: "detail", params: { entryId: "3f2a" } });
    // Explicit undefined still records the key.
    stack.push("undef", undefined);
    expect("params" in (stack.routes()[2] as object)).toBe(false);
  });

  it("replace swaps the top entry and seeds an empty stack", () => {
    const stack = createNavigationStack();
    expect(stack.replace("home")).toEqual({ ok: true, result: { screen: "home", depth: 1 } });
    stack.push("two");
    expect(stack.replace("three")).toEqual({ ok: true, result: { screen: "three", depth: 2 } });
    expect(stack.routes().map((r) => r.screen)).toEqual(["home", "three"]);
  });

  it("pop on an empty stack is CONFLICT and the last pop reports canPop false", () => {
    const stack = createNavigationStack();
    const empty = stack.pop();
    expect(empty).toMatchObject({ ok: false, error: { code: "CONFLICT" } });
    stack.push("a");
    // Popping the only route empties the stack: nothing is left to pop back to.
    expect(stack.pop()).toEqual({ ok: true, result: { canPop: false } });
    expect(stack.pop()).toMatchObject({ ok: false, error: { code: "CONFLICT" } });
    stack.push("a");
    stack.push("b");
    stack.push("c");
    expect(stack.pop()).toEqual({ ok: true, result: { canPop: true, screen: "b" } });
    expect(stack.pop()).toEqual({ ok: true, result: { canPop: true, screen: "a" } });
    expect(stack.pop()).toEqual({ ok: true, result: { canPop: false } });
    expect(stack.routes()).toEqual([]);
  });

  it("refuses a 17th route at the registry bound and never mutates the stack on the refusal", () => {
    const stack = createNavigationStack();
    for (let i = 0; i < MAX_STACK_DEPTH; i += 1) expect(stack.push(`s${i}`).ok).toBe(true);
    const refused = stack.push("overflow");
    expect(refused).toMatchObject({ ok: false, error: { code: "INVALID_ARGUMENT" } });
    expect(refused).toMatchObject({ error: { message: `navigation stack depth cannot exceed ${MAX_STACK_DEPTH}` } });
    expect(stack.routes()).toHaveLength(MAX_STACK_DEPTH);
    // replace() is allowed at the bound: it is not growth.
    expect(stack.replace("top").ok).toBe(true);
    expect(stack.routes()).toHaveLength(MAX_STACK_DEPTH);
  });

  it("hands out copies so a caller cannot rewrite the stack through routes() or current()", () => {
    const stack = createNavigationStack();
    stack.push("inbox", { n: 1 });
    const rows = stack.routes();
    rows[0]!.screen = "mutated";
    rows.push({ screen: "ghost" });
    expect(stack.routes()[0]?.screen).toBe("inbox");
    expect(stack.routes()).toHaveLength(1);
    const top = stack.current() as { screen: string };
    top.screen = "mutated-too";
    expect(stack.current()?.screen).toBe("inbox");
    // reset() empties it for a new preview session.
    stack.reset();
    expect(stack.routes()).toEqual([]);
    expect(stack.current()).toBeUndefined();
  });
});

describe("outbox store (providers/outbox.ts, J-02 preview half)", () => {
  const record = (over: Partial<OutboxRecord> = {}): OutboxRecord => ({
    id: "11111111-1111-4111-8111-111111111111",
    operation: "jobs.submit",
    payload: { type: "research" },
    idempotencyKey: "key-alpha",
    status: "queued_local",
    attempts: 0,
    capturedAt: "2023-11-14T22:13:20.000Z",
    ...over,
  });

  it("stores insertion order, hands out a fresh list and indexes by idempotency key", () => {
    const store = createOutboxStore();
    expect(store.list()).toEqual([]);
    store.add(record());
    store.add(record({ id: "22222222-2222-4222-8222-222222222222", operation: "outbox.probe", idempotencyKey: "key-beta" }));
    expect(store.list().map((r) => r.id)).toEqual([
      "11111111-1111-4111-8111-111111111111",
      "22222222-2222-4222-8222-222222222222",
    ]);
    const copy = store.list();
    copy.push(record());
    expect(store.list()).toHaveLength(2);
    expect(store.byKey("key-alpha")?.id).toBe("11111111-1111-4111-8111-111111111111");
    expect(store.get("missing")).toBeUndefined();
    expect(store.byKey("missing")).toBeUndefined();
  });

  it("re-adds under one key point at the newest record while keeping both rows", () => {
    const store = createOutboxStore();
    store.add(record());
    store.add(record({ id: "33333333-3333-4333-8333-333333333333" }));
    // The index is last-write-wins, so the older row is unreachable by key but still queued.
    expect(store.byKey("key-alpha")?.id).toBe("33333333-3333-4333-8333-333333333333");
    expect(store.list()).toHaveLength(2);
    expect(store.get("11111111-1111-4111-8111-111111111111")).toBeDefined();
    store.reset();
    expect(store.list()).toEqual([]);
    expect(store.byKey("key-alpha")).toBeUndefined();
  });
});

describe("quota accountant edges (providers/quota.ts, K-03 / RR10-003)", () => {
  it("treats an absent, NaN, infinite or negative reader as zero bytes", () => {
    const accountant = createQuotaAccountant(1_000);
    accountant.register("nan", () => Number.NaN);
    accountant.register("neg", () => -50);
    accountant.register("inf", () => Number.POSITIVE_INFINITY);
    accountant.register("zero", () => 0);
    expect(accountant.used("app")).toBe(0);
    expect(accountant.otherBytes("app", "nan")).toBe(0);
    expect(accountant.fits("app", "nan", 1_000)).toBe(true);
    expect(accountant.fits("app", "nan", 1_001)).toBe(false);
    expect(accountant.budgetBytes).toBe(1_000);
    expect(accountant.providers()).toEqual(["nan", "neg", "inf", "zero"]);
    // A caller that is not a registered provider is charged the full usage.
    accountant.register("live", () => 400);
    expect(accountant.otherBytes("app", "unregistered")).toBe(400);
    expect(accountant.otherBytes("app", "live")).toBe(0);
  });

  it("keeps registration order across a re-register and defaults to the registry budget", () => {
    const accountant = createQuotaAccountant();
    expect(accountant.budgetBytes).toBe(SHARED_BUDGET_BYTES);
    accountant.register("a", () => 10);
    accountant.register("b", () => 20);
    accountant.register("a", () => 30);
    expect(accountant.providers()).toEqual(["a", "b"]);
    expect(accountant.used("app")).toBe(50);
  });
});

describe("preview badge chrome (render/chrome.ts, W-02 labelling)", () => {
  function makeChrome() {
    const dom = new JSDOM(
      "<!doctype html><div id='c'><div id='bezel'><div id='screen'><div id='vp'></div></div></div></div>",
    );
    const doc = dom.window.document;
    const cast = (id: string): HTMLElement => doc.getElementById(id) as HTMLElement;
    const bannerAnchors: BannerAnchors = {
      container: cast("c"),
      screen: cast("screen"),
      bezel: cast("bezel"),
      viewport: cast("vp"),
    };
    return { doc, banner: createBanner(doc), anchors: bannerAnchors, get: cast };
  }

  it("creates a bare role=note element with no text or label yet", () => {
    const { banner } = makeChrome();
    expect(banner.className).toBe("smush-preview-banner");
    expect(banner.getAttribute("role")).toBe("note");
    expect(banner.textContent).toBe("");
    expect(banner.getAttribute("aria-label")).toBeNull();
    expect(banner.isConnected).toBe(false);
  });

  it("keeps the full accessible name in every profile while the watch text is the compact one", () => {
    const { banner, anchors, get } = makeChrome();
    applyBannerProfile(banner, "watch", anchors);
    expect(banner.textContent).toBe(BANNER_TEXT_WATCH);
    expect(banner.getAttribute("aria-label")).toBe(BANNER_ACCESSIBLE_NAME);
    expect(banner.dataset["profile"]).toBe("watch");
    // Inside the screen, above the viewport, and never larger than the chrome budget.
    expect(banner.parentElement).toBe(get("screen"));
    expect(banner.nextElementSibling).toBe(get("vp"));

    for (const profile of ["iphone", "android"] as const) {
      applyBannerProfile(banner, profile, anchors);
      expect(banner.textContent, profile).toBe(BANNER_TEXT);
      expect(banner.getAttribute("aria-label"), profile).toBe(BANNER_ACCESSIBLE_NAME);
      expect(banner.parentElement, profile).toBe(get("c"));
      expect(banner.nextElementSibling, profile).toBe(get("bezel"));
    }
    expect(WATCH_CHROME_MAX_HEIGHT_PX).toBe(16);
  });

  it("re-anchors exactly once per profile change and is idempotent on a repeat", () => {
    const { banner, anchors, get } = makeChrome();
    applyBannerProfile(banner, "iphone", anchors);
    applyBannerProfile(banner, "iphone", anchors);
    expect(get("c").children).toHaveLength(2); // banner + bezel
    applyBannerProfile(banner, "watch", anchors);
    applyBannerProfile(banner, "watch", anchors);
    expect(get("c").children).toHaveLength(1);
    expect(get("screen").children).toHaveLength(2); // banner + viewport
    // Exactly one badge exists in the document at any time, wherever it is anchored.
    expect(get("c").querySelectorAll(".smush-preview-banner")).toHaveLength(1);
    applyBannerProfile(banner, "android", anchors);
    expect(banner.parentElement).toBe(get("c"));
    expect(get("c").children).toHaveLength(2); // banner + bezel
    expect(get("screen").children).toHaveLength(1); // the viewport again alone
    expect(get("c").querySelectorAll(".smush-preview-banner")).toHaveLength(1);
  });
});

describe("image uri allow-list (render/renderer.ts, M1-R-014)", () => {
  it("allows blob: and the raster data: types, rejects everything else", () => {
    expect(isSafeImageUri("blob:https://preview.local/uuid-1")).toBe(true);
    expect(isSafeImageUri("blob:")).toBe(true);
    for (const type of ["png", "jpeg", "jpg", "gif", "webp", "avif", "bmp", "x-icon", "vnd.microsoft.icon"]) {
      expect(isSafeImageUri(`data:image/${type};base64,AAAA`), type).toBe(true);
      expect(isSafeImageUri(`data:image/${type},AAAA`), type).toBe(true);
    }
    // The check is case-insensitive on the scheme and type.
    expect(isSafeImageUri("DATA:IMAGE/PNG;base64,AAAA")).toBe(true);
    // Extra parameters are allowed, a missing comma is not.
    expect(isSafeImageUri("data:image/png;charset=binary;base64,AAAA")).toBe(true);
    expect(isSafeImageUri("data:image/png;base64")).toBe(false);
    expect(isSafeImageUri("data:image/png")).toBe(false);
    expect(isSafeImageUri("")).toBe(false);
    for (const evil of [
      "data:image/svg+xml;base64,PHN2Zz48c2NyaXB0Pg==",
      "data:image/png+xml,",
      "data:image/apng;base64,",
      "data:text/html,<script>alert(1)</script>",
      "data:application/javascript,",
      "javascript:alert(1)",
      "https://example.com/a.png",
      "/assets/a.png",
      " BLOB:x",
      "BLOB:x",
      " data:image/png;base64,AA",
    ]) {
      expect(isSafeImageUri(evil), evil).toBe(false);
    }
  });
});

describe("embed helpers (embed.ts)", () => {
  it("normalises both origins to scheme://host[:port] and percent-encodes the parent", () => {
    expect(buildPreviewUrl("https://preview.example/app/preview?x=1", "http://localhost:9000/console")).toBe(
      "https://preview.example/index.html#parent=http%3A%2F%2Flocalhost%3A9000",
    );
    expect(buildPreviewUrl("https://a.b:8443/", "http://c.d")).toBe(
      "https://a.b:8443/index.html#parent=http%3A%2F%2Fc.d",
    );
    // An unparseable origin is passed through untouched, which onMessage will refuse later.
    expect(buildPreviewUrl("not a url", "also not a url")).toBe(
      "not a url/index.html#parent=also%20not%20a%20url",
    );
    // A file: URL normalises to the opaque origin string "null".
    expect(buildPreviewUrl("file:///etc/passwd", "http://c.d")).toBe(
      "null/index.html#parent=http%3A%2F%2Fc.d",
    );
  });

  it("carries code and retryable out of a SmushError, but not details", () => {
    const err = new PreviewDebugError({ code: "DENIED", message: "nope", retryable: true });
    expect(err).toBeInstanceOf(Error);
    expect(err.name).toBe("PreviewDebugError");
    expect(err.code).toBe("DENIED");
    expect(err.retryable).toBe(true);
    expect(err.message).toBe("nope");
    // The registry's optional `details` bag is dropped on the way through the class.
    const withDetails = new PreviewDebugError({
      code: "QUOTA",
      message: "full",
      retryable: false,
      details: { budgetBytes: 1 },
    });
    expect("details" in withDetails).toBe(false);
    expect(withDetails.retryable).toBe(false);
  });
});

describe("vm budget table (vm.ts, §6.1 containment)", () => {
  it("gives the watch 16 MiB and both phone profiles 32 MiB with a shared stack and slices", () => {
    expect(defaultLimitsForProfile("watch")).toEqual({
      memoryBytes: WATCH_MEMORY_LIMIT,
      stackBytes: MAX_STACK_SIZE,
      evalSliceMs: EVAL_SLICE_MS,
      sliceMs: EXECUTION_SLICE_MS,
      maxPendingTimers: MAX_PENDING_TIMERS,
      maxMessageBytes: 1_048_576,
    });
    expect(WATCH_MEMORY_LIMIT).toBe(16 * 1024 * 1024);
    expect(PHONE_MEMORY_LIMIT).toBe(32 * 1024 * 1024);
    expect(MAX_STACK_SIZE).toBe(512 * 1024);
    expect(MAX_PENDING_TIMERS).toBe(256);
    for (const profile of ["iphone", "android"] as const) {
      expect(defaultLimitsForProfile(profile).memoryBytes, profile).toBe(PHONE_MEMORY_LIMIT);
    }
    expect(defaultLimitsForProfile("watch").memoryBytes).toBeLessThan(
      defaultLimitsForProfile("iphone").memoryBytes,
    );
  });

  it("classifies engine aborts and keeps the fatal strings callers match on", () => {
    expect(isEngineAbort(new WebAssembly.RuntimeError("trap"), "out of bounds")).toBe(true);
    expect(isEngineAbort(new Error("x"), "Error: Aborted(oob)")).toBe(true);
    expect(isEngineAbort(new Error("x"), "Aborted(x)")).toBe(true);
    expect(isEngineAbort(new Error("x"), "thrown: Aborted( inside")).toBe(false);
    expect(INTERRUPT_ERROR_MESSAGE).toContain("infinite loop");
    expect(ENGINE_ABORT_ERROR_MESSAGE).toBe("Script failed with an engine abort");
  });
});

describe("provider registry metadata (providers/index.ts)", () => {
  it("registers unique ids and reports the grant/metadata the host's permission checks use", () => {
    const methods = createProviderRegistry().listMethods();
    const ids = methods.map((m) => m.id);
    expect(new Set(ids).size).toBe(ids.length);
    for (const meta of methods) {
      expect(meta.id).toMatch(/^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$/);
      expect(meta.version).toBe(1);
      expect(["device", "server"]).toContain(meta.location);
      expect(["works", "unavailable", "queued", "platform-dependent"]).toContain(meta.offline);
    }
    const byId = new Map(methods.map((m) => [m.id, m] as const));
    // Grant-free methods must be callable in a session with no grants at all.
    for (const id of ["log.info", "device.info", "device.capabilities", "haptics.play", "config.get", "permissions.status", "capabilities.status"]) {
      expect(byId.get(id)?.grant, id).toBeNull();
    }
    for (const id of ["storage.get", "db.query", "files.read", "voice.dictate", "jobs.submit", "outbox.status", "notifications.request", "navigation.openApp", "ai.chat"]) {
      expect(byId.get(id)?.grant, id).toBeTruthy();
    }
    expect(byId.has("ai.models")).toBe(true);
    expect(byId.has("connections.list")).toBe(true);
  });
});

/**
 * Minimal JSON-Schema subset validator for registry schemas, the same shape as the ones in
 * test/ai-connections.test.ts and test/outbox.test.ts (the registry uses only these keywords).
 */
interface Schema {
  type?: string | string[];
  enum?: unknown[];
  pattern?: string;
  minLength?: number;
  maxLength?: number;
  minItems?: number;
  maxItems?: number;
  properties?: Record<string, Schema>;
  required?: string[];
  additionalProperties?: boolean | Schema;
  items?: Schema;
}

function schemaErrors(value: unknown, schema: Schema, path = "$"): string[] {
  const errors: string[] = [];
  if (Array.isArray(schema.type)) {
    if (!schema.type.some((t) => matchesType(value, t))) return [`${path}: type ${schema.type.join("|")}`];
  } else if (typeof schema.type === "string") {
    if (!matchesType(value, schema.type)) return [`${path}: type ${schema.type}`];
  }
  if (schema.enum !== undefined && !schema.enum.some((v) => v === value)) errors.push(`${path}: enum`);
  if (typeof value === "string") {
    if (schema.pattern !== undefined && !new RegExp(schema.pattern).test(value)) errors.push(`${path}: pattern`);
    if (schema.minLength !== undefined && value.length < schema.minLength) errors.push(`${path}: minLength`);
    if (schema.maxLength !== undefined && value.length > schema.maxLength) errors.push(`${path}: maxLength`);
  }
  if (Array.isArray(value)) {
    if (schema.minItems !== undefined && value.length < schema.minItems) errors.push(`${path}: minItems`);
    if (schema.maxItems !== undefined && value.length > schema.maxItems) errors.push(`${path}: maxItems`);
    if (schema.items !== undefined) {
      value.forEach((item, index) => errors.push(...schemaErrors(item, schema.items as Schema, `${path}[${index}]`)));
    }
  }
  if (typeof value === "object" && value !== null && !Array.isArray(value)) {
    const record = value as Record<string, unknown>;
    for (const key of schema.required ?? []) {
      if (!(key in record)) errors.push(`${path}.${key}: required`);
    }
    const props = schema.properties ?? {};
    if (schema.additionalProperties === false) {
      for (const key of Object.keys(record)) {
        if (!(key in props)) errors.push(`${path}.${key}: additionalProperties`);
      }
    }
    for (const [key, child] of Object.entries(props)) {
      if (key in record) errors.push(...schemaErrors(record[key], child, `${path}.${key}`));
    }
  }
  return errors;
}

function matchesType(value: unknown, type: string): boolean {
  switch (type) {
    case "object":
      return typeof value === "object" && value !== null && !Array.isArray(value);
    case "array":
      return Array.isArray(value);
    case "null":
      return value === null;
    case "integer":
      return typeof value === "number" && Number.isInteger(value);
    case "string":
    case "number":
    case "boolean":
      return typeof value === type;
    default:
      return true;
  }
}

interface RegistryMethodDoc {
  methods: Array<Record<string, unknown> & { id: string; input?: Schema; output?: Schema }>;
}

function registryDoc(file: string): RegistryMethodDoc {
  return JSON.parse(
    readFileSync(new URL(`../../../protocol/capabilities/${file}`, import.meta.url), "utf8"),
  ) as RegistryMethodDoc;
}

const capabilityFiles = readdirSync(new URL("../../../protocol/capabilities/", import.meta.url))
  .filter((name) => name.endsWith(".json") && name !== "catalog.json")
  .sort();

/** The twelve required describe fields (+ optional consent) of every registry method, read back from the canonical files. */
const canonicalDescribeRows: Map<string, Record<string, unknown>> = new Map(
  capabilityFiles
    .flatMap((file) => registryDoc(file).methods)
    .map((method) => {
      const row: Record<string, unknown> = {};
      for (const field of [
        "id", "version", "grant", "targets", "location", "interaction", "offline", "timeoutMs",
        "errors", "sensitive", "consent", "idempotent", "description",
      ]) {
        if (method[field] !== undefined) row[field] = method[field];
      }
      return [method.id, row] as const;
    }),
);

describe("BUG candidates pinned against protocol/capabilities", () => {
  it("haptics.play accepts exactly the registry pattern enum (packages/preview/src/providers/haptics.ts)", () => {
    // Registry (protocol/capabilities/haptics.json) declares the input enum
    //   ["success","failure","warning","click","start","stop"].
    // The preview fake used to accept ["tap","click","success","warning","error","notification"],
    // so registry-valid patterns failed and three registry-unknown patterns succeeded.
    const doc = JSON.parse(
      readFileSync(new URL("../../../protocol/capabilities/haptics.json", import.meta.url), "utf8"),
    ) as { methods: Array<{ id: string; input: { properties: { pattern: { enum: string[] } } } }> };
    const declared = doc.methods[0]!.input.properties.pattern.enum;
    const { host } = makeHost();
    for (const pattern of declared) {
      // A successful ProviderResult carries no `error` key at all, so the equality form of the
      // pinned `{ ok: true, error: undefined }` matcher is spelled out here instead.
      expect(host.invokeProvider("haptics.play", { pattern }), pattern).toEqual({
        ok: true,
        result: { played: true, simulated: true },
      });
    }
    // The three patterns only the preview invented are gone: the registry answers INVALID_ARGUMENT.
    for (const pattern of ["tap", "error", "notification"]) {
      expect(host.invokeProvider("haptics.play", { pattern }), pattern).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }
    expect(host.invokeProvider("haptics.play", {})).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
  });

  it("capabilities.status/describe results satisfy their registry output schemas (packages/preview/src/providers/capabilities.ts)", () => {
    // protocol/capabilities/capabilities.json: `reason` is the enum
    //   [not_supported, not_configured, not_granted, offline, user_denied, os_denied, rate_limited, platform_unavailable]
    // and each describe row requires [id, version, grant, targets, location, interaction, offline,
    //   timeoutMs, errors, sensitive, idempotent, description] with additionalProperties: false.
    // Preview used to answer reason "unsupported" and "denied", and describe rows carried none of
    // interaction/timeoutMs/errors/sensitive/idempotent/description. `packages/sdk` hands both
    // results straight to apps.
    //
    // RR35-002: `capabilities.status` for an id with *no registry record* is NOT_FOUND on both
    // native hosts (CapabilityBroker.kt:273-274, CapabilityBroker.swift:969-973), so it is here;
    // `supported:false`/`reason:"not_supported"` is reserved for a registered method this host does
    // not implement (see test/capabilities-status.test.ts for both branches).
    const { host } = makeHost();
    expect(host.invokeProvider("capabilities.status", { method: "zz.no" })).toMatchObject({
      ok: false,
      error: { code: "NOT_FOUND", message: "Unknown capability method: zz.no" },
    });
    host.configure({ profile: "watch", manifest: { grants: [] } });
    expect(host.invokeProvider("capabilities.status", { method: "ai.chat" })).toMatchObject({
      ok: true,
      result: { granted: false, reason: "not_granted" },
    });
    const described = host.invokeProvider("capabilities.describe", { method: "device.info" }) as {
      ok: true;
      result: { methods: Array<Record<string, unknown>> };
    };
    expect(Object.keys(described.result.methods[0]!).sort()).toEqual(
      ["description", "errors", "grant", "id", "idempotent", "interaction", "location", "offline", "sensitive", "targets", "timeoutMs", "version"].sort(),
    );

    // Every row the preview describes validates against the registry's own output schema and equals
    // the canonical registry row; this is the drift guard for the committed table in
    // src/providers/registry-rows.ts (as CapabilityContractTest is for the Android host).
    const describeMethodsSchema = registryDoc("capabilities.json").methods
      .find((m) => m.id === "capabilities.describe")!
      .output!.properties!.methods as Schema;
    const itemSchema = describeMethodsSchema.items as Schema;
    expect(canonicalDescribeRows.size).toBeGreaterThan(40);
    for (const [id, canonical] of canonicalDescribeRows) {
      const answer = host.invokeProvider("capabilities.describe", { method: id }) as {
        ok: boolean;
        result?: { methods: Array<Record<string, unknown>> };
      };
      expect(answer.ok, id).toBe(true);
      const rows = answer.result!.methods;
      expect(rows, id).toHaveLength(1);
      expect(schemaErrors(rows[0], itemSchema), id).toEqual([]);
      expect(rows[0], id).toEqual(canonical);
    }

    // A namespace filter answers its methods, still inside the item schema (maxItems 32); an unknown
    // filter is NOT_FOUND and a missing filter INVALID_ARGUMENT, as both native hosts answer.
    const storage = host.invokeProvider("capabilities.describe", { method: "storage" }) as {
      ok: true;
      result: { methods: Array<Record<string, unknown>> };
    };
    expect(storage.result.methods.map((row) => row["id"])).toEqual([
      "storage.delete",
      "storage.get",
      "storage.keys",
      "storage.set",
      "storage.transaction",
    ]);
    expect(schemaErrors(storage.result.methods, describeMethodsSchema)).toEqual([]);
    expect(host.invokeProvider("capabilities.describe", { method: "nope.no" })).toMatchObject({
      ok: false,
      error: { code: "NOT_FOUND" },
    });
    expect(host.invokeProvider("capabilities.describe", {})).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    expect(host.invokeProvider("capabilities.describe", { method: "device", extra: 1 })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
  });

  it("config.get/device.info/device.capabilities reject the arguments their registry forbids (packages/preview/src/providers/config.ts)", () => {
    // All three declare input `{type:"object", properties:{}, additionalProperties:false}`, so any
    // argument key is INVALID_ARGUMENT — the check `providers/remote.ts` implements for ai.models and
    // connections.list via rejectArguments(), and the check Apple applies to config.get
    // (CapabilityBroker.swift:373). These preview handlers read `ctx` only and ignore `args`
    // entirely, so a call the canonical registry rejects answers ok in preview (M1-R-009).
    const { host } = makeHost();
    for (const [method, args] of [
      ["config.get", { key: "units" }],
      ["device.info", { verbose: true }],
      ["device.capabilities", { targets: [] }],
    ] as const) {
      expect(host.invokeProvider(method, args)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }
  });
});
