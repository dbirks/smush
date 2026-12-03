import wasmAssetUrl from "@jitl/quickjs-ng-wasmfile-release-sync/wasm?url";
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
  // Opaque-origin sandboxed iframes (without allow-same-origin) throw SecurityError
  // when constructing dedicated Workers in Chromium. Use Worker on same-origin frames
  // and fall back cleanly to the main-thread QuickJS-NG VM with strict interrupt slices
  // when window.origin === "null" or Worker construction is blocked.
  if (typeof Worker !== "undefined" && window.origin !== "null") {
    try {
      const worker = new Worker(new URL("./worker.ts", import.meta.url), { type: "module" });
      worker.addEventListener("message", (ev: MessageEvent) => {
        const data = ev.data as { t?: string; json?: string; level?: LogLevel; message?: string } | null;
        if (!data || typeof data !== "object") return;
        if (data.t === "post" && typeof data.json === "string") {
          callbacks.onPost(data.json);
        } else if (data.t === "log" && data.level && typeof data.message === "string") {
          callbacks.onLog(data.level, data.message);
        } else if (data.t === "fatal" && typeof data.message === "string") {
          callbacks.onFatal(data.message);
        }
      });
      worker.addEventListener("error", (ev) => {
        callbacks.onFatal(ev.message || "Worker error");
      });
      return {
        mode: "worker",
        async load(bundle, profile) {
          worker.postMessage({ t: "load", bundle, profile, wasmUrl: resolvedWasmUrl });
        },
        deliver(json) {
          worker.postMessage({ t: "deliver", json });
        },
        dispose() {
          worker.postMessage({ t: "dispose" });
          worker.terminate();
        },
      };
    } catch {
      // Fall through to main-thread VM runner
    }
  }

  let vm: SmushVm | null = null;
  return {
    mode: "main-thread",
    async load(bundle, profile) {
      if (vm) {
        vm.dispose();
        vm = null;
      }
      const created = await SmushVm.create(profile, callbacks, { wasmUrl: resolvedWasmUrl });
      vm = created;
      if (created.evalBundle(bundle, "bundle.js")) {
        created.start();
      }
    },
    deliver(json) {
      if (vm && !vm.isDisposed) {
        vm.deliver(json);
      }
    },
    dispose() {
      if (vm) {
        vm.dispose();
        vm = null;
      }
    },
  };
}

export function bootPreviewFrame(): void {
  const root = document.getElementById("smush-preview-root");
  if (!root) return;

  let parentTargetOrigin = "*";

  const postToParent = (msg: FrameToParentMessage): void => {
    const check = assertJsonSafeAndSized(msg);
    if (!check.ok) {
      const fallback: FrameToParentMessage = {
        t: "fatal",
        message: `Preview message rejected: ${check.error}`,
      };
      window.parent.postMessage(fallback, parentTargetOrigin);
      return;
    }
    window.parent.postMessage(msg, parentTargetOrigin);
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
    runner = createRunner({
      onPost: (json) => host.handleGuestMessage(json),
      onLog: (level, message) => host.addLog(level, message),
      onFatal: (message) => {
        host.addLog("error", message);
        debuggerApi.invalidateRefs();
        renderer.renderDiagnostic("Runtime Fatal Error", message);
        postToParent({ t: "fatal", message });
      },
    });
    await runner.load(spec.bundle, spec.profile);
  };

  window.addEventListener("message", (event: MessageEvent) => {
    if (event.source !== window.parent) return;
    const msg = validateParentToFrameMessage(event.data);
    if (!msg) return;

    if (event.origin && event.origin !== "null") {
      parentTargetOrigin = event.origin;
    }

    switch (msg.t) {
      case "load":
        void loadApp({
          bundle: msg.bundle,
          manifest: msg.manifest,
          profile: msg.profile,
          fixtures: msg.fixtures,
        });
        return;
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

  postToParent({ t: "ready" });
}

if (typeof document !== "undefined") {
  bootPreviewFrame();
}
