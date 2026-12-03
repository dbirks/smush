import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type RequestArgs = CapabilityMap["notifications.request"]["args"];

/**
 * Request one local notification, subject to host rate limits (K-01).
 * Registry: `notifications.request`.
 *
 * @param req `{ title, body, at? }`; `at` is a UTC RFC 3339 timestamp.
 */
export function request(req: RequestArgs): Promise<CapabilityMap["notifications.request"]["result"]> {
  return invoke("notifications.request", { ...req });
}

/**
 * OS notification permission state for this app (K-01). Registry:
 * `notifications.permission`.
 */
export function permission(): Promise<CapabilityMap["notifications.permission"]["result"]> {
  return invoke("notifications.permission", {});
}

/** The notifications namespace (K-01). */
export const notifications = { request, permission };
