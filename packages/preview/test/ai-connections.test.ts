import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";
import type { PreviewFixtures } from "../src/protocol/types.js";

/**
 * Preview coverage for `ai.models` and `connections.list` (docs/research/host-coverage.md gaps
 * 9 and 10). Both are implemented by packages/preview/src/providers/remote.ts; results are checked
 * against the registry's own output schemas (protocol/capabilities/{ai,connections}.json) with the
 * minimal JSON-Schema subset those schemas use, the same way outbox.test.ts does.
 */

interface Schema {
  type?: string | string[];
  enum?: unknown[];
  pattern?: string;
  minLength?: number;
  maxLength?: number;
  minItems?: number;
  maxItems?: number;
  properties?: Record<string, Schema>;
  required?: string[];
  additionalProperties?: boolean | Schema;
  items?: Schema;
}

interface RegistryMethod {
  id: string;
  input: Schema;
  output: Schema;
  errors: string[];
}

function loadRegistry(relativePath: string): RegistryMethod[] {
  const file = JSON.parse(readFileSync(new URL(relativePath, import.meta.url), "utf8")) as {
    methods: RegistryMethod[];
  };
  return file.methods;
}

const registry = new Map<string, RegistryMethod>(
  [
    ...loadRegistry("../../../protocol/capabilities/ai.json"),
    ...loadRegistry("../../../protocol/capabilities/connections.json"),
  ].map((m) => [m.id, m] as const),
);

/** Validate a result against a registry output schema; returns error paths. */
function schemaErrors(value: unknown, schema: Schema, path = "$"): string[] {
  const errors: string[] = [];
  if (Array.isArray(schema.type)) {
    if (!schema.type.some((t) => matchesType(value, t))) return [`${path}: type ${schema.type.join("|")}`];
  } else if (typeof schema.type === "string") {
    if (!matchesType(value, schema.type)) return [`${path}: type ${schema.type}`];
  }
  if (schema.enum !== undefined && !schema.enum.some((v) => v === value)) errors.push(`${path}: enum`);
  if (typeof value === "string") {
    if (schema.pattern !== undefined && !new RegExp(schema.pattern).test(value)) errors.push(`${path}: pattern`);
    if (schema.minLength !== undefined && value.length < schema.minLength) errors.push(`${path}: minLength`);
    if (schema.maxLength !== undefined && value.length > schema.maxLength) errors.push(`${path}: maxLength`);
  }
  if (Array.isArray(value)) {
    if (schema.minItems !== undefined && value.length < schema.minItems) errors.push(`${path}: minItems`);
    if (schema.maxItems !== undefined && value.length > schema.maxItems) errors.push(`${path}: maxItems`);
    if (schema.items !== undefined) {
      value.forEach((item, index) => errors.push(...schemaErrors(item, schema.items as Schema, `${path}[${index}]`)));
    }
  }
  if (typeof value === "object" && value !== null && !Array.isArray(value)) {
    const record = value as Record<string, unknown>;
    for (const key of schema.required ?? []) {
      if (!(key in record)) errors.push(`${path}.${key}: required`);
    }
    const props = schema.properties ?? {};
    if (schema.additionalProperties === false) {
      for (const key of Object.keys(record)) {
        if (!(key in props)) errors.push(`${path}.${key}: additionalProperties`);
      }
    }
    for (const [key, child] of Object.entries(props)) {
      if (key in record) errors.push(...schemaErrors(record[key], child, `${path}.${key}`));
    }
  }
  return errors;
}

function matchesType(value: unknown, type: string): boolean {
  switch (type) {
    case "object":
      return typeof value === "object" && value !== null && !Array.isArray(value);
    case "array":
      return Array.isArray(value);
    case "null":
      return value === null;
    case "integer":
      return typeof value === "number" && Number.isInteger(value);
    case "string":
    case "number":
    case "boolean":
      return typeof value === type;
    default:
      return true;
  }
}

type InvokeResult = ReturnType<PreviewHost["invokeProvider"]>;

function makeHost(opts: { grants?: string[]; fixtures?: PreviewFixtures } = {}): PreviewHost {
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
    now: () => 1_700_000_000_000,
  });
  host.configure({ profile: "watch", manifest: { grants: opts.grants ?? [] }, fixtures: opts.fixtures });
  return host;
}

function errorCode(res: InvokeResult): string | null {
  return res.ok ? null : res.error.code;
}

