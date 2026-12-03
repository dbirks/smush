import { isNodeType, NODE_TYPES, type NodeType } from "./wire.js";

/** Event callback registered in the instance-local handler table (SDK-02). */
export type Handler = (payload?: { value?: string | number | boolean }) => void | Promise<void>;

/** Node props; `key` makes the node id stable across renders. */
export type Props = Record<string, unknown> & { key?: string };

/** Virtual node produced by `node()`; children are already normalised. */
export interface VNode {
  type: NodeType;
  props: Props;
  children: VNode[];
}

/** What callers may pass as a child. Strings become Text nodes; null/false/undefined are skipped. */
export type Child = VNode | string | null | false | undefined;

export type Children = readonly (Child | Child[])[];

/**
 * Typed node constructor (SDK-02). Strings in the children of a non-Text node become Text nodes, which
 * keeps raw-script apps free of ad-hoc prop shapes. Unknown node types are a programming error, so they
 * throw rather than commit a tree the host will reject anyway.
 */
export function node(type: NodeType, props: Props = {}, children?: Children): VNode {
  if (!isNodeType(type)) {
    throw new TypeError(`smush ui: unknown node type ${String(type)} (expected one of ${NODE_TYPES.join(", ")})`);
  }
  const kidList: VNode[] = [];
  if (children !== undefined) {
    for (const child of children) {
      if (Array.isArray(child)) {
        for (const nested of child) pushChild(kidList, nested, type);
      } else {
        pushChild(kidList, child, type);
      }
    }
  }
  return { type, props: { ...props }, children: kidList };
}

function pushChild(out: VNode[], child: Child, parent: NodeType): void {
  if (child === null || child === false || child === undefined) return;
  if (typeof child === "string") {
    if (child !== "") out.push(textNode(child));
    return;
  }
  if (typeof child === "number") {
    // Not in the declared Child union, but a common mistake (`node("Text", {}, [count])`): render it.
    out.push(textNode(String(child)));
    return;
  }
  if (isVNode(child)) {
    out.push(child);
    return;
  }
  throw new TypeError(`smush ui: unsupported ${typeof child} child of ${parent}`);
}

function textNode(text: string): VNode {
  return { type: "Text", props: { text }, children: [] };
}

export function isVNode(value: unknown): value is VNode {
  return (
    typeof value === "object" &&
    value !== null &&
    "type" in value &&
    typeof (value as VNode).type === "string" &&
    isNodeType((value as VNode).type) &&
    Array.isArray((value as VNode).children)
  );
}
