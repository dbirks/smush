/**
 * @smush/ui — framework-neutral tree API and mounting (R-02, R-03, SDK-01, SDK-02).
 *
 * Raw script apps use `node()` + `ui.createRoot()`/`mount()`; `@smush/react` builds the same VNodes through
 * its reconciler. Nothing here depends on React, JSX, the DOM or Node.
 */

import type { VNode } from "./node.js";
import { createRoot, type Root } from "./root.js";

export { node, isVNode, type Child, type Children, type Handler, type Props, type VNode } from "./node.js";
export { createRoot, type Root } from "./root.js";
export { HandlerTable, MAX_HANDLERS, type HandlerEntry } from "./handlers.js";
export { childId, ROOT_ID } from "./ids.js";
export {
  EVENT_FOR_PROP,
  HANDLER_PROPS,
  isHandlerProp,
  isNodeType,
  MAX_DEPTH,
  MAX_ID_CHARS,
  MAX_NODES,
  NODE_TYPES,
  type HandlerProp,
  type NodeType,
  type UiEvent,
  type UiEventPayload,
  type UiEventType,
  type UiNode,
  type UiTree,
} from "./wire.js";

/** Mounting entry point (SDK-02): `ui.createRoot()` → `root.render(node(...))`. */
export const ui = {
  createRoot(): Root {
    return createRoot();
  },
};

let defaultRoot: Root | undefined;

/** Render into a lazily created default root — the `ui.mount(tree)` shape from R-03. */
export function mount(tree: VNode): void {
  defaultRoot ??= ui.createRoot();
  defaultRoot.render(tree);
}

/** Test hook: tear the default root down so tests do not share handler state. */
export function unmountDefault(): void {
  defaultRoot?.unmount();
  defaultRoot = undefined;
}

/** Test-only helpers. */
export const __testing = {
  unmountDefault,
  /** Revision of the default root, or 0 when nothing is mounted. */
  defaultRevision(): number {
    return defaultRoot?.revision ?? 0;
  },
  /** Live handler count of a root (proves disposal), or -1 for a foreign implementation. */
  handlerCount(root: Root): number {
    const count = (root as unknown as { handlerCount?: number }).handlerCount;
    return typeof count === "number" ? count : -1;
  },
};
