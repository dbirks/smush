import { capabilityLimit, capabilityRow, fail } from "./registry.js";
import type { Fake } from "./host.js";

/** Declared field of a mock collection (db.createCollection). */
export interface FieldDecl {
  name: string;
  type: "string" | "number" | "integer" | "boolean" | "json" | "datetime";
  indexed?: boolean;
  required?: boolean;
}

export interface MockCollection {
  name: string;
  primaryKey: string;
  fields: FieldDecl[];
  version: number;
  rows: Map<string, Record<string, unknown>>;
}

export interface WhereClause {
  field: string;
  op: "=" | "!=" | "<" | "<=" | ">" | ">=" | "in" | "prefix";
  value: unknown;
}

export interface OrderClause {
  field: string;
  dir?: "asc" | "desc";
}

const NAME_PATTERN = /^[a-z][A-Za-z0-9_]{0,63}$/u;
const ID_PATTERN = /^[A-Za-z0-9_.:-]{1,128}$/u;
const DATETIME_PATTERN = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,6})?Z$/u;

/**
 * Canonical `db.query` pagination, identical in both native hosts and in the preview fake:
 * an omitted `limit` defaults to the registry maximum (`db.query.limits.maxLimit`, 500)
 * (Android `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:164-173`;
 * Apple `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1092-1104`),
 * and the cursor is the plain decimal row offset of the next page, no leading zeros, at most 18
 * digits (Android `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt:309`
 * with the `CURSOR` regex at `:734`; Apple `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift:323`
 * decoding in `CapabilityBroker.swift:1307-1318`). Anything else is `INVALID_ARGUMENT`.
 */
const CURSOR_PATTERN = /^(?:0|[1-9][0-9]{0,17})$/u;

/** Registry `db.query.limits.maxLimit`; also the default page size, as on the hosts. */
function maxQueryLimit(): number {
  return capabilityLimit("db.query", "maxLimit", 500);
}

function asString(value: unknown): string {
  return String(value);
}

function deepEqual(a: unknown, b: unknown): boolean {
  if (a === b) return true;
  if (Array.isArray(a) && Array.isArray(b)) {
    return a.length === b.length && a.every((item, index) => deepEqual(item, b[index]));
  }
  if (a !== null && b !== null && typeof a === "object" && typeof b === "object") {
    const ka = Object.keys(a as object).sort();
    const kb = Object.keys(b as object).sort();
    return (
      ka.length === kb.length &&
      ka.every((key, index) => key === kb[index] && deepEqual((a as Record<string, unknown>)[key], (b as Record<string, unknown>)[key]))
    );
  }
  return false;
}

/** `null` sorts before every value (SQLite ASC semantics); incomparable pairs return null. */
function compareValues(a: unknown, b: unknown): number | null {
  if (a === undefined || a === null || b === undefined || b === null) {
    const an = a === undefined || a === null;
    const bn = b === undefined || b === null;
    if (an && bn) return 0;
    return an ? -1 : 1;
  }
  if (typeof a === "number" && typeof b === "number") return a === b ? 0 : a < b ? -1 : 1;
  if (typeof a === "boolean" && typeof b === "boolean") return Number(a) - Number(b);
  if (typeof a === "string" && typeof b === "string") return a === b ? 0 : a < b ? -1 : 1;
  return null;
}

