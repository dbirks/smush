import type { PreviewHost } from "./host.js";
import type { PreviewRenderer } from "./render/renderer.js";
import type { DebugCommand, SmushError, UiNode, UiTree } from "./protocol/types.js";
import { evalInIsolatedContext } from "./vm.js";

export interface SnapshotBounds {
  x: number;
  y: number;
  w: number;
  h: number;
}

export interface SnapshotElement {
  ref: string;
  role: string;
  label: string;
  value?: string | number | boolean;
  state?: string;
  testId?: string;
  bounds: SnapshotBounds;
}

export interface SnapshotResult {
  instanceId: string;
  revision: number;
  elements: SnapshotElement[];
}

export type DebugResult =
  | { ok: true; result: unknown }
  | { ok: false; error: SmushError };

const STALE_REF_ERROR: SmushError = {
  code: "STALE_REVISION",
  message: "ref is stale; take a new snapshot",
  retryable: false,
};

function inferRole(node: UiNode): string {
  switch (node.type) {
    case "Button":
    case "NavigationLink":
      return "button";
    case "TextInput":
      return "textbox";
    case "Toggle":
      return "switch";
    case "Picker":
      return "combobox";
    case "Slider":
      return "slider";
    case "Progress":
      return "progressbar";
    case "List":
      return "list";
    case "Modal":
      return "dialog";
    case "Image":
    case "Icon":
      return "image";
    case "Text":
      return "text";
    default:
      return node.type.toLowerCase();
  }
}

function inferLabel(node: UiNode): string {
  const p = node.props;
  if (typeof p["accessibilityLabel"] === "string") return p["accessibilityLabel"];
  if (typeof p["label"] === "string") return p["label"];
  if (typeof p["text"] === "string") return p["text"];
  if (typeof p["title"] === "string") return p["title"];
  if (typeof p["placeholder"] === "string") return p["placeholder"];
  if (typeof p["name"] === "string") return p["name"];
  if (typeof p["asset"] === "string") return p["asset"];
  return "";
}

function inferValue(node: UiNode): string | number | boolean | undefined {
  const v = node.props["value"];
  if (typeof v === "string" || typeof v === "number" || typeof v === "boolean") {
    return v;
  }
  return undefined;
}

function inferState(node: UiNode): string | undefined {
  if (node.props["hidden"] === true) return "hidden";
  if (node.props["disabled"] === true) return "disabled";
  if (node.type === "Modal") return node.props["open"] === true ? "open" : "closed";
  return undefined;
}

export class PreviewDebugger {
  private readonly host: PreviewHost;
  private readonly renderer?: PreviewRenderer;
  private readonly wasmUrl?: string;

  private activeSnapshotRevision: number | null = null;
  private activeSnapshotInstanceId: string | null = null;
  private activeRefs = new Map<string, UiNode>();
  private refCounter = 1;

  constructor(options: { host: PreviewHost; renderer?: PreviewRenderer; wasmUrl?: string }) {
    this.host = options.host;
    this.renderer = options.renderer;
    this.wasmUrl = options.wasmUrl;
  }

  /** Invalidates active refs when tree changes or resets. */
  invalidateRefs(): void {
    this.activeRefs.clear();
    this.activeSnapshotRevision = null;
    this.activeSnapshotInstanceId = null;
  }

  async execute(command: DebugCommand, args: Record<string, unknown> = {}): Promise<DebugResult> {
    switch (command) {
      case "snapshot":
        return this.handleSnapshot();
      case "tap":
        return this.handleTap(args);
      case "input":
        return this.handleInput(args);
      case "scroll":
        return this.handleScroll(args);
      case "wait":
        return this.handleWait(args);
      case "inspect":
        return this.handleInspect(args);
      case "logs":
        return this.handleLogs(args);
      case "screenshot":
        return {
          ok: true,
          result: {
            unavailable: true,
            reason: "Screenshots are captured by Playwright from outside the preview frame",
          },
        };
      case "eval":
        return this.handleEval(args);
      default:
        return {
          ok: false,
          error: {
            code: "INVALID_ARGUMENT",
            message: `Unknown debug command '${String(command)}'`,
            retryable: false,
          },
        };
    }
  }

