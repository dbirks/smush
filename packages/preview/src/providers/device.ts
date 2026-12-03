import { ok, type MethodMetadata } from "./types.js";

export const deviceMethods: MethodMetadata[] = [
  {
    id: "device.info",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(_args, ctx) {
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
    handler() {
      return ok({
        targets: ["watchos", "ios", "android", "preview"],
        protocolVersion: 1,
        runtimeVersion: "1.0.0",
        sdkVersion: "1.0.0",
      });
    },
  },
];
