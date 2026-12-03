import {
  DEFAULT_CALL_TIMEOUT_MS,
  MAX_PENDING_CALLS,
  PROTOCOL_VERSION,
  SmushError,
  errorMessage,
} from "./errors.js";
import { clearHostTimer, setHostTimer } from "./host.js";
import type { TimerHandle } from "./host.js";
import { postMessage } from "./messaging.js";
import type { BridgeRequest, BridgeResponse, SmushErrorShape } from "./wire.js";

export interface CallOptions {
  /** methodVersion of the capability method (default 1). */
  version?: number;
  /** Deadline for this request; 0 disables it. Defaults to 30s. */
  timeoutMs?: number;
}

interface Pending {
  requestId: string;
  method: string;
  resolve: (value: unknown) => void;
  reject: (err: Error) => void;
  timer?: { handle: TimerHandle };
}

const pending = new Map<string, Pending>();
const byMethod = new Map<string, number>();
let requestSeq = 0;
let down = false;

const METHOD_PATTERN = /^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$/;

/**
 * Capability bridge call (R-04, SDK-04). The returned promise settles exactly once: by the matching
 * `bridge.response`, by a timeout (TIMEOUT, retryable), or by runtime shutdown (CANCELLED).
 */
export async function call<T = unknown>(
  method: string,
  args: Record<string, unknown> = {},
  opts: CallOptions = {},
): Promise<T> {
  if (down) throw new SmushError("CANCELLED", "runtime shut down", false);
  if (typeof method !== "string" || !METHOD_PATTERN.test(method)) {
    throw new SmushError("INVALID_ARGUMENT", `invalid bridge method name: ${String(method)}`, false);
  }
  if (args === null || typeof args !== "object" || Array.isArray(args)) {
    throw new SmushError("INVALID_ARGUMENT", `${method}: args must be a plain object`, false);
  }
  if (pending.size >= MAX_PENDING_CALLS) {
    throw new SmushError("QUOTA", `too many pending bridge calls (max ${MAX_PENDING_CALLS})`, true);
  }
  const version = opts.version ?? 1;
  if (!Number.isInteger(version) || version < 1 || version > 1000) {
    throw new SmushError("INVALID_ARGUMENT", `${method}: methodVersion must be an integer 1..1000`, false);
  }
  const timeoutMs = opts.timeoutMs ?? DEFAULT_CALL_TIMEOUT_MS;
  if (!Number.isFinite(timeoutMs) || timeoutMs < 0) {
    throw new SmushError("INVALID_ARGUMENT", `${method}: timeoutMs must be >= 0`, false);
  }

  const requestId = `r${(requestSeq += 1)}`;
  const request: BridgeRequest = { v: PROTOCOL_VERSION, requestId, method, methodVersion: version, args };

  return await new Promise<T>((resolve, reject) => {
    const entry: Pending = { requestId, method, resolve: resolve as (value: unknown) => void, reject };
    pending.set(requestId, entry);
    byMethod.set(method, (byMethod.get(method) ?? 0) + 1);

    if (timeoutMs > 0) {
      const handle = setHostTimer(() => {
        settle(requestId, {
          reject: new SmushError("TIMEOUT", `${method}: timed out after ${timeoutMs}ms`, true, {
            timeoutMs,
          }),
        });
      }, timeoutMs);
      if (handle !== undefined) entry.timer = { handle };
    }

    try {
      postMessage({ type: "bridge.request", request });
    } catch (err) {
      const failure =
        err instanceof SmushError
          ? err
          : new SmushError("INVALID_ARGUMENT", `${method}: ${errorMessage(err)}`, false);
      settle(requestId, { reject: failure });
    }
  });
}

interface Outcome {
  value?: unknown;
  reject?: Error;
}

/** Settle one pending request; returns false when the id is unknown or already settled. */
function settle(requestId: string, outcome: Outcome): boolean {
  const entry = pending.get(requestId);
  if (entry === undefined) return false;
  pending.delete(requestId);
  releaseMethod(entry.method);
  if (entry.timer !== undefined) clearHostTimer(entry.timer.handle);
  if (outcome.reject !== undefined) entry.reject(outcome.reject);
  else entry.resolve(outcome.value);
  return true;
}

function releaseMethod(method: string): void {
  const count = byMethod.get(method);
  if (count === undefined) return;
  if (count > 1) byMethod.set(method, count - 1);
  else byMethod.delete(method);
}

/** Handle a host `bridge.response`: settled once, late/unknown/duplicate ids dropped (§6.1, SDK-04). */
export function handleBridgeResponse(response: BridgeResponse): void {
  if (response === null || typeof response !== "object") return;
  const requestId = typeof response.requestId === "string" ? response.requestId : "";
  if (!pending.has(requestId)) return;
  if (response.ok === true) {
    settle(requestId, { value: response.result });
    return;
  }
  const error: SmushErrorShape =
    response.error ?? { code: "INTERNAL", message: "bridge response missing error", retryable: false };
  settle(requestId, { reject: SmushError.fromShape(error) });
}

/** Reject every pending call with CANCELLED and stop accepting new ones. */
export function shutdownBridge(): number {
  down = true;
  const ids = [...pending.keys()];
  for (const id of ids) {
    settle(id, {
      reject: new SmushError("CANCELLED", "runtime shut down before the response arrived", false),
    });
  }
  return ids.length;
}

export function isBridgeDown(): boolean {
  return down;
}

export function pendingCount(): number {
  return pending.size;
}

/** Test hook: method names currently holding pending calls (quota introspection). */
export function pendingMethods(): string[] {
  return [...byMethod.keys()];
}

/** Test hook / instance reload: forget the shutdown flag and drop bookkeeping without rejecting. */
export function resetBridge(): void {
  for (const entry of pending.values()) {
    if (entry.timer !== undefined) clearHostTimer(entry.timer.handle);
  }
  pending.clear();
  byMethod.clear();
  down = false;
}

/** Test hook: request ids restart at r1. */
export function resetRequestSeq(): void {
  requestSeq = 0;
}
