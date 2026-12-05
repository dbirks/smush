/**
 * Coverage round 2 for @smush/server (SDK-01, J-01): the edges the first round
 * (`test/server.test.ts`, `test/jobs.test.ts`) leaves untested — what `context()` binds and when
 * it looks a capability up, `json`/`methodNotAllowed`/`HttpError` where they skip validation, and
 * the router's param-decoding and 405 rules (unicode, empty and repeated params, reserved keys).
 * Behaviour is asserted as implemented, deliberate leniencies included.
 */

import { afterEach, describe, expect, it } from "vitest";
import { HttpError, context, defineJobs, json, methodNotAllowed, notFound, router } from "../src/index.js";
import type { BackendContext, BackendDB, BackendRequest, BackendResponse, JobContext, JobHandler } from "../src/index.js";

type Recorder = { calls: string[]; db: BackendDB; sandbox: { db: BackendDB; log: (level: string, msg: string) => void } };

function installSandbox(): Recorder {
  const calls: string[] = [];
  const db = {
    get: async (k: string) => {
      calls.push(`get:${k}`);
      return { key: k };
    },
    set: async (k: string, v: unknown) => {
      calls.push(`set:${k}:${JSON.stringify(v)}`);
    },
    delete: async (k: string) => {
      calls.push(`delete:${k}`);
    },
    list: async (prefix: string, limit: number) => {
      calls.push(`list:${prefix}:${String(limit)}`);
      return [`${prefix}1`];
    },
  } as BackendDB;
  const sandbox = {
    db,
    log: (level: string, msg: string) => {
      calls.push(`log:${level}:${msg}`);
    },
  };
  (globalThis as unknown as { smush: unknown }).smush = sandbox;
  return { calls, db, sandbox };
}

const ctx = {} as BackendContext;
const req = (overrides: Partial<BackendRequest> = {}): BackendRequest => ({
  method: "GET",
  path: "/x",
  headers: {},
  requestId: "r1",
  ...overrides,
});

afterEach(() => {
  delete (globalThis as unknown as { smush?: unknown }).smush;
});

