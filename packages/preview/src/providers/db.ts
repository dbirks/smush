import { fail, ok, type MethodMetadata, type ProviderResult } from "./types.js";

/**
 * In-memory `db.*` fake (K-01, K-03, Step 0 of docs/research/db-capability.md), driven by
 * `protocol/capabilities/db.json`. Behaviour the registry demands and preview skipped:
 * `db.transaction` accepts the declared `maxOps` (1..200); one per-app byte budget (20 MiB,
 * K-03) shared with the `files` and KV surfaces via `providers/quota.ts` and measured the way
 * `providers/files.ts` measures files, which makes `QUOTA` reachable on the
 * four mutation surfaces that declare it and *only* there — `collections`/`delete`/`query`
 * have no `QUOTA` in their error sets (research R4); the declared collection bound answers
 * `QUOTA`; an identical re-declaration replays as `created: false` with the stored version
 * while a different one is `CONFLICT` (never an implicit alter); deleting an absent id
 * answers `deleted: false`; and every id handed back is checked against the registry's
 * response pattern `^[A-Za-z0-9_.:-]{1,128}$`, so preview cannot emit an id a device host
 * would reject. Names are re-validated before use (K-03: no untrusted SQL identifiers) and
 * query comparison follows SQL-like three-valued logic. State is per-process memory: preview
 * proves the contract shape, never AC-09 restart survival.
 */

export const IDENT_RE = /^[a-z][A-Za-z0-9_]{0,63}$/; // collection / field / primaryKey names
export const ID_RE = /^[A-Za-z0-9_.:-]{1,128}$/; // record ids (outputs and id args)
// Canonical db.query cursor: the plain decimal row offset of the next page, no leading zeros,
// at most 18 digits — the native hosts' format (Android AppCollectionsSqlite.kt:309 + the CURSOR
// regex at :734; Apple AppCollections.swift:323 decoded by CapabilityBroker.swift:1307-1318).
const CURSOR_RE = /^(?:0|[1-9][0-9]{0,17})$/;
// ADR-0037 rule 1: an RFC 3339 `date-time` with an explicit offset. The registry states the grammar
// in `db.createCollection.description`; the ranges (month 01-12, day valid for the month, hour
// 00-23, minute 00-59, second 00-60, offset hour 00-23) are checked below, and a lowercase `t`/`z`
// or a missing offset never gets past this pattern.
const DATETIME_RE = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$/;

const FIELD_TYPES = new Set<string>(["string", "number", "integer", "boolean", "json", "datetime"]);
const WHERE_OPS = new Set<string>(["=", "!=", "<", "<=", ">", ">=", "in", "prefix"]);
const OP_KINDS = new Set<string>(["insert", "update", "delete"]);
const QUERY_ARGS = new Set<string>(["collection", "where", "orderBy", "limit", "cursor"]);
const OP_KEYS = new Set<string>(["op", "collection", "id", "record", "patch"]);

// Registry `$defs/jsonValue` bounds plus the ADR-0037 rule 3 depth cap, applied to every record
// value and to every `where` value alike.
const MAX_JSON_STRING_CHARS = 262_144;
const MAX_JSON_ARRAY_ITEMS = 1024;
const MAX_JSON_OBJECT_PROPS = 1024;
const MAX_JSON_KEY_CHARS = 256;
const MAX_JSON_DEPTH = 32; // a scalar is depth 0, `[1]` is depth 1

const MAX_WHERE_CLAUSES = 32; // registry db.query input where.maxItems
const MAX_ORDER_CLAUSES = 8; // registry db.query input orderBy.maxItems
const MAX_RECORD_PROPS = 64; // registry db.insert/db.update record|patch.maxProperties
const MAX_QUERY_LIMIT = 500; // registry db.query limits.maxLimit; also the default page size on both hosts
const MAX_TRANSACTION_OPS = 200; // registry db.transaction limits.maxOps
const MAX_COLLECTIONS = 64; // registry db.createCollection limits.maxCollections
const MAX_FIELDS = 64; // registry db.createCollection limits.maxFields
const MAX_APP_BYTES = 20_971_520; // K-03 initial watch quota (20 MiB per app), shared with files/KV

export type FieldTypeName = "string" | "number" | "integer" | "boolean" | "json" | "datetime";
export type DbErrorCode = "INVALID_ARGUMENT" | "NOT_FOUND" | "CONFLICT" | "QUOTA" | "INTERNAL";
export type Invalid = Failure<"INVALID_ARGUMENT">;
type Quota = Failure<"QUOTA">;
type AnyFailure = Failure<DbErrorCode>;

export interface FieldSchema {
  name: string;
  type: FieldTypeName;
  indexed?: boolean;
  required?: boolean;
}

export interface CollectionInfo {
  name: string;
  primaryKey: string;
  fields: FieldSchema[];
  recordCount: number;
}

interface Failure<C extends DbErrorCode> {
  ok: false;
  code: C;
  message: string;
}

export interface DbStoreLimits {
  /** registry `db.createCollection.limits.maxCollections`. */
  maxCollections: number;
  /** registry `db.createCollection.limits.maxFields`. */
  maxFields: number;
  /** K-03 per-app byte budget for the app's stored data. */
  maxAppBytes: number;
  /**
   * Bytes this app already occupies on the other device surfaces (KV, files). K-03 budgets the
   * app, not the surface, so the preview registry projects the rest of the budget in here through
   * `providers/quota.ts` (review RR10-003); a store built without one charges only its own bytes.
   */
  otherBytes?: () => number;
}