  private handleSnapshot(): DebugResult {
    const tree = this.host.getCurrentTree();
    if (!tree) {
      return {
        ok: false,
        error: { code: "UNAVAILABLE", message: "No UI tree committed yet", retryable: true },
      };
    }
    this.activeRefs.clear();
    this.activeSnapshotRevision = tree.revision;
    this.activeSnapshotInstanceId = tree.instanceId;
    const elements: SnapshotElement[] = [];

    const visit = (node: UiNode) => {
      if (node.props["hidden"] === true) return;
      if (node.type === "Modal" && node.props["open"] !== true) return;

      const ref = `e${this.refCounter++}`;
      this.activeRefs.set(ref, node);

      const el = this.renderer?.getElementByNodeId(node.id) ?? null;
      if (el) {
        el.dataset["smushRef"] = ref;
      }
      let bounds: SnapshotBounds = { x: 0, y: 0, w: 0, h: 0 };
      if (el && typeof el.getBoundingClientRect === "function") {
        const rect = el.getBoundingClientRect();
        bounds = {
          x: Math.round(rect.x),
          y: Math.round(rect.y),
          w: Math.round(rect.width),
          h: Math.round(rect.height),
        };
      }

      const value = inferValue(node);
      const state = inferState(node);
      const testId = typeof node.props["testId"] === "string" ? node.props["testId"] : undefined;

      elements.push({
        ref,
        role: inferRole(node),
        label: inferLabel(node),
        ...(value !== undefined ? { value } : {}),
        ...(state !== undefined ? { state } : {}),
        ...(testId !== undefined ? { testId } : {}),
        bounds,
      });

      for (const child of node.children) {
        visit(child);
      }
    };

    visit(tree.root);
    const snapshot: SnapshotResult = {
      instanceId: tree.instanceId,
      revision: tree.revision,
      elements,
    };
    return { ok: true, result: snapshot };
  }

  private resolveRef(rawRef: unknown): { ok: true; node: UiNode; tree: UiTree } | { ok: false; error: SmushError } {
    if (typeof rawRef !== "string" || rawRef.length === 0) {
      return {
        ok: false,
        error: { code: "INVALID_ARGUMENT", message: "ref is required", retryable: false },
      };
    }
    const tree = this.host.getCurrentTree();
    if (
      !tree ||
      this.activeSnapshotRevision !== tree.revision ||
      this.activeSnapshotInstanceId !== tree.instanceId
    ) {
      return { ok: false, error: STALE_REF_ERROR };
    }
    const node = this.activeRefs.get(rawRef);
    if (!node) {
      return { ok: false, error: STALE_REF_ERROR };
    }
    return { ok: true, node, tree };
  }

  private handleTap(args: Record<string, unknown>): DebugResult {
    const resolved = this.resolveRef(args["ref"]);
    if (!resolved.ok) return { ok: false, error: resolved.error };
    const { node, tree } = resolved;
    if (node.props["disabled"] === true) {
      return {
        ok: false,
        error: { code: "DENIED", message: "Element is disabled", retryable: false },
      };
    }

    if (node.type === "Toggle") {
      const handlerId = node.props["onToggle"];
      if (typeof handlerId !== "string") {
        return {
          ok: false,
          error: { code: "UNAVAILABLE", message: "Toggle has no onToggle handler", retryable: false },
        };
      }
      const nextVal = !Boolean(node.props["value"]);
      this.host.dispatchUiEvent({
        instanceId: tree.instanceId,
        revision: tree.revision,
        nodeId: node.id,
        eventType: "toggle",
        handlerId,
        payload: { value: nextVal },
      });
      return { ok: true, result: { tapped: true, nodeId: node.id, value: nextVal } };
    }

    const handlerId = node.props["onPress"];
    if (typeof handlerId !== "string") {
      return {
        ok: false,
        error: { code: "UNAVAILABLE", message: `Node '${node.type}' has no press handler`, retryable: false },
      };
    }
    this.host.dispatchUiEvent({
      instanceId: tree.instanceId,
      revision: tree.revision,
      nodeId: node.id,
      eventType: "press",
      handlerId,
    });
    return { ok: true, result: { tapped: true, nodeId: node.id } };
  }

  private handleInput(args: Record<string, unknown>): DebugResult {
    const resolved = this.resolveRef(args["ref"]);
    if (!resolved.ok) return { ok: false, error: resolved.error };
    const { node, tree } = resolved;
    const text = args["text"];
    if (typeof text !== "string") {
      return {
        ok: false,
        error: { code: "INVALID_ARGUMENT", message: "text string is required", retryable: false },
      };
    }

    if (node.type === "TextInput") {
      const domEl = this.renderer?.getElementByNodeId(node.id);
      if (domEl && ("value" in domEl)) {
        (domEl as HTMLInputElement).value = text;
      }
      if (typeof node.props["onChange"] === "string") {
        this.host.dispatchUiEvent({
          instanceId: tree.instanceId,
          revision: tree.revision,
          nodeId: node.id,
          eventType: "change",
          handlerId: node.props["onChange"],
          payload: { value: text },
        });
      }
      if (args["submit"] === true && typeof node.props["onSubmit"] === "string") {
        this.host.dispatchUiEvent({
          instanceId: tree.instanceId,
          revision: tree.revision,
          nodeId: node.id,
          eventType: "submit",
          handlerId: node.props["onSubmit"],
          payload: { value: text },
        });
      }
      return { ok: true, result: { updated: true, nodeId: node.id } };
    }

    if (node.type === "Picker" && typeof node.props["onChange"] === "string") {
      this.host.dispatchUiEvent({
        instanceId: tree.instanceId,
        revision: tree.revision,
        nodeId: node.id,
        eventType: "change",
        handlerId: node.props["onChange"],
        payload: { value: text },
      });
      return { ok: true, result: { updated: true, nodeId: node.id } };
    }

    if (node.type === "Slider" && typeof node.props["onChange"] === "string") {
      const num = Number(text);
      if (!Number.isFinite(num)) {
        return {
          ok: false,
          error: { code: "INVALID_ARGUMENT", message: "Slider input must be a number", retryable: false },
        };
      }
      this.host.dispatchUiEvent({
        instanceId: tree.instanceId,
        revision: tree.revision,
        nodeId: node.id,
        eventType: "change",
        handlerId: node.props["onChange"],
        payload: { value: num },
      });
      return { ok: true, result: { updated: true, nodeId: node.id } };
    }

    return {
      ok: false,
      error: { code: "INVALID_ARGUMENT", message: `Node '${node.type}' does not accept input`, retryable: false },
    };
  }

