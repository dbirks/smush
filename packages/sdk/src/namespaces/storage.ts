import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type GetResult = CapabilityMap["storage.get"]["result"];
type SetArgs = CapabilityMap["storage.set"]["args"];
type KeysArgs = CapabilityMap["storage.keys"]["args"];
type Ops = CapabilityMap["storage.transaction"]["args"]["ops"];

/**
 * App-scoped key/value store (K-01). Registry: `storage.get`.
 *
 * The registry reports absence as `{ found: false }`; absence maps to
 * `undefined` here so callers can use ``??`` defaults, while a stored
 * `null` stays `null` (found wins over value presence).
 *
 * @typeParam T type the value was stored as.
 * @param key app-scoped key (`[A-Za-z0-9_.:-]{1,256}`).
 */
export async function get<T = unknown>(key: string): Promise<T | undefined> {
  const result: GetResult = await invoke("storage.get", { key });
  return result.found ? (result.value as T) : undefined;
}

/** Store a JSON-safe value under `key` (K-01). Registry: `storage.set`. */
export function set(key: string, value: SetArgs["value"]): Promise<CapabilityMap["storage.set"]["result"]> {
  return invoke("storage.set", { key, value });
}

/**
 * Delete a key; deleting an absent key succeeds (K-01). Registry:
 * `storage.delete`. Named `remove` because `delete` is a reserved word; the
 * namespace object also exposes it as `delete`.
 */
export function remove(key: string): Promise<CapabilityMap["storage.delete"]["result"]> {
  return invoke("storage.delete", { key });
}

/**
 * List stored keys, optionally only those under `prefix` (K-01).
 * Registry: `storage.keys`.
 */
export async function keys(prefix?: string, limit?: number): Promise<CapabilityMap["storage.keys"]["result"]> {
  const args: KeysArgs = {};
  if (prefix !== undefined) args.prefix = prefix;
  if (limit !== undefined) args.limit = limit;
  return invoke("storage.keys", args);
}

/**
 * Apply storage operations atomically (K-01). Registry:
 * `storage.transaction`.
 *
 * @param ops 1..100 `{ op: "set" | "delete", key, value? }` records.
 */
export function transaction(ops: readonly Ops[number][]): Promise<CapabilityMap["storage.transaction"]["result"]> {
  return invoke("storage.transaction", { ops: ops.map((op) => ({ ...op })) });
}

/** The storage namespace (K-01). */
export const storage = { get, set, delete: remove, remove, keys, transaction };
