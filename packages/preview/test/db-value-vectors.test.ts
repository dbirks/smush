/**
 * ADR-0037 in the preview fake: every vector of the shared db value contract file, run as a live
 * `db.*` call against a fresh preview host. The same byte-identical file is read by the
 * `@smush/testing` fakes (`packages/testing/test/db-value-vectors.test.ts`), by the Android core
 * suite (`clients/android/core/src/test/resources/db-value-vectors.json`) and by the Apple suite
 * (`clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/db-value-vectors.json`);
 * `TestSharedDbValueVectorsCopiesAreIdentical` in `internal/appconfig/db_value_vectors_test.go`
 * fails the build when the copies drift, and the `note` in the file documents the expansion
 * markers (`$repeat`, `$props`, `$depth`), the `{"$match": pattern}` result matcher and the optional
 * `after` follow-up calls. `op` names the db method under test, `transaction` included since
 * rereview-39 `RR39-006`: ADR-0037 rules 1 and 5 cover batch writes, so a host that starts trusting
 * `db.transaction` records now fails here.
 */

import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";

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

const T0 = 1_700_000_000_000;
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
      const out: Record<string, unknown> = {};
      for (let i = 0; i < (record["$props"] as number); i += 1) out[`k${String(i)}`] = 1;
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

/** The pinned subset of a result, with `{"$match": pattern}` read as "any string matching". */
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

function makeHost(): PreviewHost {
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
    now: () => T0,
  });
  host.configure({ profile: "watch", manifest: { grants: ["storage.db"] } });
  return host;
}

function runVector(vector: Vector): { result?: Record<string, unknown>; code?: string } {
  const host = makeHost();
  const attempt = (method: string, args: unknown): { result?: Record<string, unknown>; code?: string } => {
    const res = host.invokeProvider(method, args as Record<string, unknown>);
    return res.ok ? { result: res.result as Record<string, unknown> } : { code: res.error.code };
  };
  if (vector.op !== "createCollection") {
    const created = attempt("db.createCollection", expand(vector.collection));
    if (created.code !== undefined) throw new Error(`setup createCollection failed: ${created.code}`);
  }
  for (const step of vector.setup ?? []) {
    const applied = attempt(`db.${step.op}`, expand(step.args));
    if (applied.code !== undefined) throw new Error(`setup ${step.op} failed: ${applied.code}`);
  }
  const outcome = attempt(`db.${vector.op}`, expand(vector.args));
  // An `after` step is an ordinary follow-up call judged by its own `expect`; it is how the file pins
  // state a call left behind, e.g. that a refused db.transaction applied none of its ops.
  for (const step of vector.after ?? []) {
    const follow = attempt(`db.${step.op}`, expand(step.args));
    const label = `${vector.id}: after db.${step.op}`;
    if (step.expect.code !== undefined) {
      expect(follow.code, label).toBe(step.expect.code);
      continue;
    }
    expect(follow.code, `${label}: ${follow.code ?? "no error"}`).toBeUndefined();
    if (step.expect.result !== undefined) expectSubset(follow.result, expand(step.expect.result), label);
  }
  return outcome;
}

describe("db value vectors (protocol/fixtures/db-value-vectors.json, ADR-0037)", () => {
  it("pins every ADR-0037 rule on both sides of its boundary", () => {
    const rules = new Set(VECTORS.map((vector) => vector.rule));
    for (const rule of [1, 2, 3, 4, 5, 6]) expect(rules.has(rule), `rule ${String(rule)}`).toBe(true);
    expect(VECTORS.length).toBeGreaterThan(40);
    expect(DOCUMENT.note).toContain("$repeat");
  });

  for (const vector of VECTORS) {
    it(`${vector.id} (rule ${String(vector.rule)}, ${vector.op})`, () => {
      const outcome = runVector(vector);
      if (vector.expect.code !== undefined) {
        expect(outcome.code, `${vector.id} ${JSON.stringify(vector.args).slice(0, 120)}`).toBe(vector.expect.code);
        return;
      }
      expect(outcome.code, `${vector.id}: ${outcome.code ?? "no error"}`).toBeUndefined();
      if (vector.expect.result !== undefined) {
        expectSubset(outcome.result, expand(vector.expect.result), vector.id);
      }
    });
  }
});
