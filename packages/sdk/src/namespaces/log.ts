import { call } from "@smush/runtime";
import { capability } from "../invoke.js";

/**
 * App-scoped, bounded and sanitised structured logging (K-01). Logging is
 * fire-and-forget: the returned promise resolves once the host accepted the
 * line and never rejects, so logging cannot break app flow. Registry:
 * `log.debug` / `log.info` / `log.warn` / `log.error`.
 *
 * @param message human-readable message (host truncates and sanitises)
 * @param data optional JSON-safe structured context
 */
export async function emit(level: "debug" | "info" | "warn" | "error", message: string, data?: unknown): Promise<void> {
  try {
    const row = capability(`log.${level}`);
    const args: Record<string, unknown> = { message };
    if (data !== undefined) args.data = data;
    await call(row.id, args, { version: row.version, timeoutMs: row.timeoutMs });
  } catch {
    /* logging never surfaces errors to app code (SDK-04) */
  }
}

/** Log at debug level (K-01). Registry: `log.debug`. */
export function debug(message: string, data?: unknown): Promise<void> {
  return emit("debug", message, data);
}
/** Log at info level (K-01). Registry: `log.info`. */
export function info(message: string, data?: unknown): Promise<void> {
  return emit("info", message, data);
}
/** Log at warn level (K-01). Registry: `log.warn`. */
export function warn(message: string, data?: unknown): Promise<void> {
  return emit("warn", message, data);
}
/** Log at error level (K-01). Registry: `log.error`. */
export function error(message: string, data?: unknown): Promise<void> {
  return emit("error", message, data);
}

/** The log namespace (K-01). */
export const log = { debug, info, warn, error };
