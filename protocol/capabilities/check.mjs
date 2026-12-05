#!/usr/bin/env node
// Canonical capability registry validator (SDK-03 / K-01 / AC-27).
//
// Dependency-free: re-implements the constraints of protocol/schemas/capability.v1.json
// by hand (no ajv), plus the cross-file and Smush-specific invariants that schema cannot
// express (id/namespace agreement, unique ids, timeout policy, required error codes,
// example conformance). Loads every *.json in this directory and exits non-zero on any
// problem, so CI fails on a stale or malformed registry.
//
// Usage: node protocol/capabilities/check.mjs [--quiet]
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join, basename } from "node:path";
import { fileURLToPath } from "node:url";

const DIR = dirname(fileURLToPath(import.meta.url));
const QUIET = process.argv.includes("--quiet");
const errors = [];
const fail = (where, msg) => errors.push(`${where}: ${msg}`);

const TARGETS = ["watchos", "ios", "android", "preview"];
const LOCATIONS = ["device", "server", "preview"];
const INTERACTIONS = ["query", "mutation", "user-initiated"];
const OFFLINE = ["works", "queued", "unavailable", "platform-dependent"];
const ERROR_CODES = [
  "UNAVAILABLE", "DENIED", "OFFLINE", "QUOTA", "TIMEOUT", "INVALID_ARGUMENT", "CONFLICT",
  "STALE_REVISION", "INCOMPATIBLE", "INTERNAL", "NOT_FOUND", "CANCELLED",
];
const METHOD_FIELDS = [
  "id", "version", "grant", "targets", "location", "interaction", "offline", "timeoutMs",
  "input", "output", "errors", "sensitive", "consent", "idempotent", "limits", "description",
  "examples", "deprecated",
];
const REQUIRED_METHOD_FIELDS = [
  "id", "version", "grant", "targets", "location", "interaction", "offline", "timeoutMs",
  "input", "output", "errors", "sensitive", "idempotent", "description",
];
// Timeout policy: server calls 30s; otherwise queries 5s, mutations 10s, user prompts 130s.
const TIMEOUT_POLICY = { server: 30000, query: 5000, mutation: 10000, "user-initiated": 130000 };
const NS_PATTERN = /^[a-z][a-zA-Z]*$/;
// Derived artifacts that live beside the registry but are generated, not canonical.
const DERIVED = new Set(["catalog"]);
const ID_PATTERN = /^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$/;
const TIMEOUT_MIN = 1;
const TIMEOUT_MAX = 600000;

const isPlainObject = (v) => typeof v === "object" && v !== null && !Array.isArray(v);
const isInt = (v) => Number.isInteger(v);
const typeOf = (v) =>
  Array.isArray(v) ? "array" : v === null ? "null" : typeof v === "number" ? "number" : typeof v;

// ---------------------------------------------------------------------------
// Minimal JSON Schema subset validator, used only for registry examples.
// Supports: type, properties, required, additionalProperties, propertyNames,
// enum, pattern, minLength, maxLength, minimum, maximum, minItems, maxItems,
// minProperties, maxProperties, $ref (#/$defs/...), oneOf, anyOf, allOf, not,
// plus the boolean schemas of 2020-12 §4.3.2 (`true` accepts, `false` rejects)
// in every subschema position. propertyNames applies to every member name,
// declared or not, as in packages/protocol/src/schema.ts and the native hosts.
//
// Recursion is bounded exactly as in packages/protocol/src/schema.ts (RR33-008, RR34-008): a
// schema-driven edge ($ref / combinator / not) may not re-enter a schema already on the current
// chain nor pass MAX_SCHEMA_CHAIN edges, and total nesting — counting descent into the value, which
// is how a legitimately recursive definition nests — is capped at MAX_SCHEMA_DEPTH. A cyclic `$ref`
// in a registry file therefore costs one `schema nesting too deep` problem line instead of a
// RangeError that aborts the run and hides every other file's findings.
// ---------------------------------------------------------------------------

/** Cap on schema-driven nesting (cycles); the same bound as packages/protocol/src/schema.ts. */
const MAX_SCHEMA_CHAIN = 64;

/** Hard backstop on total recursion, counting descent into the value too (stack safety). */
const MAX_SCHEMA_DEPTH = 512;

