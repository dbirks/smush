import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

/**
 * Apps visible to a launcher-designated app: safe display metadata only, never
 * private app data (K-02). Registry: `apps.listInstalled`.
 */
export function listInstalled(): Promise<CapabilityMap["apps.listInstalled"]["result"]> {
  return invoke("apps.listInstalled", {});
}

/** The apps namespace (K-01, K-02). */
export const apps = { listInstalled };
