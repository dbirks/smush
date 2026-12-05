/**
 * ADR-0037 in the `@smush/testing` fakes: every vector of the shared db value contract file, run as
 * a live call against a fresh fake host. `protocol/fixtures/db-value-vectors.json` is the same
 * byte-identical file the Android core suite and the Apple suite read (and the preview suite reads
 * here), so a fake that drifts from the registry verdict fails like a device would; see the `note`
 * in the file for the conventions (the expansion markers, the `{"$match": …}` matcher and the optional
 * `after` follow-up calls), and `TestSharedDbValueVectorsCopiesAreIdentical` in
 * `internal/appconfig/db_value_vectors_test.go` for the copy assertion. `op` names the db method under
 * test and includes `transaction` since rereview-39 `RR39-006`: rules 1 and 5 cover batch writes, so
 * this fake is pinned on `db.transaction` exactly as it is on a single `db.insert`.
 */

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { dbFakes } from "../src/index.js";
import type { Fake } from "../src/index.js";

interface Vector {
  id: string;
  rule: number;
  op: "insert" | "update" | "query" | "createCollection" | "transaction";
  setup?: { op: string; args: Record<string, unknown> }[];
  collection: { name: string; primaryKey: string; fields: Record<string, unknown> };
  args: Record<string, unknown>;
  expect: { ok?: true; result?: Record<string, unknown>; code?: string };
  /** Follow-up calls that pin the state the call under test left behind (see the file's `note`). */
  after?: { op: string; args: Record<string, unknown>; expect: { ok?: true; result?: Record<string, unknown>; code?: string } }[];
  note?: string;
}

const DOCUMENT = JSON.parse(
  readFileSync(new URL("../../../protocol/fixtures/db-value-vectors.json", import.meta.url), "utf8"),
) as { note: string; vectors: Vector[] };
const VECTORS = DOCUMENT.vectors;

/** Expands the `$repeat` / `$props` / `$depth` markers the vector file documents. */
function expand(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(expand);
  if (value === null || typeof value !== "object") return value;
  const record = value as Record<string, unknown>;
  if (Object.keys(record).length === 1) {
    if ("$repeat" in record) {
      const [item, count] = record["$repeat"] as [unknown, number];
      return typeof item === "string" ? item.repeat(count) : Array.from({ length: count }, () => expand(item));
    }
    if ("$props" in record) {
      const count = record["$props"] as number;
      const out: Record<string, unknown> = {};
      for (let i = 0; i < count; i += 1) out[`k${String(i)}`] = 1;
      return out;
    }
    if ("$depth" in record) {
      let node: unknown = 1;
      for (let level = 0; level < (record["$depth"] as number); level += 1) node = { k: node };
      return node;
    }
  }
  const out: Record<string, unknown> = {};
  for (const [key, child] of Object.entries(record)) out[key] = expand(child);
  return out;
}

/** Compares the pinned subset of a result, treating `{"$match": pattern}` as "any matching string". */
function expectSubset(actual: unknown, expected: unknown, path: string): void {
  if (expected !== null && typeof expected === "object" && !Array.isArray(expected) && "$match" in expected) {
    expect(typeof actual, path).toBe("string");
    expect(new RegExp((expected as { $match: string }).$match).test(actual as string), path).toBe(true);
    return;
  }
  if (Array.isArray(expected)) {
    expect(Array.isArray(actual), path).toBe(true);
    const list = actual as unknown[];
    expect(list.length, path).toBe(expected.length);
    expected.forEach((item, index) => expectSubset(list[index], item, `${path}[${String(index)}]`));
    return;
  }
  if (expected !== null && typeof expected === "object") {
    expect(actual === null || typeof actual, path).toBe("object");
    const target = actual as Record<string, unknown>;
    for (const [key, child] of Object.entries(expected as Record<string, unknown>)) {
      expect(Object.prototype.hasOwnProperty.call(target, key), `${path}.${key}`).toBe(true);
      expectSubset(target[key], child, `${path}.${key}`);
    }
    return;
  }
  expect(actual, path).toEqual(expected);
}

function runVector(vector: Vector): { result?: Record<string, unknown>; code?: string } {
  const { fakes } = dbFakes();
  const call = (method: string, args: Record<string, unknown>): Record<string, unknown> => {
    const fn = fakes[method] as Fake | undefined;
    if (fn === undefined) throw new Error(`no fake for ${method}`);
    return fn(args, { v: 1, requestId: "v", method, methodVersion: 1, args }) as Record<string, unknown>;
  };
  const attempt = (method: string, args: Record<string, unknown>): { result?: Record<string, unknown>; code?: string } => {
    try {
      return { result: call(method, args) };
    } catch (err) {
      const code = (err as { code?: unknown }).code;
      if (typeof code === "string") return { code };
      throw err;
    }
  };
  if (vector.op !== "createCollection") {
    const created = attempt("db.createCollection", expand(vector.collection) as Record<string, unknown>);
    if (created.code !== undefined) throw new Error(`setup createCollection failed: ${created.code}`);
  }
  for (const step of vector.setup ?? []) {
    const applied = attempt(`db.${step.op}`, expand(step.args) as Record<string, unknown>);
    if (applied.code !== undefined) throw new Error(`setup ${step.op} failed: ${applied.code}`);
  }
  const outcome = attempt(`db.${vector.op}`, expand(vector.args) as Record<string, unknown>);
  // An `after` step is an ordinary follow-up call judged by its own `expect`; it is how the file pins
  // state a call left behind, e.g. that a refused db.transaction applied none of its ops.
  for (const step of vector.after ?? []) {
    const follow = attempt(`db.${step.op}`, expand(step.args) as Record<string, unknown>);
    const label = `${vector.id}: after db.${step.op}`;
    if (step.expect.code !== undefined) {
      expect(follow.code, label).toBe(step.expect.code);
      continue;
    }
    expect(follow.code, `${label}: ${follow.code ?? "no error"}`).toBeUndefined();
    if (step.expect.result !== undefined) {
      expectSubset(follow.result, expand(step.expect.result), label);
    }
  }
  return outcome;
}

describe("db value vectors (protocol/fixtures/db-value-vectors.json, ADR-0037)", () => {
  it("pins every ADR-0037 rule on both sides of its boundary", () => {
    const rules = new Set(VECTORS.map((vector) => vector.rule));
    for (const rule of [1, 2, 3, 4, 5, 6]) expect(rules.has(rule), `rule ${String(rule)}`).toBe(true);
    expect(VECTORS.length).toBeGreaterThan(40);
  });

  for (const vector of VECTORS) {
    it(`${vector.id} (rule ${String(vector.rule)}, ${vector.op})`, () => {
      const outcome = runVector(vector);
      if (vector.expect.code !== undefined) {
        expect(outcome.code, JSON.stringify(vector.args).slice(0, 120)).toBe(vector.expect.code);
        return;
      }
      expect(outcome.code, `${vector.id}: ${outcome.code ?? "no error"}`).toBeUndefined();
      if (vector.expect.result !== undefined) {
        expectSubset(outcome.result, expand(vector.expect.result), vector.id);
      }
    });
  }
});
