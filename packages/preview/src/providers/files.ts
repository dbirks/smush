import { fail, ok, type MethodMetadata, type ProviderContext, type ProviderResult } from "./types.js";

/**
 * In-memory `files.*` fake (K-01, K-03, Step 0 of docs/research/files-capability.md).
 *
 * Contract comes from `protocol/capabilities/files.json`: app-relative paths only
 * (absolute paths, `..` and leading dots are rejected with `INVALID_ARGUMENT`), 1 MiB per
 * file, one shared 20 MiB budget per app, utf8/base64 data, atomic replace with
 * `{path,sizeBytes,created}`, deterministic `list` with synthetic directory rows, idempotent
 * `remove` that refuses directory paths with `NOT_FOUND`, and `QUOTA` failures that leave prior
 * content untouched. Grant `storage.files`
 * is enforced by the provider registry, like every other device method.
 *
 * The app budget is *shared* with the other storage surfaces (K-03, review RR10-003): the registry
 * wires `otherBytes` to `providers/quota.ts`, so records and key/value data already stored by the
 * app count against the 20 MiB this store measures itself. Left unwired (plain `FILE_LIMITS`) only
 * this store's own bytes count, as before.
 */

const B64_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
const B64_LOOKUP = new Int8Array(128).fill(-1);
for (let i = 0; i < B64_ALPHABET.length; i++) {
  B64_LOOKUP[B64_ALPHABET.charCodeAt(i)] = i;
}
// The registry bounds paths with `^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$` plus a `not: ".."`
// pattern. That regex still admits `a//b` and `a/./b`, which no normalised sandbox path can
// contain, so the host additionally requires every `/`-separated segment to be non-empty and
// to start with a registry-legal character (mirrors the SDK's client-side path check).
const PATH_RE = /^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$/;
const DIR_RE = /^$|^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,254}$/;
const MAX_LIST_ITEMS = 2000;
const MAX_DATA_CHARS = 1_400_000;

export type FileEncoding = "utf8" | "base64";

export interface FileStoreLimits {
  maxFileBytes: number;
  maxAppBytes: number;
  /**
   * Bytes this app already occupies on the other storage surfaces (records, key/value data).
   * K-03 budgets the app, not the surface, so `write` refuses a file that would push the total
   * past `maxAppBytes`. Defaults to nothing for a store wired without an accountant.
   */
  otherBytes?: () => number;
}

export interface FileError {
  code: "INVALID_ARGUMENT" | "NOT_FOUND" | "QUOTA";
  message: string;
}

export interface FileEntry {
  path: string;
  kind: "file" | "dir";
  sizeBytes?: number;
  modifiedAt?: string;
}

export interface FileStore {
  read(path: string): { bytes: Uint8Array; encoding: FileEncoding; modifiedAt: string } | FileError;
  write(
    path: string,
    bytes: Uint8Array,
    encoding: FileEncoding,
    atMs?: number,
  ): { path: string; sizeBytes: number; created: boolean } | FileError;
  list(dir: string, limit: number): FileEntry[] | FileError;
  remove(path: string): { path: string; deleted: boolean } | FileError;
  names(): string[];
  usedBytes(): number;
  reset(): void;
}

export const FILE_LIMITS: FileStoreLimits = { maxFileBytes: 1_048_576, maxAppBytes: 20_971_520 };

const encoder = new TextEncoder();
const decoder = new TextDecoder();

function isPath(value: string): boolean {
  if (!PATH_RE.test(value) || value.includes("..") || value.includes("\\")) return false;
  return value.split("/").every((segment) => segment !== "" && segment !== "." && !segment.startsWith(".") && !segment.includes("\\"));
}

function isDir(value: string): boolean {
  return DIR_RE.test(value) && (value === "" || isPath(value));
}

/** Registry-shaped UTC timestamp (second precision with optional fraction). */
function formatRfc3339(ms: number): string {
  return new Date(Math.floor(ms / 1000) * 1000).toISOString().replace(".000Z", "Z");
}

function bytesToBase64(bytes: Uint8Array): string {
  let out = "";
  for (let i = 0; i < bytes.length; i += 3) {
    const b0 = bytes[i] ?? 0;
    const b1 = i + 1 < bytes.length ? (bytes[i + 1] ?? 0) : 0;
    const b2 = i + 2 < bytes.length ? (bytes[i + 2] ?? 0) : 0;
    const triplet = (b0 << 16) | (b1 << 8) | b2;
    out += B64_ALPHABET[(triplet >> 18) & 63];
    out += B64_ALPHABET[(triplet >> 12) & 63];
    out += i + 1 < bytes.length ? B64_ALPHABET[(triplet >> 6) & 63] : "=";
    out += i + 2 < bytes.length ? B64_ALPHABET[triplet & 63] : "=";
  }
  return out;
}

