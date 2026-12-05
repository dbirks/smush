/**
 * Stateful `files.*` fake for the mock host (K-01, K-03, AC-09/AC-30).
 *
 * The contract is read from `protocol/capabilities/files.json`, exactly like the preview provider and the
 * two native hosts implement it: app-relative paths only (`..`, absolute paths, empty and `.` segments are
 * `INVALID_ARGUMENT`), one 1 MiB file ceiling, one shared per-app budget (20 MiB in the registry), atomic
 * replace reporting `{path,sizeBytes,created}`, deterministic `list` with synthetic directory rows and a
 * 2000-entry ceiling, idempotent `remove`, `QUOTA` refusals that leave prior content untouched, `CONFLICT`
 * when a path component collides with a file or a directory, and `DENIED` before anything else when the
 * `storage.files` grant is missing (AC-27).
 *
 * Everything this returns is mock evidence: an in-memory map, never a device filesystem.
 */

import { capabilityLimit, capabilityRow, fail } from "./registry.js";
import { checkLimit } from "./fakes.js";
import type { Fake } from "./host.js";

const PATH_RE = /^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,255}$/u;
const DIR_RE = /^$|^[A-Za-z0-9_-][A-Za-z0-9_./-]{0,254}$/u;
// Registry `not: pattern ".."` plus the segment rules the native hosts enforce on top of the pattern.
const MAX_LIST_ITEMS = 2000;
const MAX_DATA_CHARS = 1_400_000; // registry: files.write input `data` maxLength
const B64_RE = /^[A-Za-z0-9+/]*={0,2}$/u;
const GRANT = capabilityRow("files.read")?.grant ?? "storage.files";

export type FileEncoding = "utf8" | "base64";

/** One stored file in the mock sandbox (raw bytes, host-clock mtime). */
export interface MockFileEntry {
  bytes: Uint8Array;
  encoding: FileEncoding;
  mtimeMs: number;
}

/** Live state of the files fake, for assertions in tests. */
export interface FilesState {
  files: Map<string, MockFileEntry>;
  maxFileBytes: number;
  maxAppBytes: number;
  grants: readonly string[];
  usedBytes(): number;
  names(): string[];
  reset(): void;
}

export interface FilesFakesOptions {
  /** Override the registry `maxFileBytes` (1 MiB) ceiling. */
  maxFileBytes?: number;
  /** Override the registry `maxAppBytes` app budget (20 MiB). */
  maxAppBytes?: number;
  /** Grants this mock app holds; without `storage.files` every `files.*` call answers `DENIED` (AC-27). */
  grants?: readonly string[];
  /** Millisecond clock for `modifiedAt` (wired to the mock host clock by `memoryFakes`). */
  now?: () => number;
}

function isPath(value: unknown): value is string {
  if (typeof value !== "string" || !PATH_RE.test(value) || value.includes("..")) return false;
  return value.split("/").every((segment) => segment !== "" && segment !== ".");
}

function isDir(value: unknown): value is string {
  if (typeof value !== "string" || !DIR_RE.test(value) || value.includes("..")) return false;
  return value === "" || value.split("/").every((segment) => segment !== "" && segment !== ".");
}

function rfc3339(ms: number): string {
  return new Date(ms).toISOString();
}

function decodedBytes(method: string, data: unknown, encoding: FileEncoding): Uint8Array {
  if (typeof data !== "string") fail("INVALID_ARGUMENT", `${method}: data must be a string`, { method });
  if (data.length > MAX_DATA_CHARS) {
    fail("INVALID_ARGUMENT", `${method}: data exceeds ${String(MAX_DATA_CHARS)} characters`, { method });
  }
  if (encoding === "utf8") return new Uint8Array(Buffer.from(data, "utf8"));
  if (data.length % 4 !== 0 || !B64_RE.test(data)) {
    fail("INVALID_ARGUMENT", `${method}: data is not valid base64`, { method });
  }
  const bytes = new Uint8Array(Buffer.from(data, "base64"));
  if (bytes.byteLength !== (data.length / 4) * 3 - (data.endsWith("==") ? 2 : data.endsWith("=") ? 1 : 0)) {
    fail("INVALID_ARGUMENT", `${method}: data is not valid base64`, { method });
  }
  return bytes;
}

function encodedBytes(bytes: Uint8Array, encoding: FileEncoding): string {
  return encoding === "utf8" ? Buffer.from(bytes).toString("utf8") : Buffer.from(bytes).toString("base64");
}

/**
 * `files.*` fakes over one in-memory app sandbox. `grants` models the host-side grant check so a test can
 * prove `DENIED` and `UNAVAILABLE` stay distinct (AC-27) without a native broker.
 */
