import { describe, expect, it } from "vitest";
import {
  ERROR_CODES,
  LIMITS,
  NODE_TYPES,
  SCHEMA_NODE_TYPES,
  UI_PROTOCOL_VERSION,
  isRecord,
  safeJson,
  validateBridgeRequest,
  validateBridgeResponse,
  validateEvent,
  validateTree,
} from "../src/index.js";

type Tree = Record<string, unknown>;

function node(id: string, type: string, props: Record<string, unknown> = {}, children: unknown[] = []): Tree {
  return { id, type, props, children };
}

function tree(root: Tree, instanceId = "inst_test", revision = 1): Tree {
  return { protocol: UI_PROTOCOL_VERSION, instanceId, revision, root };
}

function messages(result: ReturnType<typeof validateTree>): string {
  return result.ok === true ? "" : result.errors.map((e) => `${e.path}: ${e.message}`).join(" | ");
}

function expectInvalid(result: ReturnType<typeof validateTree>): void {
  expect(result.ok, messages(result)).toBe(false);
}

describe("constants", () => {
  it("node types match ui-tree.v1", () => {
    expect([...SCHEMA_NODE_TYPES].sort()).toEqual([...NODE_TYPES].sort());
  });

  it("error codes are unique and wire-shaped", () => {
    expect(new Set(ERROR_CODES).size).toBe(ERROR_CODES.length);
    for (const code of ERROR_CODES) expect(code).toMatch(/^[A-Z_]+$/u);
  });

  it("limits match the architecture contract", () => {
    expect(LIMITS.watch.maxNodes).toBe(500);
    expect(LIMITS.watch.maxTreeBytes).toBe(262144);
    expect(LIMITS.phone.maxNodes).toBe(2000);
    expect(LIMITS.phone.maxTreeBytes).toBe(1048576);
    expect(LIMITS.maxDepth).toBe(32);
    expect(LIMITS.maxMessageBytes).toBe(1048576);
    expect(LIMITS.maxPendingCalls).toBe(256);
  });
});

