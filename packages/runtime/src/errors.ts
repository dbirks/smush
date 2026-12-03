import { ERROR_CODES } from "./wire.js";
import type { ErrorCode, SmushErrorShape } from "./wire.js";

/** Documented budgets (docs/ARCHITECTURE.md §6.1, spec R-01/R-04). */
export const PROTOCOL_VERSION = 1;
export const MAX_PENDING_CALLS = 256;
export const MAX_MESSAGE_BYTES = 1024 * 1024;
export const DEFAULT_CALL_TIMEOUT_MS = 30_000;
export const MAX_LOG_CHARS = 4096;

/** Typed SDK error (error.v1 / R-04). */
export class SmushError extends Error {
  readonly code: ErrorCode;
  readonly retryable: boolean;
  readonly details?: Record<string, unknown>;

  constructor(code: ErrorCode, message: string, retryable = false, details?: Record<string, unknown>) {
    super(message);
    this.name = "SmushError";
    this.code = code;
    this.retryable = retryable;
    if (details !== undefined) this.details = details;
  }

  static fromShape(shape: SmushErrorShape): SmushError {
    const code = (ERROR_CODES as readonly string[]).includes(shape.code)
      ? (shape.code as ErrorCode)
      : "INTERNAL";
    const message = typeof shape.message === "string" && shape.message !== "" ? shape.message : "bridge error";
    return new SmushError(code, message.slice(0, 2048), shape.retryable === true, shape.details);
  }

  toShape(): SmushErrorShape {
    const shape: SmushErrorShape = { code: this.code, message: this.message, retryable: this.retryable };
    if (this.details !== undefined) shape.details = this.details;
    return shape;
  }
}

export function errorMessage(err: unknown): string {
  if (err instanceof Error) return err.message;
  if (typeof err === "string") return err;
  try {
    return JSON.stringify(err) ?? String(err);
  } catch {
    return String(err);
  }
}

export function errorStack(err: unknown): string | undefined {
  if (err instanceof Error && typeof err.stack === "string") return err.stack;
  return undefined;
}
