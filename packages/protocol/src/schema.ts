// Minimal, dependency-free JSON Schema subset validator (SDK-01, §6).
// Deliberately small: it runs inside QuickJS with no DOM/node globals, so no ajv.
// Supports exactly the keywords the Smush protocol schemas use:
// $ref, type, const, enum, pattern, minLength, maxLength, minimum, maximum,
// exclusiveMinimum, exclusiveMaximum, required, properties, additionalProperties,
// propertyNames, items, minItems, maxItems, uniqueItems, minProperties,
// maxProperties, not, allOf, anyOf, oneOf, if/then/else.
// Subschema positions (properties values, items, additionalProperties, propertyNames,
// not, allOf/anyOf/oneOf branches, if/then/else) also accept the boolean schemas of
// 2020-12 §4.3.2: `true` validates anything, `false` validates nothing. The entry point
// `validateWithSchema` follows the same convention (RR34-009). Any other
// non-object subschema value is treated as absent, matching the lenient style above.
// Recursion is bounded two ways so a cyclic schema can never raise a RangeError out
// of a guest: schema-driven hops (an allOf/if/not/$ref edge that does not consume the
// value) may not re-enter a schema already on the current chain nor exceed
// MAX_SCHEMA_CHAIN, and total nesting (including descent into the value, which is how
// ui-tree.v1's own recursive Node definition nests) is capped at MAX_SCHEMA_DEPTH.
// Either way the caller gets a `schema nesting too deep` ValidationError.

import { isRecord, schemaKey, type ValidationError } from "./internal.js";

export type SchemaMap = Record<string, Record<string, unknown>>;

const MAX_POINTER_DEPTH = 16;

/** Cap on schema-driven nesting (cycles); hosts enforce the same bound for values, ReleaseCache.swift. */
const MAX_SCHEMA_CHAIN = 64;

/** Hard backstop on total recursion, counting descent into the value too (stack safety). */
const MAX_SCHEMA_DEPTH = 512;

const DEPTH_MESSAGE = "schema nesting too deep";
const FALSE_SCHEMA_MESSAGE = "nothing is valid against a false schema";

/** Schemas currently being evaluated along schema-driven edges (no value descent). */
type SchemaChain = readonly Record<string, unknown>[];

const NO_CHAIN: SchemaChain = [];

function depthErrors(errors: ValidationError[]): ValidationError[] {
  return errors.filter((error) => error.message === DEPTH_MESSAGE);
}

function pointerWalk(node: Record<string, unknown> | undefined, segments: string[]): Record<string, unknown> | undefined {
  let current = node;
  for (const segment of segments) {
    if (current === undefined) return undefined;
    const next = current[segment];
    if (!isRecord(next)) return undefined;
    current = next;
  }
  return current;
}

/** Resolve a `$ref` of the form "#/$defs/Name", "error.v1.json" or "file.json#/$defs/X". */
export function resolveRef(ref: string, root: Record<string, unknown>, schemas: SchemaMap): Record<string, unknown> | undefined {
  const hash = ref.indexOf("#");
  const filePart = hash === -1 ? ref : ref.slice(0, hash);
  const pointer = hash === -1 ? "" : ref.slice(hash + 1);
  let base: Record<string, unknown> | undefined;
  if (filePart === "" || filePart === root["$id"] || basename(filePart) === basename(String(root["$id"] ?? ""))) {
    base = root;
  } else {
    base = schemas[schemaKey(filePart)];
  }
  if (base === undefined) return undefined;
  if (pointer === "") return base;
  const segments = pointer.split("/").slice(1).map(decodePointer);
  if (segments.length > MAX_POINTER_DEPTH) return undefined;
  return pointerWalk(base, segments);
}

function decodePointer(segment: string): string {
  return segment.replace(/~1/gu, "/").replace(/~0/gu, "~");
}

function basename(path: string): string {
  const parts = path.split("/");
  return parts[parts.length - 1] ?? "";
}

function matchesType(value: unknown, expected: string): boolean {
  switch (expected) {
    case "object":
      return isRecord(value);
    case "array":
      return Array.isArray(value);
    case "string":
      return typeof value === "string";
    case "number":
      return typeof value === "number" && Number.isFinite(value);
    case "integer":
      return typeof value === "number" && Number.isInteger(value);
    case "boolean":
      return typeof value === "boolean";
    case "null":
      return value === null;
    default:
      return true;
  }
}

/**
 * Validate `value` against a subschema, honouring boolean schemas and the recursion
 * caps. Every recursive edge in this file goes through here, so neither the cycle
 * chain nor the depth counter can be bypassed. `viaValue` marks the edges that
 * descend into the value (properties/items/propertyNames/additionalProperties): they
 * restart the cycle chain because re-entering a definition from a deeper value level
 * is legitimate recursion (ui-tree's Node), while a cycle that never consumes the
 * value (not/$ref back into the same definition) is not.
 */