export const DB_LIMITS: DbStoreLimits = {
  maxCollections: MAX_COLLECTIONS,
  maxFields: MAX_FIELDS,
  maxAppBytes: MAX_APP_BYTES,
};

export type CreateCollectionResult =
  | { ok: true; created: boolean; version: number }
  | Failure<"INVALID_ARGUMENT" | "CONFLICT" | "QUOTA">;
export type QueryResult =
  | { ok: true; records: Record<string, unknown>[]; truncated: boolean; nextCursor?: string }
  | Failure<"INVALID_ARGUMENT" | "NOT_FOUND">;
export type InsertResult =
  | { ok: true; id: string; created: boolean }
  | Failure<"INVALID_ARGUMENT" | "NOT_FOUND" | "CONFLICT" | "QUOTA" | "INTERNAL">;
export type UpdateResult =
  | { ok: true; id: string; updated: boolean }
  | Failure<"INVALID_ARGUMENT" | "NOT_FOUND" | "CONFLICT" | "QUOTA">;
export type DeleteResult = { ok: true; id: string; deleted: boolean } | Failure<"INVALID_ARGUMENT" | "NOT_FOUND">;
export type TransactionResult =
  | { ok: true; count: number }
  | Failure<"INVALID_ARGUMENT" | "NOT_FOUND" | "CONFLICT" | "QUOTA" | "INTERNAL">;

export interface DbStore {
  collections(): CollectionInfo[];
  createCollection(name: string, fieldsObj: Record<string, unknown>, primaryKey?: string): CreateCollectionResult;
  query(args: Record<string, unknown>): QueryResult;
  insert(collection: string, record: Record<string, unknown>): InsertResult;
  update(collection: string, id: string, patch: Record<string, unknown>): UpdateResult;
  delete(collection: string, id: string): DeleteResult;
  transaction(ops: unknown[]): TransactionResult;
  /** Stored payload bytes charged against the per-app budget (excluding `otherBytes`). */
  usedBytes(): number;
  reset(): void;
}

interface WhereClause {
  field: string;
  op: string;
  value: unknown;
  fieldType: FieldTypeName;
}

interface OrderClause {
  field: string;
  dir: 1 | -1;
  /** Declared type of `field` (the primary key counts as `string`); an `json` key orders by canonical text. */
  fieldType?: FieldTypeName;
}

interface CollectionData {
  name: string;
  primaryKey: string;
  fields: FieldSchema[];
  /** Canonical form of the declaration: identity check plus byte measure. */
  definition: string;
  definitionBytes: number;
  version: number;
  records: Map<string, StoredRecord>;
  /** Sum of stored record payload bytes in this collection. */
  bytes: number;
}

interface StoredRecord {
  record: Record<string, unknown>;
  bytes: number;
}

interface TransactionOp {
  op: string;
  collection: CollectionData;
  id?: string;
  record?: Record<string, unknown>;
  patch?: Record<string, unknown>;
}

const encoder = new TextEncoder();

/** Stored-payload size: the same UTF-8-JSON measure `providers/files.ts` charges its budget. */
export function payloadBytes(value: unknown): number {
  const json = JSON.stringify(value);
  return json === undefined ? 0 : encoder.encode(json).byteLength;
}

function cloneRecord(record: Record<string, unknown>): Record<string, unknown> {
  return JSON.parse(JSON.stringify(record)) as Record<string, unknown>;
}

function invalid(message: string): Invalid {
  return { ok: false, code: "INVALID_ARGUMENT", message };
}

function notFound(message: string): Failure<"NOT_FOUND"> {
  return { ok: false, code: "NOT_FOUND", message };
}

function conflict(message: string): Failure<"CONFLICT"> {
  return { ok: false, code: "CONFLICT", message };
}

/** Host-generated primary key: UUIDv4-shaped, so tests stay stable and pattern-legal. */
function makeUuidLike(counter: number): string {
  return `00000000-0000-4000-8000-${counter.toString(16).padStart(12, "0")}`;
}

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function hasOnlyKeys(obj: Record<string, unknown>, allowed: Set<string>): boolean {
  return Object.keys(obj).every((key) => allowed.has(key));
}

/**
 * ADR-0037 rule 1: an RFC 3339 `date-time` with an explicit offset. The pattern takes the shape,
 * this function adds the ranges the registry spells out (month 01-12, day valid for the month
 * including the leap-year rule, hour 00-23, minute 00-59, second 00-60 so a leap second is
 * accepted, offset hour 00-23 and minute 00-59). A lowercase `t`/`z` and a missing offset never
 * reach the range checks because the pattern itself refuses them.
 */
export function isDatetime(value: unknown): boolean {
  if (typeof value !== "string") return false;
  const parts = DATETIME_RE.exec(value);
  if (parts === null) return false;
  const year = Number(parts[1]);
  const month = Number(parts[2]);
  const day = Number(parts[3]);
  const hour = Number(parts[4]);
  const minute = Number(parts[5]);
  const second = Number(parts[6]);
  if (month < 1 || month > 12 || hour > 23 || minute > 59 || second > 60) return false;
  if (day < 1 || day > daysInMonth(year, month)) return false;
  const zone = parts[7];
  if (zone === undefined || zone === "Z") return zone === "Z";
  return Number(zone.slice(1, 3)) <= 23 && Number(zone.slice(4, 6)) <= 59;
}

