import { describe, expect, it } from "vitest";
import { parseExpectedParentOrigin } from "../src/frame.js";

describe("preview frame origin parsing (M1-R-004)", () => {
  it("accepts valid http and https origins from #parent=<origin>", () => {
    expect(parseExpectedParentOrigin("#parent=http%3A%2F%2F127.0.0.1%3A8080")).toBe("http://127.0.0.1:8080");
    expect(parseExpectedParentOrigin("#parent=https://admin.example.com")).toBe("https://admin.example.com");
    expect(parseExpectedParentOrigin("foo=1&parent=http%3A%2F%2F127.0.0.1%3A9642")).toBe("http://127.0.0.1:9642");
  });

  it("rejects missing, wildcard, opaque, non-http(s), or non-origin #parent values", () => {
    expect(parseExpectedParentOrigin("")).toBeNull();
    expect(parseExpectedParentOrigin("#")).toBeNull();
    expect(parseExpectedParentOrigin("#other=1")).toBeNull();
    expect(parseExpectedParentOrigin("#parent=*")).toBeNull();
    expect(parseExpectedParentOrigin("#parent=null")).toBeNull();
    expect(parseExpectedParentOrigin("#parent=javascript:alert(1)")).toBeNull();
    expect(parseExpectedParentOrigin("#parent=http://127.0.0.1:8080/path")).toBeNull();
    expect(parseExpectedParentOrigin("#parent=http://127.0.0.1:8080?x=1")).toBeNull();
  });
});
