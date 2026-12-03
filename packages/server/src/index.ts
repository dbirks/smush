export interface BackendRequest { method: string; path: string; headers: Record<string, string>; body?: unknown; requestId: string }
export interface BackendResponse { status: number; headers?: Record<string, string>; body?: unknown }
export interface BackendDB {
  get(key: string): Promise<unknown>;
  set(key: string, value: unknown): Promise<void>;
  delete(key: string): Promise<void>;
  list(prefix: string, limit: number): Promise<string[]>;
}
export interface BackendContext { appId: string; deviceId: string; generation: number; db: BackendDB; log(level: string, msg: string): void }
export type Handler = (req: BackendRequest, ctx: BackendContext) => Promise<BackendResponse>;
export type RouteHandler = (req: BackendRequest, ctx: BackendContext, params: Record<string, string>) => Promise<BackendResponse>;

/** Bind the invocation identity to the sandbox-provided capabilities. */
export function context(identity: Pick<BackendContext, "appId" | "deviceId" | "generation">): BackendContext {
  const sandbox = (globalThis as unknown as { smush: Pick<BackendContext, "db" | "log"> }).smush;
  return { ...identity, db: sandbox.db, log: (level, msg) => sandbox.log(level, msg) };
}
export function json(status: number, body: unknown): BackendResponse { return { status, headers: { "content-type": "application/json" }, body }; }
export class HttpError extends Error {
  constructor(public readonly status: number, message: string) { super(message); this.name = "HttpError"; }
}
export function router(): { on(method: string, path: string, handler: RouteHandler): void; handle: Handler } {
  const routes: { method: string; parts: string[]; handler: RouteHandler }[] = [];
  return {
    on(method, path, handler) { routes.push({ method: method.toUpperCase(), parts: path.split("/"), handler }); },
    async handle(req, ctx) {
      const parts = req.path.split("?")[0]!.split("/");
      for (const route of routes) {
        if (route.method !== req.method.toUpperCase() || route.parts.length !== parts.length) continue;
        const params: Record<string, string> = {};
        let matches = true;
        for (let i = 0; i < parts.length; i++) {
          const pattern = route.parts[i]!; const part = parts[i]!;
          if (pattern.startsWith(":")) { try { params[pattern.slice(1)] = decodeURIComponent(part); } catch { matches = false; break; } }
          else if (pattern !== part) { matches = false; break; }
        }
        if (matches) { try { return await route.handler(req, ctx, params); } catch (err) { if (err instanceof HttpError) return json(err.status, { error: err.message }); throw err; } }
      }
      return json(404, { error: "Not found" });
    },
  };
}
