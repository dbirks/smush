import { handleBridgeResponse, resetBridge, shutdownBridge } from "./bridge.js";
import { emitEvent, emitLifecycle, resetEvents, setDispatchEnabled } from "./events.js";
import { errorMessage } from "./errors.js";
import { globals, resetInstanceCounter, resetInstanceId } from "./host.js";
import type { ConsoleLike, HostGlobals } from "./host.js";
import {
  formatArgs,
  log,
  postFatal,
  postReady,
  resetMessaging,
  setFirstCommitListener,
} from "./messaging.js";
import type { HostMessage, LogLevel } from "./wire.js";

export interface GuestController {
  /** Run the app entrypoint (script main / react mount) and post `ready`. Idempotent. */
  start(): Promise<void>;
  /** Cancel pending bridge work; further calls reject with CANCELLED. Idempotent. */
  shutdown(): void;
}

const CONSOLE_METHODS: readonly (readonly [keyof ConsoleLike, LogLevel])[] = [
  ["debug", "debug"],
  ["log", "info"],
  ["info", "info"],
  ["warn", "warn"],
  ["error", "error"],
];

let installed: GuestController | undefined;
let startPromise: Promise<void> | undefined;
let stopped = false;
let entryKindRef: "script" | "react" = "script";
let reactMounter: ((component: unknown) => void) | undefined;
let savedConsole: ConsoleLike | undefined;

/** Register the React mounter provided by @smush/react (only needed for `entry_kind = "react"`). */
export function setReactMounter(fn: (component: unknown) => void): void {
  reactMounter = fn;
}

/**
 * Install `globalThis.__smushGuest.receive`, route `console.*` to the app log, and hand the host a
 * controller. Calling it twice returns the same controller (§6.1).
 */
export function installGuest(): GuestController {
  if (installed !== undefined) return installed;
  patchConsole();
  const g = globals();
  // Every host (preview VM, Apple, Android) calls __smushGuest.start() once after evaluating the
  // bundle (docs/ARCHITECTURE.md §6.1); start() runs the app entry exactly once.
  g.__smushGuest = { receive, start: () => installed?.start() };
  stopped = false;
  // A first commit implies the app is alive: `ready` may precede main() resolving.
  setFirstCommitListener(() => postReady(entryKindRef));
  const controller: GuestController = {
    start: () => (startPromise ??= runStart()),
    shutdown,
  };
  installed = controller;
  return controller;
}

/** Called by the host after the bundle is evaluated. */
async function runStart(): Promise<void> {
  const app = globals().__smushApp;
  const kind = app?.kind === "react" ? "react" : app?.kind === "script" ? "script" : undefined;
  if (kind === undefined) {
    postFatal(new Error('smush runtime: globalThis.__smushApp.kind must be "script" or "react"'));
    return;
  }
  entryKindRef = kind;
  try {
    if (kind === "script") {
      const main = app?.default;
      if (typeof main !== "function") {
        throw new Error("smush runtime: script entrypoint must export a default function");
      }
      await (main as () => unknown | Promise<unknown>)();
    } else {
      const mount = reactMounter;
      const component = app?.default;
      if (typeof mount !== "function") {
        throw new Error("smush runtime: react entrypoint requires setReactMounter() (@smush/react)");
      }
      mount(component);
    }
  } catch (err) {
    postFatal(err instanceof Error ? err : new Error(errorMessage(err)));
    return;
  }
  postReady(kind);
}

function shutdown(): void {
  if (stopped) return;
  stopped = true;
  setDispatchEnabled(false);
  setFirstCommitListener(undefined);
  shutdownBridge();
}

/** Host → guest entry point (docs/ARCHITECTURE.md §6.1). */
export function receive(json: string): void {
  let msg: HostMessage;
  try {
    if (typeof json !== "string") throw new Error("host message must be a JSON string");
    msg = JSON.parse(json) as HostMessage;
  } catch (err) {
    postFatal(new Error(`smush runtime: undecodable host message: ${errorMessage(err)}`));
    return;
  }
  try {
    switch (msg?.type) {
      case "bridge.response":
        handleBridgeResponse(msg.response);
        break;
      case "ui.event":
        emitEvent(msg.event);
        break;
      case "lifecycle":
        emitLifecycle(msg.phase);
        break;
      default:
        break; // unknown types are forward-compatible noise; ignore rather than fail the app
    }
  } catch (err) {
    postFatal(err instanceof Error ? err : new Error(errorMessage(err)));
  }
}

function patchConsole(): void {
  if (savedConsole !== undefined) return;
  const c = ensureConsole();
  const saved = {} as ConsoleLike;
  for (const [name, level] of CONSOLE_METHODS) {
    const original = c[name];
    saved[name] = typeof original === "function" ? original.bind(c) : () => undefined;
    c[name] = (...args: unknown[]) => {
      try {
        log(level, formatArgs(args));
      } catch {
        saved[name]?.(...args); // no host bridge: keep the engine's own console behaviour
      }
    };
  }
  savedConsole = saved;
}

function ensureConsole(): ConsoleLike {
  const g = globals();
  const existing = g.console;
  if (existing !== undefined) return existing;
  const noop = (): void => undefined;
  const created: ConsoleLike = { log: noop, info: noop, warn: noop, error: noop, debug: noop };
  g.console = created;
  return created;
}

function restoreConsole(): void {
  if (savedConsole === undefined) return;
  const c = globals().console;
  if (c !== undefined) {
    for (const name of Object.keys(savedConsole) as (keyof ConsoleLike)[]) {
      c[name] = savedConsole[name];
    }
  }
  savedConsole = undefined;
}

/** Test hook: full module reset, removes guest/host globals. */
export function resetForTests(): void {
  restoreConsole();
  resetMessaging();
  resetEvents();
  resetBridge();
  resetInstanceId();
  resetInstanceCounter();
  setFirstCommitListener(undefined);
  installed = undefined;
  startPromise = undefined;
  stopped = false;
  reactMounter = undefined;
  entryKindRef = "script";
  const g = globals();
  delete g.__smushGuest;
  delete g.__smushHost;
  delete g.__smushApp;
}

/** Test hook: current host handle (or undefined). */
export function currentHost(): HostGlobals | undefined {
  return globals().__smushHost;
}
