import type { ValidationError } from "@smush/protocol";
import { validateWithSchema } from "@smush/protocol";
import { SmushError } from "@smush/runtime";

/**
 * Client-side argument checks (SDK-04): the obvious misuse — path traversal,
 * malformed keys, out-of-range limits, wrong enums — is rejected locally with a
 * `SmushError` coded INVALID_ARGUMENT *before* anything is posted. The host
 * still validates authoritatively; this layer only saves a round trip and a
 * log line. Validation reuses the registry's own input JSON Schema through
 * @smush/protocol's dependency-free subset validator, so it can never drift
 * from the wire contract.
 */

/** Arg names carrying an app-relative file path (only for files.* methods). */
const PATH_ARGS = new Set(["path", "dir", "from", "to"]);

function invalid(message: string, details?: Record<string, unknown>): SmushError {
  return new SmushError("INVALID_ARGUMENT", message, false, details);
}

function checkPaths(method: string, args: Record<string, unknown>): void {
  if (!method.startsWith("files.")) return; // connections/backend paths are absolute URL paths
  for (const name of Object.keys(args)) {
    if (!PATH_ARGS.has(name)) continue;
    const value = args[name];
    if (typeof value !== "string" || value === "") continue;
    if (value.startsWith("/") || value.startsWith("~") || /^[A-Za-z]:[\\/]/.test(value)) {
      throw invalid(`${method}: ${name} must be an app-relative path, not absolute: ${value}`);
    }
    if (value.split(/[\\/]/).includes("..")) {
      throw invalid(`${method}: ${name} must not contain '..' path segments: ${value}`);
    }
  }
}

/**
 * Validate one bridge arg object against a capability's registry input schema.
 * Returns a JSON deep copy (so caller mutations cannot race into the wire
 * payload) or throws SmushError(INVALID_ARGUMENT).
 */
export function validateArgs(
  method: string,
  schema: Record<string, unknown> | undefined,
  args: unknown,
): Record<string, unknown> {
  if (args !== undefined && (typeof args !== "object" || args === null || Array.isArray(args))) {
    throw invalid(`${method}: args must be a plain object`);
  }
  const value = (args ?? {}) as Record<string, unknown>;
  checkPaths(method, value);
  if (schema) {
    const errors: ValidationError[] = validateWithSchema(value, schema, schema, {}, "$");
    if (errors.length > 0) {
      throw invalid(
        `${method}: ${errors.map((e) => `${e.path}: ${e.message}`).join("; ")}`,
        { errors: errors.slice(0, 8) },
      );
    }
  }
  return JSON.parse(JSON.stringify(value)) as Record<string, unknown>;
}
