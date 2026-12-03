import { assertJsonSafeAndSized, validateFrameToParentMessage } from "./protocol/messages.js";
import type {
  DebugCommand,
  LogLevel,
  ParentToFrameMessage,
  PreviewFixtures,
  PreviewManifest,
  PreviewProfile,
  SimSettings,
  SmushError,
  UiEvent,
  UiTree,
} from "./protocol/types.js";

export type {
  DebugCommand,
  FrameToParentMessage,
  LogLevel,
  ParentToFrameMessage,
  PreviewFixtures,
  PreviewManifest,
  PreviewProfile,
  SimSettings,
  SmushError,
  UiEvent,
  UiTree,
} from "./protocol/types.js";

export interface LoadOptions {
  bundle: string;
  manifest?: PreviewManifest;
  profile: PreviewProfile;
  fixtures?: PreviewFixtures;
}

export interface PreviewController {
  load(options: LoadOptions): void;
  sendEvent(event: UiEvent): void;
  sendDebug<T = unknown>(command: DebugCommand, args?: Record<string, unknown>, timeoutMs?: number): Promise<T>;
  onTree(cb: (tree: UiTree) => void): () => void;
  onLog(cb: (entry: { level: LogLevel; message: string }) => void): () => void;
  onFatal(cb: (message: string) => void): () => void;
  onReady(cb: () => void): () => void;
  reset(): void;
  simulate(setting: SimSettings): void;
  dispose(): void;
}

export class PreviewDebugError extends Error {
  readonly code: string;
  readonly retryable: boolean;

  constructor(err: SmushError) {
    super(err.message);
    this.name = "PreviewDebugError";
    this.code = err.code;
    this.retryable = err.retryable;
  }
}

function isOpaqueSandboxedIframe(iframe: HTMLIFrameElement): boolean {
  if (!iframe.hasAttribute("sandbox")) return false;
  return !iframe.sandbox.contains("allow-same-origin");
}

function normalizeOrigin(origin: string): string {
  try {
    return new URL(origin).origin;
  } catch {
    return origin;
  }
}

export function buildPreviewUrl(previewOrigin: string, parentOrigin = window.location.origin): string {
  const base = normalizeOrigin(previewOrigin);
  const parent = normalizeOrigin(parentOrigin);
  return `${base}/index.html#parent=${encodeURIComponent(parent)}`;
}

