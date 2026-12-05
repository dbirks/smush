import { capabilityLimit, fail } from "./registry.js";
import type { Fake } from "./host.js";
import { jsonBytes } from "./db.js";

const KEY_PATTERN = /^[A-Za-z0-9_.:-]{1,256}$/u;
/** `storage.keys` prefix: optional, and the empty string ("every key") is legal (protocol/capabilities/storage.json). */
const PREFIX_PATTERN = /^[A-Za-z0-9_.:-]{0,256}$/u;

/** Registry `limit` arguments are JSON-schema integers: a non-integer number, a string, a boolean or null is
 * rejected, never coerced (`Number(true) === 1` would otherwise let a mock accept what a real host refuses). */
export function checkLimit(limit: unknown, method: string, max: number, fallback: number): number {
  if (limit === undefined) return fallback;
  if (typeof limit !== "number" || !Number.isInteger(limit) || limit < 1 || limit > max) {
    fail("INVALID_ARGUMENT", `${method}: limit must be an integer 1..${String(max)}`);
  }
  return limit;
}
const UUID_TAIL = (kind: string, n: number) => `${kind}${n.toString(16).padStart(11, "0")}`;
/** Deterministic, schema-shaped UUID for jobs/outbox ids. */
export function fakeUuid(kind: string, n: number): string {
  return `00000000-0000-4000-8000-${UUID_TAIL(kind, n)}`;
}

function cursorOffset(cursor: unknown, what: string): number {
  if (cursor === undefined) return 0;
  if (typeof cursor !== "string" || !/^c\d+$/u.test(cursor)) fail("INVALID_ARGUMENT", `unrecognised ${what} cursor: ${String(cursor)}`);
  return Number(cursor.slice(1));
}

// ---------------------------------------------------------------- storage

export interface StorageState {
  values: Map<string, unknown>;
  quotaBytes: number;
  usedBytes(): number;
}

function usedBytesOf(values: Map<string, unknown>): number {
  let total = 0;
  for (const value of values.values()) total += jsonBytes(value);
  return total;
}

/** `storage.*` fakes with a byte quota and an all-or-nothing `storage.transaction`. */
export function storageFakes(options: { quotaBytes?: number } = {}): {
  fakes: Record<string, Fake>;
  state: StorageState;
} {
  const values = new Map<string, unknown>();
  const quotaBytes = options.quotaBytes ?? 1024 * 1024;
  const maxValueBytes = capabilityLimit("storage.set", "maxValueBytes", 262144);
  const state: StorageState = {
    values,
    quotaBytes,
    usedBytes: () => usedBytesOf(values),
  };

  function sizeOf(key: string, value: unknown): number {
    const bytes = jsonBytes(value);
    if (bytes > maxValueBytes) fail("QUOTA", `storage: value for "${key}" is ${String(bytes)} bytes, over the per-value limit of ${String(maxValueBytes)}`);
    return bytes;
  }

  function checkQuota(nextValues: Map<string, unknown>): void {
    const used = usedBytesOf(nextValues);
    if (used > quotaBytes) fail("QUOTA", `storage: ${String(used)} bytes exceed the app quota of ${String(quotaBytes)}`);
  }

  function plan(ops: unknown): { op: string; key: string; value?: unknown }[] {
    if (!Array.isArray(ops) || ops.length === 0) fail("INVALID_ARGUMENT", "storage.transaction: ops must be a non-empty array");
    if (ops.length > capabilityLimit("storage.transaction", "maxOps", 100)) fail("INVALID_ARGUMENT", "storage.transaction: too many ops");
    return (ops as Record<string, unknown>[]).map((raw) => {
      const op = raw?.["op"];
      const key = String(raw?.["key"] ?? "");
      if (op !== "set" && op !== "delete") fail("INVALID_ARGUMENT", `storage.transaction: unsupported op ${String(op)}`);
      if (!KEY_PATTERN.test(key)) fail("INVALID_ARGUMENT", `storage.transaction: invalid key ${key}`);
      return { op, key, ...(op === "set" ? { value: raw["value"] } : {}) };
    });
  }

  const fakes: Record<string, Fake> = {
    "storage.get": ({ key }) => {
      const name = String(key);
      return values.has(name) ? { found: true, value: values.get(name) } : { found: false, value: null };
    },
    "storage.set": ({ key, value }) => {
      const name = String(key);
      const bytes = sizeOf(name, value);
      const next = new Map(values);
      next.set(name, value);
      checkQuota(next);
      values.clear();
      for (const [k, v] of next) values.set(k, v);
      return { applied: true, sizeBytes: bytes };
    },
    "storage.delete": ({ key }) => ({ deleted: values.delete(String(key)) }),
    "storage.keys": ({ prefix = "", limit, cursor }) => {
      if (typeof prefix !== "string" || !PREFIX_PATTERN.test(prefix)) fail("INVALID_ARGUMENT", `storage.keys: invalid prefix ${String(prefix)}`);
      const max = checkLimit(limit, "storage.keys", 1000, 1000);
      const offset = cursorOffset(cursor, "storage.keys");
      const all = [...values.keys()].filter((key) => key.startsWith(prefix)).sort();
      const slice = all.slice(offset, offset + max);
      const next = offset + slice.length;
      return {
        keys: slice,
        truncated: next < all.length,
        ...(next < all.length ? { cursor: `c${String(next)}` } : {}),
      };
    },
    "storage.transaction": ({ ops }) => {
      const steps = plan(ops);
      const next = new Map(values);
      for (const step of steps) {
        if (step.op === "set") {
          sizeOf(step.key, step.value);
          next.set(step.key, step.value);
        } else {
          next.delete(step.key);
        }
      }
      checkQuota(next); // throws before anything is applied
      values.clear();
      for (const [k, v] of next) values.set(k, v);
      return { applied: true, count: steps.length };
    },
  };

  return { fakes, state };
}

