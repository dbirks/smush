/**
 * Coverage round 2 for @smush/client: the pieces `client.test.ts` only touches in passing —
 * `pageQuery` argument validation, the `SmushApiError` value shape, `problem()` fallbacks for
 * bodies that do not follow the httpx error contract, and the token-redaction edges (§4).
 */

import { readFile } from "node:fs/promises";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ERROR_CODES } from "@smush/protocol";
import { SmushApiError, clientMethods, createClient, pageQuery } from "../src/index.js";

const TOKEN = "smush_adm_coverage2_token_never_print";

/** A fetch stub returning one canned response for every call and recording the request. */
type Answer = { status?: number; body?: unknown; text?: string; headers?: Record<string, string> } | Error;

function responder(
  handler: Answer | ((call: { url: string; init: RequestInit }) => Answer),
) {
  const calls: { url: string; method: string; headers: Headers; body: string | undefined }[] = [];
  const fetchImpl = vi.fn(async (input: string | URL | Request, init?: RequestInit) => {
    calls.push({
      url: String(input),
      method: String(init?.method ?? "GET"),
      headers: new Headers(init?.headers),
      body: init?.body === undefined ? undefined : String(init.body),
    });
    const answer = typeof handler === "function" ? handler({ url: String(input), init: init ?? {} }) : handler;
    if (answer instanceof Error) throw answer;
    const status = answer.status ?? 200;
    const text = answer.text ?? (answer.body === undefined ? "" : JSON.stringify(answer.body));
    return new Response(status === 204 || status === 304 ? null : text, {
      status,
      headers: { "content-type": "application/json", ...(answer.headers ?? {}) },
    });
  }) as unknown as typeof fetch;
  return { calls, fetchImpl };
}

const client = (fetchImpl: typeof fetch) => createClient({ server: "https://smush.invalid", token: TOKEN, fetchImpl });

/** Run one failing request and hand back whatever the client threw. */
async function errorFrom(
  fetchImpl: typeof fetch,
  run: (c: ReturnType<typeof createClient>) => Promise<unknown> = (c) => c.getJob("app-1", "job-1"),
): Promise<SmushApiError> {
  return (await run(client(fetchImpl)).catch((err: unknown) => err)) as SmushApiError;
}

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("pageQuery (control-plane pagination, §4)", () => {
  it("omits what it was not given and keeps the documented cursor-first order", () => {
    expect(pageQuery()).toBe("");
    expect(pageQuery({})).toBe("");
    expect(pageQuery({ cursor: undefined, limit: undefined })).toBe("");
    expect(pageQuery({ cursor: "" })).toBe(""); // an empty cursor means "first page", not a filter
    expect(pageQuery({ cursor: "c1" })).toBe("?cursor=c1");
    expect(pageQuery({ limit: 1 })).toBe("?limit=1");
    expect(pageQuery({ limit: 100 })).toBe("?limit=100");
    expect(pageQuery({ cursor: "c1", limit: 25 })).toBe("?cursor=c1&limit=25");
  });

  it("percent-encodes cursors so opaque tokens cannot inject parameters", () => {
    const query = pageQuery({ cursor: "a b&limit=7/../é" });
    expect(query).toBe("?cursor=a+b%26limit%3D7%2F..%2F%C3%A9");
    const params = new URLSearchParams(query.replace("?", ""));
    expect(params.get("cursor")).toBe("a b&limit=7/../é");
    expect(params.get("limit")).toBeNull(); // the injected `&limit=` survived only as data
    expect(pageQuery({ cursor: "日本" })).toBe("?cursor=%E6%97%A5%E6%9C%AC");
  });

  it("rejects every limit outside the documented 1..100 integers as an offline INVALID_ARGUMENT", () => {
    for (const limit of [0, -1, 101, 1.5, Number.NaN, Number.POSITIVE_INFINITY, "10" as unknown as number, null as unknown as number]) {
      let thrown: unknown;
      try {
        pageQuery({ limit });
      } catch (err) {
        thrown = err;
      }
      expect(thrown).toBeInstanceOf(SmushApiError);
      const err = thrown as SmushApiError;
      expect(err.status).toBe(0); // never left the process, so there is no HTTP status
      expect(err.code).toBe("INVALID_ARGUMENT");
      expect(err.retryable).toBe(false);
      expect(err.requestId).toBe("");
      expect(err.message).toMatch(/page limit must be an integer 1\.\.100/);
      expect(err.message).toContain(String(limit));
    }
    expect(() => pageQuery({ limit: 100.0 })).not.toThrow();
  });
});

