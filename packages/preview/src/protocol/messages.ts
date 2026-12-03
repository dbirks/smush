import {
  MAX_MESSAGE_BYTES,
  type DebugCommand,
  type FrameToParentMessage,
  type GuestToHostMessage,
  type LogLevel,
  type ParentToFrameMessage,
  type PreviewProfile,
  type SimSettings,
  type UiEvent,
  type UiEventType,
} from "./types.js";

const encoder = new TextEncoder();

const PROFILES = new Set<PreviewProfile>(["watch", "iphone", "android"]);
const LOG_LEVELS = new Set<LogLevel>(["debug", "info", "warn", "error"]);
const EVENT_TYPES = new Set<UiEventType>([
  "press",
  "change",
  "submit",
  "toggle",
  "dismiss",
  "endReached",
]);
const DEBUG_COMMANDS = new Set<DebugCommand>([
  "snapshot",
  "tap",
  "input",
  "scroll",
  "wait",
  "inspect",
  "logs",
  "screenshot",
  "eval",
]);
const HANDLER_RE = /^h[0-9]{1,15}$/;
const REQUEST_ID_RE = /^r[0-9]{1,15}$/;
const METHOD_RE = /^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$/;

export function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * Ensures value contains no NaN, Infinity, functions, symbols, undefined in arrays,
 * or cyclic references, and serializes within maxBytes (default 1 MiB).
 */
export function assertJsonSafeAndSized(
  value: unknown,
  maxBytes = MAX_MESSAGE_BYTES,
): { ok: true; json: string; bytes: number } | { ok: false; error: string } {
  const seen = new Set<object>();
  function check(v: unknown): string | null {
    if (v === null || typeof v === "boolean" || typeof v === "string") return null;
    if (typeof v === "number") {
      return Number.isFinite(v) ? null : "Non-finite number (NaN/Infinity) is not allowed";
    }
    if (typeof v === "undefined") return null;
    if (typeof v !== "object") {
      return `Unsupported value type: ${typeof v}`;
    }
    if (seen.has(v)) {
      return "Cyclic reference is not allowed";
    }
    seen.add(v);
    try {
      if (Array.isArray(v)) {
        for (const item of v) {
          if (item === undefined) {
            return "Array items cannot be undefined";
          }
          const err = check(item);
          if (err) return err;
        }
      } else {
        for (const val of Object.values(v)) {
          const err = check(val);
          if (err) return err;
        }
      }
      return null;
    } finally {
      seen.delete(v);
    }
  }

  const shapeErr = check(value);
  if (shapeErr) return { ok: false, error: shapeErr };

  let json: string;
  try {
    json = JSON.stringify(value);
  } catch (err) {
    return { ok: false, error: err instanceof Error ? err.message : "Serialization failed" };
  }
  const bytes = encoder.encode(json).byteLength;
  if (bytes > maxBytes) {
    return { ok: false, error: `Message size ${bytes} bytes exceeds limit of ${maxBytes} bytes` };
  }
  return { ok: true, json, bytes };
}

export function validateUiEvent(raw: unknown): raw is UiEvent {
  if (!isPlainObject(raw)) return false;
  for (const k of Object.keys(raw)) {
    if (
      k !== "instanceId" &&
      k !== "revision" &&
      k !== "nodeId" &&
      k !== "eventType" &&
      k !== "handlerId" &&
      k !== "payload"
    ) {
      return false;
    }
  }
  if (typeof raw["instanceId"] !== "string" || raw["instanceId"].length === 0 || raw["instanceId"].length > 64) {
    return false;
  }
  if (typeof raw["revision"] !== "number" || !Number.isInteger(raw["revision"]) || raw["revision"] < 0) {
    return false;
  }
  if (typeof raw["nodeId"] !== "string" || raw["nodeId"].length === 0 || raw["nodeId"].length > 64) {
    return false;
  }
  if (typeof raw["eventType"] !== "string" || !EVENT_TYPES.has(raw["eventType"] as UiEventType)) {
    return false;
  }
  if (typeof raw["handlerId"] !== "string" || !HANDLER_RE.test(raw["handlerId"])) {
    return false;
  }
  if (raw["payload"] !== undefined) {
    if (!isPlainObject(raw["payload"])) return false;
    const keys = Object.keys(raw["payload"]);
    if (keys.length > 1 || (keys.length === 1 && keys[0] !== "value")) return false;
    const val = raw["payload"]["value"];
    if (val !== undefined) {
      if (typeof val === "string") {
        if (val.length > 4096) return false;
      } else if (typeof val === "number") {
        if (!Number.isFinite(val)) return false;
      } else if (typeof val !== "boolean") {
        return false;
      }
    }
  }
  return true;
}

