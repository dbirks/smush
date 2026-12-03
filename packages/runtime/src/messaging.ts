import { MAX_LOG_CHARS, MAX_MESSAGE_BYTES, errorStack } from "./errors.js";
import { globals, hostGlobals, getInstanceId } from "./host.js";
import type { EntryKind, GuestMessage, LogLevel } from "./wire.js";

const LOG_LEVELS: readonly LogLevel[] = ["debug", "info", "warn", "error"];

let committed = false;
let readyPosted = false;
let firstCommitListener: ((tree: unknown) => void) | undefined;

/** True once a `ui.commit` has been posted (drives the `ready` message). */
export function hasCommitted(): boolean {
  return committed;
}

/** installGuest hooks this up so `ready` can follow the first commit. */
export function setFirstCommitListener(fn?: (tree: unknown) => void): void {
  firstCommitListener = fn;
}

/**
 * Serialize and send one guest → host message. Throws (never silently drops) when the payload is not
 * JSON-compatible: cycles, non-finite numbers, bigint, or > 1 MiB once serialized (§6.1).
 */
export function postMessage(msg: GuestMessage): void {
  const host = hostGlobals();
  if (host === undefined) {
    throw new Error("smush runtime: no host bridge installed (globalThis.__smushHost missing or malformed)");
  }
  const json = encode(msg);
  if (json.length > MAX_MESSAGE_BYTES) {
    throw new Error(`smush runtime: message of ${json.length} chars exceeds the 1 MiB limit`);
  }
  if (msg.type === "ui.commit") {
    committed = true;
    firstCommitListener?.(msg.tree);
  }
  host.post(json);
}

function encode(msg: GuestMessage): string {
  let json: string | undefined;
  try {
    json = JSON.stringify(msg, (_key, value: unknown) => {
      if (typeof value === "number" && !Number.isFinite(value)) {
        throw new Error(`non-finite number (NaN/Infinity) is not JSON-compatible`);
      }
      if (typeof value === "bigint") {
        throw new Error(`bigint is not JSON-compatible`);
      }
      return value;
    });
  } catch (err) {
    const reason = err instanceof Error ? err.message : String(err);
    throw new Error(`smush runtime: message not serializable: ${reason}`);
  }
  if (typeof json !== "string") {
    throw new Error("smush runtime: message serialized to undefined");
  }
  return json;
}

export function log(level: LogLevel, message: string): void {
  const lvl = LOG_LEVELS.includes(level) ? level : "info";
  const text = typeof message === "string" ? message : safeString(message);
  postMessage({ type: "log", level: lvl, message: text.slice(0, MAX_LOG_CHARS) });
}

/** Format console-style variadic arguments into one log line. */
export function formatArgs(args: readonly unknown[]): string {
  const parts: string[] = [];
  for (const arg of args) {
    if (typeof arg === "string") parts.push(arg);
    else parts.push(safeString(arg));
  }
  return parts.join(" ");
}

function safeString(value: unknown): string {
  if (value instanceof Error) return `${value.name}: ${value.message}`;
  if (typeof value === "symbol") return value.toString();
  if (typeof value === "function") return `[Function ${value.name || "anonymous"}]`;
  if (typeof value === "undefined") return "undefined";
  if (value === null) return "null";
  try {
    return JSON.stringify(value, cyclicSafeReplacer) ?? String(value);
  } catch {
    return String(value);
  }
}

function cyclicSafeReplacer(_key: string, value: unknown): unknown {
  if (typeof value === "number" && !Number.isFinite(value)) return String(value);
  if (typeof value === "bigint") return String(value);
  return value;
}

/** `ready` is posted at most once, after the first commit or after main resolves. */
export function postReady(entryKind: EntryKind): void {
  if (readyPosted) return;
  readyPosted = true;
  postMessage({ type: "ready", entryKind });
}

export function hasPostedReady(): boolean {
  return readyPosted;
}

export function postFatal(error: unknown): void {
  const message = error instanceof Error ? error.message : String(error);
  const stack = errorStack(error) ?? `instance=${getInstanceId()}`;
  try {
    postMessage({ type: "fatal", message: message.slice(0, 2048), stack: stack.slice(0, 8192) });
  } catch {
    // The host channel is broken; nothing else we can do from inside the guest.
    const c = globals().console;
    c?.error?.(`smush fatal: ${message}`);
  }
}

export function resetMessaging(): void {
  committed = false;
  readyPosted = false;
  firstCommitListener = undefined;
}
