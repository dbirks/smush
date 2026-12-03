import { afterEach, describe, expect, it, vi } from "vitest";
import { HttpError, context, json, methodNotAllowed, notFound, router } from "../src/index.js";
import type { BackendContext, BackendRequest } from "../src/index.js";

interface Sandbox {
  get: ReturnType<typeof vi.fn>;
  set: ReturnType<typeof vi.fn>;
  del: ReturnType<typeof vi.fn>;
  list: ReturnType<typeof vi.fn>;
  log: ReturnType<typeof vi.fn>;
}

function installSandbox(): Sandbox {
  const sandbox: Sandbox = {
    get: vi.fn(async () => ({ from: "host" })),
    set: vi.fn(async () => undefined),
    del: vi.fn(async () => undefined),
    list: vi.fn(async () => ["a/1", "a/2"]),
    log: vi.fn(),
  };
  (globalThis as unknown as { smush: unknown }).smush = {
    db: { get: sandbox.get, set: sandbox.set, delete: sandbox.del, list: sandbox.list },
    log: sandbox.log,
  };
  return sandbox;
}

const req = (overrides: Partial<BackendRequest> = {}): BackendRequest => ({
  method: "GET",
  path: "/notes",
  headers: {},
  requestId: "r1",
  ...overrides,
});

const ctx = {} as BackendContext;

afterEach(() => {
  delete (globalThis as unknown as { smush?: unknown }).smush;
});

describe("context (sandbox capability facade)", () => {
  it("binds identity and forwards every db call and log line to the sandbox", async () => {
    const sandbox = installSandbox();
    const bound = context({ appId: "app.one", deviceId: "dev-1", generation: 7 });
    expect(bound).toMatchObject({ appId: "app.one", deviceId: "dev-1", generation: 7 });
    expect(await bound.db.get("k")).toEqual({ from: "host" });
    await bound.db.set("k", { a: 1 });
    await bound.db.delete("k");
    expect(await bound.db.list("p/", 10)).toEqual(["a/1", "a/2"]);
    bound.log("warn", "careful");
    expect(sandbox.get).toHaveBeenCalledWith("k");
    expect(sandbox.set).toHaveBeenCalledWith("k", { a: 1 });
    expect(sandbox.del).toHaveBeenCalledWith("k");
    expect(sandbox.list).toHaveBeenCalledWith("p/", 10);
    expect(sandbox.log).toHaveBeenCalledWith("warn", "careful");
  });

  it("stringifies non-string keys so a handler cannot smuggle objects into the key namespace", async () => {
    const sandbox = installSandbox();
    const bound = context({ appId: "a", deviceId: "d", generation: 1 });
    await bound.db.get(42 as unknown as string);
    await bound.db.delete(null as unknown as string);
    bound.log(5 as unknown as string, { nested: true } as unknown as string);
    expect(sandbox.get).toHaveBeenCalledWith("42");
    expect(sandbox.del).toHaveBeenCalledWith("null");
    expect(sandbox.log).toHaveBeenCalledWith("5", "[object Object]");
  });

  it("propagates sandbox rejections untouched", async () => {
    installSandbox().get.mockRejectedValueOnce(new Error("disk full"));
    const bound = context({ appId: "a", deviceId: "d", generation: 1 });
    await expect(bound.db.get("k")).rejects.toThrow("disk full");
  });

  it("refuses to build a context outside a backend sandbox", () => {
    expect(() => context({ appId: "a", deviceId: "d", generation: 1 })).toThrow(/globalThis\.smush is not installed/);
    (globalThis as unknown as { smush: unknown }).smush = { db: {}, log: 3 };
    expect(() => context({ appId: "a", deviceId: "d", generation: 1 })).toThrow(/globalThis\.smush is not installed/);
  });
});

describe("json / notFound / methodNotAllowed", () => {
  it("builds JSON responses with the content type set and the body untouched", () => {
    expect(json(201, { ok: true })).toEqual({ status: 201, headers: { "content-type": "application/json" }, body: { ok: true } });
    expect(json(204, undefined)).toEqual({ status: 204, headers: { "content-type": "application/json" }, body: undefined });
    expect(notFound()).toEqual({ status: 404, headers: { "content-type": "application/json" }, body: { error: "Not found" } });
  });

  it("lists allowed methods once, sorted, in the Allow header", () => {
    const response = methodNotAllowed(["POST", "GET", "post"]);
    expect(response.status).toBe(405);
    expect(response.headers?.["allow"]).toBe("GET, POST");
    expect(response.headers?.["content-type"]).toBe("application/json");
    expect(response.body).toEqual({ error: "Method not allowed" });
  });
});

describe("HttpError", () => {
  it("carries status, message and optional details as an Error subclass", () => {
    const err = new HttpError(409, "conflict");
    expect(err).toBeInstanceOf(Error);
    expect(err.name).toBe("HttpError");
    expect(err.status).toBe(409);
    expect(err.message).toBe("conflict");
    expect(err.details).toBeUndefined();
    const detailed = new HttpError(400, "bad", { field: "title" });
    expect(detailed.details).toEqual({ field: "title" });
    expect(String(detailed)).toContain("bad");
  });
});