function matchesWhere(record: Record<string, unknown>, clauses: readonly WhereClause[]): boolean {
  for (const clause of clauses) {
    const actual = record[clause.field];
    switch (clause.op) {
      case "=":
        if (!deepEqual(actual ?? null, clause.value ?? null)) return false;
        break;
      case "!=":
        if (deepEqual(actual ?? null, clause.value ?? null)) return false;
        break;
      case "in": {
        // `checkWhere` refused a non-array value before any row was looked at; the guard stays for
        // a hand-built clause list and mirrors the preview's `Array.isArray(target) && ...` filter.
        if (!Array.isArray(clause.value)) return false;
        if (!(clause.value as unknown[]).some((candidate) => deepEqual(actual ?? null, candidate ?? null))) return false;
        break;
      }
      case "prefix": {
        if (typeof actual !== "string" || typeof clause.value !== "string") return false;
        if (!actual.startsWith(clause.value)) return false;
        break;
      }
      default: {
        // SQL-like three-valued logic: NULL never satisfies a comparison.
        if (actual === undefined || actual === null || clause.value === undefined || clause.value === null) return false;
        const order = compareValues(actual, clause.value);
        if (order === null) return false;
        if (clause.op === "<" && !(order < 0)) return false;
        if (clause.op === "<=" && !(order <= 0)) return false;
        if (clause.op === ">" && !(order > 0)) return false;
        if (clause.op === ">=" && !(order >= 0)) return false;
        break;
      }
    }
  }
  return true;
}

function compareRecords(
  a: Record<string, unknown>,
  b: Record<string, unknown>,
  orderBy: readonly OrderClause[],
  primaryKey: string,
): number {
  for (const clause of orderBy) {
    const order = compareValues(a[clause.field], b[clause.field]);
    if (order === null) continue;
    if (order !== 0) return clause.dir === "desc" ? -order : order;
  }
  const idA = asString(a[primaryKey] ?? "");
  const idB = asString(b[primaryKey] ?? "");
  return idA === idB ? 0 : idA < idB ? -1 : 1;
}

export function jsonBytes(value: unknown): number {
  const encoded = JSON.stringify(value);
  return encoded === undefined ? 0 : Buffer.byteLength(encoded, "utf8");
}

/**
 * Primary key the mock host mints for an id-less insert, following the canonical host behaviour:
 * the device generates a UUIDv4-shaped key (Android
 * `clients/android/app/src/main/kotlin/com/smush/app/AppCollectionsSqlite.kt:484-492`, Apple
 * `clients/apple/Packages/SmushCore/Sources/SmushCore/AppCollections.swift:394`) and the preview fake
 * mints a deterministic one (`packages/preview/src/providers/db.ts:187-190`). The fake here is
 * deterministic too, and the shape satisfies the registry `db.insert` output pattern
 * `^[A-Za-z0-9_.:-]{1,128}$`, so a test can pin the id it was handed.
 */
function generatedId(counter: number): string {
  return `00000000-0000-4000-8000-${counter.toString(16).padStart(12, "0")}`;
}

/** The registry `db.query` where-op vocabulary (`input.properties.where.items.properties.op.enum`). */
const WHERE_OPS: readonly string[] = ["=", "!=", "<", "<=", ">", ">=", "in", "prefix"];

/**
 * Registry `db.query` input `where.maxItems` (32): the clause-list bound every host applies.
 * Read from the registry like the other budgets, with the shipped constant as the fallback.
 */
function maxWhereClauses(): number {
  const input = capabilityRow("db.query")?.input as { properties?: { where?: { maxItems?: number } } } | undefined;
  return input?.properties?.where?.maxItems ?? 32;
}

/** Registry `db.query` input `$defs/jsonValue` string maxLength / array maxItems, with the shipped
 *  constants as the fallback (the same reading style as `maxWhereClauses`). */
function jsonValueBound(key: "maxLength" | "maxItems", fallback: number): number {
  const input = capabilityRow("db.query")?.input as { $defs?: { jsonValue?: { oneOf?: unknown[] } } } | undefined;
  for (const branch of input?.$defs?.jsonValue?.oneOf ?? []) {
    const rule = branch as { type?: unknown } & Record<string, unknown>;
    const wanted = key === "maxLength" ? "string" : "array";
    if (rule.type === wanted && typeof rule[key] === "number") return rule[key] as number;
  }
  return fallback;
}

function maxWhereStringChars(): number {
  return jsonValueBound("maxLength", 262_144);
}

