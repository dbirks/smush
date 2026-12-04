import { fail, ok, type MethodMetadata } from "./types.js";
import { SHARED_BUDGET_BYTES } from "./quota.js";

const KEY_RE = /^[A-Za-z0-9_.:-]{1,256}$/;
const PREFIX_RE = /^[A-Za-z0-9_.:-]{0,256}$/;
const MAX_VALUE_BYTES = 262144; // 256 KiB
const MAX_SESSION_QUOTA_BYTES = 4 * 1024 * 1024; // 4 MiB
const encoder = new TextEncoder();

export interface StorageStoreLimits {
  /**
   * This store's own key/value cap. Preview-only: the registry declares no per-surface KV bound
   * (`storage.set.limits` has just `maxValueBytes`), and it is *tighter* than the K-03 app budget,
   * so it can only ever refuse earlier than a device would.
   */
  quotaBytes: number;
  /** K-03 budget shared with the `db` and `files` surfaces (review RR10-003). */
  maxAppBytes: number;
  /**
   * Bytes this app already occupies on the other storage surfaces (records, files). A write that
   * would push the combined total past `maxAppBytes` is refused. Defaults to nothing.
   */
  otherBytes?: () => number;
}

export const STORAGE_LIMITS: StorageStoreLimits = {
  quotaBytes: MAX_SESSION_QUOTA_BYTES,
  maxAppBytes: SHARED_BUDGET_BYTES,
};

export interface StorageStore {
  get(key: string): { found: boolean; value?: unknown };
  set(key: string, value: unknown): { ok: true; sizeBytes: number } | { ok: false; code: "INVALID_ARGUMENT" | "QUOTA"; message: string };
  delete(key: string): boolean;
  keys(prefix?: string, limit?: number, cursor?: string): { keys: string[]; truncated: boolean; cursor?: string };
  transaction(ops: Array<{ op: string; key: string; value?: unknown }>): { ok: true; count: number } | { ok: false; code: "INVALID_ARGUMENT" | "QUOTA"; message: string };
  /** Key/value payload bytes charged against the shared per-app budget. */
  usedBytes(): number;
  reset(): void;
}

export function createStorageStore(limits: StorageStoreLimits = STORAGE_LIMITS): StorageStore {
  const map = new Map<string, { value: unknown; serialized: string; bytes: number }>();
  let usedBytes = 0;

  /** K-03: the app budget covers this store plus the surfaces `otherBytes` projects. */
  function overAppBudget(nextUsedBytes: number): boolean {
    return nextUsedBytes + (limits.otherBytes?.() ?? 0) > limits.maxAppBytes;
  }

  function serializeValue(val: unknown): { ok: true; serialized: string; bytes: number } | { ok: false; message: string } {
    if (val === undefined) return { ok: false, message: "value is required" };
    let serialized: string;
    try {
      serialized = JSON.stringify(val);
    } catch {
      return { ok: false, message: "value must be JSON-serializable" };
    }
    const bytes = encoder.encode(serialized).byteLength;
    if (bytes > MAX_VALUE_BYTES) {
      return { ok: false, message: `value exceeds max ${MAX_VALUE_BYTES} bytes` };
    }
    return { ok: true, serialized, bytes };
  }

  return {
    get(key) {
      const entry = map.get(key);
      if (!entry) return { found: false };
      return { found: true, value: JSON.parse(entry.serialized) };
    },
    set(key, value) {
      if (!KEY_RE.test(key)) return { ok: false, code: "INVALID_ARGUMENT", message: "invalid key" };
      const ser = serializeValue(value);
      if (!ser.ok) {
        return {
          ok: false,
          code: ser.message.includes("exceeds max") ? "QUOTA" : "INVALID_ARGUMENT",
          message: ser.message,
        };
      }
      const prevBytes = map.get(key)?.bytes ?? 0;
      const nextUsed = usedBytes - prevBytes + ser.bytes;
      if (nextUsed > limits.quotaBytes || overAppBudget(nextUsed)) {
        return { ok: false, code: "QUOTA", message: "storage quota exceeded" };
      }
      usedBytes = nextUsed;
      map.set(key, { value, serialized: ser.serialized, bytes: ser.bytes });
      return { ok: true, sizeBytes: ser.bytes };
    },
    delete(key) {
      const existing = map.get(key);
      if (existing) {
        usedBytes -= existing.bytes;
        map.delete(key);
        return true;
      }
      return false;
    },
    keys(prefix = "", limit = 1000, cursor?: string) {
      const all = Array.from(map.keys())
        .filter((k) => k.startsWith(prefix))
        .sort();
      const filtered = cursor ? all.filter((k) => k > cursor) : all;
      const clampedLimit = Math.max(1, Math.min(1000, limit));
      const slice = filtered.slice(0, clampedLimit);
      const truncated = filtered.length > clampedLimit;
      const last = slice[slice.length - 1];
      return truncated && last !== undefined
        ? { keys: slice, truncated: true, cursor: last }
        : { keys: slice, truncated: false };
    },
    transaction(ops) {
      // Stage changes to keep transaction atomic
      const staged = new Map(map);
      let stagedBytes = usedBytes;
      for (const item of ops) {
        if (!KEY_RE.test(item.key)) {
          return { ok: false, code: "INVALID_ARGUMENT", message: `invalid key '${item.key}'` };
        }
        if (item.op === "set") {
          const ser = serializeValue(item.value);
          if (!ser.ok) {
            return {
              ok: false,
              code: ser.message.includes("exceeds max") ? "QUOTA" : "INVALID_ARGUMENT",
              message: ser.message,
            };
          }
          const prev = staged.get(item.key)?.bytes ?? 0;
          const next = stagedBytes - prev + ser.bytes;
          if (next > limits.quotaBytes || overAppBudget(next)) {
            return { ok: false, code: "QUOTA", message: "storage quota exceeded" };
          }
          stagedBytes = next;
          staged.set(item.key, { value: item.value, serialized: ser.serialized, bytes: ser.bytes });
        } else if (item.op === "delete") {
          const existing = staged.get(item.key);
          if (existing) {
            stagedBytes -= existing.bytes;
            staged.delete(item.key);
          }
        } else {
          return { ok: false, code: "INVALID_ARGUMENT", message: `invalid op '${item.op}'` };
        }
      }
      map.clear();
      for (const [k, v] of staged.entries()) map.set(k, v);
      usedBytes = stagedBytes;
      return { ok: true, count: ops.length };
    },
    usedBytes() {
      return usedBytes;
    },

    reset() {
      map.clear();
      usedBytes = 0;
    },
  };
}