function daysInMonth(year: number, month: number): number {
  if (month === 2) return (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0 ? 29 : 28;
  return month === 4 || month === 6 || month === 9 || month === 11 ? 30 : 31;
}

/**
 * ADR-0037 rule 3: the registry `$defs/jsonValue` bounds plus the depth cap, checked on every
 * record value, every patch value and every `where` value alike. Returns a reason phrase or null.
 */
function boundProblem(value: unknown, depth = 0): string | null {
  if (typeof value === "string") {
    return value.length > MAX_JSON_STRING_CHARS ? `string exceeds ${MAX_JSON_STRING_CHARS} characters` : null;
  }
  if (Array.isArray(value)) {
    if (depth >= MAX_JSON_DEPTH) return `value nests deeper than ${MAX_JSON_DEPTH} levels`;
    if (value.length > MAX_JSON_ARRAY_ITEMS) return `array exceeds ${MAX_JSON_ARRAY_ITEMS} items`;
    for (const item of value) {
      const problem = boundProblem(item, depth + 1);
      if (problem !== null) return problem;
    }
    return null;
  }
  if (isPlainObject(value)) {
    if (depth >= MAX_JSON_DEPTH) return `value nests deeper than ${MAX_JSON_DEPTH} levels`;
    const keys = Object.keys(value);
    if (keys.length > MAX_JSON_OBJECT_PROPS) return `object exceeds ${MAX_JSON_OBJECT_PROPS} properties`;
    for (const key of keys) {
      if (key.length > MAX_JSON_KEY_CHARS) return `object key exceeds ${MAX_JSON_KEY_CHARS} characters`;
      const problem = boundProblem(value[key], depth + 1);
      if (problem !== null) return problem;
    }
    return null;
  }
  return null;
}

const VALUE_CHECKS: Record<FieldTypeName, (value: unknown) => boolean> = {
  string: (v) => typeof v === "string",
  datetime: (v) => isDatetime(v),
  number: (v) => typeof v === "number" && Number.isFinite(v),
  integer: (v) => typeof v === "number" && Number.isSafeInteger(v), // rule 2: `3.0` is one, `2^53` is not
  boolean: (v) => typeof v === "boolean",
  json: () => true,
};

function declaredField(col: CollectionData, name: string): FieldSchema | undefined {
  return col.fields.find((f) => f.name === name);
}

/** A record may carry declared fields plus the primary key (K-03: the API validates fields). */
function isRecordKey(col: CollectionData, name: string): boolean {
  return name === col.primaryKey || declaredField(col, name) !== undefined;
}

function checkRecordKeys(col: CollectionData, props: [string, unknown][]): Invalid | null {
  if (props.length < 1 || props.length > MAX_RECORD_PROPS) {
    return invalid(`${col.name}: record must have 1..${MAX_RECORD_PROPS} properties`);
  }
  for (const [key] of props) {
    if (!IDENT_RE.test(key)) return invalid(`${col.name}: invalid field name '${key}'`);
    if (!isRecordKey(col, key)) return invalid(`${col.name}: field '${key}' is not declared`);
  }
  return null;
}

/**
 * Validate values against the declaration (ADR-0037 rules 2-4); returns an INVALID_ARGUMENT
 * message or null. `null` for an optional field is not a value error here: the caller has already
 * turned it into an absent property. Rule 3's bounds are checked on the same pass.
 */
function validateValues(col: CollectionData, values: Record<string, unknown>, partial: boolean): string | null {
  for (const [key, value] of Object.entries(values)) {
    const field = declaredField(col, key);
    if (field === undefined) continue; // an undeclared primary key is host-managed
    if (value === undefined || value === null) {
      if (field.required) return `${col.name}: invalid or missing value for field '${key}' (declared ${field.type}, required)`;
      continue;
    }
    if (!VALUE_CHECKS[field.type](value)) {
      return `${col.name}: invalid or missing value for field '${key}' (declared ${field.type}${
        field.required ? ", required" : ""
      })`;
    }
    const problem = boundProblem(value);
    if (problem !== null) return `${col.name}: field '${key}' ${problem}`;
  }
  if (!partial) {
    for (const field of col.fields) {
      if (field.required && !(field.name in values)) return `${col.name}: required field '${field.name}' is missing`;
    }
  }
  return null;
}

/**
 * ADR-0037 rule 4: writing `null` to an optional field is the same as omitting it, so the stored
 * record never carries an explicit `null` and no result can echo one back. Required `null`s are
 * left in place for `validateValues` to refuse.
 */
function dropOptionalNulls(col: CollectionData, values: Record<string, unknown>): void {
  for (const key of Object.keys(values)) {
    if (values[key] !== null) continue;
    const field = declaredField(col, key);
    if (field !== undefined && !field.required) delete values[key];
  }
}

/** Normalize a `fields` declaration into canonical FieldSchema[], or refuse the call. */
function parseFieldDeclarations(fieldsObj: unknown, maxFields: number): FieldSchema[] | Invalid {
  if (!isPlainObject(fieldsObj)) return invalid("fields must be an object keyed by field name");
  const entries = Object.entries(fieldsObj);
  if (entries.length < 1 || entries.length > maxFields) return invalid(`fields must have 1..${maxFields} properties`);
  const fields: FieldSchema[] = [];
  for (const [fieldName, rawDef] of entries) {
    if (!IDENT_RE.test(fieldName)) return invalid(`invalid field name '${fieldName}'`);
    if (!isPlainObject(rawDef) || !hasOnlyKeys(rawDef, new Set(["type", "indexed", "required"]))) {
      return invalid(`field '${fieldName}' must be a {type, indexed?, required?} object`);
    }
    const type = rawDef["type"];
    if (typeof type !== "string" || !FIELD_TYPES.has(type)) {
      return invalid(`field '${fieldName}' has unsupported type '${String(type)}'`);
    }
    for (const flag of ["indexed", "required"]) {
      if (rawDef[flag] !== undefined && typeof rawDef[flag] !== "boolean") {
        return invalid(`field '${fieldName}' option '${flag}' must be a boolean`);
      }
    }
    fields.push({
      name: fieldName,
      type: type as FieldTypeName,
      indexed: rawDef["indexed"] === true,
      required: rawDef["required"] === true,
    });
  }
  return fields;
}

/** Canonical form of a declaration: identity for replay/CONFLICT, and the byte measure. */
function canonicalDefinition(primaryKey: string, fields: FieldSchema[]): string {
  const sorted = [...fields].sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
  return JSON.stringify({
    primaryKey,
    fields: sorted.map((f) => [f.name, f.type, f.indexed === true, f.required === true]),
  });
}

function normalizeNull(value: unknown): unknown {
  return value === undefined ? null : value;
}

function deepEqual(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((item, index) => deepEqual(item, b[index]));
  }
  if (isPlainObject(a) && isPlainObject(b)) {
    const ka = Object.keys(a).sort();
    const kb = Object.keys(b).sort();
    return (
      ka.length === kb.length &&
      ka.every((key, index) => key === kb[index] && deepEqual(a[key], (b as Record<string, unknown>)[key]))
    );
  }
  return false;
}

