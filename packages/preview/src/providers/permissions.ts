import { fail, ok, type MethodMetadata } from "./types.js";

export const permissionsMethods: MethodMetadata[] = [
  {
    id: "permissions.status",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const cap = args["capability"];
      if (typeof cap !== "string" || cap.length === 0) {
        return fail("INVALID_ARGUMENT", "capability is required");
      }
      return ok({ capability: cap, state: ctx.getPermissionState(cap) });
    },
  },
  {
    id: "permissions.request",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const cap = args["capability"];
      if (typeof cap !== "string" || cap.length === 0) {
        return fail("INVALID_ARGUMENT", "capability is required");
      }
      const current = ctx.getPermissionState(cap);
      if (current === "denied") {
        return ok({ capability: cap, state: "denied" });
      }
      ctx.setPermissionState(cap, "granted");
      return ok({ capability: cap, state: "granted" });
    },
  },
];
