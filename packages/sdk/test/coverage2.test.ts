/**
 * Coverage round 2: behaviour not exercised by args/errors/bridge/facades/storage tests —
 * direct validateArgs semantics, optional-argument omission on every namespace, registry
 * enum/pattern/bounds edges (unicode, oversized, empty), transaction copy semantics,
 * log fire-and-forget when the bridge is down, and callFacade dispatch edges.
 */
import { afterEach, describe, expect, it } from "vitest";
import { installGuest, SmushError } from "@smush/runtime";
import {
  ai,
  backend,
  callFacade,
  capabilities,
  connections,
  db,
  files,
  facadeForMethod,
  jobs,
  log,
  navigation,
  notifications,
  namespaces,
  outbox,
  storage,
  ui,
  voice,
} from "../src/index.ts";
import { validateArgs } from "../src/args.ts";
import { emit } from "../src/namespaces/log.ts";
import type { MockHost } from "./mockHost.ts";
import { registryRow, setup } from "./helper.ts";

let host: MockHost | undefined;
afterEach(() => {
  host?.dispose();
  host = undefined;
});

async function expectInvalid(promise: Promise<unknown>, fragment: RegExp): Promise<SmushError> {
  const err = (await promise.then(() => null, (e: unknown) => e)) as SmushError;
  expect(err).toBeInstanceOf(SmushError);
  expect(err.code).toBe("INVALID_ARGUMENT");
  expect(err.retryable).toBe(false);
  expect(err.message).toMatch(fragment);
  return err;
}

function invalidSync(fn: () => unknown, fragment: RegExp): SmushError {
  const err = (() => {
    try {
      fn();
      return null;
    } catch (e) {
      return e as SmushError;
    }
  })();
  expect(err).toBeInstanceOf(SmushError);
  expect(err?.code).toBe("INVALID_ARGUMENT");
  expect(err?.message).toMatch(fragment);
  return err as SmushError;
}

describe("validateArgs unit behaviour (SDK-04)", () => {
  it("returns a JSON deep copy so caller mutation cannot reach the wire", () => {
    const input = { key: "entries:v1", value: { nested: [1, 2] } };
    const out = validateArgs("storage.set", registryRow("storage.set").input as Record<string, unknown>, input);
    expect(out).not.toBe(input);
    expect(out).toEqual(input);
    expect(out.value).not.toBe(input.value);
    input.value.nested.push(3);
    expect((out.value as { nested: number[] }).nested).toEqual([1, 2]);
  });

  it("treats undefined args as an empty object but rejects null and arrays", () => {
    expect(validateArgs("device.info", undefined, undefined)).toEqual({});
    invalidSync(() => validateArgs("device.info", undefined, null), /plain object/);
    invalidSync(() => validateArgs("device.info", undefined, []), /plain object/);
    invalidSync(() => validateArgs("device.info", undefined, "text"), /plain object/);
  });

  it("runs the path checks even without a schema and only for files.* methods", () => {
    // schema-less but files.*: traversal still rejected locally
    invalidSync(() => validateArgs("files.read", undefined, { path: "notes/../../etc/shadow" }), /\.\./);
    invalidSync(() => validateArgs("files.write", undefined, { path: "/etc/passwd" }), /absolute/);
    invalidSync(() => validateArgs("files.remove", undefined, { path: "~/.smush/x" }), /absolute/);
    invalidSync(() => validateArgs("files.remove", undefined, { path: "C:\\Windows\\x" }), /absolute/);
    invalidSync(() => validateArgs("files.read", undefined, { path: "notes\\..\\secret" }), /\.\./);
    // every PATH_ARGS key is screened on files.* methods, not just `path`
    invalidSync(() => validateArgs("files.read", undefined, { dir: "../x" }), /dir/);
    invalidSync(() => validateArgs("files.read", undefined, { from: "../x" }), /from/);
    invalidSync(() => validateArgs("files.read", undefined, { to: "../x" }), /to/);
    // backend/connections carry absolute URL paths by contract: untouched
    expect(validateArgs("backend.request", undefined, { method: "GET", path: "/v1/x" })).toEqual({
      method: "GET",
      path: "/v1/x",
    });
    expect(validateArgs("connections.request", undefined, { alias: "a", path: "/~x" })).toBeTruthy();
    // empty string is left to the schema (files.list allows the root dir "")
    expect(validateArgs("files.list", registryRow("files.list").input as Record<string, unknown>, { dir: "" })).toEqual({
      dir: "",
    });
    // non-strings and dots inside a segment are not traversal
    expect(validateArgs("files.read", undefined, { path: "note..s" })).toEqual({ path: "note..s" });
  });

  it("reports at most 8 validation failures in details.errors", () => {
    const schema = registryRow("backend.request").input as Record<string, unknown>;
    const args: Record<string, unknown> = { method: "GET", path: "/x" };
    for (let i = 0; i < 10; i += 1) args[`zz${i}`] = i;
    const err = invalidSync(() => validateArgs("backend.request", schema, args), /unknown property/);
    const errors = err.details?.errors as unknown[];
    expect(Array.isArray(errors)).toBe(true);
    expect(errors).toHaveLength(8);
  });

  it("names the failing JSON pointer path in the message", () => {
    host = setup();
    const err = invalidSync(
      () => validateArgs("storage.get", registryRow("storage.get").input as Record<string, unknown>, { key: "spaced key" }),
      /\$\.key/,
    );
    expect(err.message).toContain("storage.get: ");
  });
});

