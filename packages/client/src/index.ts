/**
 * @smush/client — control-plane HTTP client for the admin/device API in `api/openapi.yaml` (§4).
 *
 * Plain `fetch`, one method per documented route. Errors always surface as `SmushApiError`; the bearer
 * token never appears in a thrown error, in `JSON.stringify(err)` or in anything this package prints.
 */

import { ERROR_CODES } from "@smush/protocol";

export class SmushApiError extends Error {
  constructor(
    public readonly status: number,
    public readonly code: string,
    message: string,
    public readonly requestId: string,
    public readonly retryable = false,
    public readonly details?: Record<string, unknown>,
  ) {
    super(message);
    this.name = "SmushApiError";
  }

  /** Safe to log: never includes headers, the Authorization value or the base URL. */
  toJSON(): Record<string, unknown> {
    return {
      name: this.name,
      status: this.status,
      code: this.code,
      message: this.message,
      requestId: this.requestId,
      retryable: this.retryable,
      ...(this.details === undefined ? {} : { details: this.details }),
    };
  }
}

/**
 * The closed error-code vocabulary: `protocol/schemas/error.v1.json` pins `error.code` to an `enum` of
 * exactly these 14 codes, `internal/httpx/httpx.go:23-36` (`Code*`) is the server-side mirror, and
 * `@smush/protocol` exports the same list as `ERROR_CODES`. A server-supplied code is echoed only when it
 * is one of them; everything else becomes `INTERNAL` (RR34-007).
 *
 * A shape filter is not enough here: codes *are* UPPER_SNAKE, but so are credential literals
 * (an AWS access-key id, a 64-char all-caps blob), so `/^[A-Z][A-Z0-9_]{0,63}$/` would let an echoed
 * secret survive into `err.code`, `JSON.stringify(err)` and `err.toJSON()` — breaking the "never printable"
 * promise of the module header. The enum is the safe set precisely because it is closed.
 */
const CODES: readonly string[] = ERROR_CODES;

/** Echo a redacted code only when the protocol names it; a token turned into `[redacted]` never is. */
function safeCode(redactedCode: string): string {
  return CODES.includes(redactedCode) ? redactedCode : "INTERNAL";
}

export interface ClientOptions {
  server: string;
  token: string;
  /** Injectable fetch (tests, proxies). Defaults to the global `fetch`. */
  fetchImpl?: typeof fetch;
}

export type JsonObject = Record<string, unknown>;
export interface Page<T = JsonObject> {
  items: T[];
  nextCursor: string | null;
}
export interface PageQuery {
  cursor?: string;
  limit?: number;
}

function problem(value: unknown): { code: string; message: string; retryable: boolean; details?: Record<string, unknown> } {
  const data = (value ?? {}) as { error?: { code?: unknown; message?: unknown; retryable?: unknown; details?: unknown } };
  const error = data.error ?? {};
  return {
    code: typeof error.code === "string" && error.code !== "" ? error.code : "INTERNAL",
    message: typeof error.message === "string" && error.message !== "" ? error.message : "the server returned an error without a message",
    retryable: error.retryable === true,
    ...(error.details !== null && typeof error.details === "object" ? { details: error.details as Record<string, unknown> } : {}),
  };
}

/** Control-plane pagination: `?cursor=&limit=`, limit capped at 100 by the server (§4). */
export function pageQuery(query: PageQuery = {}): string {
  const params = new URLSearchParams();
  if (query.cursor !== undefined && query.cursor !== "") params.set("cursor", query.cursor);
  if (query.limit !== undefined) {
    if (!Number.isInteger(query.limit) || query.limit < 1 || query.limit > 100) {
      throw new SmushApiError(0, "INVALID_ARGUMENT", `page limit must be an integer 1..100, got ${String(query.limit)}`, "");
    }
    params.set("limit", String(query.limit));
  }
  const text = params.toString();
  return text === "" ? "" : `?${text}`;
}

