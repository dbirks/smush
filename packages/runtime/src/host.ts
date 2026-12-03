/**
 * The only surface the guest may touch outside its own realm: the host globals documented in
 * docs/ARCHITECTURE.md §6.1. Nothing DOM- or Node-specific is referenced anywhere else in this package.
 */

/** Provided by the host before the bundle is evaluated. */
export interface HostGlobals {
  /** guest → host message (single JSON string, ≤ 1 MiB) */
  post(json: string): void;
  /** ms since epoch; deterministic in tests */
  now(): number;
  /**
   * Optional per-instance seed used to build `instanceId` (ui-event / ui-tree correlation).
   * Hosts that do not provide it get a runtime-local counter.
   */
  instanceId?: string;
}

export interface ConsoleLike {
  log(...args: unknown[]): void;
  info(...args: unknown[]): void;
  warn(...args: unknown[]): void;
  error(...args: unknown[]): void;
  debug(...args: unknown[]): void;
}

export type TimerHandle = unknown;

interface GuestGlobals {
  __smushHost?: HostGlobals;
  __smushGuest?: { receive(json: string): void; start?(): Promise<void> | undefined };
  __smushApp?: { kind: string; default: unknown };
  setTimeout?: (fn: () => void, ms: number) => TimerHandle;
  clearTimeout?: (handle: TimerHandle) => void;
  console?: ConsoleLike;
}

export function globals(): GuestGlobals {
  return globalThis as unknown as GuestGlobals;
}

export function hostGlobals(): HostGlobals | undefined {
  const host = globals().__smushHost;
  return host && typeof host.post === "function" && typeof host.now === "function" ? host : undefined;
}

/** Host-provided timer; the runtime never polyfills them (R-01: controlled timers). */
export function setHostTimer(fn: () => void, ms: number): TimerHandle | undefined {
  const impl = globals().setTimeout;
  if (typeof impl !== "function") return undefined;
  return impl.call(globalThis, fn, ms);
}

export function clearHostTimer(handle: TimerHandle | undefined): void {
  const impl = globals().clearTimeout;
  if (handle === undefined || typeof impl !== "function") return;
  impl.call(globalThis, handle);
}

let instanceCounter = 0;
let cachedInstanceId: string | undefined;

/** "i" + host seed, or a runtime-local counter; stable for the life of this runtime. */
export function getInstanceId(): string {
  if (cachedInstanceId !== undefined) return cachedInstanceId;
  const seed = hostGlobals()?.instanceId;
  const raw = typeof seed === "string" && seed !== "" ? `i${seed}` : `i${(instanceCounter += 1)}`;
  cachedInstanceId = raw.length <= 64 ? raw : raw.slice(0, 64);
  return cachedInstanceId;
}

/** Test hook: forget the cached instance id and release the counter. */
export function resetInstanceId(): void {
  cachedInstanceId = undefined;
}

/** Test hook: full realm reset. */
export function resetInstanceCounter(): void {
  instanceCounter = 0;
}