function maxWhereArrayItems(): number {
  return jsonValueBound("maxItems", 1024);
}

/**
 * Validate a `where` clause list the way the three hosts do, so a test written against this fake
 * refuses exactly the filters a device refuses (INVALID_ARGUMENT, never a silently-empty result
 * set). Rules and the sources checked for them; the messages are the preview's wording:
 *
 *  - an omitted `where` means no filter — preview `packages/preview/src/providers/db.ts:379`,
 *    Android `clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt:168`, Apple
 *    `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1259`;
 *  - the list is an array of 1..maxItems clauses (so `where: []` is a refusal, as on every host:
 *    preview `:381`, Android `AppCollections.kt:126`, Apple `CapabilityBroker.swift:1260-1265`,
 *    registry `where.minItems` 1) —
 *    `where must be an array of 1..N clauses`;
 *  - each clause is an object carrying only `field`, `op` and `value` — preview `:385-388`,
 *    Android `AppCollections.kt:128-131`, Apple `CapabilityBroker.swift:1267-1276`, registry
 *    `additionalProperties: false` — `where clause must be an object with field, op and value`;
 *  - `field` is a lowercase identifier — preview `:390`, Android `AppCollections.kt:134`, Apple
 *    `AppCollections.swift:270` (`isValidSQLIdentifier`), registry field pattern;
 *  - `field` is declared by the collection (the primary key counts) — preview `:393`, Android
 *    `AppCollectionsSqlite.kt:271-275`, Apple `AppCollections.swift:269-273`;
 *  - `op` is one of the eight registry operators — preview `:394`, Android `AppCollections.kt:137`,
 *    Apple `AppCollections.swift:874`;
 *  - `value` is present (`null` is a legal value: `=`/`!=` compare against SQL NULL on all three) —
 *    preview `:395-397`, Android `AppCollections.kt:138`, Apple `CapabilityBroker.swift:1275`;
 *  - `in` needs an array value and `prefix` a string value — preview `:399-401`, Android
 *    `AppCollections.kt:139-142`, Apple `AppCollections.swift:822,848`;
 *  - an `in` list of at most 1024 values, and no where value (item included) longer than 262144
 *    characters when the clause compares text: `prefix` on any field, or any op on a field declared
 *    `string`/`datetime` — preview `:405-421`, Android `AppCollections.kt:143` (`valueBounds`:
 *    `value array exceeds 1024 items` / `value string exceeds 262144 characters`), Apple
 *    `AppCollections.swift:824,850,930,953` (`'in' array exceeds 1024 items` / `prefix exceeds
 *    262144 characters` / `Query string value exceeds 262144 characters`).
 *
 * Three things the hosts do *not* jointly refuse, and so neither does this fake: a value whose type
 * does not match the declared field type (Android `AppCollectionsSqlite.kt:319-341` and Apple
 * `AppCollections.swift:795,805,812-815,854` answer with an empty page, the preview with a
 * non-matching filter); the nesting depth, object property count and object key length of the
 * registry `jsonValue` (Android `AppCollections.kt:237-259` bounds them, Apple's `db.query` path
 * never looks); and an over-long string compared against a `json` or numeric field (Android refuses
 * it through the same `valueBounds` call, Apple binds or drops it without a bound).
 */
