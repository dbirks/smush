import { ok, type MethodMetadata } from "./types.js";

export const configMethods: MethodMetadata[] = [
  {
    id: "config.get",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(_args, ctx) {
      return ok({
        values: ctx.fixtures.config?.values ?? {},
        aliases: ctx.fixtures.config?.aliases ?? {},
      });
    },
  },
];