/** Invoke a method, assert it succeeded and matches its registry output schema, return the result. */
function callOk(host: PreviewHost, method: string, args: Record<string, unknown> = {}): unknown {
  const res = host.invokeProvider(method, args);
  expect(res.ok, `${method} failed: ${JSON.stringify(res)}`).toBe(true);
  const result = (res as { ok: true; result: unknown }).result;
  expect(schemaErrors(result, (registry.get(method) as RegistryMethod).output)).toEqual([]);
  return result;
}

const SECRET_FIELD =
  /secret|token|password|passwd|credential|authorization|api[-_]?key|apikey|access[-_]?key|private[-_]?key|bearer|cookie|signature|signing/i;

/** Paths of every object key that looks like a credential, anywhere in a result. */
function secretFieldPaths(value: unknown, path = "$", found: string[] = []): string[] {
  if (Array.isArray(value)) {
    value.forEach((item, index) => secretFieldPaths(item, `${path}[${index}]`, found));
  } else if (value !== null && typeof value === "object") {
    for (const [key, child] of Object.entries(value as Record<string, unknown>)) {
      if (SECRET_FIELD.test(key)) found.push(`${path}.${key}`);
      secretFieldPaths(child, `${path}.${key}`, found);
    }
  }
  return found;
}

const AI_MODELS: Array<{ alias: string; capabilities: string[] }> = [
  { alias: "default", capabilities: ["chat", "json_mode"] },
  { alias: "fast-local", capabilities: ["chat", "streaming"] },
];

/** Connection fixtures whose canned responses carry credentials the list must never echo. */
function connectionFixtures(): PreviewFixtures {
  return {
    connections: {
      weather: {
        status: 200,
        headers: { authorization: "Bearer sk-fake-weather-token", "content-type": "application/json" },
        body: { tempC: 4 },
        truncated: false,
      },
      hue: { secret: "fake-client-secret", on: true },
    },
  };
}

describe("ai.models provider", () => {
  it("lists the configured provider fixtures with registry capability flags", () => {
    const host = makeHost({
      grants: ["ai.chat"],
      fixtures: { ai: { models: AI_MODELS, chat: { content: "ok", model: "fake-chat-1", finishReason: "stop" } } },
    });
    expect(callOk(host, "ai.models")).toEqual(AI_MODELS);
  });

  it("falls back to a single chat alias when ai fixtures carry no model list", () => {
    const host = makeHost({ grants: ["ai.chat"], fixtures: { ai: { chat: "hello" } } });
    expect(callOk(host, "ai.models")).toEqual([{ alias: "default", capabilities: ["chat"] }]);
  });

  it("is DENIED without the ai.chat grant even when fixtures are configured", () => {
    const fixtures: PreviewFixtures = { ai: { models: AI_MODELS } };
    const host = makeHost({ grants: ["storage.local"], fixtures });
    expect(errorCode(host.invokeProvider("ai.models", {}))).toBe("DENIED");
    expect(host.invokeProvider("permissions.status", { capability: "ai.chat" })).toEqual({
      ok: true,
      result: { capability: "ai.chat", state: "denied" },
    });
    // RR36-008: `ai.models` is an accepted gap on all three native targets
    // (protocol/target-gaps.json), so `capabilities.status` answers like both hosts do —
    // `supported:false`/`reason:"not_supported"` — before grant or fixture state is even consulted.
    // The grant check above (`ai.models` → DENIED) still proves the provider enforces `ai.chat`.
    expect(host.invokeProvider("capabilities.status", { method: "ai.models" })).toMatchObject({
      ok: true,
      result: { supported: false, configured: false, granted: false, available: false, reason: "not_supported" },
    });
    // A manifest may request the capability by method id; that resolves to the registry grant.
    host.configure({ profile: "watch", manifest: { grants: ["ai.models"] }, fixtures });
    expect(callOk(host, "ai.models")).toEqual(AI_MODELS);
  });

  it("is UNAVAILABLE without ai fixtures and OFFLINE when offline is simulated", () => {
    const host = makeHost({ grants: ["ai.chat"] });
    expect(errorCode(host.invokeProvider("ai.models", {}))).toBe("UNAVAILABLE");
    // RR36-008: same recorded-gap answer as above; the provider itself still answers UNAVAILABLE
    // without fixtures and OFFLINE when the simulator says offline.
    expect(host.invokeProvider("capabilities.status", { method: "ai.models" })).toMatchObject({
      ok: true,
      result: { supported: false, configured: false, granted: false, available: false, reason: "not_supported" },
    });
    host.configure({ profile: "watch", manifest: { grants: ["ai.chat"] }, fixtures: { ai: { models: AI_MODELS } } });
    host.updateSim({ offline: true });
    expect(errorCode(host.invokeProvider("ai.models", {}))).toBe("OFFLINE");
  });

  // Registry fidelity: protocol/capabilities/ai.json declares ai.models items with
  // additionalProperties: false, so the provider projects every configured row to
  // { alias, capabilities } and never echoes undeclared fields (for example a credential the
  // operator configured server-side).
  it("strips fields the registry does not declare from configured model rows", () => {
    const host = makeHost({
      grants: ["ai.chat"],
      fixtures: { ai: { models: [{ alias: "default", capabilities: ["chat"], apiKey: "sk-fake-never-forward" }] } },
    });
    expect(callOk(host, "ai.models")).toEqual([{ alias: "default", capabilities: ["chat"] }]);
  });
});