export function createStorageMethods(store: StorageStore): MethodMetadata[] {
  return [
    {
      id: "storage.get",
      version: 1,
      grant: "storage.local",
      location: "device",
      offline: "works",
      handler(args) {
        const key = args["key"];
        if (typeof key !== "string" || !KEY_RE.test(key)) {
          return fail("INVALID_ARGUMENT", "invalid storage key");
        }
        return ok(store.get(key));
      },
    },
    {
      id: "storage.set",
      version: 1,
      grant: "storage.local",
      location: "device",
      offline: "works",
      handler(args) {
        const key = args["key"];
        if (typeof key !== "string" || !KEY_RE.test(key)) {
          return fail("INVALID_ARGUMENT", "invalid storage key");
        }
        if (!("value" in args)) {
          return fail("INVALID_ARGUMENT", "missing value");
        }
        const res = store.set(key, args["value"]);
        if (!res.ok) return fail(res.code, res.message);
        return ok({ applied: true, sizeBytes: res.sizeBytes });
      },
    },
    {
      id: "storage.delete",
      version: 1,
      grant: "storage.local",
      location: "device",
      offline: "works",
      handler(args) {
        const key = args["key"];
        if (typeof key !== "string" || !KEY_RE.test(key)) {
          return fail("INVALID_ARGUMENT", "invalid storage key");
        }
        return ok({ deleted: store.delete(key) });
      },
    },
    {
      id: "storage.keys",
      version: 1,
      grant: "storage.local",
      location: "device",
      offline: "works",
      handler(args) {
        const prefix = args["prefix"] === undefined ? "" : args["prefix"];
        if (typeof prefix !== "string" || !PREFIX_RE.test(prefix)) {
          return fail("INVALID_ARGUMENT", "invalid prefix");
        }
        const limit = args["limit"] === undefined ? 1000 : args["limit"];
        if (typeof limit !== "number" || !Number.isInteger(limit) || limit < 1 || limit > 1000) {
          return fail("INVALID_ARGUMENT", "limit must be integer 1..1000");
        }
        const cursor = args["cursor"];
        if (cursor !== undefined && typeof cursor !== "string") {
          return fail("INVALID_ARGUMENT", "cursor must be string");
        }
        return ok(store.keys(prefix, limit, cursor));
      },
    },
    {
      id: "storage.transaction",
      version: 1,
      grant: "storage.local",
      location: "device",
      offline: "works",
      handler(args) {
        const ops = args["ops"];
        if (!Array.isArray(ops) || ops.length < 1 || ops.length > 100) {
          return fail("INVALID_ARGUMENT", "ops must be array of 1..100 operations");
        }
        const parsed: Array<{ op: string; key: string; value?: unknown }> = [];
        for (const item of ops) {
          if (typeof item !== "object" || item === null || Array.isArray(item)) {
            return fail("INVALID_ARGUMENT", "invalid transaction operation");
          }
          const rec = item as Record<string, unknown>;
          if (typeof rec["op"] !== "string" || typeof rec["key"] !== "string") {
            return fail("INVALID_ARGUMENT", "operation requires op and key");
          }
          parsed.push({ op: rec["op"], key: rec["key"], value: rec["value"] });
        }
        const res = store.transaction(parsed);
        if (!res.ok) return fail(res.code, res.message);
        return ok({ applied: true, count: res.count });
      },
    },
  ];
}