export function validateSimSettings(raw: unknown): raw is SimSettings {
  if (!isPlainObject(raw)) return false;
  for (const k of Object.keys(raw)) {
    if (k !== "offline" && k !== "permissions" && k !== "dictationText" && k !== "jobOutcome") {
      return false;
    }
  }
  if (raw["offline"] !== undefined && typeof raw["offline"] !== "boolean") return false;
  if (raw["dictationText"] !== undefined && raw["dictationText"] !== null && typeof raw["dictationText"] !== "string") {
    return false;
  }
  if (
    raw["jobOutcome"] !== undefined &&
    raw["jobOutcome"] !== "succeeded" &&
    raw["jobOutcome"] !== "failed" &&
    raw["jobOutcome"] !== "running" &&
    raw["jobOutcome"] !== "queued"
  ) {
    return false;
  }
  if (raw["permissions"] !== undefined) {
    const p = raw["permissions"];
    if (typeof p === "string") {
      if (p !== "granted" && p !== "denied" && p !== "prompt") return false;
    } else if (isPlainObject(p)) {
      for (const v of Object.values(p)) {
        if (v !== "granted" && v !== "denied" && v !== "prompt") return false;
      }
    } else {
      return false;
    }
  }
  return true;
}

export function validateParentToFrameMessage(raw: unknown): ParentToFrameMessage | null {
  if (!isPlainObject(raw)) return null;
  const sized = assertJsonSafeAndSized(raw);
  if (!sized.ok) return null;

  switch (raw["t"]) {
    case "load": {
      if (!Number.isSafeInteger(raw["transferId"]) || !Number.isSafeInteger(raw["chunks"]) || (raw["chunks"] as number) < 0 || (raw["chunks"] as number) > 10240 || typeof raw["sha256"] !== "string" || !/^[a-f0-9]{64}$/.test(raw["sha256"])) return null;
      if (typeof raw["profile"] !== "string" || !PROFILES.has(raw["profile"] as PreviewProfile)) {
        return null;
      }
      if (raw["manifest"] !== undefined && !isPlainObject(raw["manifest"])) return null;
      if (raw["fixtures"] !== undefined && !isPlainObject(raw["fixtures"])) return null;
      return raw as ParentToFrameMessage;
    }
    case "bundle.chunk": {
      if (!assertJsonSafeAndSized(raw, 512 * 1024).ok || !Number.isSafeInteger(raw["transferId"]) || !Number.isSafeInteger(raw["index"]) || (raw["index"] as number) < 0 || typeof raw["data"] !== "string") return null;
      return raw as ParentToFrameMessage;
    }
    case "event": {
      if (!validateUiEvent(raw["event"])) return null;
      return raw as ParentToFrameMessage;
    }
    case "debug": {
      if (typeof raw["id"] !== "string" || raw["id"].length === 0 || raw["id"].length > 128) return null;
      if (typeof raw["command"] !== "string" || !DEBUG_COMMANDS.has(raw["command"] as DebugCommand)) {
        return null;
      }
      if (raw["args"] !== undefined && !isPlainObject(raw["args"])) return null;
      return raw as ParentToFrameMessage;
    }
    case "reset":
      return { t: "reset" };
    case "sim": {
      if (!validateSimSettings(raw["setting"])) return null;
      return raw as ParentToFrameMessage;
    }
    default:
      return null;
  }
}

