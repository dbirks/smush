import { useEffect, useRef } from "react";
import { onLifecycle } from "@smush/runtime";
import type { LifecycleListener, LifecyclePhase } from "@smush/runtime";

/**
 * Subscribe to host lifecycle phases ("start" | "resume" | "suspend" | "stop") for the lifetime
 * of the calling component (R-04).
 */
export function useLifecycle(listener: LifecycleListener): void {
  const listenerRef = useRef<LifecycleListener>(listener);
  listenerRef.current = listener;

  useEffect(() => {
    return onLifecycle((phase: LifecyclePhase) => {
      listenerRef.current(phase);
    });
  }, []);
}
