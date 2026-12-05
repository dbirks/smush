/// <reference types="vite/client" />

import targetGapsRaw from "../../../../protocol/target-gaps.json?raw";
import { rejectUnexpectedKeys } from "./log.js";
import { PREVIEW_REGISTRY_ROWS, type DescribeRow } from "./registry-rows.js";
import { fail, ok, type MethodMetadata } from "./types.js";
import type { PreviewProfile } from "../protocol/types.js";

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

/**
 * Accepted device gaps (protocol/target-gaps.json, read as a raw string so the browser bundle carries
 * the file and not a hand-copied list — same `?raw` import web/src/pages/Sdk.tsx uses).
 *
 * `capabilities.status` consults it (RR36-008). Both native hosts answer `supported:false` /
 * `reason:"not_supported"` for the methods they do not dispatch, while the preview registers every
 * registry row, so without this the preview would advertise `supported:true` for a method a watch
 * refuses with `UNAVAILABLE` — today exactly one method: `ai.models`, an admin-only route with no
 * device API (docs/DECISIONS.md, `node scripts/check-target-matrix.mjs`).
 */
type GapTarget = "watchos" | "ios" | "android" | "preview";
type TargetGaps = { [method: string]: { [target in GapTarget]?: string } };

/** Registry target for each preview profile; the preview emulates one device per session. */
const GAP_TARGET_BY_PROFILE: Record<PreviewProfile, GapTarget> = {
  watch: "watchos",
  iphone: "ios",
  android: "android",
};

/** The other host family for a preview profile: Apple is one host for watchOS + iOS. */
const OTHER_HOST_TARGETS: Record<GapTarget, readonly GapTarget[]> = {
  watchos: ["ios", "android"],
  ios: ["watchos", "android"],
  android: ["watchos", "ios"],
  preview: ["watchos", "ios", "android"],
};

const targetGaps: TargetGaps = parseTargetGaps(targetGapsRaw);

/** Parse the gap file; malformed or missing data must not break the host, it only means "no gaps". */
function parseTargetGaps(raw: string): TargetGaps {
  try {
    const parsed: unknown = JSON.parse(raw);
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed)) return {};
    return parsed as TargetGaps;
  } catch {
    return {};
  }
}

/**
 * True when the hosts this session stands in for both record the method as an accepted gap, so the
 * preview must report it unsupported too. An explicit `preview` entry is authoritative on its own;
 * a gap only one host family recorded is not enough — the preview then keeps advertising the method
 * it does implement (RR36-008: "only diverge where the devices agree").
 */
function gappedForProfile(methodId: string, profile: PreviewProfile): boolean {
  const entry = targetGaps[methodId];
  if (!entry) return false;
  if (typeof entry["preview"] === "string" && entry["preview"]!.length > 0) return true;
  const own = GAP_TARGET_BY_PROFILE[profile];
  if (typeof entry[own] !== "string" || entry[own] === "") return false;
  return OTHER_HOST_TARGETS[own].some(
    (other) => typeof entry[other] === "string" && (entry[other] as string).length > 0,
  );
}

/**
 * The `supported:false` / `reason:"not_supported"` availability report both native hosts give for a
 * registered method outside their implemented set (CapabilityContractTest
 * `.statusAdvertisesExactlyTheMethodsThisHostSupports`), reused for the recorded-gap case.
 */
function unsupportedRow(online: boolean) {
  return {
    supported: false,
    configured: false,
    granted: false,
    online,
    available: false,
    // Registry enum value (capabilities.status output.reason), as on Android
    // (CapabilityBroker.kt `capabilitiesStatusResult`) and Apple (CapabilityBroker.swift).
    reason: "not_supported",
  };
}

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
          return ok(unsupportedRow(online));
        }
        if (gappedForProfile(methodId, ctx.profile)) {
          // RR36-008: the preview registers all 53 rows, so a method both native hosts deliberately
          // do not dispatch (protocol/target-gaps.json) would otherwise be advertised `supported:true`
          // here while the device refuses it with `UNAVAILABLE`. Answer like the hosts do.
          return ok(unsupportedRow(online));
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
