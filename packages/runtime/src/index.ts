/**
 * @smush/runtime — guest bootstrap, capability bridge and event pump (R-01 guest side, R-02/R-04,
 * SDK-01, SDK-02, SDK-04). Runs inside QuickJS-NG: the only ambient API is the host globals from
 * docs/ARCHITECTURE.md §6.1 plus host-provided `setTimeout`/`clearTimeout`.
 */

import { call, isBridgeDown, pendingCount, resetBridge, resetRequestSeq } from "./bridge.js";
import { listenerCount, MAX_LISTENERS, onEvent, onLifecycle, resetEvents } from "./events.js";
import {
  DEFAULT_CALL_TIMEOUT_MS,
  MAX_LOG_CHARS,
  MAX_MESSAGE_BYTES,
  MAX_PENDING_CALLS,
  PROTOCOL_VERSION,
  SmushError,
} from "./errors.js";
import { getInstanceId, resetInstanceCounter, resetInstanceId } from "./host.js";
import { installGuest, receive, resetForTests, setReactMounter } from "./guest.js";
import { hasCommitted, hasPostedReady, log, postMessage, resetMessaging } from "./messaging.js";
import { ERROR_CODES, NODE_TYPES, UI_EVENT_TYPES } from "./wire.js";

export {
  call,
  DEFAULT_CALL_TIMEOUT_MS,
  ERROR_CODES,
  getInstanceId,
  hasCommitted,
  hasPostedReady,
  installGuest,
  isBridgeDown,
  listenerCount,
  log,
  MAX_LISTENERS,
  MAX_LOG_CHARS,
  MAX_MESSAGE_BYTES,
  MAX_PENDING_CALLS,
  NODE_TYPES,
  onEvent,
  onLifecycle,
  pendingCount,
  postMessage,
  PROTOCOL_VERSION,
  receive,
  resetBridge,
  resetEvents,
  resetInstanceCounter,
  resetInstanceId,
  resetMessaging,
  resetRequestSeq,
  setReactMounter,
  SmushError,
  UI_EVENT_TYPES,
};
export type { CallOptions } from "./bridge.js";
export type { EventListener, LifecycleListener } from "./events.js";
export type { HostGlobals } from "./host.js";
export type { GuestController } from "./guest.js";
export type {
  BridgeRequest,
  BridgeResponse,
  EntryKind,
  ErrorCode,
  GuestMessage,
  HostMessage,
  LifecyclePhase,
  LogLevel,
  NodeType,
  SmushErrorShape,
  UiEvent,
  UiEventType,
  UiEventPayload,
  UiNode,
  UiTree,
} from "./wire.js";

/** Test-only helpers; app code never references them, so app bundles drop them. */
export const __testing = {
  /** Restore module state and remove host/app globals so tests stay independent. */
  resetForTests,
  /** Install `__smushGuest` and the console routing; returns the host controller. */
  installGuest,
  /** Register the @smush/react mounter. */
  setReactMounter,
  pendingCount,
  listenerCount,
  resetRequestSeq,
  resetMessaging,
  resetEvents,
  resetBridge,
  resetInstanceId,
  resetInstanceCounter,
};
