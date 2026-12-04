// The golden fixtures in protocol/fixtures are shared with the Go, Swift and
// Kotlin runtimes: file name prefixes are the expected verdict.

import { readFileSync, readdirSync } from "node:fs";
import { describe, expect, it } from "vitest";
import {
  LIMITS,
  validateBridgeRequest,
  validateBridgeResponse,
  validateEvent,
  validateTree,
  validateWithSchema,
  type SchemaMap,
  type ValidationResult,
} from "../src/index.js";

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

  it("request-db-insert.json is a valid bridge request", () => {
    const request = load("bridge", "request-db-insert.json") as { method: string; args: Record<string, unknown> };
    expect(request.method).toBe("db.insert");
    expect(request.args["collection"]).toBe("ideas");
    const result = validateBridgeRequest(request);
    expect(result.ok, firstError(result)).toBe(true);
  });

  it("response-db-insert.json answers request-db-insert.json", () => {
    const request = load("bridge", "request-db-insert.json") as { requestId: string };
    const response = load("bridge", "response-db-insert.json") as { requestId: string; ok: boolean; result: Record<string, unknown> };
    expect(response.requestId).toBe(request.requestId);
    expect(response.ok).toBe(true);
    expect(response.result).toEqual({ id: "i0001", created: true });
    const result = validateBridgeResponse(response);
    expect(result.ok, firstError(result)).toBe(true);
  });

  it("request-db-query.json is a valid bridge request", () => {
    const request = load("bridge", "request-db-query.json") as { method: string };
    expect(request.method).toBe("db.query");
    const result = validateBridgeRequest(request);
    expect(result.ok, firstError(result)).toBe(true);
  });

  it("response-db-query.json answers request-db-query.json", () => {
    const request = load("bridge", "request-db-query.json") as { requestId: string };
    const response = load("bridge", "response-db-query.json") as {
      requestId: string;
      ok: boolean;
      result: { records: unknown[]; truncated: boolean };
    };
    expect(response.requestId).toBe(request.requestId);
    expect(response.ok).toBe(true);
    expect(response.result.records).toHaveLength(1);
    expect(response.result.truncated).toBe(false);
    const result = validateBridgeResponse(response);
    expect(result.ok, firstError(result)).toBe(true);
  });

  it("response-error-denied-db.json is a DENIED response for the storage.db grant", () => {
    const response = load("bridge", "response-error-denied-db.json") as {
      ok: boolean;
      error: { code: string; message: string; details?: Record<string, unknown> };
    };
    expect(response.ok).toBe(false);
    expect(response.error.code).toBe("DENIED");
    expect(response.error.message).toContain("storage.db");
    expect(response.error.details?.["method"]).toBe("db.insert");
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

interface RegistryMethod {
  id: string;
  version: number;
  grant: string;
  input: Record<string, unknown>;
  output: Record<string, unknown>;
  errors: string[];
}

interface BridgeRequestFixture {
  v: number;
  requestId: string;
  method: string;
  methodVersion: number;
  args: Record<string, unknown>;
}

interface BridgeResponseFixture {
  v: number;
  requestId: string;
  ok: boolean;
  result?: Record<string, unknown>;
  error?: { code: string; message: string; retryable: boolean; details?: Record<string, unknown> };
}

function listErrors(result: ValidationResult): string[] {
  return result.ok === true ? [] : result.errors.map((e) => `${e.path}: ${e.message}`);
}

// outbox.* goldens (J-02): the wire envelope for the offline intent queue. Shapes come
// strictly from protocol/capabilities/outbox.json; success results are also checked
// against the registry output schema, so a host cannot drift and stay green.
const OUTBOX_REGISTRY = JSON.parse(
  readFileSync(new URL("../../../protocol/capabilities/outbox.json", import.meta.url), "utf8"),
) as { methods: RegistryMethod[] };
const OUTBOX_BY_ID = new Map(OUTBOX_REGISTRY.methods.map((method) => [method.id, method]));
const OUTBOX_VECTORS = [
  "outbox.enqueue",
  "outbox.status",
  "outbox.retry",
  "outbox.cancel",
].flatMap((id) => [id, `${id}#bad-args`, `${id}#denied`]);

describe("outbox bridge fixtures", () => {
  const requests = filesIn("bridge")
    .filter((name) => name.startsWith("request-outbox-"))
    .sort();

  it("has one success, one bad-args and one denied vector per outbox method", () => {
    const names = requests.map((name) =>
      `outbox.${name.slice("request-outbox-".length, -".json".length)}`.replace(/-(bad-args|denied)$/, "#$1"),
    );
    expect([...names].sort()).toEqual([...OUTBOX_VECTORS].sort());
  });

  for (const requestFile of requests) {
    const suffix = requestFile.slice("request-".length, -".json".length);
    const request = load("bridge", requestFile) as BridgeRequestFixture;
    const method = OUTBOX_BY_ID.get(request.method);
    const badArgs = suffix.endsWith("-bad-args");
    const denied = suffix.endsWith("-denied");
    const response = load("bridge", `response-${suffix}.json`) as BridgeResponseFixture;

    it(`${requestFile} is a valid request whose args ${badArgs ? "violate" : "match"} the ${request.method} input schema`, () => {
      expect(method, request.method).toBeDefined();
      if (method === undefined) return;
      expect(request.v).toBe(1);
      expect(request.methodVersion).toBe(method.version);
      const envelope = validateBridgeRequest(request);
      expect(envelope.ok, listErrors(envelope).join("; ")).toBe(true);
      // The registry input schema carries its own $defs, so it is its own root document.
      const args = validateWithSchema(request.args, method.input, method.input, {} as SchemaMap, "$.args").map(
        (e) => `${e.path}: ${e.message}`,
      );
      if (badArgs) {
        // The one argument the vector gets wrong is the one the response names.
        const field = String(response.error?.details?.["field"]);
        expect(field).not.toBe("undefined");
        expect(args.join("; "), request.method).toContain(`$.args.${field}`);
      } else {
        expect(args).toEqual([]);
      }
    });

    it(`response-${suffix}.json answers ${requestFile} within the ${request.method} contract`, () => {
      expect(method, request.method).toBeDefined();
      if (method === undefined) return;
      expect(response.requestId).toBe(request.requestId);
      const envelope = validateBridgeResponse(response);
      expect(envelope.ok, listErrors(envelope).join("; ")).toBe(true);

      if (denied) {
        expect(response.ok).toBe(false);
        expect(response.error?.code).toBe("DENIED");
        expect(response.error?.message).toContain(method.grant);
        expect(response.error?.details?.["method"]).toBe(method.id);
        expect(response.error?.details?.["grant"]).toBe(method.grant);
        expect(response.error?.retryable).toBe(false);
        expect(method.errors).toContain("DENIED");
      } else if (badArgs) {
        expect(response.ok).toBe(false);
        expect(response.error?.code).toBe("INVALID_ARGUMENT");
        expect(response.error?.details?.["method"]).toBe(method.id);
        expect(method.errors).toContain("INVALID_ARGUMENT");
      } else {
        expect(response.ok).toBe(true);
        const result = validateWithSchema(response.result, method.output, method.output, {} as SchemaMap, "$.result").map(
          (e) => `${e.path}: ${e.message}`,
        );
        expect(result).toEqual([]);
        expect(method.errors).toEqual(expect.arrayContaining(["DENIED", "INVALID_ARGUMENT"]));
      }
    });
  }
});
