import wasmAssetUrl from "@jitl/quickjs-ng-wasmfile-release-sync/wasm?url";
import workerAssetUrl from "./worker.ts?worker&url";
import { PreviewDebugger } from "./debug.js";
import { PreviewHost } from "./host.js";
import { assertJsonSafeAndSized, validateParentToFrameMessage } from "./protocol/messages.js";
import type {
  FrameToParentMessage,
  LogLevel,
  PreviewFixtures,
  PreviewManifest,
  PreviewProfile,
} from "./protocol/types.js";
import { PreviewRenderer } from "./render/renderer.js";
import { SmushVm } from "./vm.js";

const resolvedWasmUrl = new URL(wasmAssetUrl, import.meta.url).href;
const resolvedWorkerUrl = new URL(workerAssetUrl, import.meta.url).href;

/**
 * Extracts and validates the expected parent origin from `#parent=<origin>`.
 * Returns `null` when missing or not an explicit `http:`/`https:` origin.
 */
export function parseExpectedParentOrigin(hash: string): string | null {
  const raw = hash.startsWith("#") ? hash.slice(1) : hash;
  if (!raw) return null;
  const params = new URLSearchParams(raw);
  const parent = params.get("parent");
  if (!parent) return null;
  try {
    const parsed = new URL(parent);
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
      return null;
    }
    if (parsed.origin === "null" || parsed.origin !== parent) {
      return null;
    }
    return parsed.origin;
  } catch {
    return null;
  }
}

interface VmRunner {
  load(bundle: string, profile: PreviewProfile): Promise<void>;
  deliver(json: string): void;
  dispose(): void;
  readonly mode: "worker" | "main-thread";
}

function createRunner(callbacks: {
  onPost: (json: string) => void;
  onLog: (level: LogLevel, message: string) => void;
  onFatal: (message: string) => void;
}): VmRunner {
  let worker: Worker | null = null;
  let blobUrl: string | null = null;
  let vm: SmushVm | null = null;
  let currentMode: "worker" | "main-thread" = "main-thread";
  let disposed = false;

  const cleanupWorker = () => {
    if (worker) {
      try {
        worker.postMessage({ t: "dispose" });
      } catch {
        // Ignore postMessage failure during teardown
      }
      worker.terminate();
      worker = null;
    }
    if (blobUrl) {
      URL.revokeObjectURL(blobUrl);
      blobUrl = null;
    }
  };

  const cleanupVm = () => {
    if (vm) {
      vm.dispose();
      vm = null;
    }
  };

  const tryLoadInWorker = async (bundle: string, profile: PreviewProfile): Promise<boolean> => {
    if (typeof Worker === "undefined") return false;
    cleanupWorker();

    let createdWorker: Worker;
    let createdBlobUrl: string | null = null;
    try {
      if (window.origin !== "null") {
        createdWorker = new Worker(resolvedWorkerUrl);
      } else {
        // Opaque-origin sandboxed iframes (without allow-same-origin) block cross-origin/script-URL
        // Workers in Chromium, but allow classic Workers instantiated from a same-document Blob URL
        // under CSP `worker-src 'self' blob:` + `connect-src 'self'`.
        const resp = await fetch(resolvedWorkerUrl);
        if (!resp.ok) {
          throw new Error(`Failed to fetch worker script (${resp.status})`);
        }
        const scriptText = await resp.text();
        if (disposed) return false;
        createdBlobUrl = URL.createObjectURL(new Blob([scriptText], { type: "text/javascript" }));
        createdWorker = new Worker(createdBlobUrl);
      }
    } catch {
      if (createdBlobUrl) URL.revokeObjectURL(createdBlobUrl);
      return false;
    }

    if (disposed) {
      createdWorker.terminate();
      if (createdBlobUrl) URL.revokeObjectURL(createdBlobUrl);
      return false;
    }

    worker = createdWorker;
    blobUrl = createdBlobUrl;

    return await new Promise<boolean>((resolve) => {
      let settled = false;
      const settle = (ok: boolean) => {
        if (settled) return;
        settled = true;
        resolve(ok);
      };

      createdWorker.addEventListener("message", (ev: MessageEvent) => {
        if (disposed || worker !== createdWorker) return;
        const data = ev.data as { t?: string; json?: string; level?: LogLevel; message?: string } | null;
        if (!data || typeof data !== "object") return;
        if (data.t === "post" && typeof data.json === "string") {
          callbacks.onPost(data.json);
        } else if (data.t === "log" && data.level && typeof data.message === "string") {
          callbacks.onLog(data.level, data.message);
        } else if (data.t === "fatal" && typeof data.message === "string") {
          callbacks.onFatal(data.message);
        } else if (data.t === "loaded") {
          currentMode = "worker";
          settle(true);
        }
      });

      createdWorker.addEventListener("error", (ev) => {
        if (!settled) {
          cleanupWorker();
          settle(false);
          return;
        }
        if (!disposed && worker === createdWorker) {
          callbacks.onFatal(ev.message || "Worker error");
        }
      });

      createdWorker.postMessage({ t: "load", bundle, profile, wasmUrl: resolvedWasmUrl });
    });
  };

  return {
    get mode() {
      return currentMode;
    },
    async load(bundle, profile) {
      if (disposed) return;
      const workerOk = await tryLoadInWorker(bundle, profile);
      if (disposed) {
        cleanupWorker();
        return;
      }
      if (workerOk) {
        cleanupVm();
        return;
      }

      // Safe main-thread fallback with strict QuickJS interrupt deadlines
      // (EVAL_SLICE_MS = 2000ms initial eval, EXECUTION_SLICE_MS = 100ms per event/timer slice).
      cleanupWorker();
      cleanupVm();
      currentMode = "main-thread";
      const created = await SmushVm.create(profile, callbacks, { wasmUrl: resolvedWasmUrl });
      if (disposed) {
        created.dispose();
        return;
      }
      vm = created;
      if (created.evalBundle(bundle, "bundle.js")) {
        created.start();
      }
    },
    deliver(json) {
      if (disposed) return;
      if (worker) {
        worker.postMessage({ t: "deliver", json });
      } else if (vm && !vm.isDisposed) {
        vm.deliver(json);
      }
    },
    dispose() {
      disposed = true;
      cleanupWorker();
      cleanupVm();
    },
  };
}