function validateSubschema(
  value: unknown,
  subschema: unknown,
  root: Record<string, unknown>,
  schemas: SchemaMap,
  path: string,
  depth: number,
  chain: SchemaChain,
  viaValue: boolean,
): ValidationError[] {
  if (subschema === true) return [];
  if (subschema === false) return [{ path, message: FALSE_SCHEMA_MESSAGE }];
  if (!isRecord(subschema)) return [];
  const nextDepth = depth + 1;
  if (nextDepth > MAX_SCHEMA_DEPTH) return [{ path, message: DEPTH_MESSAGE }];
  if (viaValue) return validateAt(value, subschema, root, schemas, path, nextDepth, NO_CHAIN);
  if (chain.length + 1 > MAX_SCHEMA_CHAIN || chain.includes(subschema)) {
    return [{ path, message: DEPTH_MESSAGE }];
  }
  return validateAt(value, subschema, root, schemas, path, nextDepth, [...chain, subschema]);
}

/**
 * Validate `value` against `schema`. `root` is the document the schema's local
 * pointers resolve against; `schemas` maps schema ids (no extension) to documents.
 * A boolean `schema` is honoured here too (`true` accepts everything, `false` yields one
 * error, RR34-009), so no caller can reach the `in`-operator of `validateAt` with a boolean.
 */
export function validateWithSchema(
  value: unknown,
  schema: Record<string, unknown> | boolean,
  root: Record<string, unknown>,
  schemas: SchemaMap,
  path: string,
): ValidationError[] {
  if (typeof schema === "boolean") {
    return schema ? [] : [{ path, message: FALSE_SCHEMA_MESSAGE }];
  }
  return validateAt(value, schema, root, schemas, path, 0, [schema]);
}

