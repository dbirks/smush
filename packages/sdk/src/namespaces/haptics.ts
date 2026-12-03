import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type Pattern = CapabilityMap["haptics.play"]["args"]["pattern"];

/**
 * Play one bounded haptic pattern (K-01). Registry: `haptics.play`. The
 * registry enumerates the allowed patterns and the enum is checked locally.
 */
export function play(pattern: Pattern): Promise<CapabilityMap["haptics.play"]["result"]> {
  return invoke("haptics.play", { pattern });
}

/** The haptics namespace (K-01). */
export const haptics = { play };
