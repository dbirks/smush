import { rejectUnexpectedKeys } from "./log.js";
import { PREVIEW_REGISTRY_ROWS, type DescribeRow } from "./registry-rows.js";
import { fail, ok, type MethodMetadata } from "./types.js";

/**
 * `capabilities.describe` filter (protocol/capabilities/capabilities.json, input.method): a string
 * matching `^[a-z][a-zA-Z]*(\.[a-z][a-zA-Z]*)?$`, max length 64, required, no other keys. Same
 * reading as clients/android/core/src/main/kotlin/com/smush/core/CapabilityBroker.kt
 * `capabilitiesDescribeResult` (namespace filter, then `NOT_FOUND` on an empty match) and
 * clients/apple/Packages/SmushCore/Sources/SmushCore/CapabilityBroker.swift `handleCapabilities`.
 */
const DESCRIBE_FILTER = /^[a-z][a-zA-Z]*(\.[a-z][a-zA-Z]*)?$/;
const DESCRIBE_KEYS: ReadonlySet<string> = new Set(["method"]);
/** `capabilities.status` input.method pattern (same file, stricter: full method id only). */
const METHOD_ID = /^[a-z][a-zA-Z]*\.[a-z][a-zA-Z]*$/;
const STATUS_KEYS: ReadonlySet<string> = new Set(["method"]);
/** Output `methods.maxItems` on capabilities.describe; a namespace match always stays under it. */
const MAX_DESCRIBE_ROWS = 32;
/** `targets` of every registry method the preview registers (all four targets). */
const PREVIEW_TARGETS = ["watchos", "ios", "android", "preview"];

const rowsById = new Map<string, DescribeRow>(PREVIEW_REGISTRY_ROWS.map((row) => [row.id, row] as const));

/** Copy a canonical row so callers can never mutate the committed table through a result. */
function copyRow(row: DescribeRow): DescribeRow {
  return { ...row, targets: [...row.targets], errors: [...row.errors] };
}

/**
 * Row for a method the preview registers that has no canonical row (should not happen: the table
 * and the registry are kept in step by test/coverage2.test.ts). Filled in from the preview's own
 * metadata under the registry timeout policy of protocol/capabilities/check.mjs so the result still
 * satisfies the describe item schema instead of answering with a broken row.
 */
function fallbackRow(meta: MethodMetadata): DescribeRow {
  const { id, version, grant, location, offline } = meta;
  const interaction = offline === "works" ? "query" : "mutation";
  return {
    id,
    version,
    grant,
    targets: [...PREVIEW_TARGETS],
    location,
    interaction,
    offline,
    timeoutMs: location === "server" ? 30000 : interaction === "query" ? 5000 : 10000,
    errors: ["INVALID_ARGUMENT", "INTERNAL"],
    sensitive: false,
    idempotent: interaction === "query",
    description: `Capability ${id} (no canonical registry row).`,
  };
}

export function createCapabilitiesMethods(getCatalog: () => MethodMetadata[]): MethodMetadata[] {
  return [
    {
      id: "capabilities.describe",
      version: 1,
      grant: null,
      location: "device",
      offline: "works",
      handler(args) {
        const unexpected = rejectUnexpectedKeys(args, DESCRIBE_KEYS, "capabilities.describe");
        if (unexpected) return unexpected;
        const filter = args["method"];
        if (typeof filter !== "string" || filter.length > 64 || !DESCRIBE_FILTER.test(filter)) {
          return fail("INVALID_ARGUMENT", "capabilities.describe needs a method or namespace filter");
        }
        // A namespace filter matches every id below it, an exact id matches one (Android's
        // `capabilitiesDescribeResult` and Apple's `handleCapabilities` read the filter the same way).
        const isNamespace = !filter.includes(".");
        const prefix = `${filter}.`;
        const matched = getCatalog()
          .filter((m) => m.id === filter || (isNamespace && m.id.startsWith(prefix)))
          .map((m) => rowsById.get(m.id) ?? fallbackRow(m))
          // Canonical order, as the Android `CAPABILITY_INFO_LINES` table and the registry files sort.
          .sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0))
          .slice(0, MAX_DESCRIBE_ROWS);
        if (matched.length === 0) {
          return fail("NOT_FOUND", `capability '${filter}' is not in the registry`);
        }
        return ok({ methods: matched.map(copyRow) });
      },
    },
    {
      id: "capabilities.status",
      version: 1,
      grant: null,
      location: "device",
      offline: "works",
      handler(args, ctx) {
        const unexpected = rejectUnexpectedKeys(args, STATUS_KEYS, "capabilities.status");
        if (unexpected) return unexpected;
        const methodId = args["method"];
        if (typeof methodId !== "string" || methodId.length === 0 || methodId.length > 64 || !METHOD_ID.test(methodId)) {
          return fail("INVALID_ARGUMENT", "method is required and must be a capability method id");
        }
        const online = !ctx.sim.offline;
        const meta = getCatalog().find((m) => m.id === methodId);
        if (!meta && !rowsById.has(methodId)) {
          // No registry record at all: this is the protocol's NOT_FOUND, not an availability
          // report. Both native hosts answer the same way for an id they do not know
          // (CapabilityBroker.kt `capabilitiesStatusResult`: "Unknown capability method: $method";
          // CapabilityBroker.swift `handleCapabilities` reads `registryMetadataById` the same way),
          // and capabilities.describe already fails like this in this file.
          return fail("NOT_FOUND", `Unknown capability method: ${methodId}`);
        }
        if (!meta) {
          // A method that *is* in the registry but that this preview host does not implement:
          // an ordinary availability report with the registry's `not_supported` reason, exactly
          // what the hosts answer for a registered method outside their implemented set
          // (CapabilityContractTest.statusAdvertisesExactlyTheMethodsThisHostSupports).
          return ok({
            supported: false,
            configured: false,
            granted: false,
            online,
            available: false,
            // Registry enum value (capabilities.status output.reason), as on Android
            // (CapabilityBroker.kt `capabilitiesStatusResult`) and Apple (CapabilityBroker.swift).
            reason: "not_supported",
          });
        }
        const granted = meta.grant ? ctx.getPermissionState(meta.grant) === "granted" : true;
        let configured = true;
        if (methodId.startsWith("ai.")) configured = ctx.fixtures.ai !== undefined;
        if (methodId.startsWith("backend.")) configured = ctx.fixtures.backend !== undefined;
        if (methodId === "connections.request") configured = ctx.fixtures.connections !== undefined;
        const offlineOk = meta.location === "device" || online;
        const available = granted && configured && offlineOk;
        // Reason precedence follows the Apple host (granted, then configured, then offline).
        let reason: string | undefined;
        if (!granted) reason = "not_granted";
        else if (!configured) reason = "not_configured";
        else if (!offlineOk) reason = "offline";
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
