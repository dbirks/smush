export const PROTOCOL_VERSION = 1 as const;
export const MAX_MESSAGE_BYTES = 1024 * 1024; // 1 MiB
export const WATCH_MAX_NODES = 500;
export const PHONE_MAX_NODES = 2000;
export const WATCH_MAX_TREE_BYTES = 256 * 1024; // 256 KiB
export const PHONE_MAX_TREE_BYTES = 1024 * 1024; // 1 MiB
export const MAX_TREE_DEPTH = 32;
export const MAX_CHILDREN_PER_NODE = 500;

export type PreviewProfile = "watch" | "iphone" | "android";
export type TreeProfile = "watch" | "phone";

export function toTreeProfile(profile: PreviewProfile): TreeProfile {
  return profile === "watch" ? "watch" : "phone";
}

export type SmushErrorCode =
  | "UNAVAILABLE"
  | "DENIED"
  | "OFFLINE"
  | "QUOTA"
  | "TIMEOUT"
  | "INVALID_ARGUMENT"
  | "CONFLICT"
  | "STALE_REVISION"
  | "INCOMPATIBLE"
  | "INTERNAL"
  | "UNAUTHENTICATED"
  | "FORBIDDEN"
  | "NOT_FOUND"
  | "CANCELLED";

export interface SmushError {
  code: SmushErrorCode;
  message: string;
  retryable: boolean;
  details?: Record<string, unknown>;
}

export type UiNodeType =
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

export interface UiStyle {
  color?: string;
  background?: string;
  padding?: number;
  paddingH?: number;
  paddingV?: number;
  cornerRadius?: number;
  fontSize?: "caption" | "footnote" | "body" | "headline" | "title" | "largeTitle";
  fontWeight?: "regular" | "medium" | "semibold" | "bold";
  textAlign?: "leading" | "center" | "trailing";
  flex?: number;
  align?: "leading" | "center" | "trailing" | "stretch";
  opacity?: number;
}

export interface UiCommonProps {
  key?: string;
  accessibilityLabel?: string;
  accessibilityHint?: string;
  testId?: string;
  hidden?: boolean;
  style?: UiStyle;
}

export interface UiNode {
  id: string;
  type: string;
  props: Record<string, unknown>;
  children: UiNode[];
}

export interface UiTree {
  protocol: 1;
  instanceId: string;
  revision: number;
  root: UiNode;
}

export type UiEventType =
  | "press"
  | "change"
  | "submit"
  | "toggle"
  | "dismiss"
  | "endReached";

export interface UiEvent {
  instanceId: string;
  revision: number;
  nodeId: string;
  eventType: UiEventType;
  handlerId: string;
  payload?: {
    value: string | number | boolean;
  };
}

export interface BridgeRequest {
  v: 1;
  requestId: string;
  method: string;
  methodVersion: number;
  args: Record<string, unknown>;
}

export type BridgeResponse =
  | {
      v: 1;
      requestId: string;
      ok: true;
      result: unknown;
    }
  | {
      v: 1;
      requestId: string;
      ok: false;
      error: SmushError;
    };

export type LogLevel = "debug" | "info" | "warn" | "error";

export interface PreviewManifest {
  appId?: string;
  name?: string;
  version?: string;
  entryKind?: "script" | "react";
  grants?: string[];
  assets?: Record<string, string>;
  [key: string]: unknown;
}

export interface PreviewFixtures {
  config?: {
    values?: Record<string, unknown>;
    aliases?: Record<string, string>;
  };
  connections?: Record<string, unknown>;
  backend?: Record<string, unknown>;
  ai?: Record<string, unknown>;
  apps?: Array<{ id: string; name: string; version?: string }>;
  [key: string]: unknown;
}

export type PermissionState = "granted" | "denied" | "prompt";

export interface SimSettings {
  offline?: boolean;
  permissions?: PermissionState | Record<string, PermissionState>;
  dictationText?: string | null;
  jobOutcome?: "succeeded" | "failed" | "running" | "queued";
}

export type DebugCommand =
  | "snapshot"
  | "tap"
  | "input"
  | "scroll"
  | "wait"
  | "inspect"
  | "logs"
  | "screenshot"
  | "eval";

export type ParentToFrameMessage =
  | {
      t: "load";
      transferId: number;
      chunks: number;
      sha256: string;
      manifest?: PreviewManifest;
      profile: PreviewProfile;
      fixtures?: PreviewFixtures;
    }
  | { t: "bundle.chunk"; transferId: number; index: number; data: string }
  | {
      t: "event";
      event: UiEvent;
    }
  | {
      t: "debug";
      id: string;
      command: DebugCommand;
      args?: Record<string, unknown>;
    }
  | {
      t: "reset";
    }
  | {
      t: "sim";
      setting: SimSettings;
    };

export type FrameToParentMessage =
  | {
      t: "ready";
    }
  | {
      t: "tree";
      tree: UiTree;
    }
  | {
      t: "log";
      level: LogLevel;
      message: string;
    }
  | {
      t: "debug-result";
      id: string;
      ok: true;
      result: unknown;
    }
  | {
      t: "debug-result";
      id: string;
      ok: false;
      error: SmushError;
    }
  | {
      t: "fatal";
      message: string;
    };

export type GuestToHostMessage =
  | ({ type: "bridge.request" } & BridgeRequest)
  | { type: "ui.commit"; tree?: UiTree; protocol?: 1; instanceId?: string; revision?: number; root?: UiNode }
  | { type: "log"; level: LogLevel; message: string; data?: unknown }
  | { type: "ready"; entryKind?: string }
  | { type: "fatal"; message: string; stack?: string };

export type HostToGuestMessage =
  | ({ type: "bridge.response" } & BridgeResponse)
  | ({ type: "ui.event" } & UiEvent)
  | { type: "lifecycle"; phase: "start" | "resume" | "suspend" | "stop" };