/**
 * Canonical JSON text of a value: `JSON.stringify` with every object's keys sorted, which is the
 * form both device ports write into a `json` TEXT column (Android
 * `AppCollectionsSqlite.kt` `canonicalJson(...).toString()`, Apple `encodeCanonicalJSON` with
 * `.sortedKeys`). ADR-0037 rule 2 compares an ordering clause on a `json` field over that text, so
 * `10` sorts before `6`; the text form of a number is host-specific (ADR-0037), so a `json` number
 * must not be ordered.
 */
function canonicalJsonText(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map((item) => canonicalJsonText(item)).join(",")}]`;
  if (isPlainObject(value)) {
    const parts: string[] = [];
    for (const key of Object.keys(value).sort()) {
      parts.push(`${JSON.stringify(key)}:${canonicalJsonText(value[key])}`);
    }
    return `{${parts.join(",")}}`;
  }
  return JSON.stringify(value === undefined ? null : value) ?? "null";
}

/** Ordering comparison; `null` means the pair is incomparable (SQL returns NULL). */
function compareValues(a: unknown, b: unknown): number | null {
  const aNull = a === undefined || a === null;
  const bNull = b === undefined || b === null;
  if (aNull || bNull) return aNull && bNull ? 0 : aNull ? -1 : 1; // NULL sorts first in SQL ASC
  if (typeof a === "number" && typeof b === "number") return a === b ? 0 : a < b ? -1 : 1;
  if (typeof a === "boolean" && typeof b === "boolean") return Number(a) - Number(b);
  if (typeof a === "string" && typeof b === "string") return a === b ? 0 : a < b ? -1 : 1;
  return null;
}

/** SQL-like three-valued logic: absent values compare as NULL and NULL never satisfies `<`,`>`. */
function matchesFilter(record: Record<string, unknown>, clause: WhereClause): boolean {
  if (neverMatches(clause)) return false;
  const actual = normalizeNull(record[clause.field]);
  const target = normalizeNull(clause.value);
  switch (clause.op) {
    case "=":
      return deepEqual(actual, target);
    case "!=":
      return !deepEqual(actual, target);
    case "in":
      return Array.isArray(target) && target.some((candidate) => deepEqual(actual, normalizeNull(candidate)));
    case "prefix": {
      // ADR-0037 rule 2: `prefix` is a text compare over the stored text, so a `json` column matches
      // against the canonical JSON text and the needle carries the value's opening quote - the same
      // `"text%` LIKE pattern the Android port binds (AppCollectionsSqlite.kt `buildWhere`). A `json`
      // value that is not a string never matches, as on the ports.
      if (typeof target !== "string") return false;
      if (clause.fieldType === "json") return canonicalJsonText(actual).startsWith(`"${target}`);
      return typeof actual === "string" && actual.startsWith(target);
    }
    default: {
      if (actual === null || target === null) return false;
      // ADR-0037 rule 2: a `json` column stores canonical TEXT and both SQLite ports bind the clause
      // value as text, so an ordering clause over a `json` field compares that text - numbers sort as
      // text, which is why both operands go through `orderingValue` first.
      const order = compareValues(orderingValue(actual, clause.fieldType), orderingValue(target, clause.fieldType));
      if (order === null) return false;
      if (clause.op === "<") return order < 0;
      if (clause.op === "<=") return order <= 0;
      if (clause.op === ">") return order > 0;
      return order >= 0;
    }
  }
}

/** Rule 2 verdict for a non-null `where` value: may this value live in a column of this type? */
function compatibleValue(fieldType: FieldTypeName, value: unknown): boolean {
  if (value === null || value === undefined) return false;
  return VALUE_CHECKS[fieldType](value);
}

/** A JSON scalar: an array or an object is incomparable in an ordering clause on a `json` field. */
function isJsonPrimitive(value: unknown): boolean {
  return typeof value === "string" || typeof value === "number" || typeof value === "boolean";
}

