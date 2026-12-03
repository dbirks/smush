// Hand-written protocol validators (SDK-01, §6): no ajv, no node/DOM globals,
// safe to run inside the QuickJS guest, in the host and in the browser preview.
// Per-type property allowlists are derived from the generated schema objects at
// module init so they can never drift from protocol/schemas/ui-tree.v1.json.

import { LIMITS, type TreeProfile } from "./constants.js";
import { schemas } from "./generated/schemas.js";
import {
  asArray,
  asRecord,
  isRecord,
  patternToRegExp,
  readString,
  readStringArray,
  utf8Length,
  type ValidationError,
  type ValidationResult,
} from "./internal.js";
import { resolveRef, validateWithSchema, type SchemaMap } from "./schema.js";

const ALL_SCHEMAS = schemas as unknown as SchemaMap;

function schemaDocument(id: string): Record<string, unknown> {
  const document = ALL_SCHEMAS[id];
  if (document === undefined) throw new Error(`@smush/protocol: schema ${id} is not generated`);
  return document;
}

const UI_TREE = schemaDocument("ui-tree.v1");
const UI_EVENT = schemaDocument("ui-event.v1");
const BRIDGE_REQUEST = schemaDocument("bridge-request.v1");
const BRIDGE_RESPONSE = schemaDocument("bridge-response.v1");

const DEFS = asRecord(UI_TREE["$defs"]);
const NODE_DEF = asRecord(DEFS["Node"]);
const COMMON_PROPS = Object.keys(asRecord(asRecord(DEFS["Common"])["properties"])).sort();
const ID_PATTERN = patternToRegExp(readString(asRecord(DEFS["Id"])["pattern"]) ?? "^[A-Za-z0-9_.:-]{1,64}$");
const HANDLER_PATTERN = patternToRegExp(readString(asRecord(DEFS["Handler"])["pattern"]) ?? "^h[0-9]{1,15}$");
const STYLE_PROPS = Object.keys(asRecord(asRecord(DEFS["Style"])["properties"])).sort();
const NODE_KEYS: readonly string[] = ["id", "type", "props", "children"];

/** Node types, straight from ui-tree.v1 (the schema is the source of truth). */
export const SCHEMA_NODE_TYPES: readonly string[] = readStringArray(
  asRecord(asRecord(NODE_DEF["properties"])["type"])["enum"],
);

export interface NodeSpec {
  /** allowed prop names */
  readonly allow: readonly string[];
  /** required prop names */
  readonly required: readonly string[];
  /** props carrying an opaque handler token */
  readonly handlers: readonly string[];
  /** node must have no children */
  readonly leaf: boolean;
}

function collectInto(
  def: Record<string, unknown>,
  allow: Set<string>,
  required: Set<string>,
  handlers: Set<string>,
): void {
  const ref = readString(def["$ref"]);
  if (ref !== undefined) {
    const target = resolveRef(ref, UI_TREE, ALL_SCHEMAS);
    if (target !== undefined) collectInto(target, allow, required, handlers);
  }
  const properties = asRecord(def["properties"]);
  for (const name of Object.keys(properties)) allow.add(name);
  for (const name of readStringArray(def["required"])) required.add(name);
  for (const name of Object.keys(properties)) {
    const prop = asRecord(properties[name]);
    const flat = JSON.stringify(prop);
    if (flat.includes("$defs/Handler")) handlers.add(name);
  }
}

function specFor(propsDefs: readonly string[], leaf: boolean): NodeSpec {
  const allow = new Set<string>();
  const required = new Set<string>();
  const handlers = new Set<string>();
  for (const defName of propsDefs) {
    const def = DEFS[defName];
    if (isRecord(def)) collectInto(def, allow, required, handlers);
  }
  return {
    allow: [...allow].sort(),
    required: [...required].sort(),
    handlers: [...handlers].sort(),
    leaf,
  };
}

function mergeSpecs(a: NodeSpec, b: NodeSpec): NodeSpec {
  return {
    allow: [...new Set([...a.allow, ...b.allow])].sort(),
    required: [...new Set([...a.required, ...b.required])].sort(),
    handlers: [...new Set([...a.handlers, ...b.handlers])].sort(),
    leaf: a.leaf && b.leaf,
  };
}