const DEPTH_MESSAGE = "schema nesting too deep";
const FALSE_SCHEMA_MESSAGE = "nothing is valid against a false schema";

/** Schemas currently being evaluated along schema-driven edges (no value descent). */
const NO_CHAIN = [];

const depthProblem = (path) => `${path}: ${DEPTH_MESSAGE}`;

function depthOnly(problems) {
  return problems.filter((p) => p.endsWith(`: ${DEPTH_MESSAGE}`));
}

/**
 * One edge into a subschema. `viaValue` marks edges that descend into the value
 * (properties/items/propertyNames/additionalProperties): they restart the cycle chain, because
 * re-entering a definition from a deeper value level is legitimate recursion, while a cycle that
 * never consumes the value is not. Every recursive edge in this file goes through here.
 */
function enterSubschema(subschema, value, root, path, depth, chain, viaValue) {
  if (subschema === true) return [];
  if (subschema === false) return [`${path}: ${FALSE_SCHEMA_MESSAGE}`];
  if (!isPlainObject(subschema)) return [];
  const nextDepth = depth + 1;
  if (nextDepth > MAX_SCHEMA_DEPTH) return [depthProblem(path)];
  if (viaValue) return validateValue(subschema, value, root, path, nextDepth, NO_CHAIN);
  if (chain.length + 1 > MAX_SCHEMA_CHAIN || chain.includes(subschema)) {
    return [depthProblem(path)];
  }
  return validateValue(subschema, value, root, path, nextDepth, [...chain, subschema]);
}

function validateValue(rawSchema, value, root, path, depth = 0, chain = null) {
  const problems = [];
  if (rawSchema === true) return problems;
  if (rawSchema === false) return [`${path}: ${FALSE_SCHEMA_MESSAGE}`];
  const schema = rawSchema;
  if (!isPlainObject(schema) || Object.keys(schema).length === 0) return problems;
  const currentChain = chain ?? [schema];
  if (depth + 1 > MAX_SCHEMA_DEPTH) return [depthProblem(path)];
  if (typeof schema.$ref === "string") {
    const target = resolveRef(schema.$ref, root);
    if (target === undefined) return [`${path} unresolved $ref ${schema.$ref}`];
    return enterSubschema(target, value, root, path, depth, currentChain, false);
  }
  const push = (m) => problems.push(`${path}: ${m}`);

  if (schema.type !== undefined) {
    const types = Array.isArray(schema.type) ? schema.type : [schema.type];
    const t = typeOf(value);
    const ok = types.some((want) =>
      want === "number" ? t === "number"
        : want === "integer" ? t === "number" && isInt(value)
        : want === "object" ? t === "object" : t === want);
    if (!ok) push(`expected type ${types.join("|")}, got ${t}`);
  }
  if (schema.enum !== undefined && !schema.enum.some((e) => deepEqual(e, value))) {
    push(`value ${JSON.stringify(value)} not in enum [${schema.enum.map((e) => JSON.stringify(e)).join(", ")}]`);
  }
  if (typeof value === "string") {
    if (typeof schema.minLength === "number" && value.length < schema.minLength) push(`shorter than minLength ${schema.minLength}`);
    if (typeof schema.maxLength === "number" && value.length > schema.maxLength) push(`longer than maxLength ${schema.maxLength}`);
    if (typeof schema.pattern === "string" && !new RegExp(schema.pattern).test(value)) push(`${JSON.stringify(value)} does not match ${schema.pattern}`);
  }
  if (typeof value === "number") {
    if (typeof schema.minimum === "number" && value < schema.minimum) push(`${value} < minimum ${schema.minimum}`);
    if (typeof schema.maximum === "number" && value > schema.maximum) push(`${value} > maximum ${schema.maximum}`);
    if (schema.type === "integer" && !isInt(value)) push(`${value} is not an integer`);
  }
  if (Array.isArray(value)) {
    if (typeof schema.minItems === "number" && value.length < schema.minItems) push(`fewer than minItems ${schema.minItems}`);
    if (typeof schema.maxItems === "number" && value.length > schema.maxItems) push(`more than maxItems ${schema.maxItems}`);
    if (schema.items !== undefined) {
      value.forEach((item, i) =>
        problems.push(...enterSubschema(schema.items, item, root, `${path}[${i}]`, depth, currentChain, true)));
    }
  }
  if (isPlainObject(value)) {
    const keys = Object.keys(value);
    if (typeof schema.minProperties === "number" && keys.length < schema.minProperties) push(`fewer than minProperties ${schema.minProperties}`);
    if (typeof schema.maxProperties === "number" && keys.length > schema.maxProperties) push(`more than maxProperties ${schema.maxProperties}`);
    for (const req of schema.required ?? []) {
      if (!Object.hasOwn(value, req)) push(`missing required property ${req}`);
    }
    const props = isPlainObject(schema.properties) ? schema.properties : {};
    // §6.5.3: propertyNames constrains every name, not only the undeclared ones.
    if (schema.propertyNames !== undefined) {
      for (const key of keys) {
        problems.push(...enterSubschema(schema.propertyNames, key, root, `${path}#name`, depth, currentChain, true));
      }
    }
    for (const key of keys) {
      const childPath = `${path}.${key}`;
      if (Object.hasOwn(props, key)) {
        problems.push(...enterSubschema(props[key], value[key], root, childPath, depth, currentChain, true));
      }
      if (schema.additionalProperties === false && !Object.hasOwn(props, key)) {
        push(`unknown property ${key} (additionalProperties: false)`);
      } else if (isPlainObject(schema.additionalProperties) && !Object.hasOwn(props, key)) {
        problems.push(...enterSubschema(schema.additionalProperties, value[key], root, childPath, depth, currentChain, true));
      }
    }
  }
  for (const key of ["oneOf", "anyOf"]) {
    if (Array.isArray(schema[key])) {
      const results = schema[key].map((sub) => enterSubschema(sub, value, root, path, depth, currentChain, false));
      // A branch whose verdict the cap cut off is unknown, not a mismatch: name the cap instead.
      const cutOff = results.flatMap(depthOnly);
      const matches = results.filter((r) => r.length === 0);
      if (cutOff.length > 0) problems.push(...cutOff);
      else if (key === "oneOf" ? matches.length !== 1 : matches.length === 0) {
        push(`value does not satisfy exactly the expected ${key} branches`);
      }
    }
  }
  if (Array.isArray(schema.allOf)) {
    for (const sub of schema.allOf) problems.push(...enterSubschema(sub, value, root, path, depth, currentChain, false));
  }
  if (schema.not !== undefined) {
    const inner = enterSubschema(schema.not, value, root, path, depth, currentChain, false);
    const cutOff = depthOnly(inner);
    if (cutOff.length > 0) problems.push(...cutOff);
    else if (inner.length === 0) push(`value matches the prohibited "not" schema`);
  }
  return problems;
}

