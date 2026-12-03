import { invoke } from "../invoke.js";
import type { CapabilityMap } from "@smush/protocol";

type DictateArgs = CapabilityMap["voice.dictate"]["args"];
type RecordArgs = CapabilityMap["voice.record"]["args"];
type TranscribeArgs = CapabilityMap["voice.transcribe"]["args"];

/**
 * Interactive dictation session (K-01, AC-10). Registry: `voice.dictate`.
 * Cancellation is a typed result (`cancelled: true`), never an error.
 *
 * @param opts `{ mode?, prompt?, maxSeconds? }` per the registry schema.
 */
export function dictate(opts?: DictateArgs): Promise<CapabilityMap["voice.dictate"]["result"]> {
  return invoke("voice.dictate", opts ?? {});
}

/**
 * Capture a bounded audio clip and return its opaque app-owned handle (K-01).
 * Registry: `voice.record`.
 */
export function record(opts?: RecordArgs): Promise<CapabilityMap["voice.record"]["result"]> {
  return invoke("voice.record", opts ?? {});
}

/**
 * Transcribe a recorded handle with a configured provider alias (K-01, K-04).
 * Registry: `voice.transcribe`.
 */
export async function transcribe(handle: string, provider?: string): Promise<CapabilityMap["voice.transcribe"]["result"]> {
  const args: TranscribeArgs = { handle };
  if (provider !== undefined) args.provider = provider;
  return invoke("voice.transcribe", args);
}

/** The voice namespace (K-01). */
export const voice = { dictate, record, transcribe };
