// Guest <-> host bridge envelope (docs/ARCHITECTURE.md §6.1).
//
// Every message crossing the boundary is ONE JSON object with a `type` field plus
// exactly one payload field, serialised with safeJson() and limited to
// LIMITS.maxMessageBytes bytes:
//
//   guest -> host  {type:"bridge.request", request}   request: BridgeRequest
//                  {type:"ui.commit",      tree}      tree:    UiTree
//                  {type:"log",           level, message}
//                  {type:"ready",         entryKind}
//                  {type:"fatal",         message, stack?}
//   host  -> guest {type:"bridge.response", response} response: BridgeResponse
//                  {type:"ui.event",        event}    event:   UiEvent
//                  {type:"lifecycle",       phase}
//
// Hosts call globalThis.__smushGuest.receive(json) and guests call
// globalThis.__smushHost.post(json); nothing else is exposed to app code.

import type { BridgeRequest, BridgeResponse, UiEvent, UiTree } from "./generated/schemas.js";
import type { EntryKind, LifecyclePhase, LogLevel } from "./constants.js";

export interface BridgeRequestMessage {
  type: "bridge.request";
  request: BridgeRequest;
}

export interface UiCommitMessage {
  type: "ui.commit";
  tree: UiTree;
}

export interface LogMessage {
  type: "log";
  level: LogLevel;
  message: string;
}

export interface ReadyMessage {
  type: "ready";
  entryKind: EntryKind;
}

export interface FatalMessage {
  type: "fatal";
  message: string;
  stack?: string;
}

export type GuestMessage =
  | BridgeRequestMessage
  | UiCommitMessage
  | LogMessage
  | ReadyMessage
  | FatalMessage;

export interface BridgeResponseMessage {
  type: "bridge.response";
  response: BridgeResponse;
}

export interface UiEventMessage {
  type: "ui.event";
  event: UiEvent;
}

export interface LifecycleMessage {
  type: "lifecycle";
  phase: LifecyclePhase;
}

export type HostMessage = BridgeResponseMessage | UiEventMessage | LifecycleMessage;

export type BridgeMessage = GuestMessage | HostMessage;

export type GuestMessageType = GuestMessage["type"];
export type HostMessageType = HostMessage["type"];