function resolveRef(ref, root) {
  if (!ref.startsWith("#/")) return undefined;
  let node = root;
  for (const part of ref.slice(2).split("/")) {
    if (!isPlainObject(node)) return undefined;
    node = node[part.replace(/~1/g, "/").replace(/~0/g, "~")];
  }
  return node;
}

function deepEqual(a, b) {
  if (a === b) return true;
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((v, i) => deepEqual(v, b[i]));
  }
  if (isPlainObject(a) && isPlainObject(b)) {
    const ka = Object.keys(a);
    const kb = Object.keys(b);
    return ka.length === kb.length && ka.every((k) => Object.hasOwn(b, k) && deepEqual(a[k], b[k]));
  }
  return false;
}

// ---------------------------------------------------------------------------
// Registry checks
// ---------------------------------------------------------------------------
function checkFile(file) {
  const where = basename(file, ".json");
  let doc;
  const text = readFileSync(file, "utf8");
  try {
    doc = JSON.parse(text);
  } catch (e) {
    fail(file, `invalid JSON: ${e.message}`);
    return { methods: 0 };
  }
  if (Array.isArray(doc) || !isPlainObject(doc) || doc.namespace === undefined) {
    // Derived artifacts (for example the generated agent catalog) are not namespace
    // files; anything else named like a namespace file still has to carry its namespace.
    if (DERIVED.has(where)) skipped.push(where);
    else if (NS_PATTERN.test(where)) fail(file, `namespace file must be an object with a "namespace" field`);
    else skipped.push(where);
    return { methods: 0 };
  }
  for (const req of ["namespace", "description", "methods"]) {
    if (!Object.hasOwn(doc, req)) fail(file, `missing required field ${req}`);
  }
  for (const key of Object.keys(doc)) {
    if (!["namespace", "description", "methods"].includes(key)) {
      fail(file, `unknown top-level field ${key}`);
    }
  }
  if (typeof doc.namespace !== "string" || !NS_PATTERN.test(doc.namespace)) {
    fail(file, `namespace ${JSON.stringify(doc.namespace)} must match ${NS_PATTERN}`);
  } else if (doc.namespace !== where) {
    fail(file, `namespace ${doc.namespace} must equal file name ${where}`);
  }
  if (typeof doc.description !== "string" || doc.description.length === 0) {
    fail(file, "description must be a non-empty string");
  }
  if (!Array.isArray(doc.methods) || doc.methods.length === 0) {
    fail(file, "methods must be a non-empty array");
    return { methods: 0 };
  }
  const seenHere = new Set();
  for (const m of doc.methods) checkMethod(m, doc.namespace, file, seenHere);
  return { methods: doc.methods.length };
}

