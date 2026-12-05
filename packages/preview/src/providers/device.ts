import { rejectUnexpectedKeys } from "./log.js";
import { ok, type MethodMetadata } from "./types.js";

/**
 * Both device methods declare `input: { type: "object", properties: {}, additionalProperties: false }`
 * (protocol/capabilities/device.json), so any argument key is INVALID_ARGUMENT — the same unknown-key
 * check `providers/remote.ts` applies to ai.models / connections.list and `providers/log.ts` to log.*,
 * reached through the shared `rejectUnexpectedKeys` helper.
 */
const NO_ARGUMENTS: ReadonlySet<string> = new Set();

export const deviceMethods: MethodMetadata[] = [
  {
    id: "device.info",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const unexpected = rejectUnexpectedKeys(args, NO_ARGUMENTS, "device.info");
      if (unexpected) return unexpected;
      return ok({
        platform: "preview",
        screenClass: ctx.profile === "watch" ? "compact" : "regular",
        runtimeVersion: "1.0.0",
        sdkVersion: "1.0.0",
        locale: "en-US",
      });
    },
  },
  {
    id: "device.capabilities",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args) {
      const unexpected = rejectUnexpectedKeys(args, NO_ARGUMENTS, "device.capabilities");
      if (unexpected) return unexpected;
      return ok({
        targets: ["watchos", "ios", "android", "preview"],
        protocolVersion: 1,
        runtimeVersion: "1.0.0",
        sdkVersion: "1.0.0",
      });
    },
  },
];
