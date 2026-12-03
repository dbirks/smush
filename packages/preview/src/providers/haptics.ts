import { fail, ok, type MethodMetadata } from "./types.js";

const PATTERNS = new Set(["tap", "click", "success", "warning", "error", "notification"]);

export const hapticsMethods: MethodMetadata[] = [
  {
    id: "haptics.play",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const pattern = args["pattern"];
      if (typeof pattern !== "string" || !PATTERNS.has(pattern)) {
        return fail("INVALID_ARGUMENT", "unsupported haptic pattern");
      }
      ctx.addLog("info", `[haptics] ${pattern}`);
      ctx.triggerHapticPulse?.(pattern);
      return ok({ played: true, simulated: true });
    },
  },
];
