import { fail, ok, type MethodMetadata, type ProviderResult } from "./types.js";

/** `alias` pattern from protocol/capabilities/{ai,connections}.json. */
const ALIAS_RE = /^[a-z][a-z0-9-]{0,63}$/;

/** Registry output `maxItems` for ai.models. */
const MAX_MODEL_ROWS = 64;
/** Registry output `maxItems` for the capability flags of one ai.models row. */
const MAX_MODEL_CAPABILITIES = 8;
/** ai.models capability enum (protocol/capabilities/ai.json). */
const MODEL_CAPABILITIES = new Set(["chat", "streaming", "vision", "tools", "audio", "json_mode"]);
/** connections.list method enum (protocol/capabilities/connections.json). */
const CONNECTION_METHODS = new Set(["GET", "POST", "PUT", "PATCH", "DELETE"]);
/** connections.list pathPrefixes item pattern and maxItems. */
const PATH_PREFIX_RE = /^\/[A-Za-z0-9._\/-]{0,255}$/;
const MAX_PATH_PREFIXES = 16;
/** Rows the preview reports when a fixture declares no grants of its own. */
const DEFAULT_METHODS = ["GET", "POST"];
const DEFAULT_PATH_PREFIXES = ["/"];

function isPlainObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

/**
 * Both ai.models and connections.list declare `input: { type: "object", properties: {},
 * additionalProperties: false }`, so any argument key is unknown and INVALID_ARGUMENT is declared.
 * Same shape of unknown-key check as db.ts's `hasOnlyKeys()`.
 */
function rejectArguments(method: string, args: Record<string, unknown>): ProviderResult | null {
  const key = Object.keys(args)[0];
  if (key === undefined) return null;
  return fail("INVALID_ARGUMENT", `${method} takes no arguments (received '${key}')`);
}

/** Keep the fixture entries of an array that the registry allows, up to its maxItems. */
function registryStrings(value: unknown, allowed: (item: string) => boolean, maxItems: number): string[] {
  if (!Array.isArray(value)) return [];
  return value.filter((item): item is string => typeof item === "string" && allowed(item)).slice(0, maxItems);
}

/**
 * Project one ai.models fixture row to exactly the registry-declared properties. The registry sets
 * `additionalProperties: false` on the item, so undeclared fixture fields (an operator-configured
 * credential, say) must never be echoed to the app; rows that cannot satisfy the item schema are
 * dropped rather than emitted broken.
 */
function projectModelRow(row: unknown): { alias: string; capabilities: string[] } | null {
  if (!isPlainObject(row)) return null;
  const alias = row["alias"];
  if (typeof alias !== "string" || !ALIAS_RE.test(alias)) return null;
  return {
    alias,
    capabilities: registryStrings(row["capabilities"], (item) => MODEL_CAPABILITIES.has(item), MAX_MODEL_CAPABILITIES),
  };
}

/**
 * Project one connections fixture entry to a connections.list row, honouring the per-connection
 * `methods` / `pathPrefixes` a preview fixture may grant and falling back to the platform defaults.
 * Only the safe alias row is emitted — never the canned response, headers or secrets.
 */
function projectConnectionRow(alias: string, fixture: unknown): { alias: string; methods: string[]; pathPrefixes: string[] } {
  const row = isPlainObject(fixture) ? fixture : {};
  const methods = registryStrings(row["methods"], (item) => CONNECTION_METHODS.has(item), CONNECTION_METHODS.size);
  const pathPrefixes = registryStrings(row["pathPrefixes"], (item) => PATH_PREFIX_RE.test(item), MAX_PATH_PREFIXES);
  return {
    alias,
    methods: methods.length > 0 ? methods : [...DEFAULT_METHODS],
    // pathPrefixes declares minItems: 1, so an empty/invalid grant falls back to the root prefix.
    pathPrefixes: pathPrefixes.length > 0 ? pathPrefixes : [...DEFAULT_PATH_PREFIXES],
  };
}