export function bootPreviewFrame(): void {
  const root = document.getElementById("smush-preview-root");
  if (!root) return;

  const expectedParentOrigin = parseExpectedParentOrigin(window.location.hash);

  const postToParent = (msg: FrameToParentMessage): void => {
    if (!expectedParentOrigin) return;
    const check = assertJsonSafeAndSized(msg);
    if (!check.ok) {
      const fallback: FrameToParentMessage = {
        t: "fatal",
        message: `Preview message rejected: ${check.error}`,
      };
      window.parent.postMessage(fallback, expectedParentOrigin);
      return;
    }
    window.parent.postMessage(msg, expectedParentOrigin);
  };

  let runner: VmRunner | null = null;
  let lastLoaded: {
    bundle: string;
    manifest?: PreviewManifest;
    profile: PreviewProfile;
    fixtures?: PreviewFixtures;
  } | null = null;

  const renderer = new PreviewRenderer({
    document,
    container: root,
    profile: "watch",
    onEvent: (event) => {
      host.dispatchUiEvent(event);
    },
  });

  const host = new PreviewHost({
    deliverToGuest: (json) => {
      runner?.deliver(json);
    },
    onTree: (tree) => {
      debuggerApi.invalidateRefs();
      renderer.renderTree(tree);
      postToParent({ t: "tree", tree });
    },
    onInvalidTree: (error) => {
      debuggerApi.invalidateRefs();
      renderer.renderDiagnostic("UI Tree Validation Error", error);
    },
    onLog: (level, message) => {
      postToParent({ t: "log", level, message });
    },
    onFatal: (message) => {
      debuggerApi.invalidateRefs();
      renderer.renderDiagnostic("Runtime Fatal Error", message);
      postToParent({ t: "fatal", message });
    },
    onHapticPulse: () => {
      renderer.triggerHapticPulse();
    },
  });

  const debuggerApi = new PreviewDebugger({
    host,
    renderer,
    wasmUrl: resolvedWasmUrl,
  });

  const loadApp = async (spec: {
    bundle: string;
    manifest?: PreviewManifest;
    profile: PreviewProfile;
    fixtures?: PreviewFixtures;
  }) => {
    lastLoaded = spec;
    debuggerApi.invalidateRefs();
    renderer.setProfile(spec.profile, spec.manifest);
    host.configure({
      profile: spec.profile,
      manifest: spec.manifest,
      fixtures: spec.fixtures,
    });
    if (runner) {
      runner.dispose();
      runner = null;
    }
    const nextRunner = createRunner({
      onPost: (json) => host.handleGuestMessage(json),
      onLog: (level, message) => host.addLog(level, message),
      onFatal: (message) => {
        host.addLog("error", message);
        debuggerApi.invalidateRefs();
        renderer.renderDiagnostic("Runtime Fatal Error", message);
        postToParent({ t: "fatal", message });
      },
    });
    runner = nextRunner;
    await nextRunner.load(spec.bundle, spec.profile);
    if (runner === nextRunner) {
      root.dataset["smushVmMode"] = nextRunner.mode;
    }
  };

  let transfer: { id: number; chunks: string[]; bytes: number } | null = null;
  let transferGeneration = 0;
  window.addEventListener("message", (event: MessageEvent) => {
    if (!expectedParentOrigin) return;
    if (event.source !== window.parent) return;
    if (event.origin !== expectedParentOrigin) return;
    const msg = validateParentToFrameMessage(event.data);
    if (!msg) return;

    switch (msg.t) {
      case "bundle.chunk": {
        if (msg.index === 0) { transfer = { id: msg.transferId, chunks: [], bytes: 0 }; transferGeneration++; }
        if (!transfer || transfer.id !== msg.transferId || msg.index !== transfer.chunks.length) { transfer = null; return; }
        transfer.bytes += new TextEncoder().encode(msg.data).byteLength;
        if (transfer.bytes > 10 * 1024 * 1024) { transfer = null; return; }
        transfer.chunks.push(msg.data);
        return;
      }
      case "load": {
        const current = transfer;
        transfer = null;
        if ((!current && msg.chunks !== 0) || (current && (current.id !== msg.transferId || current.chunks.length !== msg.chunks))) return;
        const generation = ++transferGeneration;
        const bundle = current?.chunks.join("") ?? "";
        void crypto.subtle.digest("SHA-256", new TextEncoder().encode(bundle)).then((digest) => {
          const actual = Array.from(new Uint8Array(digest), b => b.toString(16).padStart(2, "0")).join("");
          if (generation !== transferGeneration || actual !== msg.sha256) return;
          return loadApp({ bundle, manifest: msg.manifest, profile: msg.profile, fixtures: msg.fixtures });
        }).catch(() => postToParent({ t: "fatal", message: "Bundle verification failed" }));
        return;
      }
      case "event":
        host.dispatchUiEvent(msg.event);
        return;
      case "debug":
        void debuggerApi.execute(msg.command, msg.args).then((res) => {
          if (res.ok) {
            postToParent({ t: "debug-result", id: msg.id, ok: true, result: res.result });
          } else {
            postToParent({ t: "debug-result", id: msg.id, ok: false, error: res.error });
          }
        });
        return;
      case "reset":
        transfer = null;
        transferGeneration++;
        debuggerApi.invalidateRefs();
        host.resetSession();
        if (lastLoaded) {
          void loadApp(lastLoaded);
        } else {
          if (runner) {
            runner.dispose();
            runner = null;
          }
          renderer.renderWaiting();
        }
        return;
      case "sim":
        host.updateSim(msg.setting);
        return;
    }
  });

  if (expectedParentOrigin) {
    postToParent({ t: "ready" });
  }
}

if (typeof document !== "undefined") {
  bootPreviewFrame();
}