/**
 * ADR-0037 rules 1-2 on the read path, the verdict table of the Android port
 * (`AppCollectionsSqlite.kt` `neverMatches`) transcribed exactly; a violation is not an error, the
 * host answers with a page that has no rows:
 *
 * - `null` compares as SQL NULL, so `=` and `!=` keep working (`IS NULL` / `IS NOT NULL` there);
 *   `<`, `<=`, `>`, `>=`, `in` and `prefix` match nothing at all with a null operand;
 * - `in` matches only if the list has at least one item that is null or compatible with the declared
 *   type - a list of nothing but wrong-typed items cannot match any row, for any field type;
 * - `prefix` needs a string value and a `string`, `datetime` or `json` field, and on a `datetime`
 *   field the prefix must itself satisfy the rule 1 grammar;
 * - every other operator - `!=` included, which is why a wrong-typed `!=` no longer keeps its old
 *   "every row differs from it" reading - never matches when the value contradicts the declaration;
 * - an array or an object in an ordering comparison on a `json` field is incomparable.
 */
function neverMatches(clause: WhereClause): boolean {
  const { fieldType, op, value } = clause;
  if (value === null || value === undefined) {
    return op === "<" || op === "<=" || op === ">" || op === ">=" || op === "in" || op === "prefix";
  }
  if (op === "in") {
    const items = Array.isArray(value) ? value : [];
    return !items.some((item) => item === null || compatibleValue(fieldType, item));
  }
  if (op === "prefix") {
    if (typeof value !== "string") return true;
    if (fieldType !== "string" && fieldType !== "datetime" && fieldType !== "json") return true;
    return fieldType === "datetime" && !isDatetime(value);
  }
  return (
    !compatibleValue(fieldType, value) ||
    (fieldType === "json" &&
      (op === "<" || op === "<=" || op === ">" || op === ">=") &&
      !isJsonPrimitive(value))
  );
}

/**
 * Ordering form of one operand. A `json` column holds canonical TEXT on both SQLite ports and an
 * ordering compare there is a text compare (ADR-0037 rule 2, rereview-39 RR39-003), so a `json`
 * value is stringified first; absent values stay absent, because SQL NULL still sorts before every
 * text value.
 */
function orderingValue(value: unknown, fieldType: FieldTypeName | undefined): unknown {
  if (fieldType !== "json" || value === undefined || value === null) return value;
  return canonicalJsonText(value);
}

/** Stable ordering: the declared keys, then the primary key, so pages never drift. */
function compareRows(
  a: Record<string, unknown>,
  b: Record<string, unknown>,
  orderBy: OrderClause[],
  primaryKey: string,
): number {
  for (const clause of orderBy) {
    const order = compareValues(orderingValue(a[clause.field], clause.fieldType), orderingValue(b[clause.field], clause.fieldType));
    if (order === null || order === 0) continue;
    return order * clause.dir;
  }
  const idA = String(a[primaryKey] ?? "");
  const idB = String(b[primaryKey] ?? "");
  return idA === idB ? 0 : idA < idB ? -1 : 1;
}

/**
 * `db.query` `where` clauses, as the registry states them (ADR-0037 rules 1-3 in
 * `db.query.description` and `$defs/jsonValue.description`). Structural rules - list bounds, clause
 * shape, field name and declaration, op vocabulary, `in` array, `prefix` string, and the `jsonValue`
 * bounds plus the depth cap on every clause value, on every declared type and for `in` items and
 * `prefix` values alike - are argument errors, never silently-empty result sets. What is *not* an
 * error is a value that merely contradicts the declaration or a `datetime` that violates the rule 1
 * grammar: rule 1-2 make those never-match rather than refuse, exactly as both device hosts answer,
 * and `neverMatches` below reproduces that verdict table - for every operator, `!=` included. A
 * wrong-typed `!=` no longer keeps its historical "every row differs from it" reading: both devices
 * drop the predicate outright, so the page has no rows.
 */
function parseWhere(col: CollectionData, raw: unknown): WhereClause[] | Invalid {
  if (raw === undefined) return [];
  if (!Array.isArray(raw) || raw.length < 1 || raw.length > MAX_WHERE_CLAUSES) {
    return invalid(`where must be an array of 1..${MAX_WHERE_CLAUSES} clauses`);
  }
  const clauses: WhereClause[] = [];
  for (const rawClause of raw) {
    if (!isPlainObject(rawClause) || !hasOnlyKeys(rawClause, new Set(["field", "op", "value"]))) {
      return invalid("where clause must be an object with field, op and value");
    }
    const field = rawClause["field"];
    const op = rawClause["op"];
    if (typeof field !== "string" || !IDENT_RE.test(field)) {
      return invalid(`where field name must be a lowercase identifier, got '${String(field)}'`);
    }
    if (!isRecordKey(col, field)) return invalid(`${col.name}: where field '${field}' is not declared`);
    if (typeof op !== "string" || !WHERE_OPS.has(op)) return invalid(`unsupported where op '${String(op)}'`);
    if (!Object.prototype.hasOwnProperty.call(rawClause, "value")) {
      return invalid(`where clause for '${field}' is missing a value`);
    }
    const value = rawClause["value"];
    if (op === "in" && !Array.isArray(value)) return invalid(`where op 'in' on '${field}' needs an array value`);
    if (op === "prefix" && typeof value !== "string") {
      return invalid(`where op 'prefix' on '${field}' needs a string value`);
    }
    // An implicit primary key (declared by `primaryKey`, absent from `fields`) is a text column on
    // both devices: Android adds it as `"string"` (`AppCollectionsSqlite.kt:75-82`), Apple defaults
    // the lookup to `.string` (`AppCollections.swift:786`).
    const declared = declaredField(col, field);
    const fieldType: FieldTypeName = declared === undefined ? "string" : declared.type;
    // ADR-0037 rule 3: every where value is bounded like a write, whatever the column type.
    const problem = boundProblem(value);
    if (problem !== null) {
      // The wording keeps the shape the hosts use: an over-long `in` *list* names the operator, an
      // over-long item inside it names the field, and a `prefix` value names the operator.
      const inList = op === "in" && problem.startsWith("array exceeds");
      return invalid(
        inList
          ? `where op 'in' on '${field}' ${problem}`
          : op === "prefix"
            ? `where op 'prefix' on '${field}' ${problem}`
            : `where value for '${field}' ${problem}`,
      );
    }
    clauses.push({ field, op, value, fieldType });
  }
  return clauses;
}

