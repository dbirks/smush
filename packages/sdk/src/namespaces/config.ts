import { invoke } from "../invoke.js";
import type { ConfigGetResult } from "@smush/protocol";

/**
 * Nonsecret per-install settings validated against the app's declared config
 * schema (CFG-01). Registry: `config.get`.
 *
 * @typeParam T result shape; defaults to the registry result
 *   `{ values, aliases }`. Narrow it to the app's own settings type.
 */
export async function get<T = ConfigGetResult>(): Promise<T> {
  return (await invoke("config.get", {})) as unknown as T;
}

/** The config namespace (K-01). */
export const config = { get };