function validateAt(
  value: unknown,
  schema: Record<string, unknown>,
  root: Record<string, unknown>,
  schemas: SchemaMap,
  path: string,
  depth: number,
  chain: SchemaChain,
): ValidationError[] {
  const errors: ValidationError[] = [];

  const ref = schema["$ref"];
  if (typeof ref === "string") {
    const target = resolveRef(ref, root, schemas);
    if (target === undefined) {
      errors.push({ path, message: `unresolvable $ref ${ref}` });
      return errors;
    }
    return validateSubschema(value, target, root, schemas, path, depth, chain, false);
  }

  const type = schema["type"];
  if (type !== undefined) {
    const expected = Array.isArray(type) ? (type as unknown[]) : [type];
    if (!expected.some((t) => typeof t === "string" && matchesType(value, t))) {
      errors.push({ path, message: `expected type ${expected.join("|")}, got ${typeName(value)}` });
      return errors;
    }
  }

  if ("const" in schema && !deepEqual(value, schema["const"])) {
    errors.push({ path, message: `expected const ${JSON.stringify(schema["const"])}` });
  }

  if (Array.isArray(schema["enum"])) {
    const allowed = schema["enum"] as unknown[];
    if (!allowed.some((candidate) => deepEqual(value, candidate))) {
      errors.push({ path, message: `${JSON.stringify(value)} is not one of ${allowed.map((a) => JSON.stringify(a)).join(", ")}` });
    }
  }

  if (typeof value === "string") {
    const pattern = schema["pattern"];
    if (typeof pattern === "string" && !new RegExp(pattern, "u").test(value)) {
      errors.push({ path, message: `does not match pattern ${pattern}` });
    }
    if (typeof schema["minLength"] === "number" && value.length < schema["minLength"]) {
      errors.push({ path, message: `shorter than minLength ${String(schema["minLength"])}` });
    }
    if (typeof schema["maxLength"] === "number" && value.length > schema["maxLength"]) {
      errors.push({ path, message: `longer than maxLength ${String(schema["maxLength"])}` });
    }
  }

  if (typeof value === "number") {
    if (typeof schema["minimum"] === "number" && value < schema["minimum"]) {
      errors.push({ path, message: `below minimum ${String(schema["minimum"])}` });
    }
    if (typeof schema["maximum"] === "number" && value > schema["maximum"]) {
      errors.push({ path, message: `above maximum ${String(schema["maximum"])}` });
    }
    if (typeof schema["exclusiveMinimum"] === "number" && value <= schema["exclusiveMinimum"]) {
      errors.push({ path, message: `not above exclusiveMinimum ${String(schema["exclusiveMinimum"])}` });
    }
    if (typeof schema["exclusiveMaximum"] === "number" && value >= schema["exclusiveMaximum"]) {
      errors.push({ path, message: `not below exclusiveMaximum ${String(schema["exclusiveMaximum"])}` });
    }
  }

  if (isRecord(value)) {
    const required = schema["required"];
    if (Array.isArray(required)) {
      for (const key of required) {
        if (typeof key === "string" && !Object.prototype.hasOwnProperty.call(value, key)) {
          errors.push({ path: `${path}.${key}`, message: "required property is missing" });
        }
      }
    }
    const nameCount = Object.keys(value).length;
    if (typeof schema["minProperties"] === "number" && nameCount < schema["minProperties"]) {
      errors.push({ path, message: `fewer than minProperties ${String(schema["minProperties"])}` });
    }
    if (typeof schema["maxProperties"] === "number" && nameCount > schema["maxProperties"]) {
      errors.push({ path, message: `more than maxProperties ${String(schema["maxProperties"])}` });
    }
    const properties = schema["properties"];
    const known = new Set<string>();
    if (isRecord(properties)) {
      for (const key of Object.keys(properties)) {
        known.add(key);
        if (Object.prototype.hasOwnProperty.call(value, key)) {
          errors.push(...validateSubschema(value[key], properties[key], root, schemas, `${path}.${key}`, depth, chain, true));
        }
      }
    }
    // propertyNames applies to every member name, declared or not (2020-12 §6.5.3).
    if ("propertyNames" in schema) {
      for (const key of Object.keys(value)) {
        for (const e of validateSubschema(key, schema["propertyNames"], root, schemas, `${path}.${key}`, depth, chain, true)) {
          errors.push({ path: e.path, message: `property name "${key}": ${e.message}` });
        }
      }
    }
    const additional = schema["additionalProperties"];
    if (additional === false) {
      for (const key of Object.keys(value)) {
        if (!known.has(key)) errors.push({ path: `${path}.${key}`, message: `unknown property "${key}"` });
      }
    } else if (additional !== true) {
      for (const key of Object.keys(value)) {
        if (!known.has(key)) errors.push(
            ...validateSubschema(value[key], additional, root, schemas, `${path}.${key}`, depth, chain, true),
          );
      }
    }
  }

  if (Array.isArray(value)) {
    if ("items" in schema) {
      const items = schema["items"];
      value.forEach((item, index) => {
        errors.push(
          ...validateSubschema(item, items, root, schemas, `${path}[${String(index)}]`, depth, chain, true),
        );
      });
    }
    if (typeof schema["minItems"] === "number" && value.length < schema["minItems"]) {
      errors.push({ path, message: `fewer than minItems ${String(schema["minItems"])}` });
    }
    if (typeof schema["maxItems"] === "number" && value.length > schema["maxItems"]) {
      errors.push({ path, message: `more than maxItems ${String(schema["maxItems"])}` });
    }
    if (schema["uniqueItems"] === true) {
      const seen: string[] = [];
      for (const item of value) {
        const key = JSON.stringify(item) ?? "?";
        if (seen.includes(key)) {
          errors.push({ path, message: `duplicate item ${key}` });
          break;
        }
        seen.push(key);
      }
    }
  }

  if ("not" in schema) {
    const inner = validateSubschema(value, schema["not"], root, schemas, path, depth, chain, false);
    const nested = depthErrors(inner);
    if (nested.length > 0) {
      errors.push(...nested);
    } else if (inner.length === 0) {
      errors.push({ path, message: "matches a schema it must not match (not)" });
    }
  }

  for (const keyword of ["allOf", "anyOf", "oneOf"] as const) {
    const branches = schema[keyword];
    if (!Array.isArray(branches)) continue;
    const results = branches.map((branch) => validateSubschema(value, branch, root, schemas, path, depth, chain, false));
    if (keyword === "allOf") {
      for (const result of results) errors.push(...result);
      continue;
    }
    // A branch whose verdict the depth cap cut off is unknown, not a mismatch: report the
    // cap instead of "does not match any/exactly one branch".
    const cutOff = results.flatMap(depthErrors);
    if (cutOff.length > 0) {
      errors.push(...cutOff);
    } else if (keyword === "anyOf") {
      if (!results.some((result) => result.length === 0)) {
        errors.push({ path, message: "does not match any anyOf branch" });
      }
    } else if (results.filter((result) => result.length === 0).length !== 1) {
      errors.push({ path, message: "does not match exactly one oneOf branch" });
    }
  }

  if ("if" in schema) {
    const condition = validateSubschema(value, schema["if"], root, schemas, path, depth, chain, false);
    const cutOff = depthErrors(condition);
    if (cutOff.length > 0) {
      errors.push(...cutOff);
      return errors;
    }
    const conditionMet = condition.length === 0;
    if (conditionMet) {
      errors.push(...validateSubschema(value, schema["then"], root, schemas, path, depth, chain, false));
    } else {
      errors.push(...validateSubschema(value, schema["else"], root, schemas, path, depth, chain, false));
    }
  }

  return errors;
}

function typeName(value: unknown): string {
  if (value === null) return "null";
  if (Array.isArray(value)) return "array";
  return typeof value;
}

function deepEqual(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((item, index) => deepEqual(item, b[index]));
  }
  if (isRecord(a) && isRecord(b)) {
    const keysA = Object.keys(a).sort();
    const keysB = Object.keys(b).sort();
    return keysA.length === keysB.length && keysA.every((key, index) => key === keysB[index] && deepEqual(a[key], b[key]));
  }
  return false;
}
