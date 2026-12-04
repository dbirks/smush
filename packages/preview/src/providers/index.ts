import type { PermissionState } from "../protocol/types.js";
import { createCapabilitiesMethods } from "./capabilities.js";
import { configMethods } from "./config.js";
import { createDbMethods, createDbStore } from "./db.js";
import { deviceMethods } from "./device.js";
import { createFileStore, createFilesMethods } from "./files.js";
import { hapticsMethods } from "./haptics.js";
import { createJobQueue, createJobsMethods } from "./jobs.js";
import { logMethods } from "./log.js";
import { createOutboxMethods, createOutboxStore } from "./outbox.js";
import { permissionsMethods } from "./permissions.js";
import { remoteAndMiscMethods } from "./remote.js";
import { createStorageMethods, createStorageStore } from "./storage.js";
import { fail, type MethodMetadata, type ProviderContext, type ProviderResult } from "./types.js";
import { voiceMethods } from "./voice.js";

export type { ProviderContext, ProviderResult, MethodMetadata };

export interface ProviderRegistry {
  invoke(method: string, methodVersion: number, args: Record<string, unknown>, ctx: ProviderContext): ProviderResult;
  reset(): void;
  listMethods(): MethodMetadata[];
}

export function createProviderRegistry(): ProviderRegistry {
  const storage = createStorageStore();
  const db = createDbStore();
  const files = createFileStore();
  const jobs = createJobQueue();
  const outbox = createOutboxStore();

  const methods = new Map<string, MethodMetadata>();
  const register = (list: MethodMetadata[]) => {
    for (const m of list) {
      methods.set(m.id, m);
    }
  };

  register(logMethods);
  register(deviceMethods);
  register(createStorageMethods(storage));
  register(createDbMethods(db));
  register(createFilesMethods(files));
  register(voiceMethods);
  register(createJobsMethods(jobs));
  register(createOutboxMethods(outbox, jobs));
  register(hapticsMethods);
  register(permissionsMethods);
  register(configMethods);
  register(remoteAndMiscMethods);
  register(createCapabilitiesMethods(() => Array.from(methods.values())));

  return {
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
      return meta.handler(args, ctx);
    },
    reset() {
      storage.reset();
      db.reset();
      files.reset();
      jobs.reset();
      outbox.reset();
    },
    listMethods() {
      return Array.from(methods.values());
    },
  };
}