// ---------------------------------------------------------------- jobs

export type JobState = "queued" | "queued_local" | "running" | "succeeded" | "failed" | "cancelled" | "blocked";

export interface JobRecord {
  id: string;
  type: string;
  state: JobState;
  attempts: number;
  createdAt: string;
  updatedAt: string;
  nextAttemptAt?: string;
  error?: string;
  input?: unknown;
  idempotencyKey: string;
}

const TERMINAL: readonly JobState[] = ["succeeded", "failed"];

export interface JobsState {
  jobs: JobRecord[];
}

/** `jobs.*` fakes: submit is idempotent per `idempotencyKey`, cancel is CANCELLED-safe and CONFLICT on terminal. */
export function jobsFakes(now: () => number, options: { maxPerHour?: number } = {}): {
  fakes: Record<string, Fake>;
  state: JobsState;
} {
  const jobs: JobRecord[] = [];
  const byKey = new Map<string, JobRecord>();
  let seq = 0;
  const iso = () => new Date(now()).toISOString();

  function projection(job: JobRecord): Record<string, unknown> {
    return {
      id: job.id,
      type: job.type,
      state: job.state,
      attempts: job.attempts,
      createdAt: job.createdAt,
      updatedAt: job.updatedAt,
      ...(job.nextAttemptAt === undefined ? {} : { nextAttemptAt: job.nextAttemptAt }),
      ...(job.error === undefined ? {} : { error: job.error }),
    };
  }

  function need(id: unknown): JobRecord {
    const job = jobs.find((row) => row.id === String(id));
    if (job === undefined) fail("NOT_FOUND", `job ${String(id)} is unknown`);
    return job;
  }

  const fakes: Record<string, Fake> = {
    "jobs.submit": ({ type, input, idempotencyKey }) => {
      const kind = String(type);
      const key = String(idempotencyKey);
      const payload = JSON.stringify(input ?? null);
      const existing = byKey.get(key);
      if (existing !== undefined) {
        if (existing.type !== kind || JSON.stringify(existing.input ?? null) !== payload) {
          fail("CONFLICT", `jobs.submit: idempotencyKey ${key} was already used for a different job`);
        }
        // A replay is not new work: it never consumes the hourly budget.
        return { id: existing.id, state: existing.state, duplicate: true };
      }
      const limit = options.maxPerHour ?? capabilityLimit("jobs.submit", "maxPerHour", 200);
      const hourAgo = now() - 3_600_000;
      const recent = jobs.filter((job) => Date.parse(job.createdAt) >= hourAgo).length;
      if (recent >= limit) fail("QUOTA", `jobs.submit: ${String(limit)} jobs per hour exceeded`);
      seq += 1;
      const stamp = iso();
      const job: JobRecord = {
        id: fakeUuid("1", seq),
        type: kind,
        state: "queued",
        attempts: 0,
        createdAt: stamp,
        updatedAt: stamp,
        input,
        idempotencyKey: key,
      };
      jobs.push(job);
      byKey.set(key, job);
      return { id: job.id, state: job.state, duplicate: false };
    },
    "jobs.get": ({ id }) => projection(need(id)),
    "jobs.list": ({ state, limit, cursor }) => {
      const max = checkLimit(limit, "jobs.list", 200, 50);
      const offset = cursorOffset(cursor, "jobs.list");
      const filter = state === undefined ? undefined : String(state);
      if (filter !== undefined && !["queued", "queued_local", "running", "succeeded", "failed", "cancelled", "blocked"].includes(filter)) {
        fail("INVALID_ARGUMENT", `jobs.list: unknown state filter ${filter}`);
      }
      const rows = jobs.filter((job) => filter === undefined || job.state === filter);
      const slice = rows.slice(offset, offset + max);
      const next = offset + slice.length;
      return { jobs: slice.map(projection), ...(next < rows.length ? { nextCursor: `c${String(next)}` } : {}) };
    },
    "jobs.cancel": ({ id }) => {
      const job = need(id);
      if (TERMINAL.includes(job.state)) fail("CONFLICT", `job ${job.id} already ${job.state}`);
      if (job.state !== "cancelled") {
        job.state = "cancelled";
        job.updatedAt = iso();
      }
      return { id: job.id, state: job.state };
    },
  };

  return { fakes, state: { jobs } };
}

