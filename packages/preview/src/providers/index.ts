import type { PermissionState } from "../protocol/types.js";
import { createCapabilitiesMethods } from "./capabilities.js";
import { configMethods } from "./config.js";
import { createDbMethods, createDbStore, DB_LIMITS } from "./db.js";
import { deviceMethods } from "./device.js";
import { createFileStore, createFilesMethods, FILE_LIMITS } from "./files.js";
import { hapticsMethods } from "./haptics.js";
import { createJobQueue, createJobsMethods } from "./jobs.js";
import { createLogLimiter, createLogMethods } from "./log.js";
import { createNavigationMethods, createNavigationStack } from "./navigation.js";
import { createNotificationStore, createNotificationsMethods } from "./notifications.js";
import { createOutboxMethods, createOutboxStore } from "./outbox.js";
import { permissionsMethods } from "./permissions.js";
import {
  createQuotaAccountant,
  DEFAULT_QUOTA_APP_ID,
  SHARED_BUDGET_BYTES,
  type QuotaAccountant,
} from "./quota.js";
import { remoteAndMiscMethods } from "./remote.js";
import { createStorageMethods, createStorageStore, STORAGE_LIMITS } from "./storage.js";
import { fail, type MethodMetadata, type ProviderContext, type ProviderResult } from "./types.js";
import { voiceMethods } from "./voice.js";

export type { ProviderContext, ProviderResult, MethodMetadata };
export { DEFAULT_QUOTA_APP_ID, SHARED_BUDGET_BYTES, type QuotaAccountant } from "./quota.js";

/** Provider name each storage surface is registered under in the quota accountant. */
export type StorageProviderName = "db" | "files" | "storage";

export interface ProviderRegistryOptions {
  /** K-03 per-app byte budget shared by `db`, `files` and `storage` (default: the registry 20 MiB). */
  budgetBytes?: number;
  /** Override `files.*` `limits.maxFileBytes` (tests only). */
  maxFileBytes?: number;
  /** Override the KV surface's own cap (tests only; the registry declares no KV bound). */
  maxKvBytes?: number;
  /** Override `db.createCollection.limits.maxCollections` (tests only). */
  maxCollections?: number;
  /** Override `db.createCollection.limits.maxFields` (tests only). */
  maxFields?: number;
}

export interface ProviderRegistry {
  invoke(method: string, methodVersion: number, args: Record<string, unknown>, ctx: ProviderContext): ProviderResult;
  reset(): void;
  listMethods(): MethodMetadata[];
  /** The K-03 budget `db`, `files` and `storage` share; readers follow the invoked app. */
  readonly quota: QuotaAccountant;
}

/**
 * The preview registry keeps one set of storage stores per host, and the bridge hands every method
 * the manifest it was configured with, so the app the accounts belong to is the app of the call in
 * flight: `invoke` records it before dispatch, and the quota readers report this session's bytes for
 * that app id and nothing for any other. `PreviewHost` resets every store when the session's
 * manifest changes, so an app never inherits another app's rows.
 */
export function createProviderRegistry(options: ProviderRegistryOptions = {}): ProviderRegistry {
  const budgetBytes = options.budgetBytes ?? SHARED_BUDGET_BYTES;
  const accountant = createQuotaAccountant(budgetBytes);
  let app = DEFAULT_QUOTA_APP_ID;

  /** Bytes the app in flight occupies on the surfaces other than `name` (K-03, RR10-003). */
  const otherBytes = (name: StorageProviderName) => () => accountant.otherBytes(app, name);
  /** A surface's own bytes, charged to the app in flight and to no other. */
  const reader = (own: () => number) => (appId: string) => (appId === app ? own() : 0);

  const storage = createStorageStore({
    ...STORAGE_LIMITS,
    quotaBytes: options.maxKvBytes ?? STORAGE_LIMITS.quotaBytes,
    maxAppBytes: budgetBytes,
    otherBytes: otherBytes("storage"),
  });
  const db = createDbStore({
    ...DB_LIMITS,
    maxCollections: options.maxCollections ?? DB_LIMITS.maxCollections,
    maxFields: options.maxFields ?? DB_LIMITS.maxFields,
    maxAppBytes: budgetBytes,
    otherBytes: otherBytes("db"),
  });
  const files = createFileStore({
    ...FILE_LIMITS,
    maxFileBytes: options.maxFileBytes ?? FILE_LIMITS.maxFileBytes,
    maxAppBytes: budgetBytes,
    otherBytes: otherBytes("files"),
  });

  accountant.register("db", reader(() => db.usedBytes()));
  accountant.register("files", reader(() => files.usedBytes()));
  accountant.register("storage", reader(() => storage.usedBytes()));

  const logs = createLogLimiter();
  const navigation = createNavigationStack();
  const notifications = createNotificationStore();
  const jobs = createJobQueue();
  const outbox = createOutboxStore();

  const methods = new Map<string, MethodMetadata>();
  const register = (list: MethodMetadata[]) => {
    for (const m of list) {
      methods.set(m.id, m);
    }
  };

  register(createLogMethods(logs));
  register(deviceMethods);
  register(createStorageMethods(storage));
  register(createDbMethods(db));
  register(createFilesMethods(files));
  register(voiceMethods);
  register(createJobsMethods(jobs));
  register(createOutboxMethods(outbox, jobs));
  register(hapticsMethods);
  register(permissionsMethods);
  register(createNavigationMethods(navigation));
  register(createNotificationsMethods(notifications));
  register(configMethods);
  register(remoteAndMiscMethods);
  register(createCapabilitiesMethods(() => Array.from(methods.values())));

  return {
    quota: accountant,
    invoke(method, methodVersion, args, ctx) {
      const meta = methods.get(method);
      if (!meta) {
        return fail("UNAVAILABLE", `Capability method '${method}' is not available in preview`);
      }
      if (methodVersion !== meta.version) {
        return fail("INCOMPATIBLE", `Method '${method}' requires version ${meta.version}, got ${methodVersion}`);
      }
      // Permission check for methods with a grant (default-deny: must be explicitly "granted")
      if (meta.grant) {
        const permState: PermissionState = ctx.getPermissionState(meta.grant);
        const simPerms = ctx.sim.permissions;
        const methodDenied =
          simPerms !== null &&
          typeof simPerms === "object" &&
          simPerms[method] === "denied";
        if (permState !== "granted" || methodDenied) {
          return fail("DENIED", `Permission '${meta.grant}' denied for '${method}'`);
        }
      }
      // Offline check for server methods
      if (meta.location === "server" && ctx.sim.offline) {
        return fail("OFFLINE", `Cannot invoke '${method}' while offline is simulated`, true);
      }
      // Storage providers charge the app of the call in flight (see the note above).
      const invoked = ctx.manifest.appId;
      app = typeof invoked === "string" && invoked !== "" ? invoked : DEFAULT_QUOTA_APP_ID;
      return meta.handler(args, ctx);
    },
    reset() {
      storage.reset();
      db.reset();
      files.reset();
      logs.reset();
      navigation.reset();
      notifications.reset();
      jobs.reset();
      outbox.reset();
      app = DEFAULT_QUOTA_APP_ID;
    },
    listMethods() {
      return Array.from(methods.values());
    },
  };
}