function checkMethod(m, ns, file, seenHere) {
  if (!isPlainObject(m)) {
    fail(file, "every method must be an object");
    return;
  }
  const id = typeof m.id === "string" ? m.id : "<invalid id>";
  const at = `${basename(file)} ${id}`;
  for (const key of Object.keys(m)) {
    if (!METHOD_FIELDS.includes(key)) fail(at, `unknown field ${key}`);
  }
  for (const req of REQUIRED_METHOD_FIELDS) {
    if (!Object.hasOwn(m, req)) fail(at, `missing required field ${req}`);
  }
  if (typeof m.id !== "string" || !ID_PATTERN.test(m.id)) {
    fail(at, `id ${JSON.stringify(m.id)} must match ${ID_PATTERN}`);
  } else {
    if (!m.id.startsWith(`${ns}.`)) fail(at, `id must start with its file namespace "${ns}."`);
    if (m.id.split(".").length !== 2) fail(at, "id must be exactly namespace.method");
    if (seenHere.has(m.id)) fail(at, "duplicate method id in file");
    seenHere.add(m.id);
    if (globalSeen.has(m.id)) fail(at, "duplicate method id across registry files");
    globalSeen.add(m.id);
  }
  if (!isInt(m.version) || m.version < 1) fail(at, "version must be an integer >= 1");
  if (m.version !== 1) fail(at, "V1 registry pins version 1");
  if (!(m.grant === null || (typeof m.grant === "string" && m.grant.length > 0))) {
    fail(at, "grant must be a non-empty string or null");
  }
  if (!Array.isArray(m.targets) || m.targets.length === 0 || m.targets.length > TARGETS.length) {
    fail(at, "targets must be a non-empty array of platform names");
  } else {
    for (const t of m.targets) if (!TARGETS.includes(t)) fail(at, `unknown target ${JSON.stringify(t)}`);
    if (new Set(m.targets).size !== m.targets.length) fail(at, "targets must be unique");
  }
  if (!LOCATIONS.includes(m.location)) fail(at, `location must be one of ${LOCATIONS.join(", ")}`);
  if (!INTERACTIONS.includes(m.interaction)) fail(at, `interaction must be one of ${INTERACTIONS.join(", ")}`);
  if (!OFFLINE.includes(m.offline)) fail(at, `offline must be one of ${OFFLINE.join(", ")}`);
  if (!isInt(m.timeoutMs) || m.timeoutMs < TIMEOUT_MIN || m.timeoutMs > TIMEOUT_MAX) {
    fail(at, `timeoutMs must be an integer in ${TIMEOUT_MIN}..${TIMEOUT_MAX}`);
  } else if (Object.hasOwn(TIMEOUT_POLICY, m.location === "server" ? "server" : m.interaction)) {
    const want = TIMEOUT_POLICY[m.location === "server" ? "server" : m.interaction];
    if (m.timeoutMs !== want) fail(at, `timeoutMs ${m.timeoutMs} violates policy (expected ${want})`);
  }
  if (typeof m.sensitive !== "boolean") fail(at, "sensitive must be a boolean");
  if (typeof m.idempotent !== "boolean") fail(at, "idempotent must be a boolean");
  if (typeof m.description !== "string" || m.description.trim().length === 0) {
    fail(at, "description must be a non-empty string");
  }
  if (Object.hasOwn(m, "consent")) {
    if (typeof m.consent !== "string" || m.consent.length === 0) fail(at, "consent must be a non-empty string");
    else if (m.sensitive !== true) fail(at, "consent requires sensitive: true");
  }
  if (Object.hasOwn(m, "limits") && !isPlainObject(m.limits)) fail(at, "limits must be an object");
  if (Object.hasOwn(m, "deprecated") && typeof m.deprecated !== "boolean") fail(at, "deprecated must be a boolean");

  checkSchema(m.input, at, "input", true);
  checkSchema(m.output, at, "output", false);

  if (!Array.isArray(m.errors) || m.errors.length === 0) {
    fail(at, "errors must be a non-empty array");
  } else {
    for (const code of m.errors) if (!ERROR_CODES.includes(code)) fail(at, `unknown error code ${JSON.stringify(code)}`);
    if (new Set(m.errors).size !== m.errors.length) fail(at, "errors must be unique");
    const has = (code) => m.errors.includes(code);
    const need = (code, why) => { if (!has(code)) fail(at, `errors must include ${code} (${why})`); };
    need("INVALID_ARGUMENT", "always");
    need("INTERNAL", "always");
    if (m.grant !== null) need("DENIED", "a grant exists");
    if (Array.isArray(m.targets) && (m.targets.length < TARGETS.length || m.offline === "platform-dependent")) {
      need("UNAVAILABLE", "method is platform-dependent");
    }
    if (m.location === "server") {
      need("OFFLINE", "server call");
      need("TIMEOUT", "server call");
    }
    if (isPlainObject(m.limits)) need("QUOTA", "resource limits are declared");
    if (m.interaction === "user-initiated") need("CANCELLED", "the user can cancel");
  }

  if (!Array.isArray(m.examples) || m.examples.length === 0) {
    fail(at, "examples must be a non-empty array");
    return;
  }
  m.examples.forEach((example, i) => {
    const eAt = `${at} examples[${i}]`;
    if (!isPlainObject(example)) { fail(eAt, "example must be an object"); return; }
    for (const key of Object.keys(example)) {
      if (!["args", "result"].includes(key)) fail(eAt, `unknown example field ${key}`);
    }
    if (!Object.hasOwn(example, "args")) { fail(eAt, "example must have args"); return; }
    validateExample(eAt, m.input, example.args, "args");
    if (Object.hasOwn(example, "result")) validateExample(eAt, m.output, example.result, "result");
  });
}