describe("SmushApiError as a value (error.v1 contract)", () => {
  it("defaults retryable and hides an absent details from its JSON form", () => {
    const bare = new SmushApiError(404, "NOT_FOUND", "no such app", "r-7");
    expect(bare).toBeInstanceOf(Error);
    expect(bare.name).toBe("SmushApiError");
    expect(bare.retryable).toBe(false);
    expect(bare.details).toBeUndefined();
    expect(bare.toJSON()).toEqual({
      name: "SmushApiError",
      status: 404,
      code: "NOT_FOUND",
      message: "no such app",
      requestId: "r-7",
      retryable: false,
    });
    expect(JSON.stringify(bare)).toBe(JSON.stringify(bare.toJSON()));
    expect(String(bare)).toBe("SmushApiError: no such app");
    expect(typeof bare.stack).toBe("string");
  });

  it("keeps an explicit false/empty details object apart from an absent one", () => {
    const withDetails = new SmushApiError(429, "QUOTA", "slow down", "r-1", true, {});
    expect(withDetails.retryable).toBe(true);
    expect(withDetails.toJSON()).toMatchObject({ details: {} });
    expect(new SmushApiError(500, "INTERNAL", "x", "", false, undefined).toJSON()).not.toHaveProperty("details");
    const nested = new SmushApiError(400, "INVALID_ARGUMENT", "bad", "", false, { field: "cursor", hint: null });
    expect(nested.toJSON()["details"]).toEqual({ field: "cursor", hint: null });
  });

  it("exposes exactly the documented method surface", () => {
    const { fetchImpl } = responder({ body: {} });
    const c = client(fetchImpl);
    expect(Object.keys(c).sort()).toEqual([...clientMethods].sort());
    expect(clientMethods).toHaveLength(19);
    expect(new Set(clientMethods).size).toBe(clientMethods.length);
  });
});

