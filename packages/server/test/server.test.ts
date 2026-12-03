import { afterEach, describe, expect, it, vi } from "vitest";
import { context, HttpError, json, router } from "../src/index.js";

const req = { method: "GET", path: "/notes/a%20b?x=1", headers: {}, requestId: "r1" };
afterEach(() => { delete (globalThis as unknown as { smush?: unknown }).smush; });
describe("backend SDK", () => {
  it("forwards all sandbox capabilities and identity", async () => {
    const db = { get: vi.fn(async () => 3), set: vi.fn(async () => {}), delete: vi.fn(async () => {}), list: vi.fn(async () => ["a"]) };
    const log = vi.fn(); (globalThis as unknown as { smush: unknown }).smush = { db, log };
    const ctx = context({ appId: "app", deviceId: "device", generation: 2 });
    expect(await ctx.db.get("a")).toBe(3); await ctx.db.set("a", 3); await ctx.db.delete("a"); expect(await ctx.db.list("a", 5)).toEqual(["a"]); ctx.log("info", "hello");
    expect(db.set).toHaveBeenCalledWith("a", 3); expect(db.delete).toHaveBeenCalledWith("a"); expect(db.list).toHaveBeenCalledWith("a", 5); expect(log).toHaveBeenCalledWith("info", "hello"); expect(ctx.generation).toBe(2);
  });
  it("matches methods and decoded parameters and maps HttpError", async () => {
    const ctx = {} as ReturnType<typeof context>; const r = router();
    r.on("get", "/notes/:id", async (_req, _ctx, params) => json(200, params));
    r.on("POST", "/notes", async () => { throw new HttpError(409, "conflict"); });
    r.on("GET", "/fail", async () => { throw new Error("unexpected"); });
    expect(await r.handle(req, ctx)).toEqual(json(200, { id: "a b" }));
    expect(await r.handle({ ...req, method: "POST", path: "/notes" }, ctx)).toEqual(json(409, { error: "conflict" }));
    expect((await r.handle({ ...req, path: "/notes/%xx" }, ctx)).status).toBe(404);
    expect((await r.handle({ ...req, method: "DELETE" }, ctx)).status).toBe(404);
    await expect(r.handle({ ...req, path: "/fail" }, ctx)).rejects.toThrow("unexpected");
  });
});
