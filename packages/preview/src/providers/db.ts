import { fail, ok, type MethodMetadata } from "./types.js";

const IDENT_RE = /^[a-z][a-z0-9_]{0,63}$/;
const FIELD_TYPES = new Set(["string", "number", "integer", "boolean", "json", "datetime"]);
const MAX_COLLECTIONS = 64;
const MAX_FIELDS = 64;

export interface FieldSchema {
  name: string;
  type: "string" | "number" | "integer" | "boolean" | "json" | "datetime";
  indexed?: boolean;
  required?: boolean;
}

interface CollectionData {
  name: string;
  primaryKey: string;
  fields: FieldSchema[];
  records: Map<string, Record<string, unknown>>;
}

function makeUuidLike(counter: number): string {
  const hex = counter.toString(16).padStart(12, "0");
  return `00000000-0000-4000-8000-${hex}`;
}

function validateFieldValue(field: FieldSchema, val: unknown): boolean {
  if (val === undefined || val === null) {
    return !field.required;
  }
  switch (field.type) {
    case "string":
    case "datetime":
      return typeof val === "string";
    case "number":
      return typeof val === "number" && Number.isFinite(val);
    case "integer":
      return typeof val === "number" && Number.isInteger(val);
    case "boolean":
      return typeof val === "boolean";
    case "json":
      return true;
  }
}

function compareValues(a: unknown, b: unknown): number {
  if (a === b) return 0;
  if (a === undefined || a === null) return -1;
  if (b === undefined || b === null) return 1;
  if (typeof a === "number" && typeof b === "number") return a - b;
  if (typeof a === "boolean" && typeof b === "boolean") return a === b ? 0 : a ? 1 : -1;
  return String(a).localeCompare(String(b));
}

function matchesFilter(record: Record<string, unknown>, field: string, op: string, target: unknown): boolean {
  const val = record[field];
  switch (op) {
    case "=":
      return val === target;
    case "!=":
      return val !== target;
    case "<":
      return val !== undefined && val !== null && compareValues(val, target) < 0;
    case "<=":
      return val !== undefined && val !== null && compareValues(val, target) <= 0;
    case ">":
      return val !== undefined && val !== null && compareValues(val, target) > 0;
    case ">=":
      return val !== undefined && val !== null && compareValues(val, target) >= 0;
    case "in":
      return Array.isArray(target) && target.includes(val);
    case "prefix":
      return typeof val === "string" && typeof target === "string" && val.startsWith(target);
    default:
      return false;
  }
}

export interface DbStore {
  collections(): Array<{ name: string; primaryKey: string; fields: FieldSchema[]; recordCount: number }>;
  createCollection(name: string, fieldsObj: Record<string, unknown>, primaryKey?: string): { ok: true; created: boolean; version: number } | { ok: false; code: "INVALID_ARGUMENT" | "CONFLICT" | "QUOTA"; message: string };
  query(args: Record<string, unknown>): { ok: true; records: Record<string, unknown>[]; truncated: boolean; nextCursor?: string } | { ok: false; code: "INVALID_ARGUMENT" | "NOT_FOUND"; message: string };
  insert(collection: string, record: Record<string, unknown>): { ok: true; id: string } | { ok: false; code: "INVALID_ARGUMENT" | "NOT_FOUND" | "CONFLICT"; message: string };
  update(collection: string, id: string, patch: Record<string, unknown>): { ok: true; id: string; updated: boolean } | { ok: false; code: "INVALID_ARGUMENT" | "NOT_FOUND"; message: string };
  delete(collection: string, id: string): { ok: true; id: string; deleted: boolean } | { ok: false; code: "INVALID_ARGUMENT" | "NOT_FOUND"; message: string };
  transaction(ops: unknown[]): { ok: true; count: number } | { ok: false; code: "INVALID_ARGUMENT" | "NOT_FOUND" | "CONFLICT"; message: string };
  reset(): void;
}