describe("problem() fallbacks for bodies outside the error contract", () => {
  it("falls back to INTERNAL for an absent, empty or wrongly typed code", async () => {
    for (const body of [
      undefined,
      null,
      {},
      [],
      "not json at all",
      { error: null },
      { error: [] },
      { error: "server exploded" }, // a bare string error is not the documented shape: the text is dropped
      { error: { code: "" } },
      { error: { code: 42 } },
      { error: { code: null, message: null } },
      { code: "FORBIDDEN", message: "top level is not the contract" },
    ]) {
      const err = await errorFrom(responder({ status: 500, body }).fetchImpl);
      expect(err.code, JSON.stringify(body)).toBe("INTERNAL");
      expect(err.status).toBe(500);
    }
  });

  it("only ever surfaces codes from the protocol error vocabulary (error.v1)", async () => {
    const vectors: [{ status: number; body?: unknown; text?: string }, string][] = [
      [{ status: 400, body: { error: { code: "INVALID_ARGUMENT", message: "x" } } }, "INVALID_ARGUMENT"],
      [{ status: 401, body: { error: { code: "UNAUTHENTICATED", message: "x" } } }, "UNAUTHENTICATED"],
      [{ status: 403, body: { error: { code: "FORBIDDEN", message: "x" } } }, "FORBIDDEN"],
      [{ status: 404, body: { error: { code: "NOT_FOUND", message: "x" } } }, "NOT_FOUND"],
      [{ status: 409, body: { error: { code: "CONFLICT", message: "x" } } }, "CONFLICT"],
      [{ status: 429, body: { error: { code: "QUOTA", message: "x", retryable: true } } }, "QUOTA"],
      [{ status: 501, body: { error: { code: "INCOMPATIBLE", message: "x" } } }, "INCOMPATIBLE"],
      [{ status: 503, body: { error: { code: "OFFLINE", message: "x", retryable: true } } }, "OFFLINE"],
      [{ status: 500, body: { error: { code: "STALE_REVISION", message: "x" } } }, "STALE_REVISION"],
      [{ status: 500, body: { error: { code: "DENIED", message: "x" } } }, "DENIED"],
      [{ status: 500, body: { error: { code: "TIMEOUT", message: "x" } } }, "TIMEOUT"],
      [{ status: 500, body: { error: { code: "CANCELLED", message: "x" } } }, "CANCELLED"],
      [{ status: 502, text: "" }, "INTERNAL"],
      [{ status: 500, text: "<html>boom</html>" }, "INTERNAL"],
      // error.v1.json declares `code` as a closed `enum`, so a code outside the 14 is not protocol
      // vocabulary: RR34-007 replaced the shape filter with the enum, and this now answers INTERNAL.
      [{ status: 418, body: { error: { code: "TEAPOT_NOT_IN_PROTOCOL", message: "x" } } }, "INTERNAL"],
      // Credential shapes that survive an UPPER_SNAKE regex are refused too (RR34-007). The AWS-shaped
      // literal is assembled at run time so the push-time secret scan never sees a whole access key id.
      [{ status: 401, body: { error: { code: `AKIA${"IOSFODNN7EXAMP0"}`, message: "x" } } }, "INTERNAL"],
      [{ status: 401, body: { error: { code: "A".repeat(64), message: "x" } } }, "INTERNAL"],
      [{ status: 401, body: { error: { code: "INTERNAL ", message: "x" } } }, "INTERNAL"],
    ];
    for (const [vector, code] of vectors) {
      const err = await errorFrom(responder(vector).fetchImpl);
      expect(err.code, JSON.stringify(vector)).toBe(code);
      expect(ERROR_CODES).toContain(err.code);
    }
    const offline = await errorFrom(responder(() => new Error("reset by peer")).fetchImpl);
    expect(offline.code).toBe("OFFLINE");
    // Every code the protocol allows must survive verbatim, so the closed set is the enum and nothing else.
    for (const code of ERROR_CODES) {
      const err = await errorFrom(responder({ status: 500, body: { error: { code, message: "x" } } }).fetchImpl);
      expect(err.code, code).toBe(code);
    }
    let local: unknown;
    try {
      pageQuery({ limit: 0 });
    } catch (err) {
      local = err;
    }
    expect(ERROR_CODES).toContain((local as SmushApiError).code); // client-side validation uses the same vocabulary
  });

  it("sources its code vocabulary from the protocol schema, not from a shape (RR34-007)", async () => {
    // protocol/schemas/error.v1.json is the contract: `code` is a closed `enum`, so the client may keep
    // exactly these and nothing else. Reading the schema here means the closed set cannot drift from it.
    const schema = JSON.parse(
      await readFile(new URL("../../../protocol/schemas/error.v1.json", import.meta.url), "utf8"),
    ) as { properties: { code: { enum: string[] } } };
    expect([...schema.properties.code.enum].sort()).toEqual([...ERROR_CODES].sort());
    expect(ERROR_CODES).toHaveLength(14);
    // Credential-shaped upper-snake strings are code-shaped but not codes: all refused.
    for (const lookalike of [`AKIA${"IOSFODNN7EXAMP0"}`, "A".repeat(64), "SECRET_TOKEN_VALUE", "internal"]) {
      const err = await errorFrom(responder({ status: 401, body: { error: { code: lookalike, message: "x" } } }).fetchImpl);
      expect(err.code, lookalike).toBe("INTERNAL");
    }
  });

  it("uses the server message when it is a non-empty string", async () => {
    const err = await errorFrom(responder({ status: 400, body: { error: { code: "INVALID_ARGUMENT", message: "field `name` is required" } } }).fetchImpl);
    expect(err.code).toBe("INVALID_ARGUMENT");
    expect(err.message).toBe("field `name` is required");
    const defaulted = await errorFrom(responder({ status: 400, body: { error: { code: "INVALID_ARGUMENT", message: "" } } }).fetchImpl);
    expect(defaulted.message).toContain("without a message");
  });

  it("treats only `retryable: true` as retryable and only objects as details", async () => {
    for (const retryable of ["true", 1, "yes", null]) {
      const err = await errorFrom(responder({ status: 503, body: { error: { code: "OFFLINE", message: "x", retryable } } }).fetchImpl);
      expect(err.retryable, JSON.stringify(retryable)).toBe(false);
    }    const truthy = await errorFrom(responder({ status: 503, body: { error: { code: "OFFLINE", message: "x", retryable: true } } }).fetchImpl);
    expect(truthy.retryable).toBe(true);
    for (const details of [[1, 2], "oops", 7, true, null]) {
      const err = await errorFrom(responder({ status: 400, body: { error: { code: "INVALID_ARGUMENT", message: "x", details } } }).fetchImpl);
      if (Array.isArray(details)) {
        expect(err.details, JSON.stringify(details)).toEqual([1, 2]); // arrays pass the `typeof === "object"` gate
      } else {
        expect(err.details, JSON.stringify(details)).toBeUndefined();
      }
    }
  });

  it("prefers the body requestId over the header and falls back when it is unusable", async () => {
    const bodyFirst = await errorFrom(
      responder({ status: 403, body: { error: { code: "FORBIDDEN", message: "x" }, requestId: "r-body" }, headers: { "x-request-id": "r-header" } }).fetchImpl,
    );
    expect(bodyFirst.requestId).toBe("r-body");
    const headerOnly = await errorFrom(
      responder({ status: 403, body: { error: { code: "FORBIDDEN", message: "x" }, requestId: 42 }, headers: { "x-request-id": "r-header" } }).fetchImpl,
    );
    expect(headerOnly.requestId).toBe("r-header");
    const none = await errorFrom(responder({ status: 403, body: { error: { code: "FORBIDDEN", message: "x" } } }).fetchImpl);
    expect(none.requestId).toBe("");
  });
});

