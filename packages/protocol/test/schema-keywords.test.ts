import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { copyFileSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { validateWithSchema } from "../src/schema.js";
import { ERROR_CODES } from "../src/constants.js";

const check = (value: unknown, schema: Record<string, unknown>) => validateWithSchema(value, schema, schema, {}, "$");

/**
 * Run `protocol/capabilities/check.mjs` over a throwaway registry directory. The checker reads the
 * directory it lives in, so it is copied next to the probe files; returns its exit status and combined
 * output. Used to pin that the checker bounds recursion exactly like schema.ts does (RR34-008).
 */
function runChecker(files: Record<string, unknown>): { status: number; output: string } {
  const dir = mkdtempSync(join(tmpdir(), "smush-check-"));
  try {
    const script = join(dir, "check.mjs");
    copyFileSync(fileURLToPath(new URL("../../../protocol/capabilities/check.mjs", import.meta.url)), script);
    for (const [name, doc] of Object.entries(files)) writeFileSync(join(dir, name), `${JSON.stringify(doc)}\n`);
    try {
      return { status: 0, output: execFileSync(process.execPath, [script], { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] }) };
    } catch (err) {
      const failure = err as { status?: number; stdout?: string; stderr?: string };
      return { status: failure.status ?? -1, output: `${failure.stdout ?? ""}${failure.stderr ?? ""}` };
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

/** A registry file with one method whose input schema is `input`, validated against `exampleArgs`. */
function probeNamespace(ns: string, input: Record<string, unknown>, exampleArgs: Record<string, unknown>): Record<string, unknown> {
  return {
    namespace: ns,
    description: `${ns} probe namespace.`,
    methods: [
      {
        id: `${ns}.probe`,
        version: 1,
        grant: null,
        targets: ["watchos", "ios", "android", "preview"],
        location: "device",
        interaction: "query",
        offline: "works",
        timeoutMs: 5000,
        input,
        output: { type: "object", additionalProperties: false },
        errors: ["INVALID_ARGUMENT", "INTERNAL"],
        sensitive: false,
        idempotent: true,
        description: `${ns} probe method.`,
        examples: [{ args: exampleArgs }],
      },
    ],
  };
}

describe("registry checker mirrors the schema.ts recursion caps (RR34-008)", () => {
  it("reports a cyclic $defs schema as a problem line instead of dying with a RangeError", () => {
    // rereview-34 probe: `input.properties.v` → `#/$defs/A`, `$defs.A` = allOf back into itself.
    const cyclic: Record<string, unknown> = {
      type: "object",
      additionalProperties: false,
      required: ["v"],
      properties: { v: { $ref: "#/$defs/A" } },
      $defs: { A: { allOf: [{ $ref: "#/$defs/A" }] } },
    };
    const result = runChecker({
      "alpha.json": probeNamespace("alpha", cyclic, { v: {} }),
      "beta.json": { namespace: "beta" }, // a second file with its own findings: they must survive
    });
    expect(result.status).toBe(1);
    expect(result.output).toMatch(/alpha\.json alpha\.probe examples\[0\]: args\.v: schema nesting too deep/u);
    expect(result.output).not.toMatch(/RangeError|Maximum call stack/u);
    // The run did not abort, so the other file's findings are still reported one line at a time.
    expect(result.output).toMatch(/beta\.json: missing required field description/u);
    expect(result.output).toMatch(/FAIL: \d+ problem\(s\)/u);
  });

  it("still validates a legitimately recursive schema that consumes the value", () => {
    // The same shape as db.json's `jsonValue`: recursion through items/$ref driven by the value.
    // The same shape as db.json's `jsonValue`: recursion through a $ref driven by the value, which
    // the chain cap must not bite because each hop consumes one level of the example.
    const recursive: Record<string, unknown> = {
      type: "object",
      additionalProperties: false,
      required: ["v"],
      properties: { v: { $ref: "#/$defs/node" } },
      $defs: {
        node: {
          type: "object",
          additionalProperties: false,
          properties: { child: { $ref: "#/$defs/node" } },
        },
      },
    };
    const result = runChecker({ "gamma.json": probeNamespace("gamma", recursive, { v: { child: { child: {} } } }) });
    expect(result.output, result.output).toMatch(/^checked 1 capability file/u);
    expect(result.status, result.output).toBe(0);
  });
});

describe("validateWithSchema keywords used by the capability registry", () => {
  it("propertyNames constrains every key of an object", () => {
    const schema = { type: "object", propertyNames: { pattern: "^[a-z][a-z0-9_]*$" } };
    expect(check({ ok_name: 1 }, schema)).toEqual([]);
    const errors = check({ ok: 1, "BAD NAME": 2 }, schema);
    expect(errors).toHaveLength(1);
    expect(errors[0]?.path).toBe("$.BAD NAME");
    expect(errors[0]?.message).toMatch(/property name "BAD NAME"/);
  });

  it("propertyNames also constrains a key declared in properties (RR33-005/007)", () => {
    const schema = {
      type: "object",
      properties: { "BAD NAME": { type: "number" } },
      propertyNames: { pattern: "^[a-z][a-z0-9_]*$" },
    };
    const errors = check({ "BAD NAME": 2 }, schema);
    expect(errors).toHaveLength(1);
    expect(errors[0]?.message).toMatch(/property name "BAD NAME"/);
  });

  it("not rejects a value that matches the negated schema and accepts one that does not", () => {
    const schema = { type: "string", not: { const: "reserved" } };
    expect(check("fine", schema)).toEqual([]);
    expect(check("reserved", schema)).toEqual([{ path: "$", message: "matches a schema it must not match (not)" }]);
  });

  it("minProperties and maxProperties bound the number of members (RR33-005)", () => {
    const schema = { type: "object", minProperties: 2, maxProperties: 3 };
    expect(check({ a: 1, b: 2 }, schema)).toEqual([]);
    expect(check({ a: 1, b: 2, c: 3 }, schema)).toEqual([]);
    expect(check({ a: 1 }, schema)).toEqual([{ path: "$", message: "fewer than minProperties 2" }]);
    expect(check({ a: 1, b: 2, c: 3, d: 4 }, schema)).toEqual([{ path: "$", message: "more than maxProperties 3" }]);
    // The bounds are object-only: an array of that length is not measured by them.
    expect(check([1], { maxProperties: 0 })).toEqual([]);
  });

  it("the map schemas in the registry get real size bounds locally", () => {
    const record = {
      type: "object",
      maxProperties: 64,
      propertyNames: { pattern: "^[a-z][a-z0-9_]*$" },
      additionalProperties: { type: "number" },
    };
    const wide: Record<string, unknown> = {};
    for (let i = 0; i < 65; i += 1) wide[`k${String(i)}`] = i;
    expect(check(Object.fromEntries(Object.entries(wide).slice(0, 2)), record)).toEqual([]);
    expect(check(wide, record)).toEqual([{ path: "$", message: "more than maxProperties 64" }]);
  });

  it("boolean subschemas accept everything (true) or reject everything (false), RR33-006", () => {
    expect(check({ a: 1 }, { type: "object", properties: { a: true } })).toEqual([]);
    expect(check({ a: 1 }, { type: "object", properties: { a: false } })).toEqual([
      { path: "$.a", message: "nothing is valid against a false schema" },
    ]);
    expect(check([1, 2], { items: true })).toEqual([]);
    expect(check([1, 2], { items: false })).toEqual([
      { path: "$[0]", message: "nothing is valid against a false schema" },
      { path: "$[1]", message: "nothing is valid against a false schema" },
    ]);
    expect(check({ a: 1 }, { type: "object", additionalProperties: true })).toEqual([]);
    // propertyNames: false rejects every name of a non-empty object.
    expect(check({}, { propertyNames: false })).toEqual([]);
    expect(check({ a: 1 }, { propertyNames: false })).toEqual([
      { path: "$.a", message: 'property name "a": nothing is valid against a false schema' },
    ]);
    // allOf/anyOf/oneOf branches and if/then/else accept booleans too.
    expect(check(1, { allOf: [true] })).toEqual([]);
    expect(check(1, { allOf: [false] })).toEqual([{ path: "$", message: "nothing is valid against a false schema" }]);
    expect(check(1, { anyOf: [false, true] })).toEqual([]);
    expect(check(1, { oneOf: [true, true] })).toEqual([{ path: "$", message: "does not match exactly one oneOf branch" }]);
    expect(check(1, { if: true, then: false })).toEqual([{ path: "$", message: "nothing is valid against a false schema" }]);
    expect(check(1, { if: false, else: true })).toEqual([]);
  });

  it("not: true rejects and not: false accepts, per 2020-12 (RR33-006)", () => {
    expect(check("x", { not: true })).toEqual([{ path: "$", message: "matches a schema it must not match (not)" }]);
    expect(check("x", { not: false })).toEqual([]);
    expect(check({ reserved: 1 }, { propertyNames: { not: { const: "free" } } })).toEqual([]);
    expect(check({ free: 1 }, { propertyNames: { not: { const: "free" } } })).toHaveLength(1);
  });

  it("the closed code set the client filters on is the schema's enum", () => {
    // RR34-007 moved @smush/client from a shape filter to this list, so the list itself has to stay
    // pinned to protocol/schemas/error.v1.json (which is what the server's httpx.Code* mirror satisfies).
    const schema = JSON.parse(readFileSync(new URL("../../../protocol/schemas/error.v1.json", import.meta.url), "utf8")) as {
      properties: { code: { enum: string[] } };
    };
    expect([...schema.properties.code.enum].sort()).toEqual([...ERROR_CODES].sort());
  });

  it("cyclic schemas report a nesting error instead of throwing (RR33-008)", () => {
    // rereview-33 probe 7: `not` pointing back at the definition that contains it.
    const schema = {
      $defs: {
        C: {
          type: "object",
          properties: { c: { $ref: "#/$defs/C" } },
          not: { $ref: "#/$defs/C" },
        },
      },
      $ref: "#/$defs/C",
    };
    let errors: unknown;
    expect(() => {
      errors = check({}, schema);
    }).not.toThrow();
    expect(errors).toEqual([{ path: "$", message: "schema nesting too deep" }]);
  });

  it("a self-referencing $ref chain is capped rather than overflowing", () => {
    const selfRef = { $defs: { A: { $ref: "#/$defs/A" } }, $ref: "#/$defs/A" };
    expect(check(1, selfRef)).toEqual([{ path: "$", message: "schema nesting too deep" }]);
    const mutual = {
      $defs: { L: { type: "array", items: { $ref: "#/$defs/M" } }, M: { $ref: "#/$defs/L" } },
      $ref: "#/$defs/L",
    };
    expect(check([], mutual)).toEqual([]);
    expect(check([[]], mutual)).toEqual([]);
  });

  it("accepts a boolean schema at the entry point, not only in a subschema position (RR34-009)", () => {
    // The header names the boolean convention of 2020-12 §4.3.2; validateWithSchema is the entry point
    // callers reach, so `false` must be a verdict rather than a TypeError from `validateAt`.
    expect(validateWithSchema(5, true, {}, {}, "$")).toEqual([]);
    expect(validateWithSchema(undefined, true, {}, {}, "$.x")).toEqual([]);
    expect(validateWithSchema(5, false, {}, {}, "$")).toEqual([
      { path: "$", message: "nothing is valid against a false schema" },
    ]);
    expect(validateWithSchema({ a: 1 }, false, {}, {}, "$.args")).toEqual([
      { path: "$.args", message: "nothing is valid against a false schema" },
    ]);
    // A boolean `root` is never dereferenced: `$ref` cannot be reached with a boolean in hand.
    expect(validateWithSchema(5, true, {} as Record<string, unknown>, {}, "$.a[0]")).toEqual([]);
  });

  it("nested schemas within the cap still validate", () => {
    let schema: Record<string, unknown> = { type: "object", properties: { ok: { type: "boolean" } } };
    for (let i = 0; i < 20; i += 1) schema = { type: "object", properties: { n: schema } };
    const value = (() => {
      let v: Record<string, unknown> = { ok: true };
      for (let i = 0; i < 20; i += 1) v = { n: v };
      return v;
    })();
    expect(check(value, schema)).toEqual([]);
  });
});
