import type { LogLevel } from "../protocol/types.js";
import { fail, ok, type MethodMetadata, type ProviderResult } from "./types.js";

export const MAX_LOG_MESSAGE_BYTES = 4096;
export const MAX_LOG_DATA_BYTES = 8192;
export const MAX_LOGS_PER_MINUTE = 120;
const RATE_WINDOW_MS = 60_000;
const MAX_JSON_STRING_LEN = 262_144;
const MAX_JSON_ARRAY_ITEMS = 1024;
const MAX_JSON_OBJECT_PROPS = 1024;
const MAX_JSON_KEY_LEN = 256;

const ALLOWED_LOG_KEYS = new Set(["message", "data"]);
const encoder = new TextEncoder();

export function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value) as unknown;
  return proto === Object.prototype || proto === null;
}

export function rejectUnexpectedKeys(
  args: Record<string, unknown>,
  allowed: ReadonlySet<string>,
  method: string,
): ProviderResult | null {
  for (const key of Object.keys(args)) {
    if (!allowed.has(key)) {
      return fail("INVALID_ARGUMENT", `${method} received unexpected argument '${key}'`);
    }
  }
  return null;
}

/** Validate a value against the registry `$defs/jsonValue` schema (used by `log.*` and `navigation.*`). */
export function validateJsonValue(value: unknown, path = "$", seen = new Set<object>()): string | null {
  if (value === null || typeof value === "boolean") return null;
  if (typeof value === "number") {
    return Number.isFinite(value) ? null : `${path} must be a finite number`;
  }
  if (typeof value === "string") {
    return value.length <= MAX_JSON_STRING_LEN
      ? null
      : `${path} exceeds max string length of ${MAX_JSON_STRING_LEN}`;
  }
  if (Array.isArray(value)) {
    if (seen.has(value)) return `${path} contains a circular reference`;
    if (value.length > MAX_JSON_ARRAY_ITEMS) {
      return `${path} exceeds max array items of ${MAX_JSON_ARRAY_ITEMS}`;
    }
    seen.add(value);
    for (let i = 0; i < value.length; i++) {
      const err = validateJsonValue(value[i], `${path}[${i}]`, seen);
      if (err) {
        seen.delete(value);
        return err;
      }
    }
    seen.delete(value);
    return null;
  }
  if (isPlainObject(value)) {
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
      const err = validateJsonValue(value[key], `${path}.${key}`, seen);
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

export interface LogLimiter {
  tryAcquire(nowMs: number): boolean;
  reset(): void;
}

export function createLogLimiter(maxPerMinute = MAX_LOGS_PER_MINUTE): LogLimiter {
  const timestamps: number[] = [];

  return {
    tryAcquire(nowMs) {
      while (timestamps.length > 0 && nowMs - timestamps[0]! >= RATE_WINDOW_MS) {
        timestamps.shift();
      }
      if (timestamps.length >= maxPerMinute) {
        return false;
      }
      timestamps.push(nowMs);
      return true;
    },
    reset() {
      timestamps.length = 0;
    },
  };
}

export function createLogMethods(limiter: LogLimiter = createLogLimiter()): MethodMetadata[] {
  function makeLogMethod(level: LogLevel): MethodMetadata {
    const methodId = `log.${level}`;
    return {
      id: `log.${level}`,
      version: 1,
      grant: null,
      location: "device",
      offline: "works",
      handler(args, ctx) {
        const badKey = rejectUnexpectedKeys(args, ALLOWED_LOG_KEYS, methodId);
        if (badKey) return badKey;

        const msg = args["message"];
        if (typeof msg !== "string" || msg.length === 0 || msg.length > MAX_LOG_MESSAGE_BYTES) {
          return fail("INVALID_ARGUMENT", "log message must be a non-empty string <= 4096 chars");
        }
        if (encoder.encode(msg).byteLength > MAX_LOG_MESSAGE_BYTES) {
          return fail("INVALID_ARGUMENT", `log message exceeds ${MAX_LOG_MESSAGE_BYTES} UTF-8 bytes`);
        }

        let serializedData: string | undefined;
        if (args["data"] !== undefined) {
          const dataErr = validateJsonValue(args["data"], "data");
          if (dataErr) {
            return fail("INVALID_ARGUMENT", dataErr);
          }
          serializedData = JSON.stringify(args["data"]);
          if (encoder.encode(serializedData).byteLength > MAX_LOG_DATA_BYTES) {
            return fail("QUOTA", `${methodId} data exceeds ${MAX_LOG_DATA_BYTES} bytes`);
          }
        }

        if (!limiter.tryAcquire(ctx.now())) {
          return fail("QUOTA", `log rate limit of ${MAX_LOGS_PER_MINUTE} entries per minute exceeded`);
        }

        const suffix = serializedData !== undefined ? ` ${serializedData}` : "";
        ctx.addLog(level, `${msg}${suffix}`);
        return ok({ accepted: true });
      },
    };
  }

  return [
    makeLogMethod("debug"),
    makeLogMethod("info"),
    makeLogMethod("warn"),
    makeLogMethod("error"),
  ];
}

export const logMethods: MethodMetadata[] = createLogMethods();
