import { fail, ok, type MethodMetadata } from "./types.js";

export function createCapabilitiesMethods(getCatalog: () => MethodMetadata[]): MethodMetadata[] {
  return [
    {
      id: "capabilities.describe",
      version: 1,
      grant: null,
      location: "device",
      offline: "works",
      handler(args) {
        const filter = args["method"];
        if (filter !== undefined && typeof filter !== "string") {
          return fail("INVALID_ARGUMENT", "method filter must be string");
        }
        const catalog = getCatalog();
        const matched = filter ? catalog.filter((m) => m.id === filter) : catalog;
        return ok({
          methods: matched.map((m) => ({
            id: m.id,
            version: m.version,
            grant: m.grant,
            targets: ["watchos", "ios", "android", "preview"],
            location: m.location,
            offline: m.offline,
          })),
        });
      },
    },
    {
      id: "capabilities.status",
      version: 1,
      grant: null,
      location: "device",
      offline: "works",
      handler(args, ctx) {
        const methodId = args["method"];
        if (typeof methodId !== "string" || methodId.length === 0) {
          return fail("INVALID_ARGUMENT", "method is required");
        }
        const meta = getCatalog().find((m) => m.id === methodId);
        if (!meta) {
          return ok({
            supported: false,
            configured: false,
            granted: false,
            online: !ctx.sim.offline,
            available: false,
            reason: "unsupported",
          });
        }
        const online = !ctx.sim.offline;
        const granted = meta.grant ? ctx.getPermissionState(meta.grant) === "granted" : true;
        let configured = true;
        if (methodId.startsWith("ai.")) configured = ctx.fixtures.ai !== undefined;
        if (methodId.startsWith("backend.")) configured = ctx.fixtures.backend !== undefined;
        if (methodId === "connections.request") configured = ctx.fixtures.connections !== undefined;
        const offlineOk = meta.location === "device" || online;
        const available = granted && configured && offlineOk;
        let reason: string | undefined;
        if (!granted) reason = "denied";
        else if (!offlineOk) reason = "offline";
        else if (!configured) reason = "not_configured";
        return ok({
          supported: true,
          configured,
          granted,
          online,
          available,
          ...(reason ? { reason } : {}),
        });
      },
    },
  ];
}