function checkSchema(schema, at, field, mustDisallowExtras) {
  if (!isPlainObject(schema)) {
    fail(at, `${field} must be an inline JSON Schema object`);
    return;
  }
  if (typeof schema.type !== "string") fail(at, `${field} must be an inline JSON Schema with a "type"`);
  if (mustDisallowExtras) {
    if (schema.type !== "object") fail(at, `input must describe an object (type "object")`);
    if (schema.additionalProperties !== false) fail(at, "input must set additionalProperties: false");
    if (Array.isArray(schema.required)) {
      for (const req of schema.required) {
        if (!isPlainObject(schema.properties) || !Object.hasOwn(schema.properties, req)) {
          fail(at, `input requires unknown property ${JSON.stringify(req)}`);
        }
      }
    }
  }
}

function validateExample(at, schema, value, label) {
  if (!isPlainObject(schema)) return;
  for (const problem of validateValue(schema, value, schema, `${at}.${label}`)) fail(at, problem.replace(`${at}.${label}`, `${label}`));
}

// ---------------------------------------------------------------------------
const dir = DIR;
const files = readdirSync(dir).filter((f) => f.endsWith(".json")).sort().map((f) => join(dir, f));
if (files.length === 0) {
  console.error("no capability files found");
  process.exit(1);
}
const globalSeen = new Set();
const skipped = [];
let total = 0;
for (const file of files) total += checkFile(file).methods;

if (!QUIET) {
  console.log(
    `checked ${files.length - skipped.length} capability files, ${total} unique methods, ${globalSeen.size} distinct ids` +
      (skipped.length ? ` (skipped non-registry ${skipped.join(", ")})` : ""),
  );
}
if (errors.length > 0) {
  console.error(`FAIL: ${errors.length} problem(s)`);
  for (const e of errors) console.error(`  ${e}`);
  process.exit(1);
}
console.log(`OK: capability registry satisfies protocol/schemas/capability.v1.json (${total} methods)`);
