import { createContext } from "react";
import ReactReconciler from "react-reconciler";
import { DefaultEventPriority, NoEventPriority } from "react-reconciler/constants.js";
import { NODE_TYPES } from "@smush/runtime";
import type { NodeType } from "@smush/runtime";
import { createRoot, node } from "@smush/ui";
import type { HostInstance, InstanceChild, TextInstance } from "./types.js";

export type UiRoot = ReturnType<typeof createRoot>;
export type UiVNode = ReturnType<typeof node>;

export interface RootContainer {
  children: InstanceChild[];
  root: UiRoot;
  unmounted: boolean;
}

interface InstanceMeta {
  key: string;
  hidden: boolean;
}

interface GuestTimerGlobals {
  setTimeout?: (fn: () => void, ms?: number) => unknown;
  clearTimeout?: (handle: unknown) => void;
}

const LEAF_TYPES: ReadonlySet<NodeType> = new Set<NodeType>([
  "Text",
  "Icon",
  "Image",
  "Divider",
  "Spacer",
  "TextInput",
  "Toggle",
  "Picker",
  "Slider",
  "Progress",
  "EmptyState",
]);

const instanceMeta = new WeakMap<InstanceChild, InstanceMeta>();
let nextKeySeq = 0;

function allocateKey(internalHandle: unknown): string {
  if (
    typeof internalHandle === "object" &&
    internalHandle !== null &&
    "key" in internalHandle &&
    typeof (internalHandle as { key?: unknown }).key === "string"
  ) {
    const fiberKey = (internalHandle as { key: string }).key;
    if (fiberKey.length > 0 && fiberKey.length <= 128) {
      return fiberKey;
    }
  }
  nextKeySeq += 1;
  return `rk${nextKeySeq}`;
}

function isTextInstance(child: InstanceChild): child is TextInstance {
  return "text" in child && !("type" in child);
}

function copyCleanProps(
  rawProps: Record<string, unknown>,
  meta: InstanceMeta | undefined,
): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(rawProps)) {
    if (k === "children" || k === "ref" || v === undefined) continue;
    out[k] = v;
  }
  if (meta !== undefined) {
    if (out["key"] === undefined) out["key"] = meta.key;
    if (meta.hidden && out["hidden"] === undefined) out["hidden"] = true;
  }
  return out;
}

function extractText(child: InstanceChild): string {
  if (isTextInstance(child)) return child.text;
  if (typeof child.props["text"] === "string") return child.props["text"];
  return child.children.map(extractText).join("");
}

function instanceToVNode(child: InstanceChild): UiVNode {
  const meta = instanceMeta.get(child);
  if (isTextInstance(child)) {
    const props: Record<string, unknown> = { text: child.text };
    if (meta !== undefined) {
      props["key"] = meta.key;
      if (meta.hidden) props["hidden"] = true;
    }
    return node("Text", props, []);
  }

  const outProps = copyCleanProps(child.props, meta);

  if (child.type === "Text") {
    if (child.children.length > 0) {
      outProps["text"] = child.children.map(extractText).join("");
    } else if (typeof outProps["text"] !== "string") {
      outProps["text"] = outProps["text"] === undefined || outProps["text"] === null ? "" : String(outProps["text"]);
    }
    return node("Text", outProps, []);
  }

  if (child.type === "Button") {
    if (
      outProps["label"] === undefined &&
      child.children.length > 0 &&
      child.children.every(isTextInstance)
    ) {
      outProps["label"] = child.children.map((c) => c.text).join("");
      return node("Button", outProps, []);
    }
  }

  if (LEAF_TYPES.has(child.type)) {
    return node(child.type, outProps, []);
  }

  return node(child.type, outProps, child.children.map(instanceToVNode));
}

export function containerToVNode(container: RootContainer): UiVNode {
  if (container.children.length === 1) {
    const only = container.children[0]!;
    return instanceToVNode(only);
  }
  return node("VStack", {}, container.children.map(instanceToVNode));
}

function appendChildToList(list: InstanceChild[], child: InstanceChild): void {
  const existing = list.indexOf(child);
  if (existing !== -1) list.splice(existing, 1);
  list.push(child);
}

function insertBeforeInList(list: InstanceChild[], child: InstanceChild, beforeChild: InstanceChild): void {
  const existing = list.indexOf(child);
  if (existing !== -1) list.splice(existing, 1);
  const idx = list.indexOf(beforeChild);
  if (idx === -1) {
    list.push(child);
  } else {
    list.splice(idx, 0, child);
  }
}

function removeChildFromList(list: InstanceChild[], child: InstanceChild): void {
  const idx = list.indexOf(child);
  if (idx !== -1) list.splice(idx, 1);
}

const timerGlobals = globalThis as unknown as GuestTimerGlobals;
const ROOT_HOST_CONTEXT: Record<string, never> = Object.freeze({});
let currentUpdatePriority: number = NoEventPriority;

const HostTransitionContext = createContext<null>(null) as unknown as ReactReconciler.ReactContext<null>;

const hostConfig: ReactReconciler.HostConfig<
  NodeType,
  Record<string, unknown>,
  RootContainer,
  HostInstance,
  TextInstance,
  never,
  never,
  never,
  never,
  InstanceChild,
  Record<string, never>,
  never,
  unknown,
  number,
  null,
  null,
  null,
  never,
  never,
  never