function parseOrderBy(col: CollectionData, raw: unknown): OrderClause[] | Invalid {
  if (raw === undefined) return [];
  if (!Array.isArray(raw) || raw.length < 1 || raw.length > MAX_ORDER_CLAUSES) {
    return invalid(`orderBy must be an array of 1..${MAX_ORDER_CLAUSES} clauses`);
  }
  const clauses: OrderClause[] = [];
  for (const rawClause of raw) {
    if (!isPlainObject(rawClause) || !hasOnlyKeys(rawClause, new Set(["field", "dir"]))) {
      return invalid("orderBy clause must be an object with field and optional dir");
    }
    const field = rawClause["field"];
    const dir = rawClause["dir"];
    if (typeof field !== "string" || !IDENT_RE.test(field)) {
      return invalid(`orderBy field name must be a lowercase identifier, got '${String(field)}'`);
    }
    if (!isRecordKey(col, field)) return invalid(`${col.name}: orderBy field '${field}' is not declared`);
    if (dir !== undefined && dir !== "asc" && dir !== "desc") return invalid("orderBy dir must be 'asc' or 'desc'");
    const declared = declaredField(col, field);
    clauses.push({ field, dir: dir === "desc" ? -1 : 1, fieldType: declared === undefined ? "string" : declared.type });
  }
  return clauses;
}