export function createPreview(iframe: HTMLIFrameElement, previewOrigin: string): PreviewController {
  const expectedOrigin = normalizeOrigin(previewOrigin);
  if (typeof window !== "undefined" && window.location?.origin) {
    const parentFrag = `parent=${encodeURIComponent(normalizeOrigin(window.location.origin))}`;
    if (!iframe.src) {
      iframe.src = `${expectedOrigin}/index.html#${parentFrag}`;
    } else {
      try {
        const u = new URL(iframe.src);
        if (u.origin === expectedOrigin && !new URLSearchParams(u.hash.replace(/^#/, "")).has("parent")) {
          u.hash = parentFrag;
          iframe.src = u.toString();
        }
      } catch {
        // Leave unparseable iframe.src untouched; onMessage will reject it
      }
    }
  }
  const treeListeners = new Set<(tree: UiTree) => void>();
  const logListeners = new Set<(entry: { level: LogLevel; message: string }) => void>();
  const fatalListeners = new Set<(message: string) => void>();
  const readyListeners = new Set<() => void>();

  let nextDebugId = 1;
  let transferId = 0;
  let readyFired = false;
  let disposed = false;

  const pendingDebug = new Map<
    string,
    {
      resolve: (val: unknown) => void;
      reject: (err: Error) => void;
      timer: ReturnType<typeof setTimeout>;
    }
  >();

  const postToFrame = (msg: ParentToFrameMessage): void => {
    if (disposed) throw new Error("Preview controller has been disposed");
    const win = iframe.contentWindow;
    if (!win) throw new Error("Preview iframe has no contentWindow");
    const check = assertJsonSafeAndSized(msg);
    if (!check.ok) {
      throw new Error(`Invalid preview message: ${check.error}`);
    }
    // Opaque-origin sandboxed iframes (without allow-same-origin) have origin "null",
    // so postMessage requires targetOrigin "*" to deliver across the opaque boundary.
    const targetOrigin = isOpaqueSandboxedIframe(iframe) ? "*" : expectedOrigin;
    win.postMessage(msg, targetOrigin);
  };

  const onMessage = (event: MessageEvent): void => {
    if (disposed) return;
    if (event.source !== iframe.contentWindow) return;

    const opaque = isOpaqueSandboxedIframe(iframe);
    if (opaque) {
      // Opaque-origin iframes always serialize event.origin as "null"
      if (event.origin !== "null" && event.origin !== expectedOrigin) return;
      if (iframe.src) {
        try {
          if (new URL(iframe.src).origin !== expectedOrigin) return;
        } catch {
          return;
        }
      }
    } else {
      if (event.origin !== expectedOrigin) return;
    }

    const msg = validateFrameToParentMessage(event.data);
    if (!msg) return;

    switch (msg.t) {
      case "ready":
        readyFired = true;
        for (const cb of readyListeners) cb();
        return;
      case "tree":
        for (const cb of treeListeners) cb(msg.tree);
        return;
      case "log":
        for (const cb of logListeners) cb({ level: msg.level, message: msg.message });
        return;
      case "fatal":
        for (const cb of fatalListeners) cb(msg.message);
        return;
      case "debug-result": {
        const entry = pendingDebug.get(msg.id);
        if (!entry) return;
        pendingDebug.delete(msg.id);
        clearTimeout(entry.timer);
        if (msg.ok) {
          entry.resolve(msg.result);
        } else {
          entry.reject(new PreviewDebugError(msg.error));
        }
        return;
      }
    }
  };

  window.addEventListener("message", onMessage);

  return {
    load(options) {
      const bytes = new TextEncoder().encode(options.bundle);
      if (bytes.byteLength > 10 * 1024 * 1024) throw new Error("Bundle exceeds 10 MiB");
      const id = ++transferId;
      void crypto.subtle.digest("SHA-256", bytes).then((digest) => {
        if (disposed || id !== transferId) return;
        const sha256 = Array.from(new Uint8Array(digest), b => b.toString(16).padStart(2, "0")).join("");
        const chunks: string[] = [];
        for (let start = 0; start < options.bundle.length;) {
          let end = Math.min(start + 65536, options.bundle.length);
          if (end < options.bundle.length && /[\uD800-\uDBFF]/.test(options.bundle[end - 1]!)) end--;
          chunks.push(options.bundle.slice(start, end));
          start = end;
        }
        for (const [index, data] of chunks.entries()) postToFrame({ t: "bundle.chunk", transferId: id, index, data });
        postToFrame({ t: "load", transferId: id, chunks: chunks.length, sha256,
          manifest: options.manifest, profile: options.profile, fixtures: options.fixtures });
      }).catch((error: unknown) => {
        const message = error instanceof Error ? error.message : String(error);
        for (const cb of fatalListeners) cb(message);
      });
    },
    sendEvent(event) {
      postToFrame({ t: "event", event });
    },
    sendDebug<T = unknown>(
      command: DebugCommand,
      args?: Record<string, unknown>,
      timeoutMs = 10000,
    ): Promise<T> {
      if (disposed) {
        return Promise.reject(new Error("Preview controller has been disposed"));
      }
      const id = `dbg-${nextDebugId++}`;
      return new Promise<T>((resolve, reject) => {
        const timer = setTimeout(() => {
          pendingDebug.delete(id);
          reject(new Error(`Debug command '${command}' timed out after ${timeoutMs} ms`));
        }, timeoutMs);
        pendingDebug.set(id, {
          resolve: resolve as (val: unknown) => void,
          reject,
          timer,
        });
        try {
          postToFrame({ t: "debug", id, command, ...(args ? { args } : {}) });
        } catch (err) {
          pendingDebug.delete(id);
          clearTimeout(timer);
          reject(err instanceof Error ? err : new Error(String(err)));
        }
      });
    },
    onTree(cb) {
      treeListeners.add(cb);
      return () => treeListeners.delete(cb);
    },
    onLog(cb) {
      logListeners.add(cb);
      return () => logListeners.delete(cb);
    },
    onFatal(cb) {
      fatalListeners.add(cb);
      return () => fatalListeners.delete(cb);
    },
    onReady(cb) {
      readyListeners.add(cb);
      if (readyFired) queueMicrotask(cb);
      return () => readyListeners.delete(cb);
    },
    reset() {
      postToFrame({ t: "reset" });
    },
    simulate(setting) {
      postToFrame({ t: "sim", setting });
    },
    dispose() {
      if (disposed) return;
      disposed = true;
      window.removeEventListener("message", onMessage);
      for (const entry of pendingDebug.values()) {
        clearTimeout(entry.timer);
        entry.reject(new Error("Preview controller disposed"));
      }
      pendingDebug.clear();
      treeListeners.clear();
      logListeners.clear();
      fatalListeners.clear();
      readyListeners.clear();
    },
  };
}
