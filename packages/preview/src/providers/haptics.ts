import { fail, ok, type MethodMetadata } from "./types.js";

/**
 * The registry pattern enum: protocol/capabilities/haptics.json,
 * `methods[haptics.play].input.properties.pattern.enum`. The same set the Android broker checks
 * (clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt `HAPTIC_PATTERNS`) and
 * that the Apple host maps onto WKHapticType / UINotificationFeedbackGenerator
 * (clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift `triggerHaptic(pattern:)`).
 */
const PATTERNS = new Set(["success", "failure", "warning", "click", "start", "stop"]);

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
