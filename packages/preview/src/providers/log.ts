import type { LogLevel } from "../protocol/types.js";
import { fail, ok, type MethodMetadata } from "./types.js";

function makeLogMethod(level: LogLevel): MethodMetadata {
  return {
    id: `log.${level}`,
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const msg = args["message"];
      if (typeof msg !== "string" || msg.length === 0 || msg.length > 4096) {
        return fail("INVALID_ARGUMENT", "log message must be a non-empty string <= 4096 chars");
      }
      const data = args["data"];
      const suffix = data !== undefined ? ` ${JSON.stringify(data)}` : "";
      ctx.addLog(level, `${msg}${suffix}`.slice(0, 8192));
      return ok({ accepted: true });
    },
  };
}

export const logMethods: MethodMetadata[] = [
  makeLogMethod("debug"),
  makeLogMethod("info"),
  makeLogMethod("warn"),
  makeLogMethod("error"),
];
