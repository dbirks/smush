import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type SubmitArgs = CapabilityMap["jobs.submit"]["args"];
type ListArgs = CapabilityMap["jobs.list"]["args"];

/**
 * Submit a background job owned by this app (K-01, AC-11). Registry:
 * `jobs.submit`. Offline submissions resolve with `state: "queued_local"`;
 * acknowledgement is not remote completion.
 */
export function submit(req: SubmitArgs): Promise<CapabilityMap["jobs.submit"]["result"]> {
  return invoke("jobs.submit", { ...req });
}

/** Fetch one of this app's jobs by id (K-01). Registry: `jobs.get`. */
export function get(id: string): Promise<CapabilityMap["jobs.get"]["result"]> {
  return invoke("jobs.get", { id });
}

/** List this app's jobs, newest first (K-01). Registry: `jobs.list`. */
export function list(opts?: ListArgs): Promise<CapabilityMap["jobs.list"]["result"]> {
  return invoke("jobs.list", opts ?? {});
}

/** Request cancellation of a queued or running job (K-01). Registry: `jobs.cancel`. */
export function cancel(id: string): Promise<CapabilityMap["jobs.cancel"]["result"]> {
  return invoke("jobs.cancel", { id });
}

/** The jobs namespace (K-01). */
export const jobs = { submit, get, list, cancel };
