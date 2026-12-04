import { fail, ok, type MethodMetadata } from "./types.js";

export const voiceMethods: MethodMetadata[] = [
  {
    id: "voice.dictate",
    version: 1,
    grant: "voice",
    location: "device",
    offline: "platform-dependent",
    handler(args, ctx) {
      if (args["mode"] !== undefined && args["mode"] !== "capture" && args["mode"] !== "short") {
        return fail("INVALID_ARGUMENT", "mode must be 'capture' or 'short'");
      }
      if (args["prompt"] !== undefined && (typeof args["prompt"] !== "string" || args["prompt"].length === 0)) {
        return fail("INVALID_ARGUMENT", "prompt must be a non-empty string");
      }
      const text = ctx.sim.dictationText;
      if (typeof text === "string") {
        return ok({ cancelled: false, text, source: "typed" });
      }
      return ok({ cancelled: true, source: "typed" });
    },
  },
  {
    id: "voice.record",
    version: 1,
    grant: "voice",
    location: "device",
    offline: "platform-dependent",
    handler(args, ctx) {
      if (ctx.sim.dictationText === null) {
        return ok({ cancelled: true });
      }
      const maxSec = typeof args["maxSeconds"] === "number" ? args["maxSeconds"] : 30;
      const durationMs = Math.min(maxSec * 1000, 3000);
      return ok({
        cancelled: false,
        handle: "rec_preview_01",
        durationMs,
        bytes: 48000,
      });
    },
  },
  {
    id: "voice.transcribe",
    version: 1,
    grant: "voice",
    location: "server",
    // Registry offline: "unavailable" (RR12-007): nothing is queued; the dispatcher
    // answers OFFLINE for server methods while the offline sim is on.
    offline: "unavailable",
    handler(_args, ctx) {
      if (typeof ctx.sim.dictationText === "string") {
        return ok({ text: ctx.sim.dictationText, language: "en", durationMs: 1200 });
      }
      return fail("UNAVAILABLE", "No canned transcription or dictationText simulated");
    },
  },
];