describe("connections.list provider", () => {
  it("returns the safe alias rows for the configured connections", () => {
    const host = makeHost({ grants: ["connections"], fixtures: connectionFixtures() });
    expect(callOk(host, "connections.list")).toEqual([
      { alias: "weather", methods: ["GET", "POST"], pathPrefixes: ["/"] },
      { alias: "hue", methods: ["GET", "POST"], pathPrefixes: ["/"] },
    ]);
  });

  it("never exposes connection credentials in the list rows", () => {
    const host = makeHost({ grants: ["connections"], fixtures: connectionFixtures() });
    const rows = callOk(host, "connections.list") as Array<Record<string, unknown>>;
    for (const row of rows) {
      expect(Object.keys(row).sort()).toEqual(["alias", "methods", "pathPrefixes"]);
    }
    expect(secretFieldPaths(rows)).toEqual([]);
    const serialized = JSON.stringify(rows);
    for (const secret of ["sk-fake-weather-token", "fake-client-secret", "Bearer"]) {
      expect(serialized, `list leaked fixture credential ${secret}`).not.toContain(secret);
    }
  });

  it("is DENIED without the connections grant", () => {
    const host = makeHost({ grants: ["storage.local"], fixtures: connectionFixtures() });
    expect(errorCode(host.invokeProvider("connections.list", {}))).toBe("DENIED");
    expect(host.invokeProvider("capabilities.status", { method: "connections.list" })).toMatchObject({
      ok: true,
      result: { supported: true, granted: false, available: false, reason: "not_granted" },
    });
    // A manifest may request the capability by method id; that resolves to the registry grant.
    host.configure({ profile: "watch", manifest: { grants: ["connections.list"] }, fixtures: connectionFixtures() });
    expect((callOk(host, "connections.list") as unknown[]).length).toBe(2);
  });

  it("returns an empty list without fixtures and keeps working offline", () => {
    const host = makeHost({ grants: ["connections"] });
    expect(callOk(host, "connections.list")).toEqual([]);
    host.configure({ profile: "watch", manifest: { grants: ["connections"] }, fixtures: connectionFixtures() });
    host.updateSim({ offline: true });
    // connections.list is a device query with registry offline: "works", so it answers offline.
    expect((callOk(host, "connections.list") as unknown[]).length).toBe(2);
    host.updateSim({ permissions: { connections: "denied" } });
    expect(errorCode(host.invokeProvider("connections.list", {}))).toBe("DENIED");
  });

  // Registry fidelity: the registry declares allowed methods and path prefixes as per-connection
  // data (see the connections.list example: methods ["GET"], pathPrefixes ["/v1/forecast"]), so a
  // preview fixture that grants them per alias is reported as granted; aliases without grants keep
  // the ["GET","POST"] / ["/"] defaults.
  it("reports each connection's granted methods and path prefixes", () => {
    const host = makeHost({
      grants: ["connections"],
      fixtures: { connections: { weather: { methods: ["GET"], pathPrefixes: ["/v1/forecast"], body: { ok: true } } } },
    });
    expect(callOk(host, "connections.list")).toEqual([
      { alias: "weather", methods: ["GET"], pathPrefixes: ["/v1/forecast"] },
    ]);
  });
});

describe("ai.models and connections.list argument validation", () => {
  // Both methods declare `input: { type: "object", properties: {}, additionalProperties: false }`
  // and list INVALID_ARGUMENT, so any argument key is rejected before the fixture rows are read.
  it("rejects unknown arguments with INVALID_ARGUMENT", () => {
    const host = makeHost({
      grants: ["ai.chat", "connections"],
      fixtures: { ai: { models: AI_MODELS }, ...connectionFixtures() },
    });
    expect(errorCode(host.invokeProvider("ai.models", { alias: "default" }))).toBe("INVALID_ARGUMENT");
    expect(errorCode(host.invokeProvider("connections.list", { filter: "weather" }))).toBe("INVALID_ARGUMENT");
  });
});