function checkWhere(collection: MockCollection, where: unknown): readonly WhereClause[] {
  if (where === undefined) return [];
  const maxClauses = maxWhereClauses();
  if (!Array.isArray(where) || where.length < 1 || where.length > maxClauses) {
    fail("INVALID_ARGUMENT", `where must be an array of 1..${String(maxClauses)} clauses`);
  }
  const clauses: WhereClause[] = [];
  for (const raw of where as unknown[]) {
    const shapeOk =
      raw !== null && typeof raw === "object" && !Array.isArray(raw) &&
      Object.keys(raw as Record<string, unknown>).every((key) => key === "field" || key === "op" || key === "value");
    if (!shapeOk) fail("INVALID_ARGUMENT", "where clause must be an object with field, op and value");
    const clause = raw as Record<string, unknown>;
    const field = clause["field"];
    if (typeof field !== "string" || !NAME_PATTERN.test(field)) {
      fail("INVALID_ARGUMENT", `where field name must be a lowercase identifier, got '${String(field)}'`);
    }
    const declared = field === collection.primaryKey || collection.fields.some((decl) => decl.name === field);
    if (!declared) fail("INVALID_ARGUMENT", `${collection.name}: where field '${field}' is not declared`);
    const op = clause["op"];
    if (typeof op !== "string" || !WHERE_OPS.includes(op)) {
      fail("INVALID_ARGUMENT", `unsupported where op '${String(op)}'`);
    }
    if (!Object.prototype.hasOwnProperty.call(clause, "value")) {
      fail("INVALID_ARGUMENT", `where clause for '${field}' is missing a value`);
    }
    const value = clause["value"];
    if (op === "in" && !Array.isArray(value)) {
      fail("INVALID_ARGUMENT", `where op 'in' on '${field}' needs an array value`);
    }
    if (op === "prefix" && typeof value !== "string") {
      fail("INVALID_ARGUMENT", `where op 'prefix' on '${field}' needs a string value`);
    }
    // The registry jsonValue bounds both device hosts enforce on a where value: the `in` list
    // length whatever the column type, and the string length wherever the value is compared as
    // text (`prefix` anywhere, `string`/`datetime` columns for the other ops). Android bounds every
    // where value (`AppCollections.kt:143`), Apple only what it binds (`AppCollections.swift:824+`);
    // the intersection is what is refused here, and it is the same intersection the preview refuses.
    if (op === "in" && (value as unknown[]).length > maxWhereArrayItems()) {
      fail("INVALID_ARGUMENT", `where op 'in' on '${field}' array exceeds ${String(maxWhereArrayItems())} items`);
    }
    const declaredType = collection.fields.find((decl) => decl.name === field)?.type ?? "string";
    if (op === "prefix" || declaredType === "string" || declaredType === "datetime") {
      const maxChars = maxWhereStringChars();
      for (const candidate of op === "in" ? (value as unknown[]) : [value]) {
        if (typeof candidate === "string" && candidate.length > maxChars) {
          fail(
            "INVALID_ARGUMENT",
            op === "prefix"
              ? `where op 'prefix' on '${field}' string exceeds ${String(maxChars)} characters`
              : `where value for '${field}' string exceeds ${String(maxChars)} characters`,
          );
        }
      }
    }
    clauses.push({ field, op: op as WhereClause["op"], value });
  }
  return clauses;
}

/**
 * Registry `db.query` input `orderBy.maxItems` (8): the clause-list bound every host applies.
 * Read from the registry like the other budgets, with the shipped constant as the fallback.
 */
function maxOrderClauses(): number {
  const input = capabilityRow("db.query")?.input as { properties?: { orderBy?: { maxItems?: number } } } | undefined;
  return input?.properties?.orderBy?.maxItems ?? 8;
}

