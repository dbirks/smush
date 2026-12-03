/**
 * Local wire types (protocol/schemas/*.json).
 *
 * TODO(protocol): `@smush/protocol` is being generated from the schemas in parallel; when it lands this file
 * becomes `export type * from "@smush/protocol"` and the hand-written shapes below are deleted. The shapes are
 * kept field-for-field compatible with the schemas so the swap is mechanical.
 */

export type NodeType =
  | "Screen"
  | "VStack"
  | "HStack"
  | "ZStack"
  | "ScrollView"
  | "Text"
  | "Button"
  | "Icon"
  | "Image"
  | "List"
  | "Divider"
  | "Spacer"
  | "TextInput"
  | "Toggle"
  | "Picker"
  | "Slider"
  | "Progress"
  | "NavigationLink"
  | "Modal"
  | "EmptyState";

/** R-03 primitive list, in schema order. */
export const NODE_TYPES: readonly NodeType[] = [
  "Screen",
  "VStack",
  "HStack",
  "ZStack",
  "ScrollView",
  "Text",
  "Button",
  "Icon",
  "Image",
  "List",
  "Divider",
  "Spacer",
  "TextInput",
  "Toggle",
  "Picker",
  "Slider",
  "Progress",
  "NavigationLink",
  "Modal",
  "EmptyState",
];

export interface UiNode {
  id: string;
  type: NodeType;
  props: Record<string, unknown>;
  children: UiNode[];
}

/** ui-tree.v1: full-tree commit (R-02). */
export interface UiTree {
  protocol: 1;
  instanceId: string;
  revision: number;
  root: UiNode;
}

export type UiEventType = "press" | "change" | "submit" | "toggle" | "dismiss" | "endReached";

/** ui-event.v1 */
export interface UiEventPayload {
  value?: string | number | boolean;
}

export interface UiEvent {
  instanceId: string;
  revision: number;
  nodeId: string;
  eventType: UiEventType;
  handlerId: string;
  payload?: UiEventPayload;
}

export const UI_EVENT_TYPES: readonly UiEventType[] = [
  "press",
  "change",
  "submit",
  "toggle",
  "dismiss",
  "endReached",
];

export const ERROR_CODES = [
  "UNAVAILABLE",
  "DENIED",
  "OFFLINE",
  "QUOTA",
  "TIMEOUT",
  "INVALID_ARGUMENT",
  "CONFLICT",
  "STALE_REVISION",
  "INCOMPATIBLE",
  "INTERNAL",
  "UNAUTHENTICATED",
  "FORBIDDEN",
  "NOT_FOUND",
  "CANCELLED",
] as const;

export type ErrorCode = (typeof ERROR_CODES)[number];

/** error.v1 */
export interface SmushErrorShape {
  code: string;
  message: string;
  retryable: boolean;
  details?: Record<string, unknown>;
}

/** bridge-request.v1 */
export interface BridgeRequest {
  v: 1;
  requestId: string;
  method: string;
  methodVersion: number;
  args: Record<string, unknown>;
}

/** bridge-response.v1 (SDK-04): settled exactly once per requestId. */
export type BridgeResponse =
  | { v: 1; requestId: string; ok: true; result: unknown }
  | { v: 1; requestId: string; ok: false; error: SmushErrorShape };

export type LifecyclePhase = "start" | "resume" | "suspend" | "stop";

export type EntryKind = "script" | "react";

export type LogLevel = "debug" | "info" | "warn" | "error";

/** Guest → host envelope (fixed contract, docs/ARCHITECTURE.md §6.1). */
export type GuestMessage =
  | { type: "bridge.request"; request: BridgeRequest }
  | { type: "ui.commit"; tree: UiTree }
  | { type: "log"; level: LogLevel; message: string }
  | { type: "ready"; entryKind: EntryKind }
  | { type: "fatal"; message: string; stack?: string };

/** Host → guest envelope (docs/ARCHITECTURE.md §6.1). */
export type HostMessage =
  | { type: "bridge.response"; response: BridgeResponse }
  | { type: "ui.event"; event: UiEvent }
  | { type: "lifecycle"; phase: LifecyclePhase };