export function createClient({ server, token, fetchImpl }: ClientOptions) {
  if (typeof server !== "string" || server === "") throw new TypeError("createClient: server must be a non-empty URL");
  if (typeof token !== "string" || token === "") throw new TypeError("createClient: token must be a non-empty string");
  const base = server.replace(/\/+$/u, "") + "/api/v1";
  const doFetch = fetchImpl ?? globalThis.fetch;
  const authorization = `Bearer ${token}`;
  const redact = (text: string): string => (token.length > 3 && text.includes(token) ? text.split(token).join("[redacted]") : text);

  async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const url = `${base}${path}`;
    let response: Awaited<ReturnType<typeof doFetch>>;
    try {
      response = await doFetch(url, {
        method,
        headers: {
          authorization,
          accept: "application/json",
          ...(body === undefined ? {} : { "content-type": "application/json" }),
        },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
    } catch (err) {
      // Never rethrow the transport error: its message and stack carry the URL.
      throw new SmushApiError(0, "OFFLINE", redact(`${method} ${path} failed: ${err instanceof Error ? err.message : String(err)}`), "", true);
    }
    const text = await response.text();
    let value: unknown;
    try {
      value = text ? (JSON.parse(text) as unknown) : undefined;
    } catch {
      value = undefined;
    }
    if (!response.ok) {
      const parsed = problem(value);
      throw new SmushApiError(
        response.status,
        safeCode(redact(parsed.code)), // redacted like every other server-supplied string
        redact(parsed.message),
        redact(typeof (value as { requestId?: unknown })?.requestId === "string" ? String((value as { requestId?: string }).requestId) : response.headers.get("x-request-id") ?? ""),
        parsed.retryable,
        parsed.details === undefined ? undefined : (JSON.parse(redact(JSON.stringify(parsed.details))) as Record<string, unknown>),
      );
    }
    return value as T;
  }

  const id = encodeURIComponent;
  return {
    listApps: (query?: PageQuery) => request<Page>("GET", `/apps${pageQuery(query)}`),
    createApp: (body: JsonObject) => request<JsonObject>("POST", "/apps", body),
    listGenerations: (appId: string, query?: PageQuery) => request<Page>("GET", `/apps/${id(appId)}/generations${pageQuery(query)}`),
    listDeployments: (appId: string, query?: PageQuery) => request<Page>("GET", `/apps/${id(appId)}/deployments${pageQuery(query)}`),
    createDeployment: (appId: string, body: JsonObject) => request<JsonObject>("POST", `/apps/${id(appId)}/deployments`, body),
    listDevices: (query?: PageQuery) => request<Page>("GET", `/devices${pageQuery(query)}`),
    revokeDevice: (deviceId: string) => request<JsonObject>("POST", `/devices/${id(deviceId)}/revoke`, {}),
    approvePhrase: (body: JsonObject) => request<JsonObject>("POST", "/enrollments/approve-phrase", body),
    listJobs: (appId: string, query?: PageQuery) => request<Page>("GET", `/apps/${id(appId)}/jobs${pageQuery(query)}`),
    createJob: (appId: string, body: JsonObject) => request<JsonObject>("POST", `/apps/${id(appId)}/jobs`, body),
    // The /jobs/{id} routes are app-scoped through the required `?app=` query parameter
    // (M1-B2-007); the server rejects the call with INVALID_ARGUMENT without it.
    getJob: (appId: string, jobId: string) => request<JsonObject>("GET", `/jobs/${id(jobId)}?app=${id(appId)}`),
    cancelJob: (appId: string, jobId: string) => request<JsonObject>("POST", `/jobs/${id(jobId)}/cancel?app=${id(appId)}`, {}),
    inspectPermissions: (appId: string) => request<JsonObject>("GET", `/apps/${id(appId)}/permissions`),
    listCapabilities: () => request<JsonObject>("GET", "/sdk/capabilities"),
    getCapability: (method: string) => request<JsonObject>("GET", `/sdk/capabilities/${id(method)}`),
    createPreviewSession: (body: JsonObject) => request<JsonObject>("POST", "/preview/sessions", body),
    getPreviewSession: (sessionId: string) => request<JsonObject>("GET", `/preview/sessions/${id(sessionId)}`),
    closePreviewSession: (sessionId: string) => request<JsonObject>("POST", `/preview/sessions/${id(sessionId)}/close`, {}),
    previewCommand: (sessionId: string, body: JsonObject) => request<JsonObject>("POST", `/preview/sessions/${id(sessionId)}/commands`, body),
  };
}

export type SmushClient = ReturnType<typeof createClient>;

/** Every method name the client exposes, so a test can assert none of them went untested. */
export const clientMethods = [
  "approvePhrase",
  "cancelJob",
  "closePreviewSession",
  "createApp",
  "createDeployment",
  "createJob",
  "createPreviewSession",
  "getCapability",
  "getJob",
  "getPreviewSession",
  "inspectPermissions",
  "listApps",
  "listCapabilities",
  "listDeployments",
  "listDevices",
  "listGenerations",
  "listJobs",
  "previewCommand",
  "revokeDevice",
] as const satisfies readonly (keyof SmushClient)[];
