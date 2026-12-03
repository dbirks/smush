import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type AlertArgs = CapabilityMap["ui.alert"]["args"];
type Alert = CapabilityMap["ui.alert"]["result"];
type Toast = CapabilityMap["ui.toast"]["result"];
type ToastKind = NonNullable<CapabilityMap["ui.toast"]["args"]["kind"]>;

/**
 * In-app modal alert (K-01). Registry: `ui.alert`.
 *
 * @param title heading shown by the host (1..256 chars).
 * @param message optional body text.
 * @param buttons optional labels (1..3); the result reports the chosen index.
 */
export async function alert(title: string, message?: string, buttons?: readonly string[]): Promise<Alert> {
  const args: AlertArgs = { title };
  if (message !== undefined) args.message = message;
  if (buttons !== undefined) args.buttons = [...buttons];
  return invoke("ui.alert", args);
}

/**
 * Transient toast (K-01). Registry: `ui.toast`.
 *
 * @param message text to show (1..512 chars).
 * @param kind optional severity: info | success | warning | failure.
 */
export async function toast(message: string, kind?: ToastKind): Promise<Toast> {
  const args: CapabilityMap["ui.toast"]["args"] = { message };
  if (kind !== undefined) args.kind = kind;
  return invoke("ui.toast", args);
}

/**
 * NOTE: tree mounting is not in this package. `ui.mount` and `ui.createRoot`
 * are provided by @smush/ui (framework-neutral nodes + mounting), and importing
 * them from here would create the forbidden sdk -> ui dependency edge (SDK-01).
 * The registry only exposes the two in-app interaction methods above.
 */

/** The ui namespace: in-app interaction only, no mounting (K-01). */
export const ui = { alert, toast };
