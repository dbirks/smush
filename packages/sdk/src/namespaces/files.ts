import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type ReadArgs = CapabilityMap["files.read"]["args"];
type WriteArgs = CapabilityMap["files.write"]["args"];
type ListArgs = CapabilityMap["files.list"]["args"];

/**
 * Read one file from this app's private sandbox (K-01, K-03). Registry:
 * `files.read`. Paths are app-relative: absolute paths and `..` segments are
 * rejected client-side before posting.
 */
export function read(path: string, encoding?: ReadArgs["encoding"]): Promise<CapabilityMap["files.read"]["result"]> {
  const args: ReadArgs = { path };
  if (encoding !== undefined) args.encoding = encoding;
  return invoke("files.read", args);
}

/** Write (create or replace) one file in the app sandbox (K-03). Registry: `files.write`. */
export function write(path: string, data: string, encoding?: WriteArgs["encoding"]): Promise<CapabilityMap["files.write"]["result"]> {
  const args: WriteArgs = { path, data };
  if (encoding !== undefined) args.encoding = encoding;
  return invoke("files.write", args);
}

/**
 * List a directory in the app sandbox; `dir` defaults to the sandbox root
 * (K-03). Registry: `files.list`.
 */
export async function list(dir?: string, limit?: number): Promise<CapabilityMap["files.list"]["result"]> {
  const args: ListArgs = {};
  if (dir !== undefined) args.dir = dir;
  if (limit !== undefined) args.limit = limit;
  return invoke("files.list", args);
}

/** Remove one file; removing an absent file succeeds (K-03). Registry: `files.remove`. */
export function remove(path: string): Promise<CapabilityMap["files.remove"]["result"]> {
  return invoke("files.remove", { path });
}

/** The files namespace (K-01, K-03). */
export const files = { read, write, list, remove };
