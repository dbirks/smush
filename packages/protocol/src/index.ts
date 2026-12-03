// @smush/protocol — wire contract for Smush runtimes (SDK-01).
// Everything here is generated-data or dependency-free code; safe in QuickJS.

export * from "./constants.js";
export * from "./messages.js";
export * from "./validate.js";
export { isRecord, asRecord, utf8Length, type ValidationError, type ValidationResult } from "./internal.js";
export { resolveRef, validateWithSchema, type SchemaMap } from "./schema.js";
export * from "./generated/schemas.js";
export * from "./generated/capabilities.js";