/**
 * Validate an `orderBy` clause list the way the three hosts do, so a test written against this
 * fake fails on exactly the queries a device would refuse (INVALID_ARGUMENT, never a silently
 * unsorted or empty result set):
 *
 *  - the list is an array of 1..maxItems clauses — preview
 *    `packages/preview/src/providers/db.ts:431`, Android
 *    `clients/android/core/src/main/kotlin/com/smush/core/AppCollections.kt:151`, Apple
 *    `clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift:1286`;
 *  - each clause is an object carrying only `field` and optional `dir` — preview `:393`, Android
 *    `AppCollections.kt:154`, Apple `CapabilityBroker.swift:1297`;
 *  - `field` is a lowercase identifier — preview `:440`, Android `AppCollections.kt:157`, Apple
 *    `AppCollections.swift:281` (`isValidSQLIdentifier`);
 *  - `field` is declared by the collection (the primary key counts) — preview `:443`
 *    `${col.name}: orderBy field '<f>' is not declared`, Android
 *    `AppCollectionsSqlite.kt:276-279` `unknown field '<f>' in collection '<name>'`, Apple
 *    `AppCollections.swift:282` `Unknown or invalid field in orderBy: <f>`;
 *  - `dir` is `asc` or `desc` — preview `:444` and Apple `CapabilityBroker.swift:1304` both say
 *    `orderBy dir must be 'asc' or 'desc'`, Android `AppCollections.kt:159` says the same in words.
 *
 * No host requires the ordering field to be `indexed` (Android and Apple test the column list, the
 * preview the declared keys), so neither does this fake.
 */
function checkOrderBy(collection: MockCollection, orderBy: unknown): readonly OrderClause[] {
  if (orderBy === undefined) return [];
  const maxClauses = maxOrderClauses();
  if (!Array.isArray(orderBy) || orderBy.length < 1 || orderBy.length > maxClauses) {
    fail("INVALID_ARGUMENT", `orderBy must be an array of 1..${String(maxClauses)} clauses`);
  }
  const clauses: OrderClause[] = [];
  for (const raw of orderBy as unknown[]) {
    const clause = raw as Partial<OrderClause> | null;
    const shapeOk =
      clause !== null && typeof clause === "object" && !Array.isArray(clause) &&
      Object.keys(clause).every((key) => key === "field" || key === "dir");
    if (!shapeOk) {
      fail("INVALID_ARGUMENT", "orderBy clause must be an object with field and optional dir");
    }
    const field = (clause as Record<string, unknown>)["field"];
    if (typeof field !== "string" || !NAME_PATTERN.test(field)) {
      fail("INVALID_ARGUMENT", `orderBy field name must be a lowercase identifier, got '${String(field)}'`);
    }
    const declared = field === collection.primaryKey || collection.fields.some((decl) => decl.name === field);
    if (!declared) fail("INVALID_ARGUMENT", `${collection.name}: orderBy field '${field}' is not declared`);
    const dir = (clause as Record<string, unknown>)["dir"];
    if (dir !== undefined && dir !== "asc" && dir !== "desc") {
      fail("INVALID_ARGUMENT", "orderBy dir must be 'asc' or 'desc'");
    }
    clauses.push({ field, ...(dir === "asc" || dir === "desc" ? { dir } : {}) });
  }
  return clauses;
}

function parseCursor(cursor: unknown): number {
  if (cursor === undefined) return 0;
  if (typeof cursor !== "string" || !CURSOR_PATTERN.test(cursor)) {
    fail("INVALID_ARGUMENT", `invalid cursor: ${String(cursor)}`);
  }
  return Number(cursor);
}

/** Registry-shaped description of one collection. */
export function describe(collection: MockCollection): {
  name: string;
  primaryKey: string;
  fields: FieldDecl[];
  recordCount: number;
} {
  return {
    name: collection.name,
    primaryKey: collection.primaryKey,
    fields: collection.fields.map((field) => ({ ...field })),
    recordCount: collection.rows.size,
  };
}

function valueMatchesDecl(value: unknown, decl: FieldDecl): boolean {
  switch (decl.type) {
    case "string":
      return typeof value === "string";
    case "datetime":
      return typeof value === "string" && DATETIME_PATTERN.test(value);
    case "number":
      return typeof value === "number" && Number.isFinite(value);
    case "integer":
      return typeof value === "number" && Number.isInteger(value);
    case "boolean":
      return typeof value === "boolean";
    case "json":
      return value === null || typeof value === "object";
  }
}