// ---------------------------------------------------------------- outbox

export type OutboxStatus = "queued_local" | "queued" | "sending" | "delivered" | "failed" | "cancelled" | "blocked";

export interface OutboxRecord {
  id: string;
  operation: string;
  status: OutboxStatus;
  attempts: number;
  capturedAt: string;
  target?: string;
  error?: string;
  payload?: unknown;
  idempotencyKey: string;
}

const SETTLED: readonly OutboxStatus[] = ["delivered", "cancelled"];

export interface OutboxState {
  items: OutboxRecord[];
}

/** `outbox.*` fakes: enqueue is idempotent per `idempotencyKey`, retry/cancel follow the documented states. */
export function outboxFakes(now: () => number, options: { maxItems?: number } = {}): {
  fakes: Record<string, Fake>;
  state: OutboxState;
} {
  const items: OutboxRecord[] = [];
  const byKey = new Map<string, OutboxRecord>();
  let seq = 0;
  const iso = () => new Date(now()).toISOString();

  function projection(item: OutboxRecord): Record<string, unknown> {
    return {
      id: item.id,
      operation: item.operation,
      status: item.status,
      attempts: item.attempts,
      capturedAt: item.capturedAt,
      ...(item.target === undefined ? {} : { target: item.target }),
      ...(item.error === undefined ? {} : { error: item.error }),
    };
  }

  function need(id: unknown): OutboxRecord {
    const item = items.find((row) => row.id === String(id));
    if (item === undefined) fail("NOT_FOUND", `outbox item ${String(id)} is unknown`);
    return item;
  }

  const fakes: Record<string, Fake> = {
    "outbox.enqueue": ({ operation, payload, idempotencyKey, target }) => {
      const key = String(idempotencyKey);
      const kind = String(operation);
      const bytes = jsonBytes(payload ?? null);
      if (bytes > capabilityLimit("outbox.enqueue", "maxPayloadBytes", 262144)) {
        fail("QUOTA", `outbox.enqueue: payload of ${String(bytes)} bytes exceeds the payload limit`);
      }
      const existing = byKey.get(key);
      if (existing !== undefined) {
        if (existing.operation !== kind || JSON.stringify(existing.payload ?? null) !== JSON.stringify(payload ?? null)) {
          fail("CONFLICT", `outbox.enqueue: idempotencyKey ${key} was already used for a different operation`);
        }
        return { id: existing.id, status: existing.status };
      }
      if (items.length >= (options.maxItems ?? capabilityLimit("outbox.enqueue", "maxItems", 512))) fail("QUOTA", "outbox is full");
      seq += 1;
      const item: OutboxRecord = {
        id: fakeUuid("2", seq),
        operation: kind,
        status: "queued_local",
        attempts: 0,
        capturedAt: iso(),
        payload,
        idempotencyKey: key,
        ...(target === undefined ? {} : { target: String(target) }),
      };
      items.push(item);
      byKey.set(key, item);
      return { id: item.id, status: item.status };
    },
    "outbox.status": ({ id }) => {
      if (id === undefined) {
        return {
          items: items.map(projection),
          pending: items.filter((item) => !SETTLED.includes(item.status) && item.status !== "failed").length,
        };
      }
      return { items: [projection(need(id))], pending: items.filter((item) => !SETTLED.includes(item.status) && item.status !== "failed").length };
    },
    "outbox.retry": ({ id }) => {
      const item = need(id);
      if (SETTLED.includes(item.status)) fail("CONFLICT", `outbox item ${item.id} is ${item.status} and cannot be retried`);
      item.status = "sending";
      item.attempts += 1;
      delete item.error;
      return { id: item.id, status: item.status };
    },
    "outbox.cancel": ({ id }) => {
      const item = need(id);
      if (item.status === "delivered") fail("CONFLICT", `outbox item ${item.id} was already delivered`);
      if (item.status !== "cancelled") item.status = "cancelled";
      return { id: item.id, status: item.status };
    },
  };

  return { fakes, state: { items } };
}

