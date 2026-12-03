// Wire constants shared by every Smush runtime (docs/ARCHITECTURE.md §6, §6.1).
// Kept by hand so that they are readable without the generated schemas; the
// test suite asserts they agree with protocol/schemas/*.json.

export const UI_PROTOCOL_VERSION = 1;
export const BRIDGE_VERSION = 1;

/** SDK + control-plane error codes (error.v1.json). */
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
] as const satisfies readonly string[];

export type ErrorCode = (typeof ERROR_CODES)[number];

/** UI node types (ui-tree.v1.json $defs.Node.properties.type.enum). */
export const NODE_TYPES = [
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
] as const satisfies readonly string[];

export type NodeType = (typeof NODE_TYPES)[number];

/** UI event types (ui-event.v1.json). */
export const UI_EVENT_TYPES = [
  "press",
  "change",
  "submit",
  "toggle",
  "dismiss",
  "endReached",
] as const satisfies readonly string[];

export type UiEventType = (typeof UI_EVENT_TYPES)[number];

export const LIFECYCLE_PHASES = ["start", "resume", "suspend", "stop"] as const satisfies readonly string[];
export type LifecyclePhase = (typeof LIFECYCLE_PHASES)[number];

export const ENTRY_KINDS = ["script", "react"] as const satisfies readonly string[];
export type EntryKind = (typeof ENTRY_KINDS)[number];

/** Guest log levels; the host routes console.* into the app log ring. */
export const LOG_LEVELS = ["debug", "info", "warn", "error"] as const satisfies readonly string[];
export type LogLevel = (typeof LOG_LEVELS)[number];

/** Props that carry an opaque handler token (ui-tree.v1.json $defs.Handler). */
export const HANDLER_PROPS = [
  "onPress",
  "onChange",
  "onSubmit",
  "onToggle",
  "onEndReached",
  "onDismiss",
] as const satisfies readonly string[];

/** Node ids and handler tokens are portable ASCII; patterns from the schemas. */
export const NODE_ID_PATTERN = "^[A-Za-z0-9_.:-]{1,64}$";
export const HANDLER_TOKEN_PATTERN = "^h[0-9]{1,15}$";
export const REQUEST_ID_PATTERN = "^r[0-9]{1,15}$";
export const CAPABILITY_ID_PATTERN = "^[a-z][a-zA-Z]*\\.[a-z][a-zA-Z]*$";

export type TreeProfile = "watch" | "phone";

export interface ProfileLimits {
  readonly maxNodes: number;
  readonly maxTreeBytes: number;
}

export interface Limits {
  readonly watch: ProfileLimits;
  readonly phone: ProfileLimits;
  readonly maxDepth: number;
  readonly maxMessageBytes: number;
  readonly maxPendingCalls: number;
}

export const LIMITS = {
  watch: { maxNodes: 500, maxTreeBytes: 262144 },
  phone: { maxNodes: 2000, maxTreeBytes: 1048576 },
  maxDepth: 32,
  maxMessageBytes: 1048576,
  maxPendingCalls: 256,
} as const satisfies Limits;

export function limitsFor(profile: TreeProfile): ProfileLimits {
  return profile === "watch" ? LIMITS.watch : LIMITS.phone;
}
