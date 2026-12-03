let csrfToken = '';
export function setCsrfToken(token: string) { csrfToken = token; }
export class ApiError extends Error {
  constructor(public status: number, public code: string, message: string, public requestId: string, public details?: unknown) { super(message); this.name = 'ApiError'; }
}
async function request<T>(path: string, method: string, body?: unknown): Promise<T> {
  const headers: Record<string,string> = { Accept:'application/json' };
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (method !== 'GET' && csrfToken) headers['X-CSRF-Token'] = csrfToken;
  const response = await fetch(`/api/v1${path}`, { method, credentials:'same-origin', headers, ...(body === undefined ? {} : {body: JSON.stringify(body)}) });
  if (!response.ok) {
    const payload = await response.json().catch(() => ({}));
    throw new ApiError(response.status, payload.error?.code ?? 'UNKNOWN', payload.error?.message ?? response.statusText, payload.requestId ?? response.headers.get('X-Request-Id') ?? '', payload.error?.details);
  }
  if (response.status === 204) return undefined as T;
  return response.json() as Promise<T>;
}
export const api = { get:<T,>(path:string) => request<T>(path,'GET'), post:<T,>(path:string,body?:unknown) => request<T>(path,'POST',body) };
