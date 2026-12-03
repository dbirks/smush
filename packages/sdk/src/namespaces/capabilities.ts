import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type Describe = CapabilityMap["capabilities.describe"]["result"];
type Status = CapabilityMap["capabilities.status"]["result"];

/**
 * Safe metadata for one capability method: grant, targets, timeout, schemas,
 * deprecation (K-01). Registry: `capabilities.describe`.
 *
 * @param method canonical method id, e.g. `"storage.get"`.
 */
export async function describe(method: string): Promise<Describe> {
  return invoke("capabilities.describe", { method });
}

/**
 * Effective availability of one capability for this install/device, distinct
 * from denied and unsupported (K-01, AC-27). Registry: `capabilities.status`.
 *
 * @param method canonical method id.
 */
export async function status(method: string): Promise<Status> {
  return invoke("capabilities.status", { method });
}

/** The capabilities namespace (K-01). */
export const capabilities = { describe, status };
