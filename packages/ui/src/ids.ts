import { MAX_ID_CHARS } from "./wire.js";

/** Root of every committed tree; children extend the parent path with a key or an index. */
export const ROOT_ID = "n0";

/**
 * Stable node id: parent path + (`k:<key>` when the node has a key, else the child index), so the same
 * position + key keeps its id across renders (R-02: "IDs stable per mounted node").
 */
export function childId(parentId: string, key: unknown, index: number): string {
  const segment = typeof key === "string" && key !== "" ? `k:${sanitize(key)}` : String(index);
  return shrink(`${parentId}.${segment}`);
}

/** Keys are used verbatim apart from characters the wire id pattern forbids. */
function sanitize(key: string): string {
  const cleaned = key.replace(/[^A-Za-z0-9_.:-]/g, "_").slice(0, 48);
  return cleaned === "" ? "_" : cleaned;
}

/**
 * Wire ids match ^[A-Za-z0-9_.:-]{1,64}$; deep paths get a deterministic digest suffix instead of a
 * truncated (colliding) prefix.
 */
export function shrink(id: string): string {
  if (id.length <= MAX_ID_CHARS) return id;
  return `${id.slice(0, MAX_ID_CHARS - 9)}.${digest(id)}`;
}

/** djb2, base36 — deterministic across runs and platforms (no Math.random, no Date). */
function digest(text: string): string {
  let hash = 5381;
  for (let i = 0; i < text.length; i += 1) {
    hash = ((hash << 5) + hash + text.charCodeAt(i)) | 0;
  }
  return (hash >>> 0).toString(36);
}

/** Disambiguate duplicate ids within one commit (keys and indexes can collide). */
export function uniqueId(candidate: string, used: Set<string>): string {
  if (!used.has(candidate)) {
    used.add(candidate);
    return candidate;
  }
  let n = 2;
  let id = `${candidate}.d${n}`;
  while (used.has(id)) {
    n += 1;
    id = `${candidate}.d${n}`;
  }
  used.add(id);
  return id;
}