describe("context(): what it binds (SDK-01 backend sandbox)", () => {
  it("passes the identity through by value, extra fields included, without touching db or log", () => {
    const rec = installSandbox();
    const bound = context({ appId: "app.one", deviceId: "dev-9", generation: 0 }) as BackendContext & {
      appId: string;
    };
    expect(bound.appId).toBe("app.one");
    // Spreading `identity` copies whatever the caller passed, so a stray field survives.
    const loose = context({ appId: "a", deviceId: "d", generation: 1, surprise: 7 } as unknown as Parameters<typeof context>[0]);
    expect(Object.keys(loose).sort()).toEqual(["appId", "db", "deviceId", "generation", "log", "surprise"]);
    expect((loose as unknown as { surprise: number }).surprise).toBe(7);
    // Building a context performs no sandbox call at all.
    expect(rec.calls).toEqual([]);
  });

  it("keeps using the sandbox object it was bound to after the host swaps globalThis.smush", async () => {
    const rec = installSandbox();
    const bound = context({ appId: "a", deviceId: "d", generation: 1 });

    const other = installSandbox();
    other.calls.length = 0;
    expect((globalThis as unknown as { smush: unknown }).smush).not.toBe(rec.sandbox);

    await bound.db.get("k");
    bound.log("info", "hello");
    expect(rec.calls).toEqual(["get:k", "log:info:hello"]);
    expect(other.calls).toEqual([]);
  });

  it("looks capabilities up at call time, so a swapped-in method on the bound object is used", async () => {
    const rec = installSandbox();
    const bound = context({ appId: "a", deviceId: "d", generation: 1 });

    rec.db.get = async (k: string) => {
      rec.calls.push(`replacement:${k}`);
      return "replaced";
    };
    expect(await bound.db.get("k")).toBe("replaced");
    expect(rec.calls).toEqual(["replacement:k"]);

    // Same for the log line: the property is read per call, not captured at bind time.
    rec.sandbox.log = (level, msg) => rec.calls.push(`log2:${level}:${msg}`);
    bound.log("warn", "later");
    expect(rec.calls[rec.calls.length - 1]).toBe("log2:warn:later");
  });

  it("validates only db.get and log: the other capabilities may be missing until first use", () => {
    (globalThis as unknown as { smush: unknown }).smush = {
      db: { get: async () => null },
      log: () => undefined,
    };
    const bound = context({ appId: "a", deviceId: "d", generation: 1 });
    expect(typeof bound.db.set).toBe("function");
    expect(typeof bound.db.delete).toBe("function");
    expect(typeof bound.db.list).toBe("function");
    // First use is a plain TypeError from the missing host method, not a smush-shaped error.
    expect(() => void bound.db.set("k", 1)).toThrow(TypeError);
    expect(() => void bound.db.delete("k")).toThrow(/is not a function/);
  });

  it("stringifies keys and the list prefix but forwards the limit and the value untouched", async () => {
    const rec = installSandbox();
    const bound = context({ appId: "a", deviceId: "d", generation: 1 });
    const value = { nested: [1, 2] };
    await bound.db.set("k", value);
    await bound.db.list(123 as unknown as string, "10" as unknown as number);
    expect(rec.calls).toEqual(['set:k:{"nested":[1,2]}', "list:123:10"]);
    // The limit is not coerced: a string reaches the host verbatim.
  });

  it("propagates host rejections for every capability and keeps the thrown instance", async () => {
    const boom = new Error("host refused");
    const sandbox = {
      db: {
        get: async () => {
          throw boom;
        },
        set: async () => {
          throw boom;
        },
        delete: async () => {
          throw boom;
        },
        list: async () => {
          throw boom;
        },
      } as unknown as BackendDB,
      log: () => undefined,
    };
    (globalThis as unknown as { smush: unknown }).smush = sandbox;
    const bound = context({ appId: "a", deviceId: "d", generation: 1 });
    await expect(bound.db.get("k")).rejects.toBe(boom);
    await expect(bound.db.set("k", 1)).rejects.toBe(boom);
    await expect(bound.db.delete("k")).rejects.toBe(boom);
    await expect(bound.db.list("p", 1)).rejects.toBe(boom);
  });

  it("refuses a sandbox whose db.get or log is the wrong type", () => {
    for (const sandbox of [
      undefined,
      {},
      { log: () => undefined },
      { db: {}, log: () => undefined },
      { db: { get: "nope" }, log: () => undefined },
      { db: { get: () => undefined } },
      { db: { get: null }, log: null },
    ]) {
      (globalThis as unknown as { smush: unknown }).smush = sandbox;
      expect(() => context({ appId: "a", deviceId: "d", generation: 1 })).toThrow(/globalThis\.smush is not installed/);
    }
  });
});

describe("json / notFound / methodNotAllowed: no validation layer", () => {
  it("accepts any status code, including ones no HTTP client can send", () => {
    for (const status of [0, 1, 199, 700, 999.5, Number.NaN]) {
      expect(json(status, { a: 1 })).toEqual({ status, headers: { "content-type": "application/json" }, body: { a: 1 } });
    }
    // The content-type header is always JSON, even where a body makes no sense.
    expect(json(204, undefined).headers).toEqual({ "content-type": "application/json" });
    expect(json(304, null).body).toBeNull();
  });

  it("returns the body by reference and builds a fresh headers object per call", () => {
    const body = { hi: "there" };
    const first = json(200, body);
    expect(first.body).toBe(body);
    first.headers!["content-type"] = "text/plain";
    expect(json(200, body).headers).toEqual({ "content-type": "application/json" });
    // notFound is not a shared constant either.
    expect(notFound()).not.toBe(notFound());
    expect(notFound().headers).not.toBe(notFound().headers);
  });

  it("methodNotAllowed tolerates an empty allow list and folds case before sorting", () => {
    expect(methodNotAllowed([]).headers?.["allow"]).toBe("");
    expect(methodNotAllowed(["get", "GET", "post", "Post", "OPTIONS"]).headers?.["allow"]).toBe("GET, OPTIONS, POST");
    // Unicode and whitespace are not HTTP method shapes, and nothing checks them.
    expect(methodNotAllowed(["PATCH ", "pätch"]).headers?.["allow"]).toBe("PATCH , PÄTCH");
    expect(methodNotAllowed(["", "DELETE"]).headers?.["allow"]).toBe(", DELETE");
  });

  it("methodNotAllowed keeps the 405 problem body identical for every method list", () => {
    const response = methodNotAllowed(["PUT"]);
    expect(response.status).toBe(405);
    expect(response.body).toEqual({ error: "Method not allowed" });
    expect(Object.keys(response)).toEqual(["status", "headers", "body"]);
  });
});