export function filesFakes(options: FilesFakesOptions = {}): { fakes: Record<string, Fake>; state: FilesState } {
  const maxFileBytes = options.maxFileBytes ?? capabilityLimit("files.write", "maxFileBytes", 1024 * 1024);
  const maxAppBytes = options.maxAppBytes ?? capabilityLimit("files.write", "maxAppBytes", 20 * 1024 * 1024);
  const grants = options.grants ?? [GRANT];
  const now = options.now ?? (() => Date.now());
  const files = new Map<string, MockFileEntry>();
  let used = 0;

  /** AC-27: a missing grant is `DENIED`, never `UNAVAILABLE`, and is answered before any argument check. */
  function requireGrant(method: string): void {
    if (!grants.includes(GRANT)) {
      fail("DENIED", `${method}: grant ${GRANT} is not granted to this app`, { method, grant: GRANT, reason: "missing-grant" });
    }
  }

  function checkedPath(method: string, value: unknown): string {
    if (!isPath(value)) fail("INVALID_ARGUMENT", `${method}: invalid app-relative path`, { method });
    return value;
  }

  function checkedDir(method: string, value: unknown): string {
    if (!isDir(value)) fail("INVALID_ARGUMENT", `${method}: invalid app-relative directory`, { method });
    return value;
  }

  function checkedEncoding(method: string, value: unknown): FileEncoding {
    if (value === undefined || value === null) return "utf8";
    if (value !== "utf8" && value !== "base64") {
      fail("INVALID_ARGUMENT", `${method}: encoding must be 'utf8' or 'base64'`, { method });
    }
    return value;
  }

  function isDirectory(path: string): boolean {
    return [...files.keys()].some((name) => name.startsWith(`${path}/`));
  }

  function write(method: string, path: string, bytes: Uint8Array, encoding: FileEncoding): { path: string; sizeBytes: number; created: boolean } {
    for (let cut = path.indexOf("/"); cut > 0; cut = path.indexOf("/", cut + 1)) {
      if (files.has(path.slice(0, cut))) {
        fail("CONFLICT", `${method}: a parent path component is an existing file`, { method, path, reason: "file-over-file" });
      }
    }
    if (isDirectory(path)) {
      fail("CONFLICT", `${method}: '${path}' is an existing directory`, { method, path, reason: "file-over-dir" });
    }
    if (bytes.byteLength > maxFileBytes) {
      fail("QUOTA", `${method}: '${path}' is ${String(bytes.byteLength)} bytes, over the ${String(maxFileBytes)} byte file limit`, {
        method,
        path,
        limit: maxFileBytes,
      });
    }
    const previous = files.get(path);
    const projected = used - (previous?.bytes.byteLength ?? 0) + bytes.byteLength;
    if (projected > maxAppBytes) {
      fail("QUOTA", `${method}: app file budget of ${String(maxAppBytes)} bytes exceeded`, { method, path, limit: maxAppBytes });
    }
    files.set(path, { bytes, encoding, mtimeMs: now() });
    used = projected;
    return { path, sizeBytes: bytes.byteLength, created: previous === undefined };
  }

  const fakes: Record<string, Fake> = {
    "files.read": ({ path, encoding }) => {
      requireGrant("files.read");
      const name = checkedPath("files.read", path);
      const want = checkedEncoding("files.read", encoding);
      const entry = files.get(name);
      if (entry === undefined) fail("NOT_FOUND", `files.read: '${name}' not found`, { method: "files.read", path: name });
      return {
        path: name,
        encoding: want,
        data: encodedBytes(entry.bytes, want),
        sizeBytes: entry.bytes.byteLength,
        modifiedAt: rfc3339(entry.mtimeMs),
      };
    },
    "files.write": ({ path, data, encoding }) => {
      requireGrant("files.write");
      const name = checkedPath("files.write", path);
      const want = checkedEncoding("files.write", encoding);
      return write("files.write", name, decodedBytes("files.write", data, want), want);
    },
    "files.list": ({ dir, limit }) => {
      requireGrant("files.list");
      const root = checkedDir("files.list", dir ?? "");
      // Same rule as storage.keys/jobs.list (RR34-006): a registry `limit` is a JSON integer, never a
      // value to coerce — `Number(true) === 1` would make the mock accept what a real host refuses.
      const max = checkLimit(limit, "files.list", MAX_LIST_ITEMS, MAX_LIST_ITEMS);
      if (root !== "" && !isDirectory(root)) {
        fail("NOT_FOUND", `files.list: directory '${root}' not found`, { method: "files.list", dir: root });
      }
      const prefix = root === "" ? "" : `${root}/`;
      const rows = new Map<string, { path: string; kind: "file" | "dir"; sizeBytes: number; mtimeMs: number }>();
      for (const [name, entry] of files) {
        if (!name.startsWith(prefix)) continue;
        const rest = name.slice(prefix.length);
        if (rest === "") continue;
        const slash = rest.indexOf("/");
        const path = prefix + (slash === -1 ? rest : rest.slice(0, slash));
        const kind: "file" | "dir" = slash === -1 ? "file" : "dir";
        const row = rows.get(path);
        if (row === undefined) {
          rows.set(path, { path, kind, sizeBytes: entry.bytes.byteLength, mtimeMs: entry.mtimeMs });
        } else {
          row.sizeBytes += entry.bytes.byteLength; // synthetic dir rows aggregate their subtree
          row.mtimeMs = Math.max(row.mtimeMs, entry.mtimeMs);
        }
      }
      return [...rows.values()]
        .sort((a, b) => (a.kind === b.kind ? (a.path < b.path ? -1 : a.path > b.path ? 1 : 0) : a.kind === "dir" ? -1 : 1))
        .slice(0, max)
        .map((row) => ({ path: row.path, kind: row.kind, sizeBytes: row.sizeBytes, modifiedAt: rfc3339(row.mtimeMs) }));
    },
    "files.remove": ({ path }) => {
      requireGrant("files.remove");
      const name = checkedPath("files.remove", path);
      const entry = files.get(name);
      if (entry === undefined) {
        // Registry: removing an absent file succeeds; a directory is not a file the caller may delete.
        if (isDirectory(name)) fail("NOT_FOUND", `files.remove: '${name}' is a directory`, { method: "files.remove", path: name });
        return { path: name, deleted: false };
      }
      files.delete(name);
      used -= entry.bytes.byteLength;
      return { path: name, deleted: true };
    },
  };

  return {
    fakes,
    state: {
      files,
      maxFileBytes,
      maxAppBytes,
      grants,
      usedBytes: () => used,
      names: () => [...files.keys()].sort(),
      reset() {
        files.clear();
        used = 0;
      },
    },
  };
}