// ---------------------------------------------------------------- voice

export type DictationEntry =
  | string
  | { text: string; source?: "native" | "remote" | "typed" }
  | { cancelled: true; source?: "native" | "remote" | "typed" }
  | { error: { code: string; message: string } };

export interface VoiceOptions {
  dictation?: DictationEntry[];
  recordings?: { text?: string; cancelled?: boolean; durationMs?: number; bytes?: number }[];
}

export interface Recording {
  handle: string;
  durationMs: number;
  bytes: number;
  text: string;
}

export interface VoiceState {
  recordings: Recording[];
  dictationScript: DictationEntry[];
}

const MAX_DICTATION_CHARS = 32768;

/**
 * `voice.*` fakes driven by a script. The script is consumed in order; every entry is either a spoken
 * string, `{ text, source }`, an explicit `{ cancelled: true }`, or an error to surface. An exhausted
 * (or empty) script answers `cancelled`, which is what a user who never spoke produces.
 */
export function voiceFakes(options: VoiceOptions = {}): { fakes: Record<string, Fake>; state: VoiceState } {
  const script = [...(options.dictation ?? [])];
  const recordingScript = [...(options.recordings ?? [])];
  const recordings: Recording[] = [];
  let handleSeq = 0;

  function nextDictation(): Record<string, unknown> {
    const entry = script.shift();
    if (entry === undefined) return { cancelled: true, source: "typed" };
    if (typeof entry === "string") {
      if (entry.length > MAX_DICTATION_CHARS) fail("INVALID_ARGUMENT", `dictation text exceeds ${String(MAX_DICTATION_CHARS)} chars`);
      return { cancelled: false, text: entry, source: "typed" };
    }
    if ("error" in entry) fail(entry.error.code, entry.error.message);
    if ("cancelled" in entry) return { cancelled: true, source: entry.source ?? "typed" };
    if (entry.text.length > MAX_DICTATION_CHARS) fail("INVALID_ARGUMENT", `dictation text exceeds ${String(MAX_DICTATION_CHARS)} chars`);
    return { cancelled: false, text: entry.text, source: entry.source ?? "typed" };
  }

  const fakes: Record<string, Fake> = {
    "voice.dictate": ({ maxSeconds }) => {
      if (maxSeconds !== undefined && (typeof maxSeconds !== "number" || maxSeconds < 1 || maxSeconds > 120)) {
        fail("INVALID_ARGUMENT", `voice.dictate: maxSeconds must be 1..120, got ${String(maxSeconds)}`);
      }
      return nextDictation();
    },
    "voice.record": () => {
      const entry = recordingScript.shift();
      if (entry === undefined || entry.cancelled === true) return { cancelled: true };
      handleSeq += 1;
      const recording: Recording = {
        handle: `mockrec${String(handleSeq).padStart(4, "0")}`,
        durationMs: entry.durationMs ?? 1000,
        bytes: entry.bytes ?? 1024,
        text: entry.text ?? "",
      };
      recordings.push(recording);
      return { cancelled: false, handle: recording.handle, durationMs: recording.durationMs, bytes: recording.bytes };
    },
    "voice.transcribe": ({ handle }) => {
      const recording = recordings.find((row) => row.handle === String(handle));
      if (recording === undefined) fail("NOT_FOUND", `no recording with handle ${String(handle)}`);
      return { text: recording.text, durationMs: recording.durationMs };
    },
  };

  return { fakes, state: { recordings, dictationScript: script } };
}

