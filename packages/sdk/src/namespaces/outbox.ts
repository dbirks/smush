import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type EnqueueArgs = CapabilityMap["outbox.enqueue"]["args"];
type StatusArgs = CapabilityMap["outbox.status"]["args"];

/**
 * Enqueue an operation for durable, offline-resilient delivery with
 * idempotency (K-01, AC-11). Registry: `outbox.enqueue`.
 */
export function enqueue(req: EnqueueArgs): Promise<CapabilityMap["outbox.enqueue"]["result"]> {
  return invoke("outbox.enqueue", { ...req });
}

/**
 * Outbox status for this app: queued entries and counts (K-01).
 * Registry: `outbox.status`.
 */
export function status(opts?: StatusArgs): Promise<CapabilityMap["outbox.status"]["result"]> {
  return invoke("outbox.status", opts ?? {});
}

/** Retry one outbox entry by id (K-01). Registry: `outbox.retry`. */
export function retry(id: string): Promise<CapabilityMap["outbox.retry"]["result"]> {
  return invoke("outbox.retry", { id });
}

/** Drop one outbox entry (K-01). Registry: `outbox.cancel`. */
export function cancel(id: string): Promise<CapabilityMap["outbox.cancel"]["result"]> {
  return invoke("outbox.cancel", { id });
}

/** The outbox namespace (K-01). */
export const outbox = { enqueue, status, retry, cancel };