function base64ToBytes(text: string): Uint8Array | null {
  if (text.length % 4 !== 0 || !/^[A-Za-z0-9+/]*={0,2}$/.test(text)) return null;
  const byteLength = (text.length / 4) * 3 - (text.endsWith("==") ? 2 : text.endsWith("=") ? 1 : 0);
  const out = new Uint8Array(byteLength);
  let o = 0;
  let buffer = 0;
  let bits = 0;
  for (const ch of text) {
    if (ch === "=") break;
    const code = ch.charCodeAt(0);
    const value = code < 128 ? B64_LOOKUP[code] : -1;
    if (value === undefined || value < 0) return null;
    buffer = (buffer << 6) | value;
    bits += 6;
    if (bits >= 8) {
      bits -= 8;
      out[o++] = (buffer >> bits) & 0xff;
    }
  }
  return o === byteLength ? out : null;
}

export function createFileStore(limits: FileStoreLimits = FILE_LIMITS, now: () => number = () => Date.now()): FileStore {
  const files = new Map<string, { bytes: Uint8Array; encoding: FileEncoding; mtimeMs: number }>();
  let used = 0;

  function normalizePath(path: unknown): string | FileError {
    if (typeof path !== "string" || !isPath(path)) {
      return { code: "INVALID_ARGUMENT", message: "invalid app-relative file path" };
    }
    return path;
  }

  function normalizeDir(dir: unknown): string | FileError {
    if (typeof dir !== "string" || !isDir(dir)) {
      return { code: "INVALID_ARGUMENT", message: "invalid app-relative directory" };
    }
    return dir;
  }

  function dirExists(dir: string): boolean {
    if (dir === "") return true;
    for (const existing of files.keys()) {
      if (existing.startsWith(`${dir}/`)) return true;
    }
    return false;
  }

  return {
    read(rawPath) {
      const path = normalizePath(rawPath);
      if (typeof path !== "string") return path;
      const entry = files.get(path);
      if (!entry) return { code: "NOT_FOUND", message: `file '${path}' not found` };
      return { bytes: entry.bytes, encoding: entry.encoding, modifiedAt: formatRfc3339(entry.mtimeMs) };
    },

    write(rawPath, bytes, encoding, atMs) {
      const path = normalizePath(rawPath);
      if (typeof path !== "string") return path;
      if (bytes.byteLength > limits.maxFileBytes) {
        return { code: "QUOTA", message: `file exceeds max ${limits.maxFileBytes} bytes` };
      }
      const prev = files.get(path);
      const nextUsed = used - (prev?.bytes.byteLength ?? 0) + bytes.byteLength;
      if (nextUsed + (limits.otherBytes?.() ?? 0) > limits.maxAppBytes) {
        return { code: "QUOTA", message: `app storage budget of ${limits.maxAppBytes} bytes exceeded` };
      }
      files.set(path, { bytes, encoding, mtimeMs: atMs ?? now() });
      used = nextUsed;
      return { path, sizeBytes: bytes.byteLength, created: prev === undefined };
    },

    list(rawDir, limit) {
      const dir = normalizeDir(rawDir);
      if (typeof dir !== "string") return dir;
      if (!dirExists(dir)) {
        return { code: "NOT_FOUND", message: `directory '${dir}' not found` };
      }
      const prefix = dir === "" ? "" : `${dir}/`;
      type Aggregated = FileEntry & { sizeBytes: number; modifiedAt: string; mtimeMs: number };
      const direct = new Map<string, Aggregated>();
      for (const [path, entry] of files) {
        if (!path.startsWith(prefix) || path === dir) continue;
        const rest = path.slice(prefix.length);
        const slash = rest.indexOf("/");
        const name = slash === -1 ? rest : rest.slice(0, slash);
        // Synthetic directory rows carry the directory path, not the descendant file path.
        const entryPath = prefix + name;
        const modifiedAt = formatRfc3339(entry.mtimeMs);
        const sizeBytes = entry.bytes.byteLength;
        const existing = direct.get(name);
        if (!existing) {
          direct.set(name, {
            path: entryPath,
            kind: slash === -1 ? "file" : "dir",
            sizeBytes,
            modifiedAt,
            mtimeMs: entry.mtimeMs,
          });
          continue;
        }
        existing.sizeBytes += sizeBytes;
        if (entry.mtimeMs > existing.mtimeMs) {
          existing.mtimeMs = entry.mtimeMs;
          existing.modifiedAt = modifiedAt;
        }
      }
      const entries: FileEntry[] = Array.from(direct.values())
        .map(({ mtimeMs: _mtimeMs, ...rest }) => rest)
        .sort((a, b) => {
          if (a.kind !== b.kind) return a.kind === "dir" ? -1 : 1;
          return a.path < b.path ? -1 : a.path > b.path ? 1 : 0;
        });
      return entries.slice(0, Math.max(1, Math.min(MAX_LIST_ITEMS, limit)));
    },

    remove(rawPath) {
      const path = normalizePath(rawPath);
      if (typeof path !== "string") return path;
      const existing = files.get(path);
      if (!existing) {
        // A directory is not a file: refuse it like the native hosts do, and leave the subtree alone.
        if (dirExists(path)) {
          return { code: "NOT_FOUND", message: `no file at path '${path}' (it is a directory)` };
        }
        // Registry: `files.remove` is idempotent — removing an absent file succeeds.
        return { path, deleted: false };
      }
      files.delete(path);
      used -= existing.bytes.byteLength;
      return { path, deleted: true };
    },

    names() {
      return Array.from(files.keys()).sort();
    },

    usedBytes() {
      return used;
    },

    reset() {
      files.clear();
      used = 0;
    },
  };
}

