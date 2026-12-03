import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type ChatArgs = CapabilityMap["ai.chat"]["args"];

/**
 * One bounded chat completion against a user-configured provider alias (K-01,
 * K-04). Registry: `ai.chat`.
 *
 * @param req `{ messages, provider?, maxTokens? }`; message count and token
 *   bounds come from the registry schema.
 */
export function chat(req: ChatArgs): Promise<CapabilityMap["ai.chat"]["result"]> {
  return invoke("ai.chat", { ...req });
}

/** Model aliases available to this app (K-04). Registry: `ai.models`. */
export function models(): Promise<CapabilityMap["ai.models"]["result"]> {
  return invoke("ai.models", {});
}

/** The ai namespace (K-01, optional capability). */
export const ai = { chat, models };
