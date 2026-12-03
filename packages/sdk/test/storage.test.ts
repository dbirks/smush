import { afterEach, describe, expect, it } from "vitest";
import { existsSync, readFileSync } from "node:fs";
import { storage } from "../src/index.ts";
import { defaultResultFor, type MockHost } from "./mockHost.ts";
import { repoPath, settled, setup } from "./helper.ts";

let host: MockHost | undefined;
afterEach(() => {
  host?.dispose();
  host = undefined;
});

describe("storage (K-01)", () => {
  it("posts storage.get and returns the stored value", async () => {
    host = setup({ results: { "storage.get": { found: true, value: 42 } } });
    await expect(storage.get<number>("counter")).resolves.toBe(42);
    expect(host.lastRequest()).toMatchObject({ v: 1, method: "storage.get", methodVersion: 1, args: { key: "counter" } });
  });

  it("maps a not-found result to undefined", async () => {
    host = setup({ results: { "storage.get": { found: false } } });
    await expect(storage.get("absent-key")).resolves.toBeUndefined();
  });

  it("maps found:false with a stale value to undefined", async () => {
    host = setup({ results: { "storage.get": { found: false, value: null } } });
    await expect(storage.get("absent-key")).resolves.toBeUndefined();
  });

  it("keeps a stored null as null", async () => {
    host = setup({ results: { "storage.get": { found: true, value: null } } });
    await expect(storage.get("null-key")).resolves.toBeNull();
  });

  it("set / delete / keys / transaction post registry-shaped args", async () => {
    host = setup();
    await storage.set("entries:v1", { count: 3 });
    expect(host.lastRequest().args).toEqual({ key: "entries:v1", value: { count: 3 } });
    await storage.remove("entries:v1");
    expect(host.lastRequest()).toMatchObject({ method: "storage.delete", args: { key: "entries:v1" } });
    await storage.keys("entries");
    expect(host.lastRequest().args).toEqual({ prefix: "entries" });
    const ops = [{ op: "set" as const, key: "a:1", value: 1 }, { op: "delete" as const, key: "a:0" }];
    await storage.transaction(ops);
    expect(host.lastRequest().args).toEqual({ ops });
    expect(host.lastRequest().args.ops).not.toBe(ops); // deep-copied for the wire
  });

  it("golden: matches protocol/fixtures/bridge/request-storage-get.json modulo requestId", async () => {
    const fixturePath = repoPath("protocol", "fixtures", "bridge", "request-storage-get.json");
    if (!existsSync(fixturePath)) return; // fixture owned by another worker
    const { requestId: _fixtureId, ...fixture } = JSON.parse(readFileSync(fixturePath, "utf8")) as Record<string, unknown>;
    host = setup();
    await storage.get(String((fixture.args as Record<string, unknown>).key));
    const { requestId: _sent, ...sent } = host.lastRequest() as unknown as Record<string, unknown>;
    expect(sent).toEqual(fixture);
  });

  it("resolves the default host result shape", async () => {
    host = setup();
    await expect(storage.get("entries:v1")).resolves.toEqual((defaultResultFor("storage.get") as { value: unknown }).value);
    await settled();
  });
});