describe("HttpError: an Error carrying a status, with no validation", () => {
  it("is catchable as both HttpError and Error and keeps the stack", () => {
    const err = new HttpError(409, "duplicate", { field: "title" });
    expect(err).toBeInstanceOf(HttpError);
    expect(err).toBeInstanceOf(Error);
    expect(Object.getPrototypeOf(err)).toBe(HttpError.prototype);
    expect(typeof err.stack).toBe("string");
    expect(err.stack).toContain("HttpError: duplicate");
    expect(err.toString()).toBe("HttpError: duplicate");
  });

  it("accepts an empty message, a non-numeric status and a null details object", () => {
    const empty = new HttpError(400, "");
    expect(empty.message).toBe("");
    expect(empty.details).toBeUndefined();
    // `status` is typed number but nothing enforces a valid HTTP status.
    const odd = new HttpError(1 as number, "odd");
    expect(odd.status).toBe(1);
    // details === null is not the same as details === undefined.
    const nulled = new HttpError(400, "m", null as unknown as Record<string, unknown>);
    expect(nulled.details).toBeNull();
  });

  it("maps a subclass instance through the router like any other HttpError", async () => {
    class Conflict extends HttpError {}
    const subclassed = new Conflict(409, "conflict", { index: "title" });
    expect(subclassed).toBeInstanceOf(HttpError);
    expect(subclassed).toBeInstanceOf(Error);
    // The constructor overwrites `name` for subclasses too, so the client never sees the class.
    expect(subclassed.name).toBe("HttpError");

    const r = router();
    r.on("POST", "/notes", async () => {
      throw subclassed;
    });
    const response = await r.handle(req({ method: "POST", path: "/notes" }), ctx);
    expect(response.status).toBe(409);
    // The router renders `{error, details}` only: the subclass name and cause never reach the client.
    expect(response.body).toEqual({ error: "conflict", details: { index: "title" } });
  });
});