function invalidPath(): ProviderResult {
  return fail("INVALID_ARGUMENT", "invalid app-relative file path");
}

function invalidDir(): ProviderResult {
  return fail("INVALID_ARGUMENT", "invalid app-relative directory");
}

function readPathArg(args: Record<string, unknown>): string | ProviderResult {
  const path = args["path"];
  if (typeof path !== "string" || !isPath(path)) return invalidPath();
  return path;
}

function readEncodingArg(args: Record<string, unknown>): FileEncoding | ProviderResult {
  const encoding = args["encoding"];
  if (encoding === undefined || encoding === null) return "utf8";
  if (encoding !== "utf8" && encoding !== "base64") {
    return fail("INVALID_ARGUMENT", "encoding must be 'utf8' or 'base64'");
  }
  return encoding;
}

function storeError(err: FileError, fallback: ProviderResult): ProviderResult {
  switch (err.code) {
    case "NOT_FOUND":
      return fail("NOT_FOUND", err.message);
    case "QUOTA":
      return fail("QUOTA", err.message);
    default:
      return fallback;
  }
}

export function createFilesMethods(store: FileStore): MethodMetadata[] {
  const readMethod: MethodMetadata = {
    id: "files.read",
    version: 1,
    grant: "storage.files",
    location: "device",
    offline: "works",
    handler(args) {
      const path = readPathArg(args);
      if (typeof path !== "string") return path;
      const encoding = readEncodingArg(args);
      if (encoding !== "utf8" && encoding !== "base64") return encoding;
      const entry = store.read(path);
      if ("code" in entry) {
        return storeError(entry, invalidPath());
      }
      const data =
        encoding === "base64" ? bytesToBase64(entry.bytes) : decoder.decode(entry.bytes);
      return ok({
        path,
        encoding,
        data,
        sizeBytes: entry.bytes.byteLength,
        modifiedAt: entry.modifiedAt,
      });
    },
  };

  const writeMethod: MethodMetadata = {
    id: "files.write",
    version: 1,
    grant: "storage.files",
    location: "device",
    offline: "works",
    handler(args, ctx: ProviderContext) {
      const path = readPathArg(args);
      if (typeof path !== "string") return path;
      const data = args["data"];
      if (typeof data !== "string" || data.length > MAX_DATA_CHARS) {
        return fail("INVALID_ARGUMENT", `data must be a string of at most ${MAX_DATA_CHARS} chars`);
      }
      const encoding = readEncodingArg(args);
      if (encoding !== "utf8" && encoding !== "base64") return encoding;
      const bytes = encoding === "base64" ? base64ToBytes(data) : encoder.encode(data);
      if (bytes === null) {
        return fail("INVALID_ARGUMENT", "data is not valid base64");
      }
      const res = store.write(path, bytes, encoding, ctx.now());
      if ("code" in res) return storeError(res, invalidPath());
      return ok(res);
    },
  };

  const listMethod: MethodMetadata = {
    id: "files.list",
    version: 1,
    grant: "storage.files",
    location: "device",
    offline: "works",
    handler(args) {
      const dir = args["dir"];
      if (dir !== undefined && (typeof dir !== "string" || !isDir(dir))) {
        return invalidDir();
      }
      const limit = args["limit"];
      if (limit !== undefined && (typeof limit !== "number" || !Number.isInteger(limit) || limit < 1 || limit > MAX_LIST_ITEMS)) {
        return fail("INVALID_ARGUMENT", `limit must be integer 1..${MAX_LIST_ITEMS}`);
      }
      const entries = store.list(dir ?? "", limit ?? MAX_LIST_ITEMS);
      if (!Array.isArray(entries)) return storeError(entries, invalidDir());
      return ok(entries);
    },
  };

  const removeMethod: MethodMetadata = {
    id: "files.remove",
    version: 1,
    grant: "storage.files",
    location: "device",
    offline: "works",
    handler(args) {
      const path = readPathArg(args);
      if (typeof path !== "string") return path;
      const res = store.remove(path);
      if ("code" in res) return storeError(res, invalidPath());
      return ok(res);
    },
  };

  return [readMethod, writeMethod, listMethod, removeMethod];
}
