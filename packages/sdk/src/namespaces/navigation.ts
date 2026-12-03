import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type PushArgs = CapabilityMap["navigation.push"]["args"];
type Json = NonNullable<PushArgs["params"]>;

/**
 * Push a screen onto this app's navigation stack (K-01). Registry: `navigation.push`.
 *
 * @param screen screen id declared by the app.
 * @param params optional JSON-safe screen parameters.
 */
export async function push(screen: string, params?: Json): Promise<CapabilityMap["navigation.push"]["result"]> {
  const args: PushArgs = { screen };
  if (params !== undefined) args.params = params;
  return invoke("navigation.push", args);
}

/** Pop the top of the navigation stack (K-01). Registry: `navigation.pop`. */
export function pop(): Promise<CapabilityMap["navigation.pop"]["result"]> {
  return invoke("navigation.pop", {});
}

/** Replace the top screen without growing the stack (K-01). Registry: `navigation.replace`. */
export async function replace(screen: string, params?: Json): Promise<CapabilityMap["navigation.replace"]["result"]> {
  const args: CapabilityMap["navigation.replace"]["args"] = { screen };
  if (params !== undefined) args.params = params;
  return invoke("navigation.replace", args);
}

/**
 * Launch another installed app by id (launcher permission only) (K-01, K-02).
 * Registry: `navigation.openApp`.
 */
export async function openApp(appId: string, screen?: string, params?: Json): Promise<CapabilityMap["navigation.openApp"]["result"]> {
  const args: CapabilityMap["navigation.openApp"]["args"] = { appId };
  if (screen !== undefined) args.screen = screen;
  if (params !== undefined) args.params = params;
  return invoke("navigation.openApp", args);
}

/** The navigation namespace (K-01). */
export const navigation = { push, pop, replace, openApp };