describe("client-side registry edges (fail closed, nothing posted)", () => {
  it("accepts a 256-char key and rejects 257 plus non-ASCII keys", async () => {
    host = setup();
    await storage.get("k".repeat(256));
    expect(host.requests()).toHaveLength(1);
    await expectInvalid(storage.get("k".repeat(257)), /key/);
    await expectInvalid(storage.set("ké", 1), /key/);
    expect(host.requests()).toHaveLength(1);
  });

  it("rejects oversized file payloads that the bridge could not carry anyway", async () => {
    host = setup();
    const tooBig = await expectInvalid(files.write("a.txt", "x".repeat(1_400_001)), /maxLength/);
    expect(tooBig).toBeInstanceOf(SmushError);
    // just within the registry maxLength but beyond the 1 MiB envelope: the bridge refuses it
    const big = await expectInvalid(files.write("a.txt", "x".repeat(1_300_000)), /1 MiB|serializ/i);
    expect(big.message).toContain("files.write");
    expect(host.requests()).toHaveLength(0);
  });

  it("enforces registry enums on every bounded string, not just haptics/voice", async () => {
    host = setup();
    await expectInvalid(ui.toast("hi", "loud" as never), /kind/);
    await expectInvalid(jobs.list({ state: "done" as never }), /state/);
    await expectInvalid(backend.request({ method: "TRACE", path: "/x" } as never), /method/);
    await expectInvalid(connections.request("api", { method: "OPTIONS", path: "/x" } as never), /method/);
    expect(host.requests()).toHaveLength(0);
  });

  it("enforces patterns for ids, aliases and timestamps", async () => {
    host = setup();
    await expectInvalid(outbox.status({ id: "not-a-uuid" }), /id/);
    await expectInvalid(backend.request({ method: "GET", path: "/x", idempotencyKey: "short" }), /idempotencyKey/);
    await expectInvalid(backend.request({ method: "GET", path: "v1/x" }), /path/);
    await expectInvalid(notifications.request({ title: "t", body: "b", at: "2026-01-01 10:00" }), /at/);
    await expectInvalid(ai.chat({ messages: [{ role: "user", content: "hi" }], provider: "Fast" } as never), /provider/);
    expect(host.requests()).toHaveLength(0);
    // and accepts the valid shapes
    await outbox.status({ id: "0b5e6d2c-1a2b-4c3d-8e9f-0123456789ab" });
    await notifications.request({ title: "t", body: "b", at: "2026-01-01T10:00:00Z" });
    expect(host.requests()).toHaveLength(2);
  });

  it("rejects empty collections where the schema demands items", async () => {
    host = setup();
    await expectInvalid(storage.transaction([]), /ops/);
    await expectInvalid(db.transaction([]), /ops/);
    await expectInvalid(ai.chat({ messages: [] }), /messages/);
    expect(host.requests()).toHaveLength(0);
  });

  it("bounds collection sizes and numeric limits inclusively", async () => {
    host = setup();
    await expectInvalid(jobs.list({ limit: 201 }), /limit/);
    await jobs.list({ limit: 200 }); // inclusive maximum posts
    await expectInvalid(ai.chat({ messages: Array.from({ length: 51 }, () => ({ role: "user", content: "x" })) }), /messages/);
    await ai.chat({ messages: [{ role: "user", content: "x" }], maxTokens: 4096 });
    await expectInvalid(ui.alert(""), /title/);
    await expectInvalid(notifications.request({ title: "", body: "b" }), /title/);
    expect(host.requests()).toHaveLength(2);
  });

  it("validates db where-operators against the registry enum", async () => {
    host = setup();
    await db.query("entries", { where: [{ field: "id", op: "=", value: "9a1b" }] });
    await expectInvalid(
      db.query("entries", { where: [{ field: "id", op: "~~" as never, value: "9a1b" }] }),
      /op/,
    );
    expect(host.requests()).toHaveLength(1);
  });
});

