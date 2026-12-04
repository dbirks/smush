import { afterEach, describe, expect, it, vi } from "vitest";
import { SmushApiError, clientMethods, createClient, pageQuery } from "../src/index.js";
import type { Page } from "../src/index.js";

const TOKEN = "smush_adm_fake_token_never_print_this";

interface Call {
  url: string;
  method: string;
  headers: Record<string, string>;
  body: string | undefined;
}

/** A fetch stub that records calls and answers with one canned response for everything. */
function stubFetch(response: { status?: number; body?: unknown; text?: string; headers?: Record<string, string> } = {}) {
  const calls: Call[] = [];
  const fetchImpl = vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
    const headers = new Headers(init?.headers);
    calls.push({
      url: String(input),
      method: String(init?.method ?? "GET"),
      headers: Object.fromEntries(headers.entries()),
      body: init?.body === undefined ? undefined : String(init.body),
    });
    const status = response.status ?? 200;
    const text = response.text ?? (response.body === undefined ? "" : JSON.stringify(response.body));
    return new Response(status === 204 || status === 304 ? null : text, {
      status,
      headers: { "content-type": "application/json", ...(response.headers ?? {}) },
    });
  }) as unknown as typeof fetch;
  return { calls, fetchImpl };
}

const client = (fetchImpl: typeof fetch) => createClient({ server: "https://smush.invalid/", token: TOKEN, fetchImpl });

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("createClient request shape", () => {
  it("rejects an unusable configuration before any request", () => {
    expect(() => createClient({ server: "", token: TOKEN })).toThrow(TypeError);
    expect(() => createClient({ server: "https://smush.invalid", token: "" })).toThrow(TypeError);
  });

  it("posts every documented route with its method, path and body", async () => {
    const { calls, fetchImpl } = stubFetch({ body: { items: [], nextCursor: null } });
    const c = client(fetchImpl);
    const body = { name: "sample app" };
    const id = "a/b";
    const jobId = "job/1";
    await c.listApps();
    await c.createApp(body);
    await c.listGenerations(id);
    await c.listDeployments(id);
    await c.createDeployment(id, body);
    await c.listDevices();
    await c.revokeDevice(id);
    await c.approvePhrase(body);
    await c.listJobs(id);
    await c.createJob(id, body);
    await c.getJob(id, jobId);
    await c.cancelJob(id, jobId);
    await c.inspectPermissions(id);
    await c.listCapabilities();
    await c.getCapability("db.query");
    await c.createPreviewSession(body);
    await c.getPreviewSession(id);
    await c.closePreviewSession(id);
    await c.previewCommand(id, body);
    expect(calls.map((call) => `${call.method} ${call.url}`)).toEqual([
      "GET https://smush.invalid/api/v1/apps",
      "POST https://smush.invalid/api/v1/apps",
      "GET https://smush.invalid/api/v1/apps/a%2Fb/generations",
      "GET https://smush.invalid/api/v1/apps/a%2Fb/deployments",
      "POST https://smush.invalid/api/v1/apps/a%2Fb/deployments",
      "GET https://smush.invalid/api/v1/devices",
      "POST https://smush.invalid/api/v1/devices/a%2Fb/revoke",
      "POST https://smush.invalid/api/v1/enrollments/approve-phrase",
      "GET https://smush.invalid/api/v1/apps/a%2Fb/jobs",
      "POST https://smush.invalid/api/v1/apps/a%2Fb/jobs",
      "GET https://smush.invalid/api/v1/jobs/job%2F1?app=a%2Fb",
      "POST https://smush.invalid/api/v1/jobs/job%2F1/cancel?app=a%2Fb",
      "GET https://smush.invalid/api/v1/apps/a%2Fb/permissions",
      "GET https://smush.invalid/api/v1/sdk/capabilities",
      "GET https://smush.invalid/api/v1/sdk/capabilities/db.query",
      "POST https://smush.invalid/api/v1/preview/sessions",
      "GET https://smush.invalid/api/v1/preview/sessions/a%2Fb",
      "POST https://smush.invalid/api/v1/preview/sessions/a%2Fb/close",
      "POST https://smush.invalid/api/v1/preview/sessions/a%2Fb/commands",
    ]);
    expect(calls).toHaveLength(clientMethods.length);
  });

  it("sends the bearer token and JSON headers only where a body belongs", async () => {
    const { calls, fetchImpl } = stubFetch({ body: { items: [], nextCursor: null } });
    const c = client(fetchImpl);
    await c.listApps();
    await c.createApp({ a: 1 });
    await c.revokeDevice("dev-1");
    const [get, post, revoke] = calls;
    expect(get?.headers["authorization"]).toBe(`Bearer ${TOKEN}`);
    expect(get?.headers["accept"]).toBe("application/json");
    expect(get?.headers["content-type"]).toBeUndefined();
    expect(get?.body).toBeUndefined();
    expect(post?.headers["content-type"]).toBe("application/json");
    expect(post?.body).toBe(JSON.stringify({ a: 1 }));
    expect(revoke?.body).toBe("{}"); // cancellations are explicit POSTs with an empty object body
  });

  it("uses the injected fetch when given and the global fetch otherwise", async () => {
    const { calls, fetchImpl } = stubFetch({ body: { items: [], nextCursor: null } });
    const global = vi.fn(async () => new Response(JSON.stringify({ items: [], nextCursor: null }), { status: 200 }));
    vi.stubGlobal("fetch", global);
    await createClient({ server: "https://smush.invalid", token: TOKEN }).listApps();
    await client(fetchImpl).listApps();
    expect(global).toHaveBeenCalledTimes(1);
    expect(calls).toHaveLength(1);
  });

  it("normalises the base URL and returns parsed JSON", async () => {
    const { calls, fetchImpl } = stubFetch({ body: { items: [{ id: "app1" }], nextCursor: "c1" } });
    const c = createClient({ server: "https://smush.invalid///", token: TOKEN, fetchImpl });
    await expect(c.listApps()).resolves.toEqual({ items: [{ id: "app1" }], nextCursor: "c1" });
    expect(calls[0]?.url).toBe("https://smush.invalid/api/v1/apps");
  });

  it("answers an empty 204 body with undefined instead of a parse error", async () => {
    const { fetchImpl } = stubFetch({ status: 204, text: "" });
    await expect(client(fetchImpl).getJob("app-1", "job-1")).resolves.toBeUndefined();
  });

  it("scopes job lookup and cancellation with the required app query parameter", async () => {
    // M1-B2-007: internal/jobs/routes.go appParam() rejects either call without ?app=.
    const { calls, fetchImpl } = stubFetch({ body: { id: "job-1", appId: "app-1" } });
    const c = client(fetchImpl);
    await c.getJob("app 1", "job/1");
    await c.cancelJob("app 1", "job/1");
    expect(calls.map((call) => `${call.method} ${call.url}`)).toEqual([
      "GET https://smush.invalid/api/v1/jobs/job%2F1?app=app%201",
      "POST https://smush.invalid/api/v1/jobs/job%2F1/cancel?app=app%201",
    ]);
    expect(calls[0]?.body).toBeUndefined();
    expect(calls[1]?.body).toBe("{}");
    const url = new URL(calls[0]!.url);
    expect(url.searchParams.get("app")).toBe("app 1");
    expect(decodeURIComponent(url.pathname)).toBe("/api/v1/jobs/job/1");
  });

  it("keeps the app id out of the job path and the job id out of the app parameter", async () => {
    const { calls, fetchImpl } = stubFetch({ body: {} });
    const c = client(fetchImpl);
    await c.getJob("app-x", "job-y");
    await c.cancelJob("app-x", "job-y");
    expect(calls[0]?.url).toBe("https://smush.invalid/api/v1/jobs/job-y?app=app-x");
    expect(calls[1]?.url).toBe("https://smush.invalid/api/v1/jobs/job-y/cancel?app=app-x");
    expect(calls[0]?.url).not.toContain("app-x%2F");
  });

  it("adds pagination query parameters", async () => {
    const { calls, fetchImpl } = stubFetch({ body: { items: [], nextCursor: null } });
    const c = client(fetchImpl);
    await c.listApps({ limit: 10, cursor: "abc" });
    await c.listJobs("app1", { cursor: "" });
    expect(calls[0]?.url).toBe("https://smush.invalid/api/v1/apps?cursor=abc&limit=10");
    expect(calls[1]?.url).toBe("https://smush.invalid/api/v1/apps/app1/jobs");
    expect(pageQuery()).toBe("");
    expect(pageQuery({ limit: 100 })).toBe("?limit=100");
    expect(() => pageQuery({ limit: 0 })).toThrow(SmushApiError);
    expect(() => pageQuery({ limit: 101 })).toThrow(/1\.\.100/);
  });
});