export function createDbStore(): DbStore {
  const collections = new Map<string, CollectionData>();
  let idCounter = 1;

  function cloneRecord(rec: Record<string, unknown>): Record<string, unknown> {
    return JSON.parse(JSON.stringify(rec)) as Record<string, unknown>;
  }

  return {
    collections() {
      return Array.from(collections.values()).map((c) => ({
        name: c.name,
        primaryKey: c.primaryKey,
        fields: c.fields.map((f) => ({ ...f })),
        recordCount: c.records.size,
      }));
    },

    createCollection(name, fieldsObj, primaryKey = "id") {
      if (!IDENT_RE.test(name)) return { ok: false, code: "INVALID_ARGUMENT", message: "invalid collection name" };
      if (!IDENT_RE.test(primaryKey)) return { ok: false, code: "INVALID_ARGUMENT", message: "invalid primaryKey" };
      if (collections.has(name)) return { ok: false, code: "CONFLICT", message: `collection '${name}' already exists` };
      if (collections.size >= MAX_COLLECTIONS) return { ok: false, code: "QUOTA", message: "max collections reached" };

      const entries = Object.entries(fieldsObj);
      if (entries.length < 1 || entries.length > MAX_FIELDS) {
        return { ok: false, code: "INVALID_ARGUMENT", message: "fields must have 1..64 properties" };
      }

      const fields: FieldSchema[] = [];
      for (const [fname, rawDef] of entries) {
        if (!IDENT_RE.test(fname) || typeof rawDef !== "object" || rawDef === null || Array.isArray(rawDef)) {
          return { ok: false, code: "INVALID_ARGUMENT", message: `invalid field '${fname}'` };
        }
        const def = rawDef as Record<string, unknown>;
        const ftype = def["type"];
        if (typeof ftype !== "string" || !FIELD_TYPES.has(ftype)) {
          return { ok: false, code: "INVALID_ARGUMENT", message: `invalid type for field '${fname}'` };
        }
        fields.push({
          name: fname,
          type: ftype as FieldSchema["type"],
          indexed: Boolean(def["indexed"]),
          required: Boolean(def["required"]),
        });
      }

      collections.set(name, {
        name,
        primaryKey,
        fields,
        records: new Map(),
      });
      return { ok: true, created: true, version: 1 };
    },

    query(args) {
      const colName = args["collection"];
      if (typeof colName !== "string" || !IDENT_RE.test(colName)) {
        return { ok: false, code: "INVALID_ARGUMENT", message: "invalid collection name" };
      }
      const col = collections.get(colName);
      if (!col) return { ok: false, code: "NOT_FOUND", message: `collection '${colName}' not found` };

      let rows = Array.from(col.records.values());

      const where = args["where"];
      if (where !== undefined) {
        if (!Array.isArray(where)) return { ok: false, code: "INVALID_ARGUMENT", message: "where must be array" };
        for (const clause of where) {
          if (typeof clause !== "object" || clause === null || Array.isArray(clause)) {
            return { ok: false, code: "INVALID_ARGUMENT", message: "invalid where clause" };
          }
          const c = clause as Record<string, unknown>;
          if (typeof c["field"] !== "string" || typeof c["op"] !== "string") {
            return { ok: false, code: "INVALID_ARGUMENT", message: "where clause missing field or op" };
          }
          rows = rows.filter((r) => matchesFilter(r, c["field"] as string, c["op"] as string, c["value"]));
        }
      }

      const orderBy = args["orderBy"];
      if (orderBy !== undefined) {
        if (!Array.isArray(orderBy)) return { ok: false, code: "INVALID_ARGUMENT", message: "orderBy must be array" };
        rows = [...rows].sort((a, b) => {
          for (const item of orderBy) {
            if (typeof item !== "object" || item === null) continue;
            const o = item as Record<string, unknown>;
            const field = String(o["field"]);
            const dir = o["dir"] === "desc" ? -1 : 1;
            const cmp = compareValues(a[field], b[field]);
            if (cmp !== 0) return cmp * dir;
          }
          return 0;
        });
      }

      const cursor = typeof args["cursor"] === "string" ? Number.parseInt(args["cursor"], 10) : 0;
      const offset = Number.isFinite(cursor) && cursor >= 0 ? cursor : 0;
      const rawLimit = args["limit"];
      const limit =
        typeof rawLimit === "number" && Number.isInteger(rawLimit) && rawLimit >= 1 && rawLimit <= 500
          ? rawLimit
          : 500;

      const sliced = rows.slice(offset, offset + limit).map(cloneRecord);
      const truncated = offset + limit < rows.length;
      return truncated
        ? { ok: true, records: sliced, truncated: true, nextCursor: String(offset + limit) }
        : { ok: true, records: sliced, truncated: false };
    },

    insert(collectionName, record) {
      const col = collections.get(collectionName);
      if (!col) return { ok: false, code: "NOT_FOUND", message: `collection '${collectionName}' not found` };

      const copy = cloneRecord(record);
      let pkVal = copy[col.primaryKey];
      if (pkVal === undefined) {
        pkVal = makeUuidLike(idCounter++);
        copy[col.primaryKey] = pkVal;
      }
      if (typeof pkVal !== "string" || pkVal.length === 0) {
        return { ok: false, code: "INVALID_ARGUMENT", message: `primary key '${col.primaryKey}' must be non-empty string` };
      }
      if (col.records.has(pkVal)) {
        return { ok: false, code: "CONFLICT", message: `record '${pkVal}' already exists` };
      }
      for (const f of col.fields) {
        if (!validateFieldValue(f, copy[f.name])) {
          return { ok: false, code: "INVALID_ARGUMENT", message: `invalid or missing field '${f.name}'` };
        }
      }
      col.records.set(pkVal, copy);
      return { ok: true, id: pkVal };
    },

    update(collectionName, id, patch) {
      const col = collections.get(collectionName);
      if (!col) return { ok: false, code: "NOT_FOUND", message: `collection '${collectionName}' not found` };
      const existing = col.records.get(id);
      if (!existing) return { ok: false, code: "NOT_FOUND", message: `record '${id}' not found` };
      const merged = { ...existing, ...cloneRecord(patch), [col.primaryKey]: id };
      for (const f of col.fields) {
        if (!validateFieldValue(f, merged[f.name])) {
          return { ok: false, code: "INVALID_ARGUMENT", message: `invalid field '${f.name}'` };
        }
      }
      col.records.set(id, merged);
      return { ok: true, id, updated: true };
    },

    delete(collectionName, id) {
      const col = collections.get(collectionName);
      if (!col) return { ok: false, code: "NOT_FOUND", message: `collection '${collectionName}' not found` };
      const existed = col.records.delete(id);
      return { ok: true, id, deleted: existed };
    },

    transaction(ops) {
      // Snapshot all collections before applying ops atomically
      const snapshot = new Map<string, Map<string, Record<string, unknown>>>();
      for (const [k, v] of collections.entries()) {
        const recs = new Map<string, Record<string, unknown>>();
        for (const [rk, rv] of v.records.entries()) recs.set(rk, cloneRecord(rv));
        snapshot.set(k, recs);
      }
      const savedCounter = idCounter;

      const restore = () => {
        idCounter = savedCounter;
        for (const [k, recs] of snapshot.entries()) {
          const col = collections.get(k);
          if (col) col.records = recs;
        }
      };

      for (const rawOp of ops) {
        if (typeof rawOp !== "object" || rawOp === null || Array.isArray(rawOp)) {
          restore();
          return { ok: false, code: "INVALID_ARGUMENT", message: "invalid transaction op" };
        }
        const op = rawOp as Record<string, unknown>;
        const kind = op["op"];
        const colName = op["collection"];
        if (typeof colName !== "string") {
          restore();
          return { ok: false, code: "INVALID_ARGUMENT", message: "missing collection" };
        }
        if (kind === "insert") {
          if (typeof op["record"] !== "object" || op["record"] === null || Array.isArray(op["record"])) {
            restore();
            return { ok: false, code: "INVALID_ARGUMENT", message: "missing record" };
          }
          const r = this.insert(colName, op["record"] as Record<string, unknown>);
          if (!r.ok) { restore(); return r; }
        } else if (kind === "update") {
          if (typeof op["id"] !== "string" || typeof op["patch"] !== "object" || op["patch"] === null) {
            restore();
            return { ok: false, code: "INVALID_ARGUMENT", message: "missing id or patch" };
          }
          const r = this.update(colName, op["id"], op["patch"] as Record<string, unknown>);
          if (!r.ok) { restore(); return r; }
        } else if (kind === "delete") {
          if (typeof op["id"] !== "string") {
            restore();
            return { ok: false, code: "INVALID_ARGUMENT", message: "missing id" };
          }
          const r = this.delete(colName, op["id"]);
          if (!r.ok) { restore(); return r; }
        } else {
          restore();
          return { ok: false, code: "INVALID_ARGUMENT", message: `unsupported db transaction op '${String(kind)}'` };
        }
      }
      return { ok: true, count: ops.length };
    },

    reset() {
      collections.clear();
      idCounter = 1;
    },
  };
}