describe("namespace optional-argument omission (wire shape stays minimal)", () => {
  it("omits every optional key when the caller does not pass it", async () => {
    host = setup();
    const cases: [() => Promise<unknown>, string, Record<string, unknown>][] = [
      [() => storage.keys(), "storage.keys", {}],
      [() => files.list(), "files.list", {}],
      [() => files.read("notes/a.txt"), "files.read", { path: "notes/a.txt" }],
      [() => voice.dictate(), "voice.dictate", {}],
      [() => voice.record(), "voice.record", {}],
      [() => voice.transcribe("abcd1234"), "voice.transcribe", { handle: "abcd1234" }],
      [() => ui.alert("Title"), "ui.alert", { title: "Title" }],
      [() => ui.toast("hi"), "ui.toast", { message: "hi" }],
      [() => navigation.push("home"), "navigation.push", { screen: "home" }],
      [() => navigation.openApp("com.example.app"), "navigation.openApp", { appId: "com.example.app" }],
      [() => outbox.status(), "outbox.status", {}],
      [() => jobs.list(), "jobs.list", {}],
      [() => db.query("entries"), "db.query", { collection: "entries" }],
      [() => capabilities.describe("storage.get"), "capabilities.describe", { method: "storage.get" }],
    ];
    for (const [run, method, args] of cases) {
      await run();
      const req = host.lastRequest();
      expect(req.method).toBe(method);
      expect(req.args, method).toEqual(args);
    }
  });

  it("includes optional keys only when provided", async () => {
    host = setup();
    await storage.keys("entries", 5);
    expect(host.lastRequest().args).toEqual({ prefix: "entries", limit: 5 });
    await files.read("a.bin", "base64");
    expect(host.lastRequest().args).toEqual({ path: "a.bin", encoding: "base64" });
    await navigation.push("detail", { id: 7 });
    expect(host.lastRequest().args).toEqual({ screen: "detail", params: { id: 7 } });
    await ui.alert("t", "m", ["A", "B"]);
    expect(host.lastRequest().args).toEqual({ title: "t", message: "m", buttons: ["A", "B"] });
    await voice.dictate({ mode: "short", maxSeconds: 5 });
    expect(host.lastRequest().args).toEqual({ mode: "short", maxSeconds: 5 });
  });

  it("produces byte-identical envelopes for identical calls (modulo requestId)", async () => {
    host = setup();
    await storage.set("counter", { n: 1 });
    await storage.set("counter", { n: 1 });
    const [a, b] = host.requests().slice(-2).map((r) => ({ ...r, requestId: "" }));
    expect(a).toEqual(b);
  });
});

describe("transactions, aliases and result unwrapping", () => {
  it("db.transaction deep-copies ops for the wire", async () => {
    host = setup();
    const ops = [
      { op: "insert" as const, collection: "entries", record: { id: "a1", body: "x" } },
      { op: "delete" as const, collection: "entries", id: "a0" },
    ];
    await db.transaction(ops);
    const wire = host.lastRequest().args.ops as unknown[];
    expect(wire).toEqual(ops);
    expect(wire).not.toBe(ops);
    expect(wire[0]).not.toBe(ops[0]);
  });

  it("exposes remove under both names on storage and db", () => {
    expect(storage.delete).toBe(storage.remove);
    expect(db.delete).toBe(db.remove);
  });

  it("wasCreated reports the registry created flag (replay vs new record)", () => {
    const dbNs = namespaces.db as unknown as Record<string, unknown>;
    expect(typeof dbNs.wasCreated).toBe("function");
    const created = dbNs.wasCreated as (r: unknown) => boolean;
    expect(created({ id: "9a1b", created: true })).toBe(true);
    expect(created({ id: "9a1b", created: false })).toBe(false);
  });

  it("db.insert unwraps the id and db.update returns the registry result", async () => {
    host = setup();
    await expect(db.insert("entries", { id: "z9", body: "hi" })).resolves.toBe("9a1b");
    await expect(db.update("entries", "9a1b", { body: "y" })).resolves.toEqual({ id: "9a1b", updated: true });
  });

  it("connections.request merges alias with the request object", async () => {
    host = setup();
    await connections.request("weather", { method: "GET", path: "/forecast", query: { days: "3" } });
    expect(host.lastRequest().args).toEqual({ alias: "weather", method: "GET", path: "/forecast", query: { days: "3" } });
  });
});