// ---------------------------------------------------------------- log

export type LogLevel = "debug" | "info" | "warn" | "error";

/** One line the app logged, exactly as the mock host's log ring holds it. */
export interface LogLine {
  level: LogLevel;
  message: string;
  /** Structured data as the app sent it (absent when it sent none). */
  data?: unknown;
  /** Mock host clock (ms) at the moment the line was accepted. */
  at: number;
}

export interface LogState {
  /** Accepted lines, oldest first; the ring keeps the newest `maxLines` of them. */
  lines: LogLine[];
}

/** `log.*` budget window; same 60 s window the preview provider uses. */
const RATE_WINDOW_MS = 60_000;
/**
 * Mock log ring size. RR36-009: it used to be 1000, i.e. larger than every host it stands in for, so a
 * test could assert history a real host had already dropped. It now equals the preview host's bound
 * (`packages/preview/src/host.ts` `MAX_LOG_RING = 500`), the host these fakes follow elsewhere; the
 * Apple host trims harder (`CapabilityBroker.swift` keeps 200), so a test that models the watch passes
 * `maxLines: 200`.
 */
const DEFAULT_LOG_RING = 500;

/** Registry `log.json` `$defs/jsonValue` bounds — the same numbers the preview provider enforces. */
const MAX_JSON_STRING_LEN = 262_144;
const MAX_JSON_ARRAY_ITEMS = 1024;
const MAX_JSON_OBJECT_PROPS = 1024;
const MAX_JSON_KEY_LEN = 256;

function isPlainJsonValueHost(value: unknown): value is Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value) as unknown;
  return proto === Object.prototype || proto === null;
}

/**
 * RR36-009: mirror of `packages/preview/src/providers/log.ts` `validateJsonValue` — same rules, same
 * message texts, same root path (`data`). A cyclic `data` used to escape `JSON.stringify` as a bare
 * `TypeError`, which the mock host reported as `INTERNAL`: a caller bug answered with a non-retryable
 * server-fault code, where the preview answers `INVALID_ARGUMENT` (a code the registry does declare for
 * `log.*`). Keeping the texts identical is what makes a harness failure read like a preview failure,
 * which is why the fake fails with this string *unprefixed*: the preview passes `dataErr` straight to
 * `fail` (`packages/preview/src/providers/log.ts:134-137`), so the only way the fake's answer can be
 * the preview's answer byte for byte is to add nothing around it (RR38-004).
 */
function validateLogData(value: unknown, path = "data", seen = new Set<object>()): string | null {
  if (value === null || typeof value === "boolean") return null;
  if (typeof value === "number") {
    return Number.isFinite(value) ? null : `${path} must be a finite number`;
  }
  if (typeof value === "string") {
    return value.length <= MAX_JSON_STRING_LEN ? null : `${path} exceeds max string length of ${MAX_JSON_STRING_LEN}`;
  }
  if (Array.isArray(value)) {
    if (seen.has(value)) return `${path} contains a circular reference`;
    if (value.length > MAX_JSON_ARRAY_ITEMS) {
      return `${path} exceeds max array items of ${MAX_JSON_ARRAY_ITEMS}`;
    }
    seen.add(value);
    for (let i = 0; i < value.length; i++) {
      const err = validateLogData(value[i], `${path}[${i}]`, seen);
      if (err) {
        seen.delete(value);
        return err;
      }
    }
    seen.delete(value);
    return null;
  }
  if (isPlainJsonValueHost(value)) {
    if (seen.has(value)) return `${path} contains a circular reference`;
    const keys = Object.keys(value);
    if (keys.length > MAX_JSON_OBJECT_PROPS) {
      return `${path} exceeds max object properties of ${MAX_JSON_OBJECT_PROPS}`;
    }
    seen.add(value);
    for (const key of keys) {
      if (key.length > MAX_JSON_KEY_LEN) {
        seen.delete(value);
        return `${path} property name '${key.slice(0, 32)}...' exceeds ${MAX_JSON_KEY_LEN} chars`;
      }
      const err = validateLogData(value[key], `${path}.${key}`, seen);
      if (err) {
        seen.delete(value);
        return err;
      }
    }
    seen.delete(value);
    return null;
  }
  return `${path} must be a JSON value`;
}