describe("error mapping", () => {
  async function failing(
    status: number,
    init: { text?: string; headers?: Record<string, string> } = {},
  ): Promise<unknown> {
    const fetchImpl = vi.fn(async () => new Response(init.text ?? "", { status, headers: init.headers ?? {} })) as unknown as typeof fetch;
    return client(fetchImpl)
      .getJob("app-1", "job-1")
      .catch((err: unknown) => err);
  }

  it("maps a problem document to a SmushApiError", async () => {
    const err = (await failing(403, {
      text: JSON.stringify({ error: { code: "FORBIDDEN", message: "scope devices is required", retryable: false }, requestId: "r-1" }),
    })) as SmushApiError;
    expect(err).toBeInstanceOf(SmushApiError);
    expect(err).toMatchObject({ status: 403, code: "FORBIDDEN", message: "scope devices is required", requestId: "r-1", retryable: false });
    expect(err.name).toBe("SmushApiError");
    expect(err.toJSON()).toMatchObject({ status: 403, code: "FORBIDDEN", requestId: "r-1" });
  });

  it("falls back to INTERNAL and the x-request-id header when the body says nothing useful", async () => {
    const html = (await failing(502, { text: "<html>bad gateway</html>", headers: { "x-request-id": "r-2" } })) as SmushApiError;
    expect(html).toMatchObject({ status: 502, code: "INTERNAL", requestId: "r-2" });
    expect(html.message).not.toContain("html");
    const empty = (await failing(500)) as SmushApiError;
    expect(empty).toMatchObject({ status: 500, code: "INTERNAL", requestId: "" });
    expect(empty.message).toContain("without a message");
  });

  it("carries problem details and the retryable flag", async () => {
    const err = (await failing(429, {
      text: JSON.stringify({ error: { code: "QUOTA", message: "slow down", retryable: true, details: { retryAfterMs: 500 } } }),
    })) as SmushApiError;
    expect(err.code).toBe("QUOTA");
    expect(err.retryable).toBe(true);
    expect(err.details).toEqual({ retryAfterMs: 500 });
  });

  it("reports transport failures as a retryable OFFLINE error, not a raw fetch rejection", async () => {
    const fetchImpl = vi.fn(async () => {
      throw new TypeError("fetch failed");
    }) as unknown as typeof fetch;
    const err = (await client(fetchImpl)
      .listDevices()
      .catch((e: unknown) => e)) as SmushApiError;
    expect(err).toBeInstanceOf(SmushApiError);
    expect(err).toMatchObject({ status: 0, code: "OFFLINE", retryable: true });
    expect(err.message).toContain("GET /devices failed");
  });
});