export function createDbMethods(store: DbStore): MethodMetadata[] {
  return [
    {
      id: "db.collections",
      version: 1,
      grant: "storage.db",
      location: "device",
      offline: "works",
      handler() {
        return ok(store.collections());
      },
    },
    {
      id: "db.createCollection",
      version: 1,
      grant: "storage.db",
      location: "device",
      offline: "works",
      handler(args) {
        const name = args["name"];
        const fields = args["fields"];
        const pk = args["primaryKey"];
        if (typeof name !== "string" || typeof fields !== "object" || fields === null || Array.isArray(fields)) {
          return fail("INVALID_ARGUMENT", "name and fields object are required");
        }
        if (pk !== undefined && typeof pk !== "string") {
          return fail("INVALID_ARGUMENT", "primaryKey must be a string");
        }
        const res = store.createCollection(name, fields as Record<string, unknown>, pk);
        if (!res.ok) return fail(res.code, res.message);
        return ok({ name, created: res.created, version: res.version });
      },
    },
    {
      id: "db.query",
      version: 1,
      grant: "storage.db",
      location: "device",
      offline: "works",
      handler(args) {
        const res = store.query(args);
        if (!res.ok) return fail(res.code, res.message);
        return ok({
          records: res.records,
          truncated: res.truncated,
          ...(res.nextCursor !== undefined ? { nextCursor: res.nextCursor } : {}),
        });
      },
    },
    {
      id: "db.insert",
      version: 1,
      grant: "storage.db",
      location: "device",
      offline: "works",
      handler(args) {
        const col = args["collection"];
        const rec = args["record"];
        if (typeof col !== "string" || typeof rec !== "object" || rec === null || Array.isArray(rec)) {
          return fail("INVALID_ARGUMENT", "collection and record object are required");
        }
        const res = store.insert(col, rec as Record<string, unknown>);
        if (!res.ok) return fail(res.code, res.message);
        return ok({ id: res.id, created: true });
      },
    },
    {
      id: "db.update",
      version: 1,
      grant: "storage.db",
      location: "device",
      offline: "works",
      handler(args) {
        const col = args["collection"];
        const id = args["id"];
        const patch = args["patch"];
        if (typeof col !== "string" || typeof id !== "string" || typeof patch !== "object" || patch === null || Array.isArray(patch)) {
          return fail("INVALID_ARGUMENT", "collection, id, and patch object are required");
        }
        const res = store.update(col, id, patch as Record<string, unknown>);
        if (!res.ok) return fail(res.code, res.message);
        return ok({ id: res.id, updated: res.updated });
      },
    },
    {
      id: "db.delete",
      version: 1,
      grant: "storage.db",
      location: "device",
      offline: "works",
      handler(args) {
        const col = args["collection"];
        const id = args["id"];
        if (typeof col !== "string" || typeof id !== "string") {
          return fail("INVALID_ARGUMENT", "collection and id are required");
        }
        const res = store.delete(col, id);
        if (!res.ok) return fail(res.code, res.message);
        return ok({ id: res.id, deleted: res.deleted });
      },
    },
    {
      id: "db.transaction",
      version: 1,
      grant: "storage.db",
      location: "device",
      offline: "works",
      handler(args) {
        const ops = args["ops"];
        if (!Array.isArray(ops) || ops.length < 1 || ops.length > 100) {
          return fail("INVALID_ARGUMENT", "ops must be array of 1..100 operations");
        }
        const res = store.transaction(ops);
        if (!res.ok) return fail(res.code, res.message);
        return ok({ applied: true, count: res.count });
      },
    },
  ];
}
