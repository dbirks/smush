/**
 * @smush/sdk — typed capability facade over the guest↔host bridge
 * (SDK-01, SDK-03, SDK-04, K-01, AC-26).
 *
 * Design rules (binding, from docs/ARCHITECTURE.md §6.1/§7 and the spec):
 * - The SDK depends only on @smush/protocol (generated registry and types) and
 *   the narrow bridge of @smush/runtime (SDK-01). It carries no UI-framework
 *   dependency and no UI-package edge: plain TypeScript apps and
 *   framework-based apps call exactly these functions over exactly this
 *   bridge, so both hit the same capability contract (AC-26).
 * - `ui.mount` / `ui.createRoot` are **not** re-exported here. Tree building
 *   and mounting live in `@smush/ui`; re-exporting them from this package would
 *   create the forbidden sdk → ui dependency edge. Import them from
 *   `@smush/ui` instead.
 * - Every call funnels through `invoke`, which reads the method version and
 *   timeout from the generated registry, validates the arguments against the
 *   registry's own input schema, and surfaces host failures as `SmushError`
 *   (from @smush/runtime) with `code`, `retryable` and optional `details`.
 *   Unknown capabilities fail closed before anything is posted (SDK-03).
 *
 * @example
 * ```ts
 * import { storage, db, haptics } from "@smush/sdk";
 * const ideas = await db.query("ideas", { limit: 10 });
 * await storage.set("lastSync", Date.now());
 * await haptics.play("success");
 * ```
 */
export { capability, invoke } from "./invoke.js";
export { SmushError, call } from "@smush/runtime";
export {
  device,
  capabilities,
  config,
  ui,
  navigation,
  apps,
  storage,
  db,
  files,
  voice,
  connections,
  backend,
  jobs,
  ai,
  outbox,
  haptics,
  notifications,
  permissions,
  log,
} from "./namespaces/mod.js";
export { callFacade, facadeForMethod, namespaces } from "./facades.js";
export type { FacadeCall, FacadeTarget } from "./facades.js";