/** Derive `node type -> prop spec` from the if/then branches of $defs.Node. */
function buildSpecs(): Record<string, NodeSpec> {
  const specs: Record<string, NodeSpec> = {};
  for (const branch of asArray(NODE_DEF["allOf"])) {
    const typeClause = asRecord(asRecord(asRecord(asRecord(branch)["if"])["properties"])["type"]);
    const single = readString(typeClause["const"]);
    const types = single !== undefined ? [single] : readStringArray(typeClause["enum"]);
    if (types.length === 0) continue;
    const thenProps = asRecord(asRecord(asRecord(branch)["then"])["properties"]);
    const propsDefs: string[] = ["Common"];
    const propsRef = readString(asRecord(thenProps["props"])["$ref"]);
    if (propsRef !== undefined && propsRef.startsWith("#/$defs/")) propsDefs.push(propsRef.slice(8));
    const leaf = asRecord(thenProps["children"])["maxItems"] === 0;
    const spec = specFor(propsDefs, leaf);
    for (const type of types) {
      const existing = specs[type];
      specs[type] = existing === undefined ? spec : mergeSpecs(existing, spec);
    }
  }
  return specs;
}

/** node type -> allowed / required / handler props, derived at module init. */
export const NODE_SPECS: Readonly<Record<string, NodeSpec>> = buildSpecs();

function checkNode(node: unknown, path: string, depth: number, seenIds: Set<string>, errors: ValidationError[]): number {
  if (!isRecord(node)) {
    errors.push({ path, message: "node must be an object" });
    return 0;
  }
  let count = 1;
  for (const key of Object.keys(node)) {
    if (!NODE_KEYS.includes(key)) errors.push({ path: `${path}.${key}`, message: `unknown node key "${key}"` });
  }
  for (const key of NODE_KEYS) {
    if (!Object.prototype.hasOwnProperty.call(node, key)) {
      errors.push({ path: `${path}.${key}`, message: `node key "${key}" is required` });
    }
  }

  const id = node["id"];
  if (typeof id !== "string") {
    errors.push({ path: `${path}.id`, message: "id must be a string" });
  } else if (!ID_PATTERN.test(id)) {
    errors.push({ path: `${path}.id`, message: `id "${id}" does not match the Id pattern` });
  } else if (seenIds.has(id)) {
    errors.push({ path: `${path}.id`, message: `duplicate node id "${id}"` });
  } else {
    seenIds.add(id);
  }

  const type = node["type"];
  const spec = typeof type === "string" ? NODE_SPECS[type] : undefined;
  if (typeof type !== "string") {
    errors.push({ path: `${path}.type`, message: "type must be a string" });
  } else if (spec === undefined) {
    errors.push({ path: `${path}.type`, message: `unknown node type "${type}"` });
  }

  const props = node["props"];
  if (!isRecord(props)) {
    errors.push({ path: `${path}.props`, message: "props must be an object" });
  } else {
    const allow = spec?.allow ?? COMMON_PROPS;
    for (const name of Object.keys(props)) {
      if (!allow.includes(name)) {
        errors.push({ path: `${path}.props.${name}`, message: `prop "${name}" is not allowed on ${String(type)}` });
      }
    }
    for (const name of spec?.required ?? []) {
      if (!Object.prototype.hasOwnProperty.call(props, name)) {
        errors.push({ path: `${path}.props.${name}`, message: `prop "${name}" is required on ${String(type)}` });
      }
    }
    for (const name of spec?.handlers ?? []) {
      const token = props[name];
      if (token !== undefined && (typeof token !== "string" || !HANDLER_PATTERN.test(token))) {
        errors.push({ path: `${path}.props.${name}`, message: `handler prop "${name}" must be a token matching ^h[0-9]{1,15}$` });
      }
    }
    const style = props["style"];
    if (isRecord(style)) {
      for (const name of Object.keys(style)) {
        if (!STYLE_PROPS.includes(name)) {
          errors.push({ path: `${path}.props.style.${name}`, message: `unknown style prop "${name}"` });
        }
      }
    }
  }

  const children = node["children"];
  if (!Array.isArray(children)) {
    errors.push({ path: `${path}.children`, message: "children must be an array" });
    return count;
  }
  if (spec?.leaf === true && children.length > 0) {
    errors.push({ path: `${path}.children`, message: `${String(type)} nodes must have no children` });
  }
  if (children.length > 0) {
    if (depth + 1 > LIMITS.maxDepth) {
      errors.push({ path: `${path}.children`, message: `depth exceeds the maximum of ${String(LIMITS.maxDepth)}` });
    } else {
      for (let index = 0; index < children.length; index += 1) {
        count += checkNode(children[index], `${path}.children[${String(index)}]`, depth + 1, seenIds, errors);
      }
    }
  }
  return count;
}

function finish(errors: ValidationError[]): ValidationResult {
  return errors.length === 0 ? { ok: true } : { ok: false, errors };
}

function serializedBytes(value: unknown): number | undefined {
  try {
    return utf8Length(JSON.stringify(value));
  } catch {
    return undefined;
  }
}

