import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type StatusArgs = CapabilityMap["permissions.status"]["args"];
type StatusResult = CapabilityMap["permissions.status"]["result"];

/**
 * Effective status of one grant for this app (K-02). Registry:
 * `permissions.status`.
 */
export function status(capability: StatusArgs["capability"]): Promise<StatusResult> {
  return invoke("permissions.status", { capability });
}

/**
 * Ask the user for one grant through the native prompt; the app cannot grant
 * itself (K-02). Registry: `permissions.request`.
 */
export function request(capability: StatusArgs["capability"]): Promise<CapabilityMap["permissions.request"]["result"]> {
  return invoke("permissions.request", { capability });
}

/** The permissions namespace (K-01, K-02). */
export const permissions = { status, request };
