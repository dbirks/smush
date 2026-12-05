import { getInstanceId, log, onEvent, postMessage } from "@smush/runtime";
import { childId, ROOT_ID, uniqueId } from "./ids.js";
import { HandlerTable, type HandlerEntry } from "./handlers.js";
import type { Handler, VNode } from "./node.js";
import {
  isHandlerProp,
  MAX_DEPTH,
  MAX_NODES,
  type UiEvent,
  type UiNode,
  type UiTree,
} from "./wire.js";

/** Public mounting API (SDK-02). */
export interface Root {
  /** Convert the VNode tree to a wire commit, rotate the handler table and bump the revision. */
  render(tree: VNode): void;
  /** Dispose every handler and stop responding to events. */
  unmount(): void;
  /** Revision of the last commit (0 before the first render). */
  readonly revision: number;
}

/** Mutable state shared by one render walk (ids and handler keys must be seen by the whole tree). */
interface Walk {
  readonly revision: number;
  readonly used: Set<string>;
  readonly alive: Set<string>;
  nodes: number;
}

/**
 * One mounted tree. Node ids come from the position/key path so they are stable across renders; function
 * props are replaced by opaque handler tokens; events are validated and then run one at a time per root so
 * repeated taps are processed in order (R-02, SDK-02).
 */
class SmushRoot implements Root {
  private readonly table = new HandlerTable();
  private revisionValue = 0;
  private queue: Promise<void> = Promise.resolve();
  private unsubscribe: (() => void) | undefined;
  private mounted = false;

  get revision(): number {
    return this.revisionValue;
  }

  /** Test/introspection helper: live handler count (disposal is observable). */
  get handlerCount(): number {
    return this.table.size;
  }

  render(tree: VNode): void {
    if (tree === null || typeof tree !== "object" || !Array.isArray(tree.children) || typeof tree.type !== "string") {
      throw new TypeError("smush ui: render expects a node() result");
    }
    const next = this.revisionValue + 1;
    const walk: Walk = { revision: next, used: new Set<string>([ROOT_ID]), alive: new Set<string>(), nodes: 0 };
    const root = this.convert(tree, ROOT_ID, 1, walk);
    const uiTree: UiTree = { protocol: 1, instanceId: getInstanceId(), revision: next, root };
    if (!this.mounted) {
      this.mounted = true;
      this.ensureSubscribed();
    }
    postMessage({ type: "ui.commit", tree: uiTree });
    this.revisionValue = next;
    // Handlers absent from the committed tree are disposed only after the commit is posted (SDK-02).
    this.table.disposeExcept(walk.alive);
  }

  unmount(): void {
    this.mounted = false;
    this.queue = Promise.resolve();
    this.table.clear();
    this.unsubscribe?.();
    this.unsubscribe = undefined;
  }

  private ensureSubscribed(): void {
    if (this.unsubscribe === undefined) this.unsubscribe = onEvent(this.onUiEvent);
  }

  private readonly onUiEvent = (event: UiEvent): void => {
    if (!this.mounted) return;
    if (event.instanceId !== getInstanceId()) {
      log("warn", `smush ui: stale handler (event addressed to instance ${String(event.instanceId)})`);
      return;
    }
    const entry = this.table.lookUp(String(event.handlerId));
    if (entry === undefined || !this.table.matches(entry, event)) {
      log("warn", `smush ui: stale handler ${String(event.handlerId)}`);
      return;
    }
    // Accept only the current or the previous revision: the host may dispatch a hair before our next
    // commit lands; anything older is a tap on a node that no longer exists.
    if (event.revision !== this.revisionValue && event.revision !== this.revisionValue - 1) {
      log("warn", `smush ui: stale handler ${event.handlerId} at revision ${event.revision}`);
      return;
    }
    // Serialize: a slow handler must not let a later tap run first.
    this.queue = this.queue.then(() => this.invoke(entry, event));
  };

  private async invoke(entry: HandlerEntry, event: UiEvent): Promise<void> {
    const current = this.table.lookUp(event.handlerId);
    if (!this.mounted || event.instanceId !== getInstanceId() || current !== entry ||
        !this.table.matches(entry, event) ||
        (event.revision !== this.revisionValue && event.revision !== this.revisionValue - 1)) {
      log("debug", `smush ui: stale handler ${event.handlerId}`);
      return;
    }
    try {
      await current.fn(event.payload);
    } catch (err) {
      // A handler error is never fatal for the runtime (SDK-02).
      const message = err instanceof Error ? err.message : String(err);
      log("error", `smush ui: handler ${entry.token} (${entry.prop}) threw: ${message}`);
    }
  }

  private convert(vnode: VNode, id: string, depth: number, walk: Walk): UiNode {
    if (depth > MAX_DEPTH) {
      throw new Error(`smush ui: tree depth exceeds ${MAX_DEPTH} at ${id}`);
    }
    if (walk.nodes >= MAX_NODES) {
      throw new Error(`smush ui: tree exceeds ${MAX_NODES} nodes (at ${id})`);
    }
    walk.nodes += 1;

    const props: Record<string, unknown> = {};
    for (const [name, value] of Object.entries(vnode.props)) {
      if (value === undefined) continue;
      if (isHandlerProp(name) && typeof value === "function") {
        walk.alive.add(HandlerTable.key(id, name));
        props[name] = this.table.register(id, name, value as Handler, walk.revision);
        continue;
      }
      // Non-function handler props (a pre-allocated token, or an app bug) and everything else pass
      // through untouched for the host's schema validator to judge.
      props[name] = value;
    }

    const children: UiNode[] = [];
    let nestedText: string | undefined;
    vnode.children.forEach((child, index) => {
      const wireChild = this.convert(
        child,
        uniqueId(childId(id, child.props.key, index), walk.used),
        depth + 1,
        walk,
      );
      if (vnode.type === "Text") {
        if (wireChild.type !== "Text") {
          log("warn", `smush ui: dropping non-Text child of ${id}`);
          return;
        }
        nestedText = (nestedText ?? "") + String(wireChild.props.text ?? "");
        return;
      }
      children.push(wireChild);
    });

    if (vnode.type === "Text") {
      // ui-tree.v1 requires Text.text and forbids Text children.
      const resolved = typeof props.text === "string" ? props.text : (nestedText ?? "");
      props.text = clampText(resolved, 4096);
      return { id, type: "Text", props, children: [] };
    }
    return { id, type: vnode.type, props, children };
  }
}

/**
 * Clamp committed text to the `ui-tree.v1.json` `$defs.Text` budget (maxLength 4096). The budget is counted the
 * way every downstream validator counts it — UTF-16 code units (`String.length`, as `packages/preview`
 * `validateTree.ts` does) — but the cut is moved back to a code-point boundary, so a surrogate pair is never
 * split and a native host never receives a string it cannot decode as UTF-8.
 */
function clampText(text: string, budget: number): string {
  if (text.length <= budget) return text;
  let units = 0;
  for (const char of text) {
    const next = units + char.length; // char is one code point: 1 or 2 UTF-16 code units
    if (next > budget) break;
    units = next;
  }
  return text.slice(0, units);
}

export function createRoot(): Root {
  return new SmushRoot();
}