describe("validateTree", () => {
  it("accepts a minimal screen", () => {
    const result = validateTree(tree(node("root", "Screen", { title: "Hi" }, [node("t", "Text", { text: "hi" })])), "watch");
    expect(result.ok, messages(result)).toBe(true);
  });

  it("rejects a non-object tree", () => {
    expectInvalid(validateTree("nope", "watch"));
    expectInvalid(validateTree(null, "watch"));
  });

  it("rejects an unknown node type", () => {
    const result = validateTree(tree(node("root", "Screen", {}, [node("x", "WebView")])), "watch");
    expectInvalid(result);
    expect(messages(result)).toContain("WebView");
  });

  it("rejects an unknown prop for a known type", () => {
    const result = validateTree(tree(node("root", "Screen", { tittle: "typo" })), "watch");
    expectInvalid(result);
    expect(messages(result)).toContain("tittle");
  });

  it("rejects a prop that is not allowed on that node type", () => {
    const result = validateTree(tree(node("t", "Text", { text: "hi", onPress: "h1" })), "watch");
    expectInvalid(result);
    expect(messages(result)).toContain("onPress");
  });

  it("rejects a bad handler token", () => {
    const result = validateTree(tree(node("root", "Screen", {}, [node("b", "Button", { label: "x", onPress: "handler-1" })])), "watch");
    expectInvalid(result);
    expect(messages(result)).toContain("handler");
  });

  it("accepts h1 style handler tokens on handler props", () => {
    expect(
      validateTree(tree(node("root", "Screen", {}, [node("b", "Button", { label: "x", onPress: "h42" })])), "watch").ok,
    ).toBe(true);
  });

  it("rejects required props that are missing", () => {
    expectInvalid(validateTree(tree(node("t", "Text", {})), "watch")); // Text.text required
    expectInvalid(validateTree(tree(node("i", "Icon", {})), "watch")); // Icon.name required
  });

  it("rejects a leaf node with children", () => {
    expectInvalid(validateTree(tree(node("t", "Text", { text: "hi" }, [node("c", "Text", { text: "sub" })])), "watch"));
  });

  it("rejects a tree deeper than maxDepth", () => {
    let current = node("n33", "VStack");
    for (let depth = 32; depth >= 1; depth -= 1) {
      current = node(`n${String(depth)}`, "VStack", {}, [current]);
    }
    expectInvalid(validateTree(tree(current), "watch"));
    // one level shallower is fine
    let okNode = node("n32", "VStack");
    for (let depth = 31; depth >= 1; depth -= 1) {
      okNode = node(`m${String(depth)}`, "VStack", {}, [okNode]);
    }
    const okTree = validateTree(tree(okNode), "phone");
    expect(okTree.ok, messages(okTree)).toBe(true);
  });

  it("rejects 501 nodes on watch but allows them on phone", () => {
    const children: Tree[] = [];
    for (let index = 0; index < 500; index += 1) {
      children.push(node(`item-${String(index)}`, "Text", { text: `row ${String(index)}` }));
    }
    const big = tree(node("root", "Screen", {}, children)); // 501 nodes total
    const watch = validateTree(big, "watch");
    expect(watch.ok, messages(watch)).toBe(false);
    expect(messages(watch)).toContain("nodes exceed");
    const phone = validateTree(big, "phone");
    expect(phone.ok, messages(phone)).toBe(true);
  });

  it("rejects duplicate node ids", () => {
    const result = validateTree(
      tree(node("root", "Screen", {}, [node("dup", "Text", { text: "a" }), node("dup", "Text", { text: "b" })])),
      "watch",
    );
    expectInvalid(result);
    expect(messages(result)).toContain("duplicate node id");
  });

  it("rejects an invalid node id", () => {
    expectInvalid(validateTree(tree(node("bad id!", "Text", { text: "a" })), "watch"));
  });

  it("rejects a bad protocol version, revision and instanceId", () => {
    const badProtocol = tree(node("r", "Text", { text: "a" }));
    badProtocol["protocol"] = 2;
    expectInvalid(validateTree(badProtocol, "watch"));
    const badRevision = tree(node("r", "Text", { text: "a" }), "inst", -1);
    expectInvalid(validateTree(badRevision, "watch"));
    expectInvalid(validateTree(tree(node("r", "Text", { text: "a" }), "x".repeat(65)), "watch"));
  });

  it("rejects an unknown style key but accepts known ones", () => {
    expectInvalid(
      validateTree(tree(node("t", "Text", { text: "a", style: { colour: "red" } })), "watch"),
    );
    expect(
      validateTree(tree(node("t", "Text", { text: "a", style: { color: "#ff0000", fontSize: "body" } })), "watch").ok,
    ).toBe(true);
  });

  it("rejects a tree over the serialized size limit", () => {
    const children: Tree[] = [];
    for (let index = 0; index < 490; index += 1) {
      children.push(node(`t${String(index)}`, "Text", { text: "x".repeat(600) }));
    }
    // 491 nodes: under the watch node cap, over the 256 KiB serialized cap
    const result = validateTree(tree(node("root", "Screen", {}, children)), "watch");
    expectInvalid(result);
    expect(messages(result)).toContain("bytes");
  });
});

describe("validateEvent", () => {
  const base = { instanceId: "inst_test", revision: 3, nodeId: "b1", handlerId: "h1" };

  it("accepts a press event without payload", () => {
    expect(validateEvent({ ...base, eventType: "press" }).ok).toBe(true);
  });

  it("accepts toggle/submit/change payloads", () => {
    expect(validateEvent({ ...base, eventType: "toggle", payload: { value: true } }).ok).toBe(true);
    expect(validateEvent({ ...base, eventType: "submit", payload: { value: "hi" } }).ok).toBe(true);
    expect(validateEvent({ ...base, eventType: "change", payload: { value: "hi" } }).ok).toBe(true);
    expect(validateEvent({ ...base, eventType: "change", payload: { value: 12 } }).ok).toBe(true);
  });

  it("rejects wrong payload types and missing payloads", () => {
    expect(validateEvent({ ...base, eventType: "toggle", payload: { value: "yes" } }).ok).toBe(false);
    expect(validateEvent({ ...base, eventType: "submit" }).ok).toBe(false);
    expect(validateEvent({ ...base, eventType: "press", payload: { value: "surprise" } }).ok).toBe(false);
  });

  it("rejects unknown event types, bad handler ids and extra keys", () => {
    expect(validateEvent({ ...base, eventType: "explode" }).ok).toBe(false);
    expect(validateEvent({ ...base, eventType: "press", handlerId: "handler-1" }).ok).toBe(false);
    expect(validateEvent({ ...base, eventType: "press", extra: 1 }).ok).toBe(false);
  });
});