export function validateFrameToParentMessage(raw: unknown): FrameToParentMessage | null {
  if (!isPlainObject(raw)) return null;
  const sized = assertJsonSafeAndSized(raw);
  if (!sized.ok) return null;

  switch (raw["t"]) {
    case "ready":
      return { t: "ready" };
    case "tree":
      if (!isPlainObject(raw["tree"])) return null;
      return raw as FrameToParentMessage;
    case "log":
      if (typeof raw["level"] !== "string" || !LOG_LEVELS.has(raw["level"] as LogLevel)) return null;
      if (typeof raw["message"] !== "string") return null;
      return raw as FrameToParentMessage;
    case "debug-result":
      if (typeof raw["id"] !== "string") return null;
      if (typeof raw["ok"] !== "boolean") return null;
      return raw as FrameToParentMessage;
    case "fatal":
      if (typeof raw["message"] !== "string") return null;
      return raw as FrameToParentMessage;
    default:
      return null;
  }
}

export function parseGuestToHostMessage(
  json: string,
): { ok: true; message: GuestToHostMessage } | { ok: false; error: string } {
  if (typeof json !== "string") {
    return { ok: false, error: "Guest message must be a JSON string" };
  }
  const bytes = encoder.encode(json).byteLength;
  if (bytes > MAX_MESSAGE_BYTES) {
    return { ok: false, error: `Guest message size ${bytes} exceeds limit ${MAX_MESSAGE_BYTES}` };
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(json);
  } catch (err) {
    return { ok: false, error: err instanceof Error ? err.message : "Invalid JSON" };
  }
  if (!isPlainObject(parsed)) {
    return { ok: false, error: "Guest message must be a JSON object" };
  }

  const type = parsed["type"];
  switch (type) {
    case "bridge.request": {
      const req = isPlainObject(parsed["request"]) ? parsed["request"] : parsed;
      if (req["v"] !== 1) return { ok: false, error: "bridge.request v must be 1" };
      if (typeof req["requestId"] !== "string" || !REQUEST_ID_RE.test(req["requestId"])) {
        return { ok: false, error: "Invalid bridge.request requestId" };
      }
      if (
        typeof req["method"] !== "string" ||
        req["method"].length > 64 ||
        !METHOD_RE.test(req["method"])
      ) {
        return { ok: false, error: "Invalid bridge.request method" };
      }
      if (
        typeof req["methodVersion"] !== "number" ||
        !Number.isInteger(req["methodVersion"]) ||
        req["methodVersion"] < 1 ||
        req["methodVersion"] > 1000
      ) {
        return { ok: false, error: "Invalid bridge.request methodVersion" };
      }
      if (!isPlainObject(req["args"])) {
        return { ok: false, error: "bridge.request args must be an object" };
      }
      return {
        ok: true,
        message: {
          type: "bridge.request",
          v: 1,
          requestId: req["requestId"],
          method: req["method"],
          methodVersion: req["methodVersion"],
          args: req["args"],
        },
      };
    }
    case "ui.commit":
      return { ok: true, message: parsed as GuestToHostMessage };
    case "log":
      if (typeof parsed["level"] !== "string" || !LOG_LEVELS.has(parsed["level"] as LogLevel)) {
        return { ok: false, error: "Invalid log level" };
      }
      if (typeof parsed["message"] !== "string") {
        return { ok: false, error: "Invalid log message" };
      }
      return { ok: true, message: parsed as GuestToHostMessage };
    case "ready":
      return { ok: true, message: parsed as GuestToHostMessage };
    case "fatal":
      if (typeof parsed["message"] !== "string") {
        return { ok: false, error: "Invalid fatal message" };
      }
      return { ok: true, message: parsed as GuestToHostMessage };
    default:
      return { ok: false, error: `Unknown guest message type: '${String(type)}'` };
  }
}
