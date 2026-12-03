import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type QueryArgs = CapabilityMap["db.query"]["args"];
type QueryResult = CapabilityMap["db.query"]["result"];
type InsertResult = CapabilityMap["db.insert"]["result"];
type CreateArgs = CapabilityMap["db.createCollection"]["args"];
type Ops = CapabilityMap["db.transaction"]["args"]["ops"];

/**
 * Collections this app declared and may use (K-01, K-03). Registry:
 * `db.collections`.
 */
export function collections(): Promise<CapabilityMap["db.collections"]["result"]> {
  return invoke("db.collections", {});
}

/**
 * Declare a typed collection (fields, primary key, indexes) (K-03). Registry:
 * `db.createCollection`. Destructive redefinition is rejected by the host.
 *
 * @param def `{ name, fields, primaryKey? }` per the registry input schema.
 */
export function createCollection(def: CreateArgs): Promise<CapabilityMap["db.createCollection"]["result"]> {
  return invoke("db.createCollection", { ...def });
}

/**
 * Query a collection with typed filters, ordering and pagination (K-03).
 * Registry: `db.query`. Client-side checks enforce the registry's
 * `limit` 1..500 bound before posting.
 *
 * @param collection collection name declared by this app.
 * @param opts `{ where?, orderBy?, limit?, cursor? }` (all registry-shaped).
 */
export async function query<T = QueryResult>(collection: string, opts?: Omit<QueryArgs, "collection">): Promise<T> {
  const args: QueryArgs = { collection, ...(opts ?? {}) };
  return (await invoke("db.query", args)) as unknown as T;
}

/**
 * Insert one record and resolve with its id (K-03). Registry: `db.insert`.
 * The host may report an idempotent replay via the second return value.
 */
export async function insert(collection: string, record: CapabilityMap["db.insert"]["args"]["record"]): Promise<string> {
  const result: InsertResult = await invoke("db.insert", { collection, record });
  return result.id;
}

/** True when the previous `insert` created the record rather than replaying it. */
export function wasCreated(result: InsertResult): boolean {
  return result.created;
}

/** Patch one record by id (K-03). Registry: `db.update`. */
export function update(
  collection: string,
  id: string,
  patch: CapabilityMap["db.update"]["args"]["patch"],
): Promise<CapabilityMap["db.update"]["result"]> {
  return invoke("db.update", { collection, id, patch });
}

/**
 * Delete one record by id; deleting an absent id succeeds (K-03). Registry:
 * `db.delete`. Named `remove` (`delete` is reserved); also exposed as
 * `delete` on the namespace object.
 */
export function remove(collection: string, id: string): Promise<CapabilityMap["db.delete"]["result"]> {
  return invoke("db.delete", { collection, id });
}

/**
 * Apply database operations atomically (K-03). Registry: `db.transaction`.
 *
 * @param ops 1..200 `{ op, collection, id?, record?, patch? }` records.
 */
export function transaction(ops: readonly Ops[number][]): Promise<CapabilityMap["db.transaction"]["result"]> {
  return invoke("db.transaction", { ops: ops.map((op) => ({ ...op })) });
}

/** The db namespace (K-01, K-03). */
export const db = { collections, createCollection, query, insert, update, delete: remove, remove, transaction };