export function createDbStore(limits: DbStoreLimits = DB_LIMITS): DbStore {
  const collections = new Map<string, CollectionData>();
  let idCounter = 1;

  /** Payload bytes this store occupies (records plus collection declarations). */
  function storedBytes(): number {
    let total = 0;
    for (const col of collections.values()) total += col.bytes + col.definitionBytes;
    return total;
  }

  function withinBudget(delta: number): boolean {
    return storedBytes() + delta + (limits.otherBytes?.() ?? 0) <= limits.maxAppBytes;
  }

  function overBudget(): Quota {
    return { ok: false, code: "QUOTA", message: `app budget of ${limits.maxAppBytes} bytes exceeded` };
  }

  function requireCollection(rawName: unknown): CollectionData | Invalid | Failure<"NOT_FOUND"> {
    if (typeof rawName !== "string" || !IDENT_RE.test(rawName)) {
      return invalid("collection name must be a lowercase identifier");
    }
    return collections.get(rawName) ?? notFound(`collection '${rawName}' is not declared`);
  }

  function checkId(rawId: unknown): string | Invalid {
    if (typeof rawId !== "string" || !ID_RE.test(rawId)) return invalid(`id must match ${ID_RE}`);
    return rawId;
  }

  function insertInto(col: CollectionData, record: unknown): InsertResult {
    if (!isPlainObject(record)) return invalid(`${col.name}: record must be an object`);
    const keys = checkRecordKeys(col, Object.entries(record));
    if (keys) return keys;

    const copy = cloneRecord(record);
    dropOptionalNulls(col, copy); // rule 4: a null on an optional field is an absent field
    const rawId = copy[col.primaryKey];
    const absent = rawId === undefined || rawId === null;
    let id: string;
    if (absent) {
      // The host generates the id when the primary key is absent, and a generated id
      // satisfies a required primary key.
      let candidate = makeUuidLike(idCounter);
      idCounter += 1;
      for (let attempt = 0; col.records.has(candidate) && attempt < 1000; attempt += 1) {
        candidate = makeUuidLike(idCounter);
        idCounter += 1;
      }
      id = candidate;
      copy[col.primaryKey] = candidate;
    } else {
      if (typeof rawId !== "string") return invalid(`${col.name}: primary key '${col.primaryKey}' must be a string`);
      id = rawId;
    }
    // The output schema pins the id pattern: never return an id a device host would reject.
    if (!ID_RE.test(id)) {
      return absent
        ? { ok: false, code: "INTERNAL", message: "generated id violates the registry id pattern" }
        : invalid(`${col.name}: primary key '${id}' does not match the registry id pattern`);
    }
    const problem = validateValues(col, copy, false);
    if (problem) return invalid(problem);
    if (col.records.has(id)) return conflict(`${col.name}: record '${id}' already exists`);
    const bytes = payloadBytes(copy);
    if (!withinBudget(bytes)) return overBudget();
    col.records.set(id, { record: copy, bytes });
    col.bytes += bytes;
    return { ok: true, id, created: true };
  }

  function updateIn(col: CollectionData, id: string, patch: unknown): UpdateResult {
    if (!isPlainObject(patch)) return invalid(`${col.name}: patch must be an object`);
    const keys = checkRecordKeys(col, Object.entries(patch));
    if (keys) return keys;
    // ADR-0037 rule 5: a patch may name the primary key with its own value (a no-op), with another
    // string (CONFLICT, the code `db.update` declares) or with a non-string (INVALID_ARGUMENT).
    if (Object.prototype.hasOwnProperty.call(patch, col.primaryKey)) {
      const patched = patch[col.primaryKey];
      if (typeof patched !== "string") {
        return invalid(`${col.name}: primary key '${col.primaryKey}' must be a string`);
      }
      if (patched !== id) return conflict(`${col.name}: primary key '${col.primaryKey}' is immutable`);
    }
    const existing = col.records.get(id);
    if (!existing) return notFound(`${col.name}: record '${id}' not found`);
    const merged = { ...cloneRecord(existing.record), ...cloneRecord(patch) };
    merged[col.primaryKey] = id;
    dropOptionalNulls(col, merged); // rule 4: null on an optional field removes the property
    const problem = validateValues(col, merged, true);
    if (problem) return invalid(problem);
    const bytes = payloadBytes(merged);
    if (!withinBudget(bytes - existing.bytes)) return overBudget();
    col.records.set(id, { record: merged, bytes });
    col.bytes += bytes - existing.bytes;
    return { ok: true, id, updated: true };
  }

  function deleteFrom(col: CollectionData, id: string): DeleteResult {
    const existing = col.records.get(id);
    if (existing === undefined) {
      // db.delete is idempotent: removing an absent record succeeds and changes nothing.
      return { ok: true, id, deleted: false };
    }
    col.records.delete(id);
    col.bytes -= existing.bytes;
    return { ok: true, id, deleted: true };
  }

  function parseOps(ops: unknown): TransactionOp[] | AnyFailure {
    if (!Array.isArray(ops) || ops.length < 1 || ops.length > MAX_TRANSACTION_OPS) {
      return invalid(`ops must be an array of 1..${MAX_TRANSACTION_OPS} operations`);
    }
    const parsed: TransactionOp[] = [];
    for (const rawOp of ops) {
      if (!isPlainObject(rawOp) || !hasOnlyKeys(rawOp, OP_KEYS)) {
        return invalid("transaction op must be an object with op, collection and op-specific fields");
      }
      const kind = rawOp["op"];
      if (typeof kind !== "string" || !OP_KINDS.has(kind)) return invalid(`unsupported db transaction op '${String(kind)}'`);
      const collection = requireCollection(rawOp["collection"]);
      if ("code" in collection) return collection;
      const op: TransactionOp = { op: kind, collection };
      if (kind === "insert") {
        if (!isPlainObject(rawOp["record"])) return invalid(`${collection.name}: insert op needs a record object`);
        op.record = rawOp["record"];
      } else {
        const id = checkId(rawOp["id"]);
        if (typeof id !== "string") return id;
        op.id = id;
        if (kind === "update") {
          if (!isPlainObject(rawOp["patch"])) return invalid(`${collection.name}: update op needs a patch object`);
          op.patch = rawOp["patch"];
        }
      }
      parsed.push(op);
    }
    return parsed;
  }

  function snapshot(names: string[]): Map<string, { rows: Map<string, StoredRecord>; bytes: number }> {
    const copies = new Map<string, { rows: Map<string, StoredRecord>; bytes: number }>();
    for (const name of names) {
      const col = collections.get(name);
      if (col && !copies.has(name)) copies.set(name, { rows: new Map(col.records), bytes: col.bytes });
    }
    return copies;
  }

  function restore(copies: ReturnType<typeof snapshot>, counter: number): void {
    idCounter = counter;
    for (const [name, copy] of copies) {
      const col = collections.get(name);
      if (col) {
        col.records = copy.rows;
        col.bytes = copy.bytes;
      }
    }
  }

  return {
    collections() {
      return Array.from(collections.values(), (col) => ({
        name: col.name,
        primaryKey: col.primaryKey,
        fields: col.fields.map((f) => ({ ...f })),
        recordCount: col.records.size,
      }));
    },

    createCollection(name, fieldsObj, primaryKey = "id") {
      if (!IDENT_RE.test(name)) return invalid("collection name must be a lowercase identifier");
      if (!IDENT_RE.test(primaryKey)) return invalid("primaryKey must be a lowercase identifier");
      const fields = parseFieldDeclarations(fieldsObj, limits.maxFields);
      if (!Array.isArray(fields)) return fields;

      const definition = canonicalDefinition(primaryKey, fields);
      const existing = collections.get(name);
      if (existing) {
        // Idempotent declaration (mirrors files.write's `created` flag). A different
        // definition is CONFLICT, never an implicit alter: K-03's destructive changes need
        // a migration preview that V1 does not register.
        if (existing.definition === definition) return { ok: true, created: false, version: existing.version };
        return conflict(`collection '${name}' is already declared differently`);
      }
      if (collections.size >= limits.maxCollections) {
        return { ok: false, code: "QUOTA", message: `at most ${limits.maxCollections} collections are allowed` };
      }
      const definitionBytes = payloadBytes(definition);
      if (!withinBudget(definitionBytes)) return overBudget();
      collections.set(name, {
        name,
        primaryKey,
        fields,
        definition,
        definitionBytes,
        version: 1,
        records: new Map(),
        bytes: 0,
      });
      return { ok: true, created: true, version: 1 };
    },

    query(args) {
      const colName = args["collection"];
      if (typeof colName !== "string" || !IDENT_RE.test(colName)) return invalid("collection must be a lowercase identifier");
      const col = collections.get(colName);
      if (!col) return notFound(`collection '${colName}' is not declared`);
      for (const key of Object.keys(args)) {
        if (!QUERY_ARGS.has(key)) return invalid(`unknown query argument '${key}'`);
      }

      const where = parseWhere(col, args["where"]);
      if (!Array.isArray(where)) return where;
      const orderBy = parseOrderBy(col, args["orderBy"]);
      if (!Array.isArray(orderBy)) return orderBy;

      const rawLimit = args["limit"];
      let limit = MAX_QUERY_LIMIT;
      if (rawLimit !== undefined) {
        if (typeof rawLimit !== "number" || !Number.isInteger(rawLimit) || rawLimit < 1 || rawLimit > MAX_QUERY_LIMIT) {
          return invalid(`limit must be an integer 1..${MAX_QUERY_LIMIT}`);
        }
        limit = rawLimit;
      }
      const rawCursor = args["cursor"];
      let offset = 0;
      if (rawCursor !== undefined) {
        if (typeof rawCursor !== "string" || !CURSOR_RE.test(rawCursor)) return invalid(`invalid cursor '${String(rawCursor)}'`);
        offset = Number.parseInt(rawCursor, 10);
      }

      let rows = Array.from(col.records.values(), (entry) => entry.record);
      for (const clause of where) rows = rows.filter((row) => matchesFilter(row, clause));
      if (orderBy.length > 0) rows = [...rows].sort((a, b) => compareRows(a, b, orderBy, col.primaryKey));

      const slice = rows.slice(offset, offset + limit).map(cloneRecord);
      const next = offset + slice.length;
      return next < rows.length
        ? { ok: true, records: slice, truncated: true, nextCursor: String(next) }
        : { ok: true, records: slice, truncated: false };
    },

    insert(collectionName, record) {
      const col = requireCollection(collectionName);
      return "code" in col ? col : insertInto(col, record);
    },

    update(collectionName, id, patch) {
      const col = requireCollection(collectionName);
      if ("code" in col) return col;
      const checked = checkId(id);
      return typeof checked === "string" ? updateIn(col, checked, patch) : checked;
    },

    delete(collectionName, id) {
      const col = requireCollection(collectionName);
      if ("code" in col) return col;
      const checked = checkId(id);
      return typeof checked === "string" ? deleteFrom(col, checked) : checked;
    },

    transaction(ops) {
      const parsed = parseOps(ops);
      if (!Array.isArray(parsed)) return parsed;
      // Only collections named by the batch can change, so snapshot exactly those.
      const names = Array.from(new Set(parsed.map((op) => op.collection.name)));
      const savedCounter = idCounter;
      const copies = snapshot(names);
      for (const op of parsed) {
        const res: InsertResult | UpdateResult | DeleteResult =
          op.op === "insert"
            ? insertInto(op.collection, op.record)
            : op.op === "update"
              ? updateIn(op.collection, op.id as string, op.patch)
              : deleteFrom(op.collection, op.id as string);
        if (!res.ok) {
          // All-or-nothing: the first failing op's error is returned verbatim, nothing commits.
          restore(copies, savedCounter);
          return res;
        }
      }
      return { ok: true, count: parsed.length };
    },

    usedBytes() {
      return storedBytes();
    },

    reset() {
      collections.clear();
      idCounter = 1;
    },
  };
}

