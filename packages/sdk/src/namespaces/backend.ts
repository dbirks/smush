import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type RequestArgs = CapabilityMap["backend.request"]["args"];

/**
 * Call this app's own backend (K-01). Registry: `backend.request`.
 *
 * @param req `{ method, path, body?, idempotencyKey? }`; passing an
 *   idempotency key makes retries duplicate-safe (AC-11).
 */
export function request(req: RequestArgs): Promise<CapabilityMap["backend.request"]["result"]> {
  return invoke("backend.request", { ...req });
}

/** The backend namespace (K-01). */
export const backend = { request };
