import { describe, expect, it } from "vitest";
import { validateWithSchema } from "../src/schema.js";

const check = (value: unknown, schema: Record<string, unknown>) => validateWithSchema(value, schema, schema, {}, "$");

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
