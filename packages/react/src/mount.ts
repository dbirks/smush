import React, { createElement } from "react";
import type { ComponentType } from "react";
import { LegacyRoot } from "react-reconciler/constants.js";
import { setReactMounter } from "@smush/runtime";
import { createRoot, node } from "@smush/ui";
import { SmushErrorBoundary, safeLogError } from "./errorBoundary.js";
import { reconciler } from "./reconciler.js";
import type { RootContainer, UiRoot } from "./reconciler.js";

/** Pinned React version required by the Smush guest runtime (SDK-01). */
export const REACT_VERSION_REQUIRED = "19.3.1";

export interface MountedApp {
  readonly root: UiRoot;
  unmount(): void;
}

/**
 * Mount a React root component onto a fresh @smush/ui Root and perform the initial synchronous
 * commit. Enforces the React version pin and wraps the app in a top-level ErrorBoundary.
 */
export function mount(Component: unknown): MountedApp {
  const actualVersion = (React as { version?: unknown }).version;
  if (actualVersion !== REACT_VERSION_REQUIRED) {
    const message = `React version mismatch: expected ${REACT_VERSION_REQUIRED}, got ${String(actualVersion)}`;
    safeLogError(message);
    const uiRoot = createRoot();
    uiRoot.render(node("EmptyState", { title: "React version mismatch", message }, []));
    return {
      root: uiRoot,
      unmount(): void {
        uiRoot.unmount();
      },
    };
  }

  const uiRoot = createRoot();
  const container: RootContainer = {
    children: [],
    root: uiRoot,
    unmounted: false,
  };

  /**
   * LegacyRoot (0) is still exported by react-reconciler 0.34.0 (React 19 internally promotes
   * FiberRoot.tag to ConcurrentRoot, while updateContainerSync + flushSyncWork provide
   * deterministic synchronous initial mount and unmount).
   */
  const fiberRoot = reconciler.createContainer(
    container,
    LegacyRoot,
    null,
    false,
    null,
    "",
    (err) => safeLogError(err),
    () => undefined,
    (err) => safeLogError(err),
    () => undefined,
    null,
  );

  const AppComponent = Component as ComponentType;
  reconciler.updateContainerSync(
    createElement(SmushErrorBoundary, null, createElement(AppComponent)),
    fiberRoot,
    null,
    null,
  );
  reconciler.flushSyncWork();
  reconciler.flushPassiveEffects();

  return {
    root: uiRoot,
    unmount(): void {
      if (container.unmounted) return;
      container.unmounted = true;
      reconciler.updateContainerSync(null, fiberRoot, null, null);
      reconciler.flushSyncWork();
      reconciler.flushPassiveEffects();
      uiRoot.unmount();
    },
  };
}

/** Register @smush/react's mounter with @smush/runtime for `entry_kind = "react"`. */
export function installReact(): void {
  setReactMounter((component: unknown) => {
    mount(component);
  });
}