> = {
  supportsMutation: true,
  supportsPersistence: false,
  supportsHydration: false,
  supportsMicrotasks: true,
  supportsResources: false,
  supportsSingletons: false,
  supportsTestSelectors: false,
  isPrimaryRenderer: true,
  warnsIfNotActing: false,

  rendererVersion: "0.1.0",
  rendererPackageName: "@smush/react",
  extraDevToolsConfig: null,
  bindToConsole: () => () => undefined,

  noTimeout: -1,
  NotPendingTransition: null,
  HostTransitionContext,

  getRootHostContext: () => ROOT_HOST_CONTEXT,
  getChildHostContext: (parentHostContext) => parentHostContext,
  getPublicInstance: (instance) => instance,
  shouldSetTextContent: () => false,

  createInstance(type, props, _rootContainer, _hostContext, internalHandle) {
    if (!(NODE_TYPES as readonly string[]).includes(type)) {
      throw new Error(`Unknown Smush UI component "${String(type)}"`);
    }
    const instance: HostInstance = {
      type,
      props: copyCleanProps(props, undefined),
      children: [],
    };
    instanceMeta.set(instance, { key: allocateKey(internalHandle), hidden: false });
    return instance;
  },

  createTextInstance(text, _rootContainer, _hostContext, internalHandle) {
    const instance: TextInstance = { text };
    instanceMeta.set(instance, { key: allocateKey(internalHandle), hidden: false });
    return instance;
  },

  appendInitialChild(parentInstance, child) {
    appendChildToList(parentInstance.children, child);
  },

  finalizeInitialChildren: () => false,
  prepareForCommit: () => null,
  resetAfterCommit(containerInfo) {
    if (containerInfo.unmounted) return;
    containerInfo.root.render(containerToVNode(containerInfo));
  },
  preparePortalMount: () => undefined,

  scheduleTimeout(fn, delay) {
    const impl = timerGlobals.setTimeout;
    if (typeof impl !== "function") return -1;
    return impl.call(globalThis, fn, delay);
  },

  cancelTimeout(id) {
    const impl = timerGlobals.clearTimeout;
    if (typeof impl !== "function") return;
    impl.call(globalThis, id);
  },

  scheduleMicrotask(fn) {
    void Promise.resolve().then(fn);
  },

  getInstanceFromNode: () => null,
  beforeActiveInstanceBlur: () => undefined,
  afterActiveInstanceBlur: () => undefined,
  prepareScopeUpdate: () => undefined,
  getInstanceFromScope: () => null,
  detachDeletedInstance: () => undefined,

  setCurrentUpdatePriority(newPriority) {
    currentUpdatePriority = newPriority;
  },
  getCurrentUpdatePriority() {
    return currentUpdatePriority;
  },
  resolveUpdatePriority() {
    return currentUpdatePriority !== NoEventPriority ? currentUpdatePriority : DefaultEventPriority;
  },

  resetFormInstance: () => undefined,
  requestPostPaintCallback: () => undefined,
  shouldAttemptEagerTransition: () => false,
  trackSchedulerEvent: () => undefined,
  resolveEventType: () => null,
  resolveEventTimeStamp: () => -1.1,

  maySuspendCommit: () => false,
  maySuspendCommitOnUpdate: () => false,
  maySuspendCommitInSyncRender: () => false,
  preloadInstance: () => true,
  startSuspendingCommit: () => null,
  suspendInstance: () => undefined,
  suspendOnActiveViewTransition: () => undefined,
  waitForCommitToBeReady: () => null,
  getSuspendedCommitReason: () => null,

  appendChild(parentInstance, child) {
    appendChildToList(parentInstance.children, child);
  },
  appendChildToContainer(container, child) {
    appendChildToList(container.children, child);
  },
  insertBefore(parentInstance, child, beforeChild) {
    insertBeforeInList(parentInstance.children, child, beforeChild);
  },
  insertInContainerBefore(container, child, beforeChild) {
    insertBeforeInList(container.children, child, beforeChild);
  },
  removeChild(parentInstance, child) {
    removeChildFromList(parentInstance.children, child);
  },
  removeChildFromContainer(container, child) {
    removeChildFromList(container.children, child);
  },
  resetTextContent: () => undefined,

  commitTextUpdate(textInstance, _oldText, newText) {
    textInstance.text = newText;
  },
  commitMount: () => undefined,
  commitUpdate(instance, _type, _prevProps, nextProps) {
    instance.props = copyCleanProps(nextProps, undefined);
  },

  hideInstance(instance) {
    const meta = instanceMeta.get(instance);
    if (meta) meta.hidden = true;
  },
  hideTextInstance(textInstance) {
    const meta = instanceMeta.get(textInstance);
    if (meta) meta.hidden = true;
  },
  unhideInstance(instance) {
    const meta = instanceMeta.get(instance);
    if (meta) meta.hidden = false;
  },
  unhideTextInstance(textInstance) {
    const meta = instanceMeta.get(textInstance);
    if (meta) meta.hidden = false;
  },
  clearContainer(container) {
    container.children = [];
  },
};

export const reconciler = ReactReconciler(hostConfig);