describe("log namespace never surfaces errors (SDK-04)", () => {
  it("unknown levels resolve quietly without posting", async () => {
    host = setup();
    await expect(emit("bogus" as never, "x")).resolves.toBeUndefined();
    await expect(log.info("ok")).resolves.toBeUndefined();
    expect(host.requests()).toHaveLength(1);
  });

  it("bypasses client-side schema checks — the host is authoritative", async () => {
    host = setup();
    await expect(log.info("")).resolves.toBeUndefined(); // minLength 1 in the registry, still posted
    expect(host.lastRequest().args).toEqual({ message: "" });
  });

  it("resolves after the bridge shuts down", async () => {
    host = setup();
    installGuest().shutdown();
    await expect(log.warn("after shutdown")).resolves.toBeUndefined();
    expect(host.requests()).toHaveLength(0);
  });
});

describe("callFacade dispatch edges (SDK-03)", () => {
  it("rejects unknown ids and ids missing from the facade table", async () => {
    host = setup();
    await expect(callFacade("no.such.method")).rejects.toThrow(/no facade entry/);
    expect(host.requests()).toHaveLength(0);
  });

  it("routes delete ids through the remove function", async () => {
    host = setup();
    expect(facadeForMethod["db.delete"]?.fn).toBe("remove");
    await expect(callFacade("db.delete", { collection: "entries", id: "x-1" })).resolves.toEqual({
      id: "9a1b",
      deleted: true,
    });
    expect(host.lastRequest()).toMatchObject({ method: "db.delete", args: { collection: "entries", id: "x-1" } });
  });

  it("reconstructs positional arguments for every call shape", async () => {
    host = setup();
    await callFacade("storage.keys", { prefix: "p", limit: 5 });
    expect(host.lastRequest().args).toEqual({ prefix: "p", limit: 5 });
    await callFacade("files.read", { path: "a.txt", encoding: "base64" });
    expect(host.lastRequest().args).toEqual({ path: "a.txt", encoding: "base64" });
    await callFacade("files.read", { path: "b.txt" }); // no encoding: single-arg branch
    expect(host.lastRequest().args).toEqual({ path: "b.txt" });
    await callFacade("db.query", { collection: "entries", limit: 10 }); // collection+opts omits collection
    expect(host.lastRequest().args).toEqual({ collection: "entries", limit: 10 });
    await callFacade("connections.request", { alias: "api", method: "POST", path: "/x" });
    expect(host.lastRequest().args).toEqual({ alias: "api", method: "POST", path: "/x" });
    await callFacade("storage.set", { key: "k.1", value: [1] });
    expect(host.lastRequest().args).toEqual({ key: "k.1", value: [1] });
    await callFacade("log.info", { message: "hello" });
    expect(host.lastRequest().args).toEqual({ message: "hello" });
    await callFacade("voice.transcribe", { handle: "abcd1234", provider: "whisper" });
    expect(host.lastRequest().args).toEqual({ handle: "abcd1234", provider: "whisper" });
  });
});

describe("schema keywords the registry uses", () => {
  // Registry input schemas use `not` and `propertyNames`; the shared validator in
  // packages/protocol/src/schema.ts enforces both, so wire-invalid args never leave the SDK.
  it("validateArgs rejects propertyNames/not violations before any request", async () => {
    host = setup();
    await expectInvalid(db.createCollection({ name: "ok", fields: { "BAD NAME": { type: "string" } } } as never), /fields/);
    expect(host.requests()).toHaveLength(0);
  });
});