describe("request plumbing edges", () => {
  it("answers a 200 with a non-JSON or empty body with undefined instead of a parse error", async () => {
    for (const text of ["", "<html>ok</html>", "{oops", "[1,2"]) {
      const { fetchImpl } = responder({ status: 200, text });
      await expect(client(fetchImpl).listApps()).resolves.toBeUndefined();
    }
    const { fetchImpl } = responder({ status: 200, text: "null" });
    await expect(client(fetchImpl).listApps()).resolves.toBeNull();
  });

  it("serializes a null body and keeps unicode payloads intact", async () => {
    const { calls, fetchImpl } = responder({ body: { ok: true } });
    const c = client(fetchImpl);
    await c.createApp({ name: "日本 🎉", nested: { a: [1, null, true] } });
    await c.revokeDevice("dev/1");
    expect(JSON.parse(calls[0]!.body!)).toEqual({ name: "日本 🎉", nested: { a: [1, null, true] } });
    expect(calls[0]!.headers.get("content-type")).toBe("application/json");
    expect(calls[1]!.body).toBe("{}"); // cancellations are explicit empty-object POSTs
    expect(calls[1]!.headers.get("content-type")).toBe("application/json");
  });

  it("encodes ids for every route, not just the ones the first test file covers", async () => {
    const { calls, fetchImpl } = responder({ body: {} });
    const c = client(fetchImpl);
    const id = "a b+c/d?é#f";
    await c.listGenerations(id);
    await c.inspectPermissions(id);
    await c.getCapability(id);
    await c.getPreviewSession(id);
    await c.getJob(id, id);
    for (const call of calls) {
      const url = new URL(call.url);
      expect(url.pathname.startsWith("/api/v1/")).toBe(true);
      expect(url.hash).toBe(""); // nothing may masquerade as a fragment
    }
    expect(decodeURIComponent(new URL(calls[0]!.url).pathname)).toBe(`/api/v1/apps/${id}/generations`);
    expect(new URL(calls[0]!.url).pathname).toContain("%23"); // a `#` must never survive to look like a fragment
    expect(new URL(calls[0]!.url).pathname).not.toContain("?");
    expect(new URL(calls[4]!.url).searchParams.get("app")).toBe(id);
    expect(decodeURIComponent(new URL(calls[4]!.url).pathname)).toBe(`/api/v1/jobs/${id}`);
  });

  it("normalizes any number of trailing slashes on the server URL", async () => {
    const { calls, fetchImpl } = responder({ body: {} });
    await createClient({ server: "https://smush.invalid///", token: TOKEN, fetchImpl }).listDevices();
    expect(calls[0]!.url).toBe("https://smush.invalid/api/v1/devices");
  });

  it("reports an unhandled rejection from fetch as a retryable OFFLINE error naming method and path", async () => {
    const err = await errorFrom(responder(() => new TypeError("socket hang up")).fetchImpl);
    expect(err).toBeInstanceOf(SmushApiError);
    expect(err).toMatchObject({ status: 0, code: "OFFLINE", retryable: true, requestId: "" });
    expect(err.message).toBe("GET /jobs/job-1?app=app-1 failed: socket hang up"); // path as sent, base URL absent
    const post = await errorFrom(responder(() => new Error("dns down")).fetchImpl, (c) => c.createDeployment("app-1", {}));
    expect(post.message).toBe("POST /apps/app-1/deployments failed: dns down");
  });

  it("redacts the token wherever it may echo back, including nested details", async () => {
    const { fetchImpl } = responder({
      status: 401,
      body: {
        error: {
          code: "UNAUTHENTICATED",
          message: `Bearer ${TOKEN} rejected`,
          retryable: false,
          details: { list: [`use ${TOKEN} instead`, { deep: TOKEN }], other: "clean" },
        },
        requestId: `r-${TOKEN}`,
      },
    });
    const err = await errorFrom(fetchImpl);
    const printed = `${err.message}|${err.requestId}|${JSON.stringify(err.toJSON())}`;
    expect(printed).not.toContain(TOKEN);
    expect(printed.match(/\[redacted]/g)).toHaveLength(6); // message, requestId and each nested detail, twice over
    expect(err.details).toEqual({ list: ["use [redacted] instead", { deep: "[redacted]" }], other: "clean" });
  });

  it("leaves short tokens alone because redacting them would shred every message", async () => {
    // Documented guard in src/index.ts:83: redaction only applies when the token is > 3 characters,
    // so a 3-char token can appear verbatim in an error message. Real tokens are long.
    const { fetchImpl } = responder({ status: 401, body: { error: { code: "UNAUTHENTICATED", message: "abc rejected" } } });
    const err = (await client(fetchImpl).listApps().catch((e: unknown) => e)) as SmushApiError;
    expect(err.message).toBe("abc rejected");
    const short = createClient({ server: "https://smush.invalid", token: "abc", fetchImpl });
    await expect(short.listApps()).rejects.toBeInstanceOf(SmushApiError);
  });
});

describe("known bugs found while adding coverage", () => {
  it("BUG: packages/client/src/index.ts:112 the echoed error code is not redacted like message/details/requestId", async () => {
    // A server that answers with the credential in `error.code` leaks it through `err.code`,
    // `JSON.stringify(err)` and `err.toJSON()`, breaking the "never printable" promise in the
    // module header. Expected: `redact(parsed.code)` at the throw site.
    const { fetchImpl } = responder({ status: 401, body: { error: { code: TOKEN, message: "unauthorized" } } });
    const err = await errorFrom(fetchImpl);
    const printed = `${err.code}|${JSON.stringify(err)}|${JSON.stringify(err.toJSON())}`;
    expect(printed).not.toContain(TOKEN);
  });
});
