export class SmushApiError extends Error {
  constructor(public readonly status: number, public readonly code: string, message: string, public readonly requestId: string) { super(message); this.name = "SmushApiError"; }
}
export interface ClientOptions { server: string; token: string }
export type JsonObject = Record<string, unknown>;
export interface Page<T = JsonObject> { items: T[]; nextCursor: string | null }
export function createClient({ server, token }: ClientOptions) {
  const base = server.replace(/\/+$/, "") + "/api/v1";
  async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
    const response = await fetch(base + path, { method, headers: { authorization: `Bearer ${token}`, ...(body === undefined ? {} : { "content-type": "application/json" }) }, ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
    const text = await response.text();
    let value: unknown;
    try { value = text ? JSON.parse(text) as unknown : undefined; } catch { value = undefined; }
    if (!response.ok) {
      const data = value as { error?: { code?: string; message?: string }; requestId?: string } | undefined;
      throw new SmushApiError(response.status, data?.error?.code ?? "INTERNAL", data?.error?.message ?? response.statusText, data?.requestId ?? response.headers.get("x-request-id") ?? "");
    }
    return value as T;
  }
  const id = encodeURIComponent;
  return {
    listApps: () => request<Page>("GET", "/apps"),
    createApp: (body: JsonObject) => request<JsonObject>("POST", "/apps", body),
    listGenerations: (appId: string) => request<Page>("GET", `/apps/${id(appId)}/generations`),
    listDeployments: (appId: string) => request<Page>("GET", `/apps/${id(appId)}/deployments`),
    createDeployment: (appId: string, body: JsonObject) => request<JsonObject>("POST", `/apps/${id(appId)}/deployments`, body),
    listDevices: () => request<Page>("GET", "/devices"),
    revokeDevice: (deviceId: string) => request<JsonObject>("POST", `/devices/${id(deviceId)}/revoke`, {}),
    approvePhrase: (body: JsonObject) => request<JsonObject>("POST", "/enrollments/approve-phrase", body),
    listJobs: (appId: string) => request<Page>("GET", `/apps/${id(appId)}/jobs`),
    createJob: (appId: string, body: JsonObject) => request<JsonObject>("POST", `/apps/${id(appId)}/jobs`, body),
    getJob: (jobId: string) => request<JsonObject>("GET", `/jobs/${id(jobId)}`),
    cancelJob: (jobId: string) => request<JsonObject>("POST", `/jobs/${id(jobId)}/cancel`, {}),
    inspectPermissions: (appId: string) => request<JsonObject>("GET", `/apps/${id(appId)}/permissions`),
    listCapabilities: () => request<JsonObject>("GET", "/sdk/capabilities"),
    getCapability: (method: string) => request<JsonObject>("GET", `/sdk/capabilities/${id(method)}`),
    createPreviewSession: (body: JsonObject) => request<JsonObject>("POST", "/preview/sessions", body),
    getPreviewSession: (sessionId: string) => request<JsonObject>("GET", `/preview/sessions/${id(sessionId)}`),
    closePreviewSession: (sessionId: string) => request<JsonObject>("POST", `/preview/sessions/${id(sessionId)}/close`, {}),
    previewCommand: (sessionId: string, body: JsonObject) => request<JsonObject>("POST", `/preview/sessions/${id(sessionId)}/commands`, body),
  };
}
