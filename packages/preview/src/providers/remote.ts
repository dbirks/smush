import { fail, ok, type MethodMetadata } from "./types.js";

export const remoteAndMiscMethods: MethodMetadata[] = [
  {
    id: "connections.list",
    version: 1,
    grant: "connections",
    location: "device",
    offline: "works",
    handler(_args, ctx) {
      const conns = ctx.fixtures.connections;
      if (!conns) return ok([]);
      return ok(
        Object.keys(conns).map((alias) => ({
          alias,
          methods: ["GET", "POST"],
          pathPrefixes: ["/"],
        })),
      );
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
    handler(_args, ctx) {
      const ai = ctx.fixtures.ai;
      if (!ai) {
        return fail("UNAVAILABLE", "No AI fixtures configured in preview");
      }
      const models = ai["models"];
      return ok(Array.isArray(models) ? models : [{ alias: "default", capabilities: ["chat"] }]);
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
