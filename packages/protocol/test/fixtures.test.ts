// The golden fixtures in protocol/fixtures are shared with the Go, Swift and
// Kotlin runtimes: file name prefixes are the expected verdict.

import { readFileSync, readdirSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { LIMITS, validateBridgeRequest, validateBridgeResponse, validateEvent, validateTree } from "../src/index.js";

const FIXTURES = new URL("../../../protocol/fixtures/", import.meta.url);

function load(dir: string, file: string): unknown {
  return JSON.parse(readFileSync(new URL(`${dir}/${file}`, FIXTURES), "utf8"));
}

function filesIn(dir: string): string[] {
  return readdirSync(new URL(dir, FIXTURES))
    .filter((name) => name.endsWith(".json"))
    .sort();
}

function firstError(result: ReturnType<typeof validateTree>): string {
  return result.ok === true ? "(no error)" : result.errors.map((e) => `${e.path}: ${e.message}`).join("; ");
}

describe("ui fixtures", () => {
  const files = filesIn("ui");

  it("covers every golden tree", () => {
    expect(files).toEqual([
      "invalid-bad-handler.json",
      "invalid-deep.json",
      "invalid-unknown-type.json",
      "valid-counter.json",
      "valid-hello.json",
    ]);
  });

  for (const file of files) {
    const tree = load("ui", file);
    const expectValid = file.startsWith("valid-");
    it(`${file} -> ${expectValid ? "valid" : "invalid"} (watch)`, () => {
      expect(file.startsWith("invalid-") || file.startsWith("valid-")).toBe(true);
      const result = validateTree(tree, "watch");
      expect(result.ok, firstError(result)).toBe(expectValid);
    });
    if (expectValid) {
      it(`${file} -> valid (phone)`, () => {
        expect(validateTree(tree, "phone").ok).toBe(true);
      });
    }
  }
});

describe("bridge fixtures", () => {
  it("request-storage-get.json is a valid bridge request", () => {
    const request = load("bridge", "request-storage-get.json");
    const result = validateBridgeRequest(request);
    expect(result.ok, firstError(result)).toBe(true);
  });

  it("response-ok.json is a valid success response", () => {
    const result = validateBridgeResponse(load("bridge", "response-ok.json"));
    expect(result.ok, firstError(result)).toBe(true);
  });

  it("response-error-denied.json is a valid error response", () => {
    const response = load("bridge", "response-error-denied.json") as { ok: boolean; error: { code: string } };
    expect(response.ok).toBe(false);
    expect(response.error.code).toBe("DENIED");
    const result = validateBridgeResponse(response);
    expect(result.ok, firstError(result)).toBe(true);
  });

  it("event-press.json is a valid ui.event payload", () => {
    const result = validateEvent(load("bridge", "event-press.json"));
    expect(result.ok, firstError(result)).toBe(true);
  });

  it("no bridge fixture is oversized", () => {
    for (const file of filesIn("bridge")) {
      const text = JSON.stringify(load("bridge", file));
      expect(text.length).toBeLessThanOrEqual(LIMITS.maxMessageBytes);
    }
  });
});
