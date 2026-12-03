import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type RequestArgs = CapabilityMap["connections.request"]["args"];

/**
 * Connection aliases this app may use (safe aliases, no secrets) (K-01).
 * Registry: `connections.list`.
 */
export function list(): Promise<CapabilityMap["connections.list"]["result"]> {
  return invoke("connections.list", {});
}

/**
 * Perform one brokered HTTP request through a connection alias; the host's
 * SSRF-safe dialer owns transport and vault secrets never surface (K-01, AC-13).
 * Registry: `connections.request`.
 *
 * @param alias connection alias from `connections.list()`.
 * @param req `{ method, path, query?, body? }`; method/path are required.
 */
export function request(
  alias: string,
  req: Pick<RequestArgs, "method" | "path"> & Partial<Pick<RequestArgs, "query" | "body">>,
): Promise<CapabilityMap["connections.request"]["result"]> {
  return invoke("connections.request", { alias, ...req });
}

/** The connections namespace (K-01). */
export const connections = { list, request };
