import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";

/**
 * Outbox provider (J-02 / AC-11 preview half). Results are checked against the
 * registry's own output schemas (protocol/capabilities/outbox.json) with the
 * minimal JSON-Schema subset those schemas use.
 */

interface Schema {
  type?: string | string[];
  enum?: unknown[];
  pattern?: string;
  maxLength?: number;
  minItems?: number;
  maxItems?: number;
  properties?: Record<string, Schema>;
  required?: string[];
  additionalProperties?: boolean | Schema;
  items?: Schema;
}

const registryPath = new URL("../../../protocol/capabilities/outbox.json", import.meta.url);
const registry = JSON.parse(readFileSync(registryPath, "utf8")) as {
  methods: Array<{ id: string; output: Schema }>;
};
const outputSchemas = new Map(registry.methods.map((m) => [m.id, m.output]));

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

function makeHost(nowMs = 1_700_000_000_000) {
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
    now: () => nowMs,
  });
  return host;
}

function grantedHost(): PreviewHost {
  const host = makeHost();
  host.configure({ profile: "watch", manifest: { grants: ["outbox", "jobs.submit"] } });
  return host;
}

/** Invoke a provider method and assert it succeeded and matches its registry output schema. */
function callOk(host: PreviewHost, method: string, args: Record<string, unknown>): Record<string, unknown> {
  const res = host.invokeProvider(method, args);
  expect(res.ok, `${method} failed: ${JSON.stringify(res)}`).toBe(true);
  const result = (res as { ok: true; result: unknown }).result;
  expect(schemaErrors(result, outputSchemas.get(method) as Schema)).toEqual([]);
  return result as Record<string, unknown>;
}

const entry = (key: string, text: string) => ({
  operation: "jobs.submit",
  payload: { type: "research", input: { text } },
  idempotencyKey: key,
});

