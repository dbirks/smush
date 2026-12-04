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

/** The context a job handler receives: the backend context plus the job identity (J-01, ARCHITECTURE §12). */
export type JobContext = BackendContext & { job: { id: string; type: string; attempt: number } };
/** One declared job kind's handler: same sandbox and budgets as `handle` (J-01). */
export type JobHandler<I = unknown, R = unknown> = (input: I, ctx: JobContext) => R | Promise<R>;

/** Identity helper that pins the per-kind input/result types of a `jobs` export (J-01). */
export function defineJobs<T extends Record<string, JobHandler>>(jobs: T): T {
  return jobs;
}

/** A router: one entry per registered method/path pair, collected for the 405 `Allow` header. */
export interface Router {
  /** Register a handler; `path` may contain `:param` segments. */
  on(method: string, path: string, handler: RouteHandler): void;
  /** Dispatch one request through the registered routes. */
  handle: Handler;
  /** Methods registered for a path (`GET, POST`); empty when no route matches. */
  allows(path: string): string[];
}

/** Bind the invocation identity to the sandbox-provided capabilities. */
export function context(identity: Pick<BackendContext, "appId" | "deviceId" | "generation">): BackendContext {
  const sandbox = (globalThis as unknown as { smush?: Pick<BackendContext, "db" | "log"> }).smush;
  if (!sandbox || typeof sandbox.db?.get !== "function" || typeof sandbox.log !== "function") {
    throw new Error("smush backend: globalThis.smush is not installed (this code must run inside a Smush backend sandbox)");
  }
  const db = sandbox.db;
  // Wrap so a host that swaps its sandbox object mid-request still cannot be reached through a stale ref,
  // and so app code can never see `undefined` where a capability should be.
  return {
    ...identity,
    db: {
      get: (key) => db.get(String(key)),
      set: (key, value) => db.set(String(key), value),
      delete: (key) => db.delete(String(key)),
      list: (prefix, limit) => db.list(String(prefix), limit),
    },
    log: (level, msg) => sandbox.log(String(level), String(msg)),
  };
}

export function json(status: number, body: unknown): BackendResponse {
  return { status, headers: { "content-type": "application/json" }, body };
}

/** 404 for a path no route matched. */
export function notFound(): BackendResponse {
  return json(404, { error: "Not found" });
}

/** 405 for a known path called with the wrong method, carrying the allowed methods. */
export function methodNotAllowed(allowed: readonly string[]): BackendResponse {
  return {
    status: 405,
    headers: { "content-type": "application/json", allow: [...new Set(allowed.map((method) => method.toUpperCase()))].sort().join(", ") },
    body: { error: "Method not allowed" },
  };
}

export class HttpError extends Error {
  constructor(public readonly status: number, message: string, public readonly details?: Record<string, unknown>) {
    super(message);
    this.name = "HttpError";
  }
}

function split(path: string): string[] {
  return path.split("?")[0]!.split("#")[0]!.split("/");
}

/** True when every non-`:param` segment of `pattern` equals the incoming segment. */
function literalMatch(pattern: readonly string[], parts: readonly string[]): boolean {
  return pattern.every((segment, index) => segment.startsWith(":") || segment === parts[index]);
}

/**
 * Minimal path router for `smush.toml [[backend.http]]` handlers: `:param` segments are decoded and handed
 * to the handler, an `HttpError` becomes a JSON problem, any other throw bubbles up to the host, an unknown
 * path answers 404 and a known path with the wrong method answers 405 with an `Allow` header.
 */
export function router(): Router {
  const routes: { method: string; parts: string[]; handler: RouteHandler }[] = [];
  return {
    on(method, path, handler) {
      if (typeof method !== "string" || method === "") throw new TypeError("router.on: method must be a non-empty string");
      if (typeof path !== "string" || !path.startsWith("/")) throw new TypeError(`router.on: path must start with "/": ${String(path)}`);
      if (typeof handler !== "function") throw new TypeError("router.on: handler must be a function");
      routes.push({ method: method.toUpperCase(), parts: split(path), handler });
    },
    allows(path) {
      const parts = split(path);
      return [...new Set(routes.filter((route) => route.parts.length === parts.length && literalMatch(route.parts, parts)).map((route) => route.method))].sort();
    },
    async handle(req, ctx) {
      const parts = split(req.path);
      const wanted = req.method.toUpperCase();
      const allowed = new Set<string>();
      for (const route of routes) {
        if (route.parts.length !== parts.length) continue;
        const params: Record<string, string> = {};
        let matches = true;
        for (let i = 0; i < parts.length; i += 1) {
          const pattern = route.parts[i]!;
          const part = parts[i]!;
          if (pattern.startsWith(":")) {
            try {
              params[pattern.slice(1)] = decodeURIComponent(part);
            } catch {
              matches = false;
              break;
            }
          } else if (pattern !== part) {
            matches = false;
            break;
          }
        }
        if (!matches) continue;
        if (route.method !== wanted) {
          allowed.add(route.method);
          continue;
        }
        try {
          return await route.handler(req, ctx, params);
        } catch (err) {
          if (err instanceof HttpError) {
            const body: Record<string, unknown> = { error: err.message };
            if (err.details !== undefined) body["details"] = err.details;
            return json(err.status, body);
          }
          throw err;
        }
      }
      if (allowed.size > 0) return methodNotAllowed([...allowed]);
      return notFound();
    },
  };
}
