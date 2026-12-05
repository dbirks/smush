import { rejectUnexpectedKeys } from "./log.js";
import { ok, type MethodMetadata } from "./types.js";

/**
 * `config.get` declares `input: { type: "object", properties: {}, additionalProperties: false }`
 * (protocol/capabilities/config.json), so every argument key is INVALID_ARGUMENT. The Apple host
 * applies the same guard (`CapabilityBroker.swift:373`, "config.get takes no arguments") and so does
 * Android (`CapabilityBroker.kt` `configResult`). Same unknown-key check as the other preview
 * providers use, via `rejectUnexpectedKeys` from providers/log.js.
 */
const NO_ARGUMENTS: ReadonlySet<string> = new Set();

export const configMethods: MethodMetadata[] = [
  {
    id: "config.get",
    version: 1,
    grant: null,
    location: "device",
    offline: "works",
    handler(args, ctx) {
      const unexpected = rejectUnexpectedKeys(args, NO_ARGUMENTS, "config.get");
      if (unexpected) return unexpected;
      return ok({
        values: ctx.fixtures.config?.values ?? {},
        aliases: ctx.fixtures.config?.aliases ?? {},
      });
    },
  },
];