/** Validate a record (or patch) against the declared schema; throws INVALID_ARGUMENT. */
function validateRecord(collection: MockCollection, record: Record<string, unknown>, partial: boolean): void {
  if (record === null || typeof record !== "object" || Array.isArray(record)) {
    fail("INVALID_ARGUMENT", `${collection.name}: record must be an object`);
  }
  const declared = new Map(collection.fields.map((field) => [field.name, field]));
  for (const key of Object.keys(record)) {
    if (key === collection.primaryKey && !declared.has(key)) continue;
    const decl = declared.get(key);
    if (decl === undefined) fail("INVALID_ARGUMENT", `${collection.name}: undeclared field "${key}"`);
    const value = record[key];
    if (value === undefined || value === null) {
      if (!partial && decl.required === true) fail("INVALID_ARGUMENT", `${collection.name}: required field "${key}" is missing`);
      continue;
    }
    if (!valueMatchesDecl(value, decl)) {
      fail("INVALID_ARGUMENT", `${collection.name}: field "${key}" is not of declared type ${decl.type}`);
    }
  }
  if (!partial) {
    for (const decl of collection.fields) {
      if (decl.required === true && !(decl.name in record)) {
        fail("INVALID_ARGUMENT", `${collection.name}: required field "${decl.name}" is missing`);
      }
    }
  }
}

export interface DbState {
  collections: Map<string, MockCollection>;
}

interface CollectionSnapshot {
  rows: [string, Record<string, unknown>][];
  version: number;
}

/**
 * `db.*` fakes: typed collections with validated records, filters (`=`,`!=`,`<`,`<=`,`>`,`>=`,`in`,`prefix`),
 * ordering, limit + cursor pagination, and an atomic `db.transaction` that rolls every op back on failure.
 */