describe("router", () => {
  it("matches literal paths and honours method case", async () => {
    const r = router();
    r.on("get", "/health", async () => json(200, { ok: true }));
    expect(await r.handle(req({ path: "/health" }), ctx)).toEqual(json(200, { ok: true }));
    expect(await r.handle(req({ method: "GET", path: "/health" }), ctx)).toEqual(json(200, { ok: true }));
  });

  it("decodes :params, strips query strings and fragments, and fills multiple params", async () => {
    const r = router();
    const seen: Record<string, string>[] = [];
    r.on("GET", "/apps/:appId/deployments/:deploymentId", async (_req, _ctx, params) => {
      seen.push(params);
      return json(200, params);
    });
    const response = await r.handle(req({ path: "/apps/app%20one/deployments/d%2F1?include=steps#frag" }), ctx);
    expect(response.status).toBe(200);
    expect(response.body).toEqual({ appId: "app one", deploymentId: "d/1" });
    expect(seen).toEqual([{ appId: "app one", deploymentId: "d/1" }]);
  });

  it("does not match a different segment count or a different literal", async () => {
    const r = router();
    r.on("GET", "/notes/:id", async (_req, _ctx, params) => json(200, params));
    expect((await r.handle(req({ path: "/notes" }), ctx)).status).toBe(404);
    expect((await r.handle(req({ path: "/notes/1/2" }), ctx)).status).toBe(404);
    expect((await r.handle(req({ path: "/labels/1" }), ctx)).status).toBe(404);
  });

  it("answers 405 with Allow when the path exists but the method does not", async () => {
    const r = router();
    r.on("GET", "/notes/:id", async (_req, _ctx, params) => json(200, params));
    r.on("DELETE", "/notes/:id", async (_req, _ctx, params) => json(200, params));
    const response = await r.handle(req({ method: "PUT", path: "/notes/7" }), ctx);
    expect(response.status).toBe(405);
    expect(response.headers?.["allow"]).toBe("DELETE, GET");
    expect(response.body).toEqual({ error: "Method not allowed" });
    expect(r.allows("/notes/7")).toEqual(["DELETE", "GET"]);
    expect(r.allows("/nothing")).toEqual([]);
  });

  it("gives the first registered route that matches both method and path", async () => {
    const r = router();
    r.on("GET", "/x", async () => json(200, "first"));
    r.on("GET", "/x", async () => json(200, "second"));
    expect(await r.handle(req({ path: "/x" }), ctx)).toEqual(json(200, "first"));
  });

  it("treats a malformed percent-encoded param as no match, in registration order", async () => {
    const r = router();
    r.on("GET", "/notes/:id", async (_req, _ctx, params) => json(200, params));
    r.on("GET", "/notes/latest", async () => json(200, "literal"));
    // `%zz` cannot be decoded, so no route matches and nothing is handed to a handler.
    expect((await r.handle(req({ path: "/notes/%zz" }), ctx)).status).toBe(404);
    // Routes are tried in registration order, so the earlier `:id` route wins.
    expect(await r.handle(req({ path: "/notes/latest" }), ctx)).toEqual(json(200, { id: "latest" }));
    const literalFirst = router();
    literalFirst.on("GET", "/notes/latest", async () => json(200, "literal"));
    literalFirst.on("GET", "/notes/:id", async (_req, _ctx, params) => json(200, params));
    expect(await literalFirst.handle(req({ path: "/notes/latest" }), ctx)).toEqual(json(200, "literal"));
    expect(await literalFirst.handle(req({ path: "/notes/7" }), ctx)).toEqual(json(200, { id: "7" }));
  });

  it("maps HttpError to a JSON problem and bubbles any other throw to the host", async () => {
    const r = router();
    r.on("POST", "/notes", async () => {
      throw new HttpError(409, "title taken", { field: "title" });
    });
    r.on("POST", "/boom", async () => {
      throw new Error("unexpected");
    });
    const conflict = await r.handle(req({ method: "POST", path: "/notes" }), ctx);
    expect(conflict.status).toBe(409);
    expect(conflict.body).toEqual({ error: "title taken", details: { field: "title" } });
    await expect(r.handle(req({ method: "POST", path: "/boom" }), ctx)).rejects.toThrow("unexpected");
  });

  it("passes the request, the context and an empty params object to a literal handler", async () => {
    const r = router();
    const handler = vi.fn(async (_req: BackendRequest, _ctx: BackendContext, params: Record<string, string>) => json(200, params));
    r.on("GET", "/health", handler);
    const request = req({ path: "/health?probe=1", headers: { "x-trace": "t" } });
    await r.handle(request, ctx);
    expect(handler).toHaveBeenCalledWith(request, ctx, {});
  });

  it("rejects malformed registrations", () => {
    const r = router();
    expect(() => r.on("", "/x", async () => json(200, {}))).toThrow(TypeError);
    expect(() => r.on("GET", "x", async () => json(200, {}))).toThrow(/must start with "/);
    expect(() => r.on("GET", "/x", undefined as never)).toThrow(/handler must be a function/);
  });
});
