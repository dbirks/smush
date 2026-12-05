// Minimal, dependency-free JSON Schema subset validator (SDK-01, §6).
// Deliberately small: it runs inside QuickJS with no DOM/node globals, so no ajv.
// Supports exactly the keywords the Smush protocol schemas use:
// $ref, type, const, enum, pattern, minLength, maxLength, minimum, maximum,
// exclusiveMinimum, required, properties, additionalProperties, items,
// minItems, maxItems, uniqueItems, allOf, anyOf, oneOf, if/then/else.

import { asRecord, isRecord, schemaKey, type ValidationError } from "./internal.js";

export type SchemaMap = Record<string, Record<string, unknown>>;

const MAX_POINTER_DEPTH = 16;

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

function isCompatible(value: unknown, schema: Record<string, unknown>, root: Record<string, unknown>, schemas: SchemaMap): boolean {
  return validateWithSchema(value, schema, root, schemas, "$").length === 0;
}

/**
 * Validate `value` against `schema`. `root` is the document the schema's local
 * pointers resolve against; `schemas` maps schema ids (no extension) to documents.
 */
export function validateWithSchema(
  value: unknown,
  schema: Record<string, unknown>,
  root: Record<string, unknown>,
  schemas: SchemaMap,
  path: string,
): ValidationError[] {
  const errors: ValidationError[] = [];

  const ref = schema["$ref"];
  if (typeof ref === "string") {
    const target = resolveRef(ref, root, schemas);
    if (target === undefined) {
      errors.push({ path, message: `unresolvable $ref ${ref}` });
      return errors;
    }
    return validateWithSchema(value, target, root, schemas, path);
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
    const properties = schema["properties"];
    const known = new Set<string>();
    if (isRecord(properties)) {
      for (const key of Object.keys(properties)) {
        known.add(key);
        if (Object.prototype.hasOwnProperty.call(value, key)) {
          errors.push(...validateWithSchema(value[key], asRecord(properties[key]), root, schemas, `${path}.${key}`));
        }
      }
    }
    const propertyNames = schema["propertyNames"];
    if (isRecord(propertyNames)) {
      for (const key of Object.keys(value)) {
        for (const e of validateWithSchema(key, propertyNames, root, schemas, `${path}.${key}`)) {
          errors.push({ path: e.path, message: `property name "${key}": ${e.message}` });
        }
      }
    }
    const additional = schema["additionalProperties"];
    if (additional === false) {
      for (const key of Object.keys(value)) {
        if (!known.has(key)) errors.push({ path: `${path}.${key}`, message: `unknown property "${key}"` });
      }
    } else if (isRecord(additional)) {
      for (const key of Object.keys(value)) {
        if (!known.has(key)) errors.push(...validateWithSchema(value[key], additional, root, schemas, `${path}.${key}`));
      }
    }
  }

  if (Array.isArray(value)) {
    const items = schema["items"];
    if (isRecord(items)) {
      value.forEach((item, index) => {
        errors.push(...validateWithSchema(item, items, root, schemas, `${path}[${String(index)}]`));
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

  if (isRecord(schema["not"]) && validateWithSchema(value, schema["not"], root, schemas, path).length === 0) {
    errors.push({ path, message: "matches a schema it must not match (not)" });
  }

  for (const keyword of ["allOf", "anyOf", "oneOf"] as const) {
    const branches = schema[keyword];
    if (!Array.isArray(branches)) continue;
    const results = branches.map((branch) => validateWithSchema(value, asRecord(branch), root, schemas, path));
    if (keyword === "allOf") {
      for (const result of results) errors.push(...result);
    } else if (keyword === "anyOf") {
      if (!results.some((result) => result.length === 0)) {
        errors.push({ path, message: "does not match any anyOf branch" });
      }
    } else if (results.filter((result) => result.length === 0).length !== 1) {
      errors.push({ path, message: "does not match exactly one oneOf branch" });
    }
  }

  if (isRecord(schema["if"]) && schema["if"] !== undefined) {
    const condition = schema["if"];
    const conditionMet = isCompatible(value, asRecord(condition), root, schemas);
    if (conditionMet && isRecord(schema["then"])) {
      errors.push(...validateWithSchema(value, asRecord(schema["then"]), root, schemas, path));
    }
    if (!conditionMet && isRecord(schema["else"])) {
      errors.push(...validateWithSchema(value, asRecord(schema["else"]), root, schemas, path));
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
