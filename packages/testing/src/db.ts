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
  /** Declared type of `field` (the primary key counts as `string`); feeds ADR-0037 rule 1-2 matching. */
  fieldType?: FieldDecl["type"];
}

export interface OrderClause {
  field: string;
  dir?: "asc" | "desc";
  /** Declared type of `field` (the primary key counts as `string`); a `json` key orders by canonical text. */
  fieldType?: FieldDecl["type"];
}

const NAME_PATTERN = /^[a-z][A-Za-z0-9_]{0,63}$/u;
const ID_PATTERN = /^[A-Za-z0-9_.:-]{1,128}$/u;
// ADR-0037 rule 1: an RFC 3339 `date-time` with an explicit offset, exactly as
// `protocol/capabilities/db.json` states it in `db.createCollection.description`. The pattern takes
// the shape; `isDatetime` adds the ranges (month 01-12, day valid for the month, hour 00-23, minute
// 00-59, second 00-60 so a leap second is accepted, offset hour 00-23).
const DATETIME_PATTERN = /^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2}):(\d{2})(?:\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$/u;

/** ADR-0037 rule 1: the registry datetime grammar, shape and ranges together. */
export function isDatetime(value: unknown): boolean {
  if (typeof value !== "string") return false;
  const parts = DATETIME_PATTERN.exec(value);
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

// ADR-0037 rule 3: the registry `$defs/jsonValue` bounds plus the depth cap, on record values,
// patch values and every `where` value alike.
const MAX_JSON_STRING_CHARS = 262_144;
const MAX_JSON_ARRAY_ITEMS = 1024;
const MAX_JSON_OBJECT_PROPS = 1024;
const MAX_JSON_KEY_CHARS = 256;
const MAX_JSON_DEPTH = 32;

/**
 * The registry value bounds as a reason phrase (`string exceeds 262144 characters`, `array exceeds
 * 1024 items`, `object exceeds 1024 properties`, `object key exceeds 256 characters`, `value nests
 * deeper than 32 levels`) or null when the value fits. A scalar is depth 0, `[1]` is depth 1.
 */
function boundProblem(value: unknown, depth = 0): string | null {
  if (typeof value === "string") {
    return value.length > MAX_JSON_STRING_CHARS ? `string exceeds ${String(MAX_JSON_STRING_CHARS)} characters` : null;
  }
  if (Array.isArray(value)) {
    if (depth >= MAX_JSON_DEPTH) return `value nests deeper than ${String(MAX_JSON_DEPTH)} levels`;
    if (value.length > MAX_JSON_ARRAY_ITEMS) return `array exceeds ${String(MAX_JSON_ARRAY_ITEMS)} items`;
    for (const item of value) {
      const problem = boundProblem(item, depth + 1);
      if (problem !== null) return problem;
    }
    return null;
  }
  if (value !== null && typeof value === "object") {
    if (depth >= MAX_JSON_DEPTH) return `value nests deeper than ${String(MAX_JSON_DEPTH)} levels`;
    const entries = Object.entries(value as Record<string, unknown>);
    if (entries.length > MAX_JSON_OBJECT_PROPS) return `object exceeds ${String(MAX_JSON_OBJECT_PROPS)} properties`;
    for (const [key, child] of entries) {
      if (key.length > MAX_JSON_KEY_CHARS) return `object key exceeds ${String(MAX_JSON_KEY_CHARS)} characters`;
      const problem = boundProblem(child, depth + 1);
      if (problem !== null) return problem;
    }
    return null;
  }
  return null;
}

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

/**
 * Canonical JSON text of a value: `JSON.stringify` with every object's keys sorted, the form both
 * device ports write into a `json` TEXT column (Android `canonicalJson(...).toString()`, Apple
 * `encodeCanonicalJSON` with `.sortedKeys`). ADR-0037 rule 2 compares an ordering clause on a `json`
 * field over that text, so `10` sorts before `6`.
 */
function canonicalJsonText(value: unknown): string {
  if (Array.isArray(value)) return `[${value.map((item) => canonicalJsonText(item)).join(",")}]`;
  if (value !== null && typeof value === "object") {
    const parts: string[] = [];
    const record = value as Record<string, unknown>;
    for (const key of Object.keys(record).sort()) {
      parts.push(`${JSON.stringify(key)}:${canonicalJsonText(record[key])}`);
    }
    return `{${parts.join(",")}}`;
  }
  return JSON.stringify(value === undefined ? null : value) ?? "null";
}

/**
 * Ordering form of one operand: a `json` column holds canonical TEXT on both SQLite ports, where an
 * ordering compare - a `<`/`>` clause or an `ORDER BY` key - is a text compare (ADR-0037 rule 2,
 * rereview-39 RR39-003). Absent values stay absent, because SQL NULL still sorts before any text.
 */
function orderingValue(value: unknown, fieldType: FieldDecl["type"] | undefined): unknown {
  if (fieldType !== "json" || value === undefined || value === null) return value;
  return canonicalJsonText(value);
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
    // ADR-0037 rules 1-2 on the read path: a value that contradicts the declaration, or a `datetime`
    // outside the grammar, is not an error - it just cannot match anything, for any operator.
    if (neverMatches(clause)) {
      return false;
    }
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
        if (typeof clause.value !== "string") return false;
        // ADR-0037 rule 2: on a `json` field the compare runs over the canonical JSON text, so the
        // needle carries the value's opening quote exactly as Android's `"text%` LIKE pattern does;
        // a `json` number, boolean or container therefore never matches a prefix.
        if ((clause.fieldType ?? "string") === "json") {
          return canonicalJsonText(actual).startsWith(`"${clause.value}`);
        }
        if (typeof actual !== "string") return false;
        if (!actual.startsWith(clause.value)) return false;
        break;
      }
      default: {
        // SQL-like three-valued logic: NULL never satisfies a comparison.
        if (actual === undefined || actual === null || clause.value === undefined || clause.value === null) return false;
        // ADR-0037 rule 2: a `json` column stores canonical TEXT and both SQLite ports bind the clause
        // value as text, so an ordering clause over a `json` field compares that text: `orderingValue`
        // stringifies both sides, which makes `payload > 6` refuse the row holding `10`.
        const order = compareValues(
          orderingValue(actual, clause.fieldType),
          orderingValue(clause.value, clause.fieldType),
        );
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

/**
 * Rule 2 verdict for a non-null `where` value on a field of declared type `fieldType`: the same
 * `valueMatchesDecl` the write path uses, exactly as Android's `DbValues.matchesFieldType` and
 * Apple's `matchesFieldType` reuse one function for both paths. Rule 2 says a `json` field takes any
 * `jsonValue`, so it does here and on writes alike.
 */
function compatibleValue(fieldType: FieldDecl["type"], value: unknown): boolean {
  if (value === null || value === undefined) return false;
  return valueMatchesDecl(value, { name: "", type: fieldType });
}

/** A JSON scalar: an array or an object is incomparable in an ordering clause on a `json` field. */
function isJsonPrimitive(value: unknown): boolean {
  return typeof value === "string" || typeof value === "number" || typeof value === "boolean";
}

/**
 * ADR-0037 rules 1-2 on the read path: the verdict table of the Android port
 * (`AppCollectionsSqlite.kt` `neverMatches`), transcribed exactly. A violation is never an error and
 * never matches; the page simply has no rows.
 *
 * - `null` compares as SQL NULL, so `=` and `!=` still work; `<`, `<=`, `>`, `>=`, `in` and `prefix`
 *   match nothing with a null operand;
 * - `in` matches only when the list holds at least one item that is null or compatible with the
 *   declared type, so a list of nothing but wrong-typed items matches no row;
 * - `prefix` needs a string value and a `string`, `datetime` or `json` field, and on a `datetime`
 *   field the prefix must itself satisfy the rule 1 grammar;
 * - every other operator - `!=` included - never matches when the value contradicts the declaration;
 * - an array or an object in an ordering comparison on a `json` field is incomparable.
 */
function neverMatches(clause: WhereClause): boolean {
  const fieldType = clause.fieldType ?? "string";
  const { op, value } = clause;
  if (value === null || value === undefined) {
    return op === "<" || op === "<=" || op === ">" || op === ">=" || op === "in" || op === "prefix";
  }
  if (op === "in") {
    const items = Array.isArray(value) ? (value as unknown[]) : [];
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

function compareRecords(
  a: Record<string, unknown>,
  b: Record<string, unknown>,
  orderBy: readonly OrderClause[],
  primaryKey: string,
): number {
  for (const clause of orderBy) {
    const order = compareValues(
      orderingValue(a[clause.field], clause.fieldType),
      orderingValue(b[clause.field], clause.fieldType),
    );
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
/** Registry `db.query` input `where.maxItems` (32): the clause-list bound every host applies.
 *  Read from the registry like the other budgets, with the shipped constant as the fallback. The
 *  *value* bounds ADR-0037 rule 3 enforces on every clause come from `boundProblem` above, which
 *  reads them out of the registry `$defs/jsonValue` shape the same file is generated from. */
function maxWhereClauses(): number {
  const input = capabilityRow("db.query")?.input as { properties?: { where?: { maxItems?: number } } } | undefined;
  return input?.properties?.where?.maxItems ?? 32;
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
 *  - every clause value inside the registry `jsonValue` bounds plus the ADR-0037 rule 3 depth cap,
 *    on every declared type and for `in` items and `prefix` values alike (`boundProblem`): a string
 *    over 262144 UTF-16 code units, an array over 1024 items, an object over 1024 properties, a key
 *    over 256 characters or a value nested past 32 levels answers `INVALID_ARGUMENT`. Before
 *    ADR-0037 this fake refused only the subset both devices happened to refuse; the registry now
 *    states the bounds once (`db.query.description`, `$defs/jsonValue.description`) and the shared
 *    `protocol/fixtures/db-value-vectors.json` pins them for every host.
 *
 * Two things are deliberately *not* refusals, because ADR-0037 rules 1-2 say so: a value whose type
 * contradicts the declaration, and a `datetime` value outside the rule 1 grammar. Both devices answer
 * those with a page that matches nothing, for every operator - `!=` included, which is why a
 * wrong-typed `!=` no longer keeps its old "every row differs from it" reading - and `neverMatches`
 * reproduces that verdict table.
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
    // ADR-0037 rule 3: every where value carries the same registry bounds as a write, whatever the
    // declared column type - string length, array items, object properties, object key length and
    // the depth cap. Before the ADR the preview refused only what both devices happened to refuse
    // (Android bounded every clause value, Apple only the ones it bound as text), which is exactly
    // the divergence the shared vector file now closes.
    const problem = boundProblem(value);
    if (problem !== null) {
      const inList = op === "in" && problem.startsWith("array exceeds");
      fail(
        "INVALID_ARGUMENT",
        inList
          ? `where op 'in' on '${field}' ${problem}`
          : op === "prefix"
            ? `where op 'prefix' on '${field}' ${problem}`
            : `where value for '${field}' ${problem}`,
      );
    }
    clauses.push({
      field,
      op: op as WhereClause["op"],
      value,
      fieldType: collection.fields.find((decl) => decl.name === field)?.type ?? "string",
    });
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
    clauses.push({
      field,
      ...(dir === "asc" || dir === "desc" ? { dir } : {}),
      fieldType: collection.fields.find((decl) => decl.name === field)?.type ?? "string",
    });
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

/**
 * Rule 2: whether a non-null value may be written to a field of declared type `decl`. The `json`
 * case takes any `jsonValue` (ADR-0037 rule 2, registry `$defs/jsonValue`) rather than only
 * `null`/object/array — the four host write checks, which one vector file pins:
 *
 *   host            | write check                                                | `json` field
 *   --------------- | ---------------------------------------------------------- | ------------
 *   @smush/testing  | this function                                              | any `jsonValue`
 *   preview         | packages/preview/src/providers/db.ts `VALUE_CHECKS.json`   | any `jsonValue`
 *   Android         | `clients/android/core/.../AppCollections.kt` `DbValues.matchesFieldType` (`"json" -> true`) | any `jsonValue`
 *   Apple           | `clients/apple/.../AppCollections.swift` `matchesFieldType` (`.json: return true`)          | any `jsonValue`
 *
 * Rule 4 keeps `null` out of here and rule 3 measures what is left against the registry bounds on
 * the same pass (`boundProblem`), so refusing a `json` string, number or boolean here was a divergence, not a bound.
 */
function valueMatchesDecl(value: unknown, decl: FieldDecl): boolean {
  switch (decl.type) {
    case "string":
      return typeof value === "string";
    case "datetime":
      return isDatetime(value);
    case "number":
      return typeof value === "number" && Number.isFinite(value);
    case "integer":
      // Rule 2: no fractional part *and* inside the IEEE-754 safe-integer range, so `3.0` is one
      // and `2^53` is not.
      return typeof value === "number" && Number.isSafeInteger(value);
    case "boolean":
      return typeof value === "boolean";
    case "json":
      // Rule 2: any `jsonValue` — string, number, boolean, array or object. `null` never reaches
      // this function (rule 4 drops it first) and rule 3 bounds the value right after it.
      return true;
  }
}

/**
 * Validate a record (or patch) against the declaration; throws INVALID_ARGUMENT. ADR-0037 rule 4
 * first: `null` on an optional field is the same patch as omitting it, so the property is dropped
 * before anything looks at the stored shape and no result can echo an explicit `null`; `null` on a
 * required field is an error. Rule 2 then matches the value against the declared type and rule 3
 * measures it against the registry bounds.
 */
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
      if (decl.required === true) fail("INVALID_ARGUMENT", `${collection.name}: required field "${key}" is missing`);
      if (value === null) delete record[key]; // rule 4: null on an optional field is an absent field
      continue;
    }
    if (!valueMatchesDecl(value, decl)) {
      fail("INVALID_ARGUMENT", `${collection.name}: field "${key}" is not of declared type ${decl.type}`);
    }
    const problem = boundProblem(value);
    if (problem !== null) fail("INVALID_ARGUMENT", `${collection.name}: field "${key}" ${problem}`);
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

  /**
   * ADR-0037 rules 4-5 for one patch. Rule 5 first, before anything looks at the row: naming the
   * primary key with a non-string is `INVALID_ARGUMENT`, with a different string the `CONFLICT` the
   * registry declares for `db.update`, and with its own value a no-op (the key is dropped from the
   * patch). Then rule 4: `null` on an optional field is the same patch as omitting it, so the
   * property disappears from the row, while `null` on a required field is refused.
   */
  function preparePatch(collection: MockCollection, id: string, patch: Record<string, unknown>): {
    values: Record<string, unknown>;
    removed: string[];
  } {
    const copy = { ...patch };
    if (Object.prototype.hasOwnProperty.call(copy, collection.primaryKey)) {
      const key = copy[collection.primaryKey];
      if (typeof key !== "string") {
        fail("INVALID_ARGUMENT", `${collection.name}: primary key "${collection.primaryKey}" must be a string`);
      }
      if (key !== id) fail("CONFLICT", `${collection.name}: the primary key "${collection.primaryKey}" is immutable`);
      delete copy[collection.primaryKey];
    }
    const removed = Object.keys(copy).filter((field) => copy[field] === null);
    validateRecord(collection, copy, true);
    return { values: copy, removed };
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
      const prepared = preparePatch(collection, id, patch as Record<string, unknown>);
      const row = collection.rows.get(id);
      if (row === undefined) fail("NOT_FOUND", `${collection.name}: record ${id} does not exist`);
      Object.assign(row, prepared.values);
      for (const key of prepared.removed) delete row[key];
      return;
    }
    if (kind === "delete") {
      const id = asString(op["id"]);
      // ADR-0037 / registry `db.delete`: deleting an absent record succeeds and changes nothing, and a
      // batch `delete` is the same call one level down. Preview (`deleteFrom` is shared by the single and
      // the batch path), Android (`AppCollectionsSqlite.deleteIn` returns 0 for an absent row) and Apple
      // (`AppCollections.deleteInTransaction` reports `deleted: false`) all answer success inside
      // `db.transaction` too; this fake was the only host that turned the no-op into `NOT_FOUND`, which
      // rolled the whole batch back (rereview-39 follow-up on `a68346d`).
      collection.rows.delete(id);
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
      const prepared = preparePatch(collection, id, patch as Record<string, unknown>);
      const row = collection.rows.get(id);
      // Matches Apple, Android and preview: updating an absent record is NOT_FOUND.
      if (row === undefined) fail("NOT_FOUND", `${collection.name}: record ${id} does not exist`);
      Object.assign(row, prepared.values);
      for (const key of prepared.removed) delete row[key];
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