describe("outbox provider", () => {
  it("delivers online immediately and leaves a job behind", () => {
    const host = grantedHost();
    const enqueued = callOk(host, "outbox.enqueue", entry("idem-0001", "tile cache"));
    expect(enqueued["status"]).toBe("delivered");
    expect(String(enqueued["id"])).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);

    const status = callOk(host, "outbox.status", {});
    expect(status["pending"]).toBe(0);
    const items = status["items"] as Array<Record<string, unknown>>;
    expect(items).toHaveLength(1);
    expect(items[0]).toMatchObject({
      id: enqueued["id"],
      operation: "jobs.submit",
      status: "delivered",
      attempts: 1,
      capturedAt: "2023-11-14T22:13:20.000Z",
    });

    const jobs = host.invokeProvider("jobs.list", {}) as { ok: true; result: { jobs: Array<Record<string, unknown>> } };
    expect(jobs.result.jobs).toHaveLength(1);
    expect(jobs.result.jobs[0]).toMatchObject({ type: "research", state: "succeeded" });
    expect(callOk(host, "outbox.status", { id: String(enqueued["id"]) })["items"]).toHaveLength(1);
  });

  it("keeps entries queued while offline and replays them FIFO on the next enqueue", () => {
    const host = grantedHost();
    host.updateSim({ offline: true });
    expect(callOk(host, "outbox.enqueue", entry("idem-0002", "first"))["status"]).toBe("queued");
    expect(callOk(host, "outbox.enqueue", entry("idem-0003", "second"))["status"]).toBe("queued");
    const offline = callOk(host, "outbox.status", {});
    expect(offline["pending"]).toBe(2);
    // jobs.* is a server capability: the offline sim blocks it, nothing was submitted.
    expect(host.invokeProvider("jobs.list", {})).toMatchObject({ ok: false, error: { code: "OFFLINE" } });

    // Going online: the next enqueue replays the backlog oldest-first, then itself.
    host.updateSim({ offline: false });
    expect(callOk(host, "outbox.enqueue", entry("idem-0004", "third"))["status"]).toBe("delivered");
    const after = callOk(host, "outbox.status", {});
    expect(after["pending"]).toBe(0);
    expect((after["items"] as Array<Record<string, unknown>>).map((item) => item["status"])).toEqual([
      "delivered",
      "delivered",
      "delivered",
    ]);
    const jobs = host.invokeProvider("jobs.list", {}) as { ok: true; result: { jobs: Array<Record<string, unknown>> } };
    expect(jobs.result.jobs.map((job) => (job["id"] as string).slice(-1))).toEqual(["1", "2", "3"]);
  });

  it("is idempotent per idempotencyKey and conflicts across operations", () => {
    const host = grantedHost();
    const first = callOk(host, "outbox.enqueue", entry("idem-0005", "once"));
    const again = callOk(host, "outbox.enqueue", entry("idem-0005", "twice"));
    expect(again).toEqual(first);
    expect((callOk(host, "outbox.status", {})["items"] as unknown[])).toHaveLength(1);

    const conflict = host.invokeProvider("outbox.enqueue", {
      operation: "backend.request",
      payload: null,
      idempotencyKey: "idem-0005",
    });
    expect(conflict).toMatchObject({ ok: false, error: { code: "CONFLICT" } });
  });

  it("retries and cancels by id, and reports one item at a time", () => {
    const host = grantedHost();
    host.updateSim({ offline: true });
    const queued = callOk(host, "outbox.enqueue", entry("idem-0006", "retry me"));
    host.updateSim({ offline: false });
    expect(callOk(host, "outbox.retry", { id: queued["id"] })["status"]).toBe("delivered");
    const delivered = callOk(host, "outbox.status", { id: String(queued["id"]) });
    expect((delivered["items"] as Array<Record<string, unknown>>)[0]).toMatchObject({ status: "delivered", attempts: 1 });
    expect(host.invokeProvider("outbox.retry", { id: queued["id"] })).toMatchObject({ ok: false, error: { code: "CONFLICT" } });

    // A simulated job failure keeps the entry retryable; retrying after the outcome clears delivers it.
    host.updateSim({ jobOutcome: "failed" });
    const failed = callOk(host, "outbox.enqueue", entry("idem-0008", "job fails"));
    expect(failed["status"]).toBe("failed");
    expect(callOk(host, "outbox.status", {})["pending"]).toBe(1);
    // Retrying replays under the same idempotency key, so the failed job is not duplicated (AC-11).
    const listJobs = () =>
      (host.invokeProvider("jobs.list", {}) as { ok: true; result: { jobs: Array<Record<string, unknown>> } }).result.jobs.map(
        (job) => job["id"],
      );
    expect(listJobs()).toHaveLength(2);
    expect(callOk(host, "outbox.retry", { id: failed["id"] })["status"]).toBe("failed");
    expect(listJobs()).toHaveLength(2);
    host.updateSim({ jobOutcome: undefined });

    host.updateSim({ offline: true });
    const other = callOk(host, "outbox.enqueue", entry("idem-0009", "cancel me"));
    expect(callOk(host, "outbox.cancel", { id: other["id"] })["status"]).toBe("cancelled");
    expect(host.invokeProvider("outbox.cancel", { id: queued["id"] })).toMatchObject({
      ok: false,
      error: { code: "CONFLICT" },
    });
    // Retrying an unsent entry while offline is an OFFLINE answer, not a silent no-op.
    host.updateSim({ offline: true });
    const pending = callOk(host, "outbox.enqueue", entry("idem-0010", "offline retry"));
    expect(host.invokeProvider("outbox.retry", { id: pending["id"] })).toMatchObject({
      ok: false,
      error: { code: "OFFLINE", retryable: true },
    });
    expect(host.invokeProvider("outbox.status", { id: "3f2a1b6c-0d0e-4a5b-8c9d-000000000999" })).toMatchObject({
      ok: false,
      error: { code: "NOT_FOUND" },
    });
    expect(host.invokeProvider("outbox.enqueue", { operation: "nope", payload: null, idempotencyKey: "short" })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
  });

  it("denies outbox calls when the grant is not granted", () => {
    const host = makeHost();
    host.configure({ profile: "watch", manifest: { grants: [] } });
    expect(host.invokeProvider("outbox.enqueue", entry("idem-0011", "nope"))).toMatchObject({
      ok: false,
      error: { code: "DENIED" },
    });
    expect(host.invokeProvider("outbox.status", {})).toMatchObject({ ok: false, error: { code: "DENIED" } });
    host.updateSim({ permissions: { outbox: "granted" } });
    expect(callOk(host, "outbox.status", {})).toEqual({ items: [], pending: 0 });
  });

  it("clears the outbox on session reset", () => {
    const host = grantedHost();
    callOk(host, "outbox.enqueue", entry("idem-0012", "before reset"));
    host.resetSession();
    expect(callOk(host, "outbox.status", {})).toEqual({ items: [], pending: 0 });
  });
});
