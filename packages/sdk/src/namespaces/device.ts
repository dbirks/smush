import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type Info = CapabilityMap["device.info"]["result"];
type Caps = CapabilityMap["device.capabilities"]["result"];

/**
 * Minimal, non-identifying platform metadata (K-01). Registry: `device.info`.
 */
export async function info(): Promise<Info> {
  return invoke("device.info", {});
}

/**
 * Effective capability availability for this install/device (K-01).
 * Registry: `device.capabilities`.
 */
export async function capabilities(): Promise<Caps> {
  return invoke("device.capabilities", {});
}

/** The device namespace (K-01). */
export const device = { info, capabilities };
