import { FILE_LIMITS } from "./files.js";

/**
 * One shared per-app byte budget across the preview storage providers (K-03, review RR10-003).
 *
 * K-03 budgets an *app*, not a surface: the watch quota is 20 MiB for the app's records, files and
 * key/value data together. Before this file the preview registry built the `db`, `files` and
 * `storage` stores independently, so an app could fill all three and see preview succeed where a
 * device host answers `QUOTA`. Each provider keeps its own byte counter (only it can price a
 * prospective write), registers a reader here, and asks `otherBytes(appId, name)` before mutating:
 * the write is legal when `used(appId) - ownBytes + newOwnBytes <= budgetBytes`.
 *
 * The accountant holds no counters of its own: it asks the providers. So a rejected write needs no
 * rollback here (the provider never mutated), a rolled-back `db.transaction` is coherent because
 * the reader reports the store's live bytes, and a delete on one surface frees budget on the others
 * the moment it lands. Providers keep their own `QUOTA` codes and messages — only the limit they
 * are measured against is shared.
 */

/** Bytes a storage provider reports for one app, e.g. `(appId) => db.usedBytes()`. */
export type BytesReader = (appId: string) => number;

/**
 * The shared budget: the registry limit the providers already charge against
 * (`files.write.limits.maxAppBytes`, mirrored by `db` in `providers/db.ts`), not a new number.
 */
export const SHARED_BUDGET_BYTES: number = FILE_LIMITS.maxAppBytes;

/** App id used when a preview session carries no manifest appId. */
export const DEFAULT_QUOTA_APP_ID = "preview";

export interface QuotaAccountant {
  /** The single K-03 per-app budget every registered provider is measured against. */
  readonly budgetBytes: number;
  /** Register (or replace) the reader for provider `name`; readers are pure live views. */
  register(name: string, read: BytesReader): void;
  /** Registered provider names, in registration order. */
  providers(): string[];
  /** Total bytes `appId` occupies on all registered providers. */
  used(appId: string): number;
  /** Bytes `appId` occupies on providers other than `name` (0 for an unregistered name). */
  otherBytes(appId: string, name: string): number;
  /** `otherBytes(appId, name) + newOwnBytes <= budgetBytes` — the K-03 check itself. */
  fits(appId: string, name: string, newOwnBytes: number): boolean;
}

export function createQuotaAccountant(budgetBytes: number = SHARED_BUDGET_BYTES): QuotaAccountant {
  const readers = new Map<string, BytesReader>();

  /** One provider's bytes for `appId`, sanitised: absent/NaN/negative readers count as zero. */
  const bytesOf = (appId: string, name: string): number => {
    const read = readers.get(name);
    if (!read) return 0;
    const value = read(appId);
    return Number.isFinite(value) && value > 0 ? value : 0;
  };

  const used = (appId: string): number => {
    let total = 0;
    for (const name of readers.keys()) total += bytesOf(appId, name);
    return total;
  };

  const otherBytes = (appId: string, name: string): number =>
    Math.max(0, used(appId) - bytesOf(appId, name));

  return {
    budgetBytes,
    register(name: string, read: BytesReader): void {
      readers.set(name, read);
    },
    providers: () => Array.from(readers.keys()),
    used,
    otherBytes,
    fits: (appId: string, name: string, newOwnBytes: number): boolean =>
      otherBytes(appId, name) + newOwnBytes <= budgetBytes,
  };
}
