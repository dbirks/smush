/**
 * Local wire types (protocol/schemas/ui-tree.v1.json, ui-event.v1.json).
 *
 * TODO(protocol): `@smush/protocol` will export these; the shapes are field-for-field compatible so the
 * swap is mechanical. Only the few types @smush/ui actually needs are duplicated here.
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

export interface UiTree {
  protocol: 1;
  instanceId: string;
  revision: number;
  root: UiNode;
}

export type UiEventType = "press" | "change" | "submit" | "toggle" | "dismiss" | "endReached";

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

/** Handler-carrying props (ui-tree.v1 ButtonProps/TextInputProps/…); value is an opaque `h<n>` token. */
export const HANDLER_PROPS = ["onPress", "onChange", "onSubmit", "onToggle", "onDismiss", "onEndReached"] as const;

export type HandlerProp = (typeof HANDLER_PROPS)[number];

/** Prop → wire event type; used to reject events that do not match the registered handler. */
export const EVENT_FOR_PROP: Record<HandlerProp, UiEventType> = {
  onPress: "press",
  onChange: "change",
  onSubmit: "submit",
  onToggle: "toggle",
  onDismiss: "dismiss",
  onEndReached: "endReached",
};

export function isHandlerProp(prop: string): prop is HandlerProp {
  return (HANDLER_PROPS as readonly string[]).includes(prop);
}

export function isNodeType(type: string): type is NodeType {
  return (NODE_TYPES as readonly string[]).includes(type);
}

/** Wire budgets (docs/ARCHITECTURE.md §6, ui-tree.v1 description). */
export const MAX_DEPTH = 32;
export const MAX_NODES = 500;
export const MAX_ID_CHARS = 64;
