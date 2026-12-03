import { capabilityRegistry, ERROR_CODES, validateWithSchema, type ValidationError } from "@smush/protocol";

/**
 * The slice of a `protocol/capabilities/*.json` record the mock host needs (SDK-03).
 * The generated registry is `as const`; this is the structural view used at runtime.
 */
export interface CapabilityRow {
  readonly id: string;
  readonly version: number;
  readonly namespace: string;
  readonly grant: string;
  readonly location: string;
  readonly interaction: string;
  readonly offline: string;
  readonly timeoutMs: number;
  readonly errors: readonly string[];
  readonly idempotent: boolean;
  readonly sensitive: boolean;
  readonly limits?: Record<string, number>;
  readonly input?: Record<string, unknown>;
  readonly output?: Record<string, unknown>;
}

const rows: ReadonlyMap<string, CapabilityRow> = new Map(
  capabilityRegistry.map((row) => [row.id, row as unknown as CapabilityRow]),
);

/** Registry row for a method id, or undefined when the id is not in the registry. */
export function capabilityRow(method: string): CapabilityRow | undefined {
  return rows.get(method);
}

/** Every registry row (sorted by id). */
export function allCapabilityRows(): CapabilityRow[] {
  return [...rows.values()].sort((a, b) => a.id.localeCompare(b.id));
}

/** A resource limit advertised by the registry (SDK-03); the fakes read their budgets here. */
export function capabilityLimit(method: string, key: string, fallback: number): number {
  return rows.get(method)?.limits?.[key] ?? fallback;
}

const KNOWN_CODES: ReadonlySet<string> = new Set(ERROR_CODES);

/** Error carrying a registry error code; the mock host maps it onto an error.v1 response. */
export class FakeError extends Error {
  readonly code: string;
  readonly details?: Record<string, unknown>;

  constructor(code: string, message: string, details?: Record<string, unknown>) {
    super(message);
    this.name = "FakeError";
    this.code = KNOWN_CODES.has(code) ? code : "INTERNAL";
    if (details !== undefined) this.details = details;
  }
}

/** Throw a registry-coded error from inside a fake. */
export function fail(code: string, message: string, details?: Record<string, unknown>): never {
  throw new FakeError(code, message, details);
}

/** Validate bridge args against a registry input schema. */
export function validateInput(row: CapabilityRow, args: unknown): ValidationError[] {
  const schema = row.input;
  if (schema === undefined) return [];
  return validateWithSchema(args ?? {}, schema, schema, {}, "$");
}

/** Validate a fake result against a registry output schema. */
export function validateOutput(row: CapabilityRow, result: unknown): ValidationError[] {
  const schema = row.output;
  if (schema === undefined) return [];
  return validateWithSchema(result, schema, schema, {}, "$");
}

export function formatErrors(errors: readonly ValidationError[], max = 5): string {
  return errors
    .slice(0, max)
    .map((e) => `${e.path}: ${e.message}`)
    .join("; ");
}