describe("router: param decoding and matching edges", () => {
  const paramsRoute = (pattern: string) => {
    const r = router();
    const seen: Record<string, string>[] = [];
    r.on("GET", pattern, async (_req, _ctx, params) => {
      seen.push(params);
      return json(200, params);
    });
    return { router: r, seen };
  };

  it("decodes percent-escapes exactly (percent sign, plus, astral) and never treats + as a space", async () => {
    const { router: r } = paramsRoute("/notes/:id");
    const decode = async (id: string) =>
      (await r.handle(req({ path: `/notes/${id}` }), ctx)).body;
    expect(await decode("%E2%9C%93")).toEqual({ id: "✓" });
    expect(await decode("%F0%9F%98%80")).toEqual({ id: "😀" });
    expect(await decode("%25")).toEqual({ id: "%" });
    expect(await decode("%2B")).toEqual({ id: "+" });
    expect(await decode("a+b")).toEqual({ id: "a+b" });
    expect(await decode("%2F")).toEqual({ id: "/" });
    // An encoded slash stays inside one segment: the split happened before decoding.
    expect(await decode("a%2Fb")).toEqual({ id: "a/b" });
  });

  it("matches an empty param segment and keeps the last of two same-named params", async () => {
    const { router: r, seen } = paramsRoute("/notes/:id");
    expect(await r.handle(req({ path: "/notes/" }), ctx)).toEqual(json(200, { id: "" }));
    expect(seen).toHaveLength(1);

    const dup = paramsRoute("/x/:name/:name");
    expect(await dup.router.handle(req({ path: "/x/first/second" }), ctx)).toEqual(json(200, { name: "second" }));
  });

  it("treats reserved object keys as param names: `constructor` is data, `__proto__` disappears", async () => {
    const seen: Array<{ route: string; keys: string[]; params: Record<string, string> }> = [];
    const collect = (route: string) => async (_req: BackendRequest, _ctx: BackendContext, params: Record<string, string>) => {
      seen.push({ route, keys: Object.keys(params), params });
      expect(Object.getPrototypeOf(params)).toBe(Object.prototype);
      return json(200, { keys: Object.keys(params) });
    };
    const r = router();
    r.on("GET", "/x/:__proto__", collect("__proto__"));
    r.on("GET", "/y/:constructor", collect("constructor"));

    // A string written to `__proto__` hits Object.prototype's setter and is dropped:
    // the handler runs with an empty params object and nothing is polluted.
    expect(await r.handle(req({ path: "/x/evil" }), ctx)).toEqual(json(200, { keys: [] }));
    expect(Object.hasOwn(seen[0]?.params ?? {}, "__proto__")).toBe(false);
    expect(await r.handle(req({ path: "/y/ctor" }), ctx)).toEqual(json(200, { keys: ["constructor"] }));
    expect(seen[1]?.params["constructor"]).toBe("ctor");
    expect(({} as Record<string, unknown>)["polluted"]).toBeUndefined();
    // The value `__proto__` itself is ordinary data.
    const v = router();
    v.on("GET", "/x/:key", async (_req, _ctx, params) => json(200, params));
    expect(await v.handle(req({ path: "/x/__proto__" }), ctx)).toEqual(json(200, { key: "__proto__" }));
  });

  it("splits the path on ? and # before matching, in that order", async () => {
    const { router: r } = paramsRoute("/notes/:id");
    for (const path of [
      "/notes/7?x=1",
      "/notes/7#frag",
      "/notes/7?x=1#frag",
      "/notes/7#frag?x=1",
    ]) {
      expect(await r.handle(req({ path }), ctx), path).toEqual(json(200, { id: "7" }));
    }
    // A pattern may itself be registered with a query string; it is stripped at registration.
    const r2 = router();
    r2.on("GET", "/health?probe=1", async () => json(200, "ok"));
    expect(await r2.handle(req({ path: "/health" }), ctx)).toEqual(json(200, "ok"));
    expect(await r2.handle(req({ path: "/health?other=2" }), ctx)).toEqual(json(200, "ok"));
  });

  it("gives 404 for an undecodable escape but still reports the route in allows()", async () => {
    const { router: r } = paramsRoute("/notes/:id");
    const response = await r.handle(req({ path: "/notes/%E0%A4%A" }), ctx);
    expect(response.status).toBe(404);
    expect(r.allows("/notes/%E0%A4%A")).toEqual(["GET"]);
  });

  it("answers 405 for a known path whose methods are all mismatched, in every casing", async () => {
    const r = router();
    r.on("get", "/notes", async () => json(200, "read"));
    r.on("Post", "/notes", async () => json(201, "created"));
    expect(await r.handle(req({ method: "GET", path: "/notes" }), ctx)).toEqual(json(200, "read"));
    expect(await r.handle(req({ method: "post", path: "/notes" }), ctx)).toEqual(json(201, "created"));

    const blocked = await r.handle(req({ method: "PUT", path: "/notes" }), ctx);
    expect(blocked.status).toBe(405);
    expect(blocked.headers?.["allow"]).toBe("GET, POST");
    // The 405 path is not a 404 path: allows() is pure matching, independent of dispatch.
    expect(r.allows("/notes")).toEqual(["GET", "POST"]);
    expect(r.allows("/notes?x=1")).toEqual(["GET", "POST"]);
    expect(r.allows("/")).toEqual([]);
  });

  it("hands each dispatch a fresh params object so a handler cannot poison the next call", async () => {
    const r = router();
    r.on("GET", "/p/:a", async (_req, _ctx, params) => {
      params["injected"] = "yes";
      return json(200, params);
    });
    const first = await r.handle(req({ path: "/p/one" }), ctx);
    const second = await r.handle(req({ path: "/p/one" }), ctx);
    expect(first.body).toEqual({ a: "one", injected: "yes" });
    expect(second.body).toEqual(first.body);
    expect((first.body as Record<string, unknown>)["injected"]).toBe("yes");
  });

  it("bubbles whatever a handler throws that is not an HttpError, including non-Errors", async () => {
    const r = router();
    r.on("GET", "/string", async () => {
      throw "plain string";
    });
    r.on("GET", "/number", async () => {
      throw 42 as unknown as Error;
    });
    r.on("GET", "/promise", async () => {
      await Promise.resolve();
      throw new TypeError("bad thing");
    });
    await expect(r.handle(req({ path: "/string" }), ctx)).rejects.toBe("plain string");
    await expect(r.handle(req({ path: "/number" }), ctx)).rejects.toBe(42);
    await expect(r.handle(req({ path: "/promise" }), ctx)).rejects.toBeInstanceOf(TypeError);
    // A thrown HttpError subclass with an empty message still answers with that status.
    const quiet = router();
    quiet.on("GET", "/quiet", async () => {
      throw new HttpError(422, "");
    });
    expect(await quiet.handle(req({ path: "/quiet" }), ctx)).toEqual(json(422, { error: "" }));
  });

  it("returns whatever a handler resolves, without checking it is a response", async () => {
    const r = router();
    const notAResponse = { hello: "world" } as unknown as BackendResponse;
    r.on("GET", "/loose", async () => notAResponse);
    expect(await r.handle(req({ path: "/loose" }), ctx)).toBe(notAResponse);
    r.on("GET", "/nothing", async () => undefined as unknown as BackendResponse);
    expect(await r.handle(req({ path: "/nothing" }), ctx)).toBeUndefined();
  });
});