// Bound untrusted input before recursive schema evaluation or JSON serialization.
function preflight(value: unknown, maxBytes: number, maxNodes?: number): ValidationResult {
  try {
    const active = new WeakSet<object>();
    const stack: { value: unknown; depth: number; exit?: boolean; node?: boolean; children?: boolean; nodeDepth?: number }[] = [{ value, depth: 0 }];
    let bytes = 0;
    let nodes = 0;
    while (stack.length > 0) {
      const item = stack.pop()!;
      const v = item.value;
      if (item.exit) { active.delete(v as object); continue; }
      if (item.depth > LIMITS.maxDepth * 3 + 8) throw new Error("maximum nesting depth exceeded");
      if (item.node && (item.nodeDepth ?? 0) > LIMITS.maxDepth) throw new Error("maximum tree depth exceeded");
      if (item.node && ++nodes > (maxNodes ?? Infinity)) throw new Error("nodes exceed maximum count");
      if (v === null || typeof v !== "object") {
        if (typeof v === "number" && !Number.isFinite(v)) throw new Error("non-finite number");
        const encoded = JSON.stringify(v);
        if (encoded !== undefined) bytes += utf8Length(encoded);
      } else {
        if (active.has(v)) throw new Error("cyclic reference");
        active.add(v);
        stack.push({ value: v, depth: item.depth, exit: true });
        const record = v as Record<string, unknown>;
        const keys = Object.keys(v);
        bytes += 2 + Math.max(0, keys.length - 1);
        for (const key of keys) {
          if (!Array.isArray(v)) bytes += utf8Length(JSON.stringify(key)) + 1;
          const child = record[key];
          const isNode = key === "root" && item.depth === 0 || (Array.isArray(v) && item.children === true);
          const childNodes = key === "children" && item.node === true;
          const nodeDepth = key === "root" && item.depth === 0 ? 1 : item.children ? (item.nodeDepth ?? 0) + 1 : item.nodeDepth;
          stack.push({ value: child, depth: item.depth + 1, node: isNode, children: childNodes, nodeDepth });
        }
      }
      if (bytes > maxBytes) throw new Error("serialized bytes exceed maximum size");
    }
    return { ok: true };
  } catch (error) {
    return { ok: false, errors: [{ path: "$", message: error instanceof Error ? error.message : "invalid input" }] };
  }
}

/** Validate a full UI tree commit (ui-tree.v1) against a device profile (§6 limits). */
export function validateTree(tree: unknown, profile: TreeProfile): ValidationResult {
  try {
    return validateTreeUnchecked(tree, profile);
  } catch {
    return { ok: false, errors: [{ path: "$", message: "invalid input" }] };
  }
}

function validateTreeUnchecked(tree: unknown, profile: TreeProfile): ValidationResult {
  if (!isRecord(tree)) return { ok: false, errors: [{ path: "$", message: "tree must be an object" }] };
  const limits = profile === "watch" ? LIMITS.watch : LIMITS.phone;
  const bounded = preflight(tree, limits.maxTreeBytes, limits.maxNodes);
  if (!bounded.ok) return bounded;
  const errors: ValidationError[] = [...validateWithSchema(tree, UI_TREE, UI_TREE, ALL_SCHEMAS, "$")];
  const size = serializedBytes(tree);
  if (size === undefined) {
    errors.push({ path: "$", message: "tree contains a cycle or a non-finite number" });
    return finish(errors);
  }
  const count = checkNode(tree["root"], "$.root", 1, new Set<string>(), errors);
  if (count > limits.maxNodes) {
    errors.push({
      path: "$.root",
      message: `${String(count)} nodes exceed the ${profile} limit of ${String(limits.maxNodes)}`,
    });
  }
  if (size > limits.maxTreeBytes) {
    errors.push({
      path: "$",
      message: `serialized tree is ${String(size)} bytes, over the ${profile} limit of ${String(limits.maxTreeBytes)}`,
    });
  }
  return finish(errors);
}

/** Validate a UI event (ui-event.v1), including payload shape per event type. */
export function validateEvent(event: unknown): ValidationResult {
  try {
    return validateEventUnchecked(event);
  } catch {
    return { ok: false, errors: [{ path: "$", message: "invalid input" }] };
  }
}