export function dbFakes(): { fakes: Record<string, Fake>; state: DbState } {
  const state: DbState = { collections: new Map<string, MockCollection>() };
  const maxCollections = () => capabilityLimit("db.createCollection", "maxCollections", 64);

  function need(collection: unknown): MockCollection {
    const name = asString(collection);
    const found = state.collections.get(name);
    if (found === undefined) fail("NOT_FOUND", `collection "${name}" is not declared`);
    return found;
  }

  let idCounter = 0;

  /**
   * Validate and store one record, minting the primary key when the record carries none — the real host
   * generates it, and a generated key satisfies a required primary-key field, so it is minted *before*
   * validation. Throws registry codes exactly like the hosts; returns the stored id.
   */
  function insertRow(collection: MockCollection, record: Record<string, unknown>): string {
    const value = { ...record };
    const rawId = value[collection.primaryKey];
    let id: string;
    if (rawId === undefined || rawId === null) {
      id = generatedId(idCounter);
      idCounter += 1;
      for (let attempt = 0; collection.rows.has(id) && attempt < 1000; attempt += 1) {
        id = generatedId(idCounter);
        idCounter += 1;
      }
      value[collection.primaryKey] = id;
    } else {
      if (typeof rawId !== "string") {
        fail("INVALID_ARGUMENT", `${collection.name}: primary key "${collection.primaryKey}" must be a string`);
      }
      id = rawId;
      if (!ID_PATTERN.test(id)) fail("INVALID_ARGUMENT", `${collection.name}: invalid primary key ${id}`);
    }
    validateRecord(collection, value, false);
    if (collection.rows.has(id)) fail("CONFLICT", `${collection.name}: record ${id} already exists`);
    collection.rows.set(id, { ...value });
    return id;
  }

  function page(records: Record<string, unknown>[], limit: number, offset: number): Record<string, unknown> {
    const slice = records.slice(offset, offset + limit);
    const next = offset + slice.length;
    const result: Record<string, unknown> = { records: slice.map((row) => ({ ...row })), truncated: next < records.length };
    if (next < records.length) result["nextCursor"] = String(next);
    return result;
  }

  /** One op of db.transaction; returns an undo closure. Throws to roll the batch back. */
  function applyOp(op: Record<string, unknown>): void {
    const kind = op["op"];
    const collection = need(op["collection"]);
    if (kind === "insert") {
      const record = op["record"];
      if (record === null || typeof record !== "object" || Array.isArray(record)) {
        fail("INVALID_ARGUMENT", `${collection.name}: insert needs a record object`);
      }
      insertRow(collection, record as Record<string, unknown>);
      return;
    }
    if (kind === "update") {
      const id = asString(op["id"]);
      const patch = op["patch"];
      if (patch === null || typeof patch !== "object" || Array.isArray(patch)) {
        fail("INVALID_ARGUMENT", `${collection.name}: update needs a patch object`);
      }
      if (Object.keys(patch as object).includes(collection.primaryKey)) {
        fail("CONFLICT", `${collection.name}: the primary key "${collection.primaryKey}" is immutable`);
      }
      validateRecord(collection, patch as Record<string, unknown>, true);
      const row = collection.rows.get(id);
      if (row === undefined) fail("NOT_FOUND", `${collection.name}: record ${id} does not exist`);
      Object.assign(row, patch);
      return;
    }
    if (kind === "delete") {
      const id = asString(op["id"]);
      if (!collection.rows.delete(id)) fail("NOT_FOUND", `${collection.name}: record ${id} does not exist`);
      return;
    }
    fail("INVALID_ARGUMENT", `unsupported transaction op: ${String(kind)}`);
  }

  const fakes: Record<string, Fake> = {
    "db.collections": () => [...state.collections.values()].sort((a, b) => a.name.localeCompare(b.name)).map(describe),

    "db.createCollection": (args) => {
      const name = asString(args["name"]);
      if (!NAME_PATTERN.test(name)) fail("INVALID_ARGUMENT", `collection name is not a valid identifier: ${name}`);
      const declared = new Set<string>();
      const fields: FieldDecl[] = [];
      for (const [fieldName, raw] of Object.entries((args["fields"] ?? {}) as Record<string, Record<string, unknown>>)) {
        if (!NAME_PATTERN.test(fieldName)) fail("INVALID_ARGUMENT", `field name is not a valid identifier: ${fieldName}`);
        const type = raw?.["type"];
        if (type !== "string" && type !== "number" && type !== "integer" && type !== "boolean" && type !== "json" && type !== "datetime") {
          fail("INVALID_ARGUMENT", `field ${fieldName} needs a supported type`);
        }
        const decl: FieldDecl = {
          name: fieldName,
          type,
          ...(raw["indexed"] === true ? { indexed: true } : {}),
          ...(raw["required"] === true ? { required: true } : {}),
        };
        declared.add(fieldName);
        fields.push(decl);
      }
      if (fields.length > capabilityLimit("db.createCollection", "maxFields", 64)) {
        fail("INVALID_ARGUMENT", `at most ${String(capabilityLimit("db.createCollection", "maxFields", 64))} fields are allowed`);
      }
      const primaryKey = args["primaryKey"] === undefined ? "id" : asString(args["primaryKey"]);
      if (!NAME_PATTERN.test(primaryKey)) fail("INVALID_ARGUMENT", `primary key name is not a valid identifier: ${primaryKey}`);
      if (!declared.has(primaryKey)) fail("INVALID_ARGUMENT", `primary key "${primaryKey}" must be declared as a field`);
      if (state.collections.size >= maxCollections()) {
        fail("QUOTA", `at most ${String(maxCollections())} collections are allowed`);
      }
      if (state.collections.has(name)) fail("CONFLICT", `collection "${name}" already exists`);
      state.collections.set(name, { name, primaryKey, fields, version: 1, rows: new Map() });
      return { name, created: true, version: 1 };
    },

    "db.insert": (args) => {
      const collection = need(args["collection"]);
      const record = args["record"];
      if (record === null || typeof record !== "object" || Array.isArray(record)) {
        fail("INVALID_ARGUMENT", `${collection.name}: insert needs a record object`);
      }
      const id = insertRow(collection, record as Record<string, unknown>);
      return { id, created: true };
    },

    "db.query": (args) => {
      const collection = need(args["collection"]);
      const where = checkWhere(collection, args["where"]);
      const orderBy = checkOrderBy(collection, args["orderBy"]);
      const maxLimit = maxQueryLimit();
      const rawLimit = args["limit"];
      // Same bounds and the same strictness as the preview fake and both hosts: an integer
      // 1..maxLimit, so an omitted limit means the registry maximum (the canonical default page
      // size) and a non-number never quietly becomes one.
      if (rawLimit !== undefined && (typeof rawLimit !== "number" || !Number.isInteger(rawLimit) || rawLimit < 1 || rawLimit > maxLimit)) {
        fail("INVALID_ARGUMENT", `limit must be an integer 1..${String(maxLimit)}`);
      }
      const limit = rawLimit === undefined ? maxLimit : rawLimit;
      const offset = parseCursor(args["cursor"]);
      let rows = [...collection.rows.values()];
      if (where.length > 0) rows = rows.filter((row) => matchesWhere(row, where));
      if (orderBy.length > 0) rows.sort((a, b) => compareRecords(a, b, orderBy, collection.primaryKey));
      return page(rows, limit, offset);
    },

    "db.update": (args) => {
      const collection = need(args["collection"]);
      const id = asString(args["id"]);
      const patch = args["patch"];
      if (patch === null || typeof patch !== "object" || Array.isArray(patch)) {
        fail("INVALID_ARGUMENT", `${collection.name}: update needs a patch object`);
      }
      const pkPatch = (patch as Record<string, unknown>)[collection.primaryKey];
      if (pkPatch !== undefined && pkPatch !== id) {
        fail("INVALID_ARGUMENT", `${collection.name}: the primary key "${collection.primaryKey}" cannot be changed`);
      }
      validateRecord(collection, patch as Record<string, unknown>, true);
      const row = collection.rows.get(id);
      // Matches Apple, Android and preview: updating an absent record is NOT_FOUND.
      if (row === undefined) fail("NOT_FOUND", `${collection.name}: record ${id} does not exist`);
      Object.assign(row, patch);
      return { id, updated: true };
    },

    "db.delete": (args) => {
      const collection = need(args["collection"]);
      const id = asString(args["id"]);
      return { id, deleted: collection.rows.delete(id) };
    },

    "db.transaction": (args) => {
      const ops = args["ops"];
      if (!Array.isArray(ops) || ops.length === 0) fail("INVALID_ARGUMENT", "ops must be a non-empty array");
      if (ops.length > capabilityLimit("db.transaction", "maxOps", 200)) fail("INVALID_ARGUMENT", "too many ops in one transaction");
      // Snapshot the affected collections first: any failure rolls the whole batch back.
      const snapshot = new Map<string, CollectionSnapshot>();
      for (const raw of ops as Record<string, unknown>[]) {
        const name = asString(raw?.["collection"]);
        const collection = state.collections.get(name);
        if (collection === undefined) fail("NOT_FOUND", `collection "${name}" is not declared`);
        if (!snapshot.has(name)) {
          snapshot.set(name, {
            version: collection.version,
            rows: [...collection.rows.entries()].map(([id, row]) => [id, structuredClone(row)] as [string, Record<string, unknown>]),
          });
        }
      }
      try {
        for (const raw of ops as Record<string, unknown>[]) applyOp(raw);
      } catch (err) {
        for (const [name, copy] of snapshot) {
          const collection = state.collections.get(name);
          if (collection !== undefined) {
            collection.rows = new Map(copy.rows.map(([id, row]) => [id, structuredClone(row)] as [string, Record<string, unknown>]));
            collection.version = copy.version;
          }
        }
        throw err;
      }
      return { applied: true, count: (ops as unknown[]).length };
    },
  };

  return { fakes, state };
}
