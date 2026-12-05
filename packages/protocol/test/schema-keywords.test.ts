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

  it("not rejects a value that matches the negated schema and accepts one that does not", () => {
    const schema = { type: "string", not: { const: "reserved" } };
    expect(check("fine", schema)).toEqual([]);
    expect(check("reserved", schema)).toEqual([{ path: "$", message: "matches a schema it must not match (not)" }]);
  });
});