/**
 * `log.*` fakes. The registry output schema of every log method is `{accepted: true}`
 * (`protocol/capabilities/log.json`) — a mock that answers anything else makes the host reject its own
 * reply, which is why this shape is asserted by test/registry-results.test.ts. Argument rules and
 * budgets follow the preview provider (`packages/preview/src/providers/log.ts`): an empty or over-long
 * message is `INVALID_ARGUMENT`, a `data` value outside the registry's `jsonValue` grammar (a cycle, a
 * `BigInt`, a function, a non-finite number) is `INVALID_ARGUMENT` carrying that provider's text
 * verbatim — unprefixed, because that is what the provider emits (RR38-004) — and oversized data or an
 * over-run per-minute budget is `QUOTA`. The `log.<level>: ` prefix on the answers whose wording is
 * this package's own is house style for method-scoped failures (`checkLimit`, the `storage.*` and
 * `jobs.*` fakes), not a preview habit. The accepted line goes to an in-memory
 * ring, so a test can assert what the app logged; the ring is bounded by `maxLines` (default: the
 * preview host's 500), `now` is the mock host clock, so `host.advance()` clears the rate window
 * deterministically.
 */
export function logFakes(
  now: () => number = () => 0,
  options: { maxPerMinute?: number; maxLines?: number } = {},
): { fakes: Record<string, Fake>; state: LogState } {
  const maxMessageBytes = capabilityLimit("log.info", "maxMessageBytes", 4096);
  const maxDataBytes = capabilityLimit("log.info", "maxDataBytes", 8192);
  const maxPerMinute = options.maxPerMinute ?? capabilityLimit("log.info", "maxPerMinute", 120);
  const maxLines = options.maxLines ?? DEFAULT_LOG_RING;
  const lines: LogLine[] = [];
  const stamps: number[] = [];

  /** Sliding one-minute window on the host clock, like the preview limiter. */
  function overBudget(at: number): boolean {
    const cutoff = at - RATE_WINDOW_MS;
    while (stamps.length > 0 && Number(stamps[0]) <= cutoff) stamps.shift();
    return stamps.length >= maxPerMinute;
  }

  function logMethod(level: LogLevel): Fake {
    return (args) => {
      const message = args["message"];
      if (typeof message !== "string" || message.length === 0) {
        fail("INVALID_ARGUMENT", `log.${level}: message must be a non-empty string`);
      }
      const bytes = Buffer.byteLength(message, "utf8");
      if (bytes > maxMessageBytes) {
        fail("INVALID_ARGUMENT", `log.${level}: message is ${String(bytes)} bytes, over the registry limit of ${String(maxMessageBytes)}`);
      }
      let serialized: string | undefined;
      if (args["data"] !== undefined) {
        const dataError = validateLogData(args["data"]);
        // No `log.<level>: ` prefix here or in the catch below: these two texts are the preview's, and
        // the preview emits them bare (RR38-004). The prefix stays on the answers whose wording is
        // this package's own.
        if (dataError !== null) fail("INVALID_ARGUMENT", dataError);
        try {
          serialized = JSON.stringify(args["data"]);
        } catch {
          // Defensive: a getter that throws, or a `toJSON` that produces a cycle, must not escape as a
          // bare TypeError either (RR36-009) — the preview answers the same code for the same cause.
          fail("INVALID_ARGUMENT", "data must be a JSON value");
        }
        if (Buffer.byteLength(serialized, "utf8") > maxDataBytes) {
          fail("QUOTA", `log.${level}: data is over the registry limit of ${String(maxDataBytes)} bytes`);
        }
      }
      const at = now();
      if (overBudget(at)) fail("QUOTA", `log.${level}: more than ${String(maxPerMinute)} lines per minute`);
      stamps.push(at);
      lines.push({ level, message, at, ...(serialized === undefined ? {} : { data: args["data"] }) });
      while (lines.length > maxLines) lines.shift();
      return { accepted: true };
    };
  }

  const fakes: Record<string, Fake> = {
    "log.debug": logMethod("debug"),
    "log.info": logMethod("info"),
    "log.warn": logMethod("warn"),
    "log.error": logMethod("error"),
  };

  return { fakes, state: { lines } };
}