  private handleScroll(args: Record<string, unknown>): DebugResult {
    const resolved = this.resolveRef(args["ref"]);
    if (!resolved.ok) return { ok: false, error: resolved.error };
    const { node, tree } = resolved;
    const direction = args["direction"];
    if (direction !== "up" && direction !== "down" && direction !== "left" && direction !== "right") {
      return {
        ok: false,
        error: { code: "INVALID_ARGUMENT", message: "direction must be up|down|left|right", retryable: false },
      };
    }

    const domEl = this.renderer?.getElementByNodeId(node.id);
    if (domEl) {
      const delta = 120;
      if (direction === "down") domEl.scrollTop += delta;
      if (direction === "up") domEl.scrollTop -= delta;
      if (direction === "right") domEl.scrollLeft += delta;
      if (direction === "left") domEl.scrollLeft -= delta;
    }

    if (direction === "down" && node.type === "List" && typeof node.props["onEndReached"] === "string") {
      this.host.dispatchUiEvent({
        instanceId: tree.instanceId,
        revision: tree.revision,
        nodeId: node.id,
        eventType: "endReached",
        handlerId: node.props["onEndReached"],
      });
    }
    return { ok: true, result: { scrolled: true, nodeId: node.id, direction } };
  }

  private async handleWait(args: Record<string, unknown>): Promise<DebugResult> {
    const text = typeof args["text"] === "string" ? args["text"] : undefined;
    const testId = typeof args["testId"] === "string" ? args["testId"] : undefined;
    if (!text && !testId) {
      return {
        ok: false,
        error: { code: "INVALID_ARGUMENT", message: "wait requires text or testId", retryable: false },
      };
    }
    const rawTimeout = typeof args["timeoutMs"] === "number" ? args["timeoutMs"] : 3000;
    const timeoutMs = Math.max(10, Math.min(30000, rawTimeout));

    const matchesTree = (): boolean => {
      const tree = this.host.getCurrentTree();
      if (!tree) return false;
      const walk = (n: UiNode): boolean => {
        if (n.props["hidden"] === true) return false;
        if (testId && n.props["testId"] === testId) return true;
        if (text) {
          const lbl = inferLabel(n);
          if (lbl.includes(text)) return true;
        }
        return n.children.some(walk);
      };
      return walk(tree.root);
    };

    const deadline = Date.now() + timeoutMs;
    while (Date.now() <= deadline) {
      if (matchesTree()) {
        return { ok: true, result: { found: true } };
      }
      await new Promise((r) => setTimeout(r, 25));
    }
    return {
      ok: false,
      error: {
        code: "TIMEOUT",
        message: `Timed out waiting for ${testId ? `testId='${testId}'` : `text='${text}'`}`,
        retryable: true,
      },
    };
  }

  private handleInspect(args: Record<string, unknown>): DebugResult {
    const resolved = this.resolveRef(args["ref"]);
    if (!resolved.ok) return { ok: false, error: resolved.error };
    const { node } = resolved;
    return {
      ok: true,
      result: {
        id: node.id,
        type: node.type,
        props: node.props,
        childCount: node.children.length,
      },
    };
  }

  private handleLogs(args: Record<string, unknown>): DebugResult {
    const rawLimit = args["limit"];
    const limit = typeof rawLimit === "number" && Number.isInteger(rawLimit) ? rawLimit : 500;
    return {
      ok: true,
      result: { logs: this.host.getLogs(limit) },
    };
  }

  private async handleEval(args: Record<string, unknown>): Promise<DebugResult> {
    const code = args["code"];
    if (typeof code !== "string" || code.length === 0) {
      return {
        ok: false,
        error: { code: "INVALID_ARGUMENT", message: "code string is required", retryable: false },
      };
    }
    const res = await evalInIsolatedContext(code, { wasmUrl: this.wasmUrl });
    if (!res.ok) {
      return {
        ok: false,
        error: { code: "INTERNAL", message: res.error, retryable: false },
      };
    }
    return { ok: true, result: res.value };
  }
}