describe("validateBridgeRequest / validateBridgeResponse", () => {
  it("accepts a well-formed request", () => {
    expect(
      validateBridgeRequest({ v: 1, requestId: "r1", method: "storage.get", methodVersion: 1, args: { key: "k" } }).ok,
    ).toBe(true);
  });

  it("rejects malformed requests", () => {
    expect(validateBridgeRequest({ v: 1, requestId: "r1", method: "storage.get", methodVersion: 1 }).ok).toBe(false);
    expect(
      validateBridgeRequest({ v: 2, requestId: "r1", method: "storage.get", methodVersion: 1, args: {} }).ok,
    ).toBe(false);
    expect(
      validateBridgeRequest({ v: 1, requestId: "req-1", method: "storage.get", methodVersion: 1, args: {} }).ok,
    ).toBe(false);
    expect(
      validateBridgeRequest({ v: 1, requestId: "r1", method: "StorageGet", methodVersion: 1, args: {} }).ok,
    ).toBe(false);
    expect(
      validateBridgeRequest({ v: 1, requestId: "r1", method: "storage.get", methodVersion: 0, args: {} }).ok,
    ).toBe(false);
  });

  it("accepts both response arms", () => {
    expect(validateBridgeResponse({ v: 1, requestId: "r1", ok: true, result: { a: 1 } }).ok).toBe(true);
    expect(
      validateBridgeResponse({
        v: 1,
        requestId: "r1",
        ok: false,
        error: { code: "DENIED", message: "no grant", retryable: false },
      }).ok,
    ).toBe(true);
  });

  it("rejects responses mixing ok/result and ok/error", () => {
    expect(validateBridgeResponse({ v: 1, requestId: "r1", ok: true }).ok).toBe(false);
    expect(validateBridgeResponse({ v: 1, requestId: "r1", ok: false }).ok).toBe(false);
    expect(
      validateBridgeResponse({
        v: 1,
        requestId: "r1",
        ok: false,
        error: { code: "NOPE", message: "x", retryable: false },
      }).ok,
    ).toBe(false);
    expect(
      validateBridgeResponse({ v: 1, requestId: "r1", ok: true, result: 1, error: { code: "DENIED", message: "x", retryable: false } }).ok,
    ).toBe(false);
  });
});

describe("safeJson", () => {
  it("round-trips plain values", () => {
    const value = { type: "log", level: "info", message: "héllo 🌍" };
    expect(JSON.parse(safeJson(value))).toEqual(value);
  });

  it("rejects cycles", () => {
    const cyclic: Record<string, unknown> = { a: 1 };
    cyclic["self"] = cyclic;
    expect(() => safeJson(cyclic)).toThrow(/cyclic/u);
    const array: unknown[] = [];
    array.push(array);
    expect(() => safeJson(array)).toThrow(/cyclic/u);
  });

  it("rejects NaN and Infinity", () => {
    expect(() => safeJson({ value: Number.NaN })).toThrow(/NaN/u);
    expect(() => safeJson({ value: Number.POSITIVE_INFINITY })).toThrow(/Infinity/u);
    expect(() => safeJson([1, Number.NEGATIVE_INFINITY])).toThrow(/Infinity/u);
  });

  it("rejects functions, symbols and bigints", () => {
    expect(() => safeJson({ fn: () => 1 })).toThrow(/function/u);
    expect(() => safeJson({ sym: Symbol("x") })).toThrow(/symbol/u);
    expect(() => safeJson({ big: 10n })).toThrow(/bigint/u);
    expect(() => safeJson(undefined)).toThrow(/undefined/u);
  });

  it("rejects messages over the size limit", () => {
    expect(() => safeJson({ blob: "x".repeat(LIMITS.maxMessageBytes + 1) })).toThrow(/bytes/u);
  });

  it("keeps the tree usable after serialisation", () => {
    const value = { ok: true, nested: { list: [1, "two", null] } };
    expect(isRecord(JSON.parse(safeJson(value)))).toBe(true);
  });
});

describe("bounded validation", () => {
  it("rejects deeply nested, cyclic, large and wide inputs without throwing", () => {
    let deep = node("leaf", "Text", { text: "x" });
    for (let i = 0; i < 2000; i++) deep = node(`n${i}`, "VStack", {}, [deep]);
    expect(validateTree(tree(deep), "phone").ok).toBe(false);
    const cyclic: Record<string, unknown> = {}; cyclic["self"] = cyclic;
    expect(validateTree(tree(cyclic), "phone").ok).toBe(false);
    expect(validateTree(tree(node("root", "VStack", {}, Array.from({ length: 100000 }, (_, i) => node(`n${i}`, "Text", { text: "x" })))), "phone").ok).toBe(false);
    expect(validateTree(tree(node("root", "Text", { text: "x".repeat(1100000) })), "phone").ok).toBe(false);
    expect(validateEvent(cyclic).ok).toBe(false);
    expect(validateBridgeRequest(cyclic).ok).toBe(false);
    expect(validateBridgeResponse(cyclic).ok).toBe(false);
  });
});