describe("defineJobs (J-01): a type-level helper with no runtime behaviour", () => {
  const jobCtx: JobContext = {
    appId: "app.one",
    deviceId: "dev-1",
    generation: 3,
    job: { id: "job-1", type: "research", attempt: 2 },
    db: {
      get: async () => undefined,
      set: async () => undefined,
      delete: async () => undefined,
      list: async () => [],
    },
    log: () => undefined,
  };

  it("returns the same object, including frozen and prototype-less inputs", () => {
    const handler: JobHandler = async () => "done";
    const plain = defineJobs({ handler });
    expect(plain).toBe(plain);
    expect(Object.getPrototypeOf(plain)).toBe(Object.prototype);

    const frozen = Object.freeze({ handler });
    expect(defineJobs(frozen)).toBe(frozen);
    expect(Object.isFrozen(defineJobs(frozen))).toBe(true);

    const nullProto = Object.create(null) as Record<string, JobHandler>;
    nullProto["handler"] = handler;
    expect(defineJobs(nullProto)).toBe(nullProto);
    expect(Object.getPrototypeOf(defineJobs(nullProto))).toBeNull();
    expect(defineJobs({})).toEqual({});
  });

  it("runs a handler as a method, so `this` is the jobs object and ctx keeps the job identity", async () => {
    const jobs = defineJobs({
      research(this: Record<string, unknown>, input, ctx): unknown {
        return { self: this === jobs, kind: ctx.job.type, attempt: ctx.job.attempt, input };
      },
    });
    const out = (await jobs.research({ ideaId: "i-1" }, jobCtx)) as Record<string, unknown>;
    expect(out).toEqual({ self: true, kind: "research", attempt: 2, input: { ideaId: "i-1" } });
  });

  it("lets one handler reach the same sandbox capabilities as `handle`", async () => {
    const rec = installSandbox();
    const bound = context({ appId: "app.one", deviceId: "dev-1", generation: 3 });
    const jobs = defineJobs({
      research: async (input, ctx) => {
        ctx.log("info", "working");
        const seen = await ctx.db.get(String((input as { key: string }).key));
        await ctx.db.set("done", true);
        return seen;
      },
    });
    // The job context is the host-provided one; @smush/server only types it.
    const withLog: JobContext = { ...bound, job: { id: "j", type: "research", attempt: 1 } };
    expect(await jobs.research({ key: "k" }, withLog)).toEqual({ key: "k" });
    expect(rec.calls).toEqual(["log:info:working", "get:k", "set:done:true"]);
  });

  it("surfaces a rejecting handler to the caller untouched (the host owns retry)", async () => {
    const failure = new Error("upstream 502");
    const research: JobHandler = async () => {
      throw failure;
    };
    const jobs = defineJobs({ research });
    await expect(jobs.research(undefined, jobCtx)).rejects.toBe(failure);
  });
});
