import { SmushError } from "./errors.js";
import { log } from "./messaging.js";
import type { LifecyclePhase, UiEvent } from "./wire.js";

export type EventListener = (event: UiEvent) => void;
export type LifecycleListener = (phase: LifecyclePhase) => void;

/** Bounded so a leaking app cannot grow the pump without limit (R-01). */
export const MAX_LISTENERS = 256;

const PHASES: readonly LifecyclePhase[] = ["start", "resume", "suspend", "stop"];

const eventListeners = new Set<EventListener>();
const lifecycleListeners = new Set<LifecycleListener>();
let dispatchEnabled = true;

/** Subscribe to host `ui.event` messages; the returned function unsubscribes. */
export function onEvent(listener: EventListener): () => void {
  if (typeof listener !== "function") {
    throw new SmushError("INVALID_ARGUMENT", "onEvent expects a listener function", false);
  }
  if (eventListeners.size >= MAX_LISTENERS && !eventListeners.has(listener)) {
    throw new SmushError("QUOTA", `too many event listeners (max ${MAX_LISTENERS})`, true);
  }
  eventListeners.add(listener);
  return () => {
    eventListeners.delete(listener);
  };
}

/** App lifecycle callbacks (R-04): best-effort, driven by host `lifecycle` messages. */
export function onLifecycle(listener: LifecycleListener): () => void {
  if (typeof listener !== "function") {
    throw new SmushError("INVALID_ARGUMENT", "onLifecycle expects a listener function", false);
  }
  if (lifecycleListeners.size >= MAX_LISTENERS && !lifecycleListeners.has(listener)) {
    throw new SmushError("QUOTA", `too many lifecycle listeners (max ${MAX_LISTENERS})`, true);
  }
  lifecycleListeners.add(listener);
  return () => {
    lifecycleListeners.delete(listener);
  };
}

export function emitEvent(event: UiEvent): void {
  if (!dispatchEnabled) return;
  // Snapshot: a listener may unsubscribe or subscribe while being notified.
  for (const listener of [...eventListeners]) {
    try {
      listener(event);
    } catch (err) {
      reportListenerError("ui.event", err);
    }
  }
}

export function emitLifecycle(phase: LifecyclePhase): void {
  if (!PHASES.includes(phase) || !dispatchEnabled) return;
  for (const listener of [...lifecycleListeners]) {
    try {
      listener(phase);
    } catch (err) {
      reportListenerError(`lifecycle ${phase}`, err);
    }
  }
}

function reportListenerError(what: string, err: unknown): void {
  const message = err instanceof Error ? err.message : String(err);
  try {
    log("error", `smush runtime: listener for ${what} threw: ${message}`);
  } catch {
    // Host channel gone; a throwing listener must not break the pump.
  }
}

export function setDispatchEnabled(enabled: boolean): void {
  dispatchEnabled = enabled;
}

export function listenerCount(): { events: number; lifecycle: number } {
  return { events: eventListeners.size, lifecycle: lifecycleListeners.size };
}

/** Test hook. */
export function resetEvents(): void {
  eventListeners.clear();
  lifecycleListeners.clear();
  dispatchEnabled = true;
}
