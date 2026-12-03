import { capabilityRegistry, type CapabilityId, type CapabilityMap } from "@smush/protocol";
import { call, SmushError } from "@smush/runtime";
import { validateArgs } from "./args.js";

/** One row of the generated capability registry (SDK-03). */
export type CapabilityRow = (typeof capabilityRegistry)[number];

const index: ReadonlyMap<string, CapabilityRow> = new Map(capabilityRegistry.map((row) => [row.id, row]));

/**
 * Registry row for a method id. Unknown or version-incompatible capabilities
 * fail closed with INCOMPATIBLE and never reach the host (SDK-03).
 */
export function capability(id: string): CapabilityRow {
  const row = index.get(id);
  if (row === undefined) {
    throw new SmushError("INCOMPATIBLE", `unknown capability ${id}: not in the generated registry`, false);
  }
  return row;
}

/**
 * The single typed entry point every namespace funnels through (SDK-04):
 * resolves the registry row for `method`, runs the client-side argument checks
 * (src/args.ts) and calls `@smush/runtime`'s bridge `call` with the registry's
 * `version` (sent as methodVersion) and `timeoutMs`.
 *
 * Host failures arrive as `SmushError` carrying `code`, `retryable` and
 * optional `details`; user cancellation is a typed result union per method
 * (e.g. `voice.dictate`), never an error.
 */
export async function invoke<M extends CapabilityId>(
  method: M,
  args: CapabilityMap[M]["args"],
): Promise<CapabilityMap[M]["result"]> {
  const row = capability(method);
  const wire = validateArgs(row.id, row.input as Record<string, unknown> | undefined, args);
  return (await call(row.id, wire, { version: row.version, timeoutMs: row.timeoutMs })) as CapabilityMap[M]["result"];
}
