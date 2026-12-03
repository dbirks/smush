import type {
  LogLevel,
  PermissionState,
  PreviewFixtures,
  PreviewManifest,
  PreviewProfile,
  SimSettings,
  SmushError,
  SmushErrorCode,
} from "../protocol/types.js";

export type ProviderResult =
  | { ok: true; result: unknown }
  | { ok: false; error: SmushError };

export interface ProviderContext {
  profile: PreviewProfile;
  manifest: PreviewManifest;
  fixtures: PreviewFixtures;
  sim: SimSettings;
  now: () => number;
  addLog: (level: LogLevel, message: string) => void;
  triggerHapticPulse?: (pattern: string) => void;
  getPermissionState: (capability: string) => PermissionState;
  setPermissionState: (capability: string, state: PermissionState) => void;
}

export interface MethodMetadata {
  id: string;
  version: number;
  grant: string | null;
  location: "device" | "server";
  offline: "works" | "unavailable" | "queued" | "platform-dependent";
  handler: (args: Record<string, unknown>, ctx: ProviderContext) => ProviderResult;
}

export function ok(result: unknown): ProviderResult {
  return { ok: true, result };
}

export function fail(
  code: SmushErrorCode,
  message: string,
  retryable = false,
  details?: Record<string, unknown>,
): ProviderResult {
  return {
    ok: false,
    error: details ? { code, message, retryable, details } : { code, message, retryable },
  };
}