/** The seven `db.*` methods wired to a store; every one carries the `storage.db` grant. */
export function createDbMethods(store: DbStore): MethodMetadata[] {
  const error = (res: AnyFailure): ProviderResult => fail(res.code, res.message);
  const method = (id: string, handler: (args: Record<string, unknown>) => ProviderResult): MethodMetadata => ({
    id,
    version: 1,
    grant: "storage.db",
    location: "device",
    offline: "works",
    handler,
  });

  return [
    method("db.collections", () => ok(store.collections())),

    method("db.createCollection", (args) => {
      const name = args["name"];
      const fields = args["fields"];
      const pk = args["primaryKey"];
      if (typeof name !== "string" || !isPlainObject(fields)) return fail("INVALID_ARGUMENT", "name and a fields object are required");
      if (pk !== undefined && typeof pk !== "string") return fail("INVALID_ARGUMENT", "primaryKey must be a string");
      const res = store.createCollection(name, fields, pk);
      return res.ok ? ok({ name, created: res.created, version: res.version }) : error(res);
    }),

    method("db.query", (args) => {
      const res = store.query(args);
      if (!res.ok) return error(res);
      return ok({
        records: res.records,
        truncated: res.truncated,
        ...(res.nextCursor !== undefined ? { nextCursor: res.nextCursor } : {}),
      });
    }),

    method("db.insert", (args) => {
      const col = args["collection"];
      const record = args["record"];
      if (typeof col !== "string" || !isPlainObject(record)) return fail("INVALID_ARGUMENT", "collection and a record object are required");
      const res = store.insert(col, record);
      return res.ok ? ok({ id: res.id, created: res.created }) : error(res);
    }),

    method("db.update", (args) => {
      const col = args["collection"];
      const id = args["id"];
      const patch = args["patch"];
      if (typeof col !== "string" || typeof id !== "string" || !isPlainObject(patch)) {
        return fail("INVALID_ARGUMENT", "collection, id and a patch object are required");
      }
      const res = store.update(col, id, patch);
      return res.ok ? ok({ id: res.id, updated: res.updated }) : error(res);
    }),

    method("db.delete", (args) => {
      const col = args["collection"];
      const id = args["id"];
      if (typeof col !== "string" || typeof id !== "string") return fail("INVALID_ARGUMENT", "collection and id are required");
      const res = store.delete(col, id);
      return res.ok ? ok({ id: res.id, deleted: res.deleted }) : error(res);
    }),

    // Registry db.transaction limits.maxOps is 200: a valid 200-op call must not be refused.
    method("db.transaction", (args) => {
      const ops = args["ops"];
      if (!Array.isArray(ops) || ops.length < 1 || ops.length > MAX_TRANSACTION_OPS) {
        return fail("INVALID_ARGUMENT", `ops must be an array of 1..${MAX_TRANSACTION_OPS} operations`);
      }
      const res = store.transaction(ops);
      return res.ok ? ok({ applied: true, count: res.count }) : error(res);
    }),
  ];
}