export const remoteAndMiscMethods: MethodMetadata[] = [
  {
    id: "connections.list",
    version: 1,
    grant: "connections",
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const bad = rejectArguments("connections.list", args);
      if (bad) return bad;
      const conns = ctx.fixtures.connections;
      if (!conns) return ok([]);
      const rows: Array<{ alias: string; methods: string[]; pathPrefixes: string[] }> = [];
      for (const [key, fixture] of Object.entries(conns)) {
        // connections.request also accepts "alias:METHOD /path" canned-response keys; those are not
        // aliases and would break the output schema's alias pattern, so skip them here.
        if (!ALIAS_RE.test(key)) continue;
        rows.push(projectConnectionRow(key, fixture));
      }
      return ok(rows);
    },
  },
  {
    id: "connections.request",
    version: 1,
    grant: "connections",
    location: "server",
    offline: "unavailable",
    handler(args, ctx) {
      const alias = args["alias"];
      const method = args["method"];
      const reqPath = args["path"];
      if (typeof alias !== "string" || typeof method !== "string" || typeof reqPath !== "string") {
        return fail("INVALID_ARGUMENT", "alias, method, and path are required");
      }
      const conns = ctx.fixtures.connections;
      if (!conns) {
        return fail("UNAVAILABLE", "No connection fixtures configured in preview");
      }
      const key = `${alias}:${method.toUpperCase()} ${reqPath}`;
      const canned = conns[key] ?? conns[alias];
      if (canned === undefined) {
        return fail("UNAVAILABLE", `No fixture response for connection '${key}'`);
      }
      return ok(
        typeof canned === "object" && canned !== null && "status" in canned
          ? canned
          : { status: 200, headers: { "content-type": "application/json" }, body: canned, truncated: false },
      );
    },
  },
  {
    id: "backend.request",
    version: 1,
    grant: "backend",
    location: "server",
    offline: "unavailable",
    handler(args, ctx) {
      const method = args["method"];
      const reqPath = args["path"];
      if (typeof method !== "string" || typeof reqPath !== "string") {
        return fail("INVALID_ARGUMENT", "method and path are required");
      }
      const backend = ctx.fixtures.backend;
      if (!backend) {
        return fail("UNAVAILABLE", "No backend fixtures configured in preview");
      }
      const key = `${method.toUpperCase()} ${reqPath}`;
      const canned = backend[key] ?? backend[reqPath];
      if (canned === undefined) {
        return fail("UNAVAILABLE", `No backend fixture response for '${key}'`);
      }
      return ok(
        typeof canned === "object" && canned !== null && "status" in canned
          ? canned
          : { status: 200, headers: { "content-type": "application/json" }, body: canned },
      );
    },
  },
  {
    id: "ai.models",
    version: 1,
    grant: "ai.chat",
    location: "server",
    offline: "unavailable",
    handler(args, ctx) {
      const bad = rejectArguments("ai.models", args);
      if (bad) return bad;
      const ai = ctx.fixtures.ai;
      if (!ai) {
        return fail("UNAVAILABLE", "No AI fixtures configured in preview");
      }
      const models = ai["models"];
      if (!Array.isArray(models)) return ok([{ alias: "default", capabilities: ["chat"] }]);
      return ok(
        models
          .map(projectModelRow)
          .filter((row): row is { alias: string; capabilities: string[] } => row !== null)
          .slice(0, MAX_MODEL_ROWS),
      );
    },
  },
  {
    id: "ai.chat",
    version: 1,
    grant: "ai.chat",
    location: "server",
    offline: "unavailable",
    handler(args, ctx) {
      if (!Array.isArray(args["messages"])) {
        return fail("INVALID_ARGUMENT", "messages array is required");
      }
      const ai = ctx.fixtures.ai;
      if (!ai) {
        return fail("UNAVAILABLE", "No AI fixtures configured in preview");
      }
      const canned = ai["chat"];
      if (canned === undefined) {
        return fail("UNAVAILABLE", "No ai.chat fixture configured in preview");
      }
      return ok(
        typeof canned === "object" && canned !== null && "content" in canned
          ? canned
          : { content: String(canned), model: "preview-fake-1", finishReason: "stop" },
      );
    },
  },
  {
    id: "apps.listInstalled",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(_args, ctx) {
      return ok(ctx.fixtures.apps ?? []);
    },
  },
  {
    id: "ui.alert",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const title = typeof args["title"] === "string" ? args["title"] : "Alert";
      ctx.addLog("info", `[ui.alert] ${title}`);
      return ok({ dismissed: true });
    },
  },
  {
    id: "ui.toast",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const message = typeof args["message"] === "string" ? args["message"] : "";
      ctx.addLog("info", `[ui.toast] ${message}`);
      return ok({ shown: true });
    },
  },
];