describe("token confidentiality", () => {
  it("never leaks the token through a thrown error, its stack, or its JSON form", async () => {
    const fetchImpl = vi.fn(async () => {
      throw new TypeError(`request to https://smush.invalid/api/v1/apps with ${TOKEN} failed`);
    }) as unknown as typeof fetch;
    const c = client(fetchImpl);
    const err = (await c.listApps().catch((e: unknown) => e)) as SmushApiError;
    const printed = `${err.message}\n${err.stack ?? ""}\n${JSON.stringify(err)}\n${JSON.stringify(err.toJSON())}\n${String(err)}`;
    expect(printed).not.toContain(TOKEN);
    expect(printed).toContain("[redacted]");
  });

  it("never leaks the token when the server echoes it back in the problem body or details", async () => {
    const fetchImpl = vi.fn(async () =>
      new Response(
        JSON.stringify({
          error: { code: "UNAUTHENTICATED", message: `token ${TOKEN} is not valid`, retryable: false, details: { shown: TOKEN } },
          requestId: "r-9",
        }),
        { status: 401, headers: { "content-type": "application/json" } },
      ),
    ) as unknown as typeof fetch;
    const err = (await client(fetchImpl)
      .listApps()
      .catch((e: unknown) => e)) as SmushApiError;
    const printed = `${err.message} ${JSON.stringify(err.toJSON())}`;
    expect(printed).not.toContain(TOKEN);
    expect(err.details?.["shown"]).toBe("[redacted]");
  });

  it("writes the token to no console output while requests succeed and fail", async () => {
    const lines: string[] = [];
    const spies = (["log", "info", "warn", "error", "debug"] as const).map((level) =>
      vi.spyOn(console, level).mockImplementation((...args: unknown[]) => {
        lines.push(...args.map(String));
      }),
    );
    try {
      const ok = stubFetch({ body: { items: [], nextCursor: null } });
      const failing = stubFetch({ status: 403, body: { error: { code: "FORBIDDEN", message: `token ${TOKEN} rejected` }, requestId: "r-3" } });
      const c = createClient({ server: "https://smush.invalid", token: TOKEN, fetchImpl: ok.fetchImpl });
      await c.listApps();
      await c.createApp({ withToken: TOKEN });
      await expect(createClient({ server: "https://smush.invalid", token: TOKEN, fetchImpl: failing.fetchImpl }).getJob("app-1", "nope"))
        .rejects.toBeInstanceOf(SmushApiError);
      expect(lines.join("\n")).not.toContain(TOKEN);
      expect(spies.every((spy) => spy.mock.calls.length === 0)).toBe(true);
    } finally {
      for (const spy of spies) spy.mockRestore();
    }
  });

  it("does not expose the token on the client object itself", async () => {
    const { fetchImpl } = stubFetch({ body: { items: [] as Page["items"], nextCursor: null } });
    const c = client(fetchImpl);
    expect(JSON.stringify(c)).not.toContain(TOKEN);
    expect(Object.getOwnPropertyNames(c).sort()).toEqual([...clientMethods].sort());
    for (const value of Object.values(c)) expect(String(value)).not.toContain(TOKEN);
  });
});