function validateEventUnchecked(event: unknown): ValidationResult {
  if (!isRecord(event)) return { ok: false, errors: [{ path: "$", message: "event must be an object" }] };
  const bounded = preflight(event, LIMITS.maxMessageBytes);
  if (!bounded.ok) return bounded;
  const errors: ValidationError[] = [...validateWithSchema(event, UI_EVENT, UI_EVENT, ALL_SCHEMAS, "$")];
  const eventType = event["eventType"];
  const handlerId = event["handlerId"];
  if (typeof handlerId === "string" && !HANDLER_PATTERN.test(handlerId)) {
    errors.push({ path: "$.handlerId", message: `handlerId "${handlerId}" is not a handler token` });
  }
  const payload = event["payload"];
  if (eventType === "change" || eventType === "submit" || eventType === "toggle") {
    const value = isRecord(payload) ? payload["value"] : undefined;
    if (payload === undefined) {
      errors.push({ path: "$.payload", message: `payload is required for ${String(eventType)} events` });
    } else if (eventType === "toggle" && typeof value !== "boolean") {
      errors.push({ path: "$.payload.value", message: "toggle payload value must be a boolean" });
    } else if (eventType === "submit" && typeof value !== "string") {
      errors.push({ path: "$.payload.value", message: "submit payload value must be a string" });
    } else if (eventType === "change" && typeof value !== "string" && typeof value !== "number") {
      errors.push({ path: "$.payload.value", message: "change payload value must be a string or number" });
    }
  } else if (payload !== undefined) {
    errors.push({ path: "$.payload", message: `${String(eventType)} events must not carry a payload` });
  }
  return finish(errors);
}

/** Validate a bridge request (bridge-request.v1). */
export function validateBridgeRequest(request: unknown): ValidationResult {
  try {
    return validateBridgeRequestUnchecked(request);
  } catch {
    return { ok: false, errors: [{ path: "$", message: "invalid input" }] };
  }
}

function validateBridgeRequestUnchecked(request: unknown): ValidationResult {
  if (!isRecord(request)) return { ok: false, errors: [{ path: "$", message: "request must be an object" }] };
  const bounded = preflight(request, LIMITS.maxMessageBytes);
  if (!bounded.ok) return bounded;
  return finish(validateWithSchema(request, BRIDGE_REQUEST, BRIDGE_REQUEST, ALL_SCHEMAS, "$"));
}

/** Validate a bridge response (bridge-response.v1) and ok/error consistency. */
export function validateBridgeResponse(response: unknown): ValidationResult {
  try {
    return validateBridgeResponseUnchecked(response);
  } catch {
    return { ok: false, errors: [{ path: "$", message: "invalid input" }] };
  }
}

function validateBridgeResponseUnchecked(response: unknown): ValidationResult {
  if (!isRecord(response)) return { ok: false, errors: [{ path: "$", message: "response must be an object" }] };
  const bounded = preflight(response, LIMITS.maxMessageBytes);
  if (!bounded.ok) return bounded;
  const errors: ValidationError[] = [...validateWithSchema(response, BRIDGE_RESPONSE, BRIDGE_RESPONSE, ALL_SCHEMAS, "$")];
  const status = response["ok"];
  if (status === true && !Object.prototype.hasOwnProperty.call(response, "result")) {
    errors.push({ path: "$.result", message: "ok:true responses must carry a result" });
  }
  if (status === false && !isRecord(response["error"])) {
    errors.push({ path: "$.error", message: "ok:false responses must carry an error object" });
  }
  return finish(errors);
}

export class ProtocolJsonError extends Error {
  override readonly name = "ProtocolJsonError";
}

/**
 * Serialise a message for the wire. Rejects cycles, functions, symbols, bigints,
 * NaN and Infinity, and anything above LIMITS.maxMessageBytes; `undefined`
 * object properties are dropped exactly like JSON.stringify does.
 */
export function safeJson(value: unknown): string {
  walk(value, "$", new Set<unknown>());
  const text = JSON.stringify(value);
  if (typeof text !== "string") throw new ProtocolJsonError("value has no JSON representation");
  const bytes = utf8Length(text);
  if (bytes > LIMITS.maxMessageBytes) {
    throw new ProtocolJsonError(`message is ${String(bytes)} bytes, limit is ${String(LIMITS.maxMessageBytes)}`);
  }
  return text;
}

function walk(value: unknown, path: string, active: Set<unknown>): void {
  if (value === null || typeof value === "boolean" || typeof value === "string") return;
  if (typeof value === "number") {
    if (!Number.isFinite(value)) throw new ProtocolJsonError(`${path}: ${String(value)} is not allowed in JSON`);
    return;
  }
  if (value === undefined) {
    if (path === "$") throw new ProtocolJsonError("undefined is not a message");
    return;
  }
  if (typeof value === "function" || typeof value === "symbol" || typeof value === "bigint") {
    throw new ProtocolJsonError(`${path}: ${typeof value} values are not allowed in JSON`);
  }
  if (typeof value !== "object") throw new ProtocolJsonError(`${path}: ${typeof value} is not allowed in JSON`);
  if (active.has(value)) throw new ProtocolJsonError(`${path}: cyclic reference`);
  active.add(value);
  if (Array.isArray(value)) {
    for (let index = 0; index < value.length; index += 1) walk(value[index], `${path}[${String(index)}]`, active);
  } else {
    for (const key of Object.keys(value)) walk((value as Record<string, unknown>)[key], `${path}.${key}`, active);
  }
  active.delete(value);
}
