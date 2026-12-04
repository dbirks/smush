import { rejectUnexpectedKeys } from "./log.js";
import { fail, ok, type MethodMetadata, type ProviderResult } from "./types.js";

export const MAX_VOICE_PROMPT_LEN = 256;
export const MAX_VOICE_SECONDS = 120;
export const MAX_VOICE_DURATION_MS = 120_000;
export const MAX_VOICE_BYTES = 10_485_760;
export const MAX_DICTATE_TEXT_CHARS = 32_768;
export const MAX_TRANSCRIBE_TEXT_CHARS = 262_144;
export const MAX_VOICE_LANGUAGE_LEN = 35;

export const VOICE_HANDLE_RE = /^[A-Za-z0-9_-]{8,64}$/;
export const VOICE_PROVIDER_RE = /^[a-z][a-z0-9-]{0,63}$/;

const VOICE_MODES = new Set(["capture", "short"]);
const VOICE_SOURCES = new Set(["native", "remote", "typed"]);
const DICTATE_KEYS = new Set(["mode", "prompt", "maxSeconds"]);
const RECORD_KEYS = new Set(["maxSeconds"]);
const TRANSCRIBE_KEYS = new Set(["handle", "provider"]);

function validateMaxSeconds(
  raw: unknown,
  method: string,
): { kind: "value"; value: number | undefined } | { kind: "error"; result: ProviderResult } {
  if (raw === undefined) return { kind: "value", value: undefined };
  if (typeof raw !== "number" || !Number.isInteger(raw) || raw < 1 || raw > MAX_VOICE_SECONDS) {
    return {
      kind: "error",
      result: fail("INVALID_ARGUMENT", `${method} maxSeconds must be an integer between 1 and ${MAX_VOICE_SECONDS}`),
    };
  }
  return { kind: "value", value: raw };
}

function clampNonNegInt(value: number, max?: number): number {
  const n = Number.isFinite(value) ? Math.trunc(value) : 0;
  const nonNeg = Math.max(0, n);
  return max !== undefined ? Math.min(max, nonNeg) : nonNeg;
}

/** Clamp/validate canned `voice.dictate` output against `voice.json`. */
export function sanitizeDictateResult(raw: {
  cancelled: boolean;
  text?: string;
  source: string;
}): ProviderResult {
  const source = VOICE_SOURCES.has(raw.source) ? raw.source : "typed";
  if (raw.cancelled) {
    return ok({ cancelled: true, source });
  }
  if (typeof raw.text !== "string") {
    return fail("INTERNAL", "voice.dictate canned result requires string text when not cancelled");
  }
  return ok({
    cancelled: false,
    text: raw.text.slice(0, MAX_DICTATE_TEXT_CHARS),
    source,
  });
}

/** Clamp/validate canned `voice.record` output against `voice.json`. */
export function sanitizeRecordResult(raw: {
  cancelled: boolean;
  handle?: string;
  durationMs?: number;
  bytes?: number;
}): ProviderResult {
  if (raw.cancelled) {
    return ok({ cancelled: true });
  }
  if (typeof raw.handle !== "string" || !VOICE_HANDLE_RE.test(raw.handle)) {
    return fail("INTERNAL", "voice.record canned handle violates registry pattern");
  }
  const durationMs = clampNonNegInt(raw.durationMs ?? 0, MAX_VOICE_DURATION_MS);
  const bytes = clampNonNegInt(raw.bytes ?? 0, MAX_VOICE_BYTES);
  return ok({
    cancelled: false,
    handle: raw.handle,
    durationMs,
    bytes,
  });
}

/** Clamp/validate canned `voice.transcribe` output against `voice.json`. */
export function sanitizeTranscribeResult(raw: {
  text: string;
  language?: string;
  durationMs?: number;
}): ProviderResult {
  if (typeof raw.text !== "string") {
    return fail("INTERNAL", "voice.transcribe canned result requires string text");
  }
  const out: { text: string; language?: string; durationMs?: number } = {
    text: raw.text.slice(0, MAX_TRANSCRIBE_TEXT_CHARS),
  };
  if (raw.language !== undefined) {
    out.language = raw.language.slice(0, MAX_VOICE_LANGUAGE_LEN);
  }
  if (raw.durationMs !== undefined) {
    out.durationMs = clampNonNegInt(raw.durationMs);
  }
  return ok(out);
}

export const voiceMethods: MethodMetadata[] = [
  {
    id: "voice.dictate",
    version: 1,
    grant: "voice",
    location: "device",
    offline: "platform-dependent",
    handler(args, ctx) {
      const badKey = rejectUnexpectedKeys(args, DICTATE_KEYS, "voice.dictate");
      if (badKey) return badKey;

      const mode = args["mode"];
      if (mode !== undefined && (typeof mode !== "string" || !VOICE_MODES.has(mode))) {
        return fail("INVALID_ARGUMENT", "voice.dictate mode must be 'capture' or 'short'");
      }

      const prompt = args["prompt"];
      if (
        prompt !== undefined &&
        (typeof prompt !== "string" || prompt.length === 0 || prompt.length > MAX_VOICE_PROMPT_LEN)
      ) {
        return fail(
          "INVALID_ARGUMENT",
          `voice.dictate prompt must be a non-empty string <= ${MAX_VOICE_PROMPT_LEN} chars`,
        );
      }

      const maxSec = validateMaxSeconds(args["maxSeconds"], "voice.dictate");
      if (maxSec.kind === "error") return maxSec.result;

      const text = ctx.sim.dictationText;
      if (typeof text === "string") {
        return sanitizeDictateResult({ cancelled: false, text, source: "typed" });
      }
      return sanitizeDictateResult({ cancelled: true, source: "typed" });
    },
  },
  {
    id: "voice.record",
    version: 1,
    grant: "voice",
    location: "device",
    offline: "platform-dependent",
    handler(args, ctx) {
      const badKey = rejectUnexpectedKeys(args, RECORD_KEYS, "voice.record");
      if (badKey) return badKey;

      const maxSecRes = validateMaxSeconds(args["maxSeconds"], "voice.record");
      if (maxSecRes.kind === "error") return maxSecRes.result;

      if (ctx.sim.dictationText === null) {
        return sanitizeRecordResult({ cancelled: true });
      }
      const maxSec = maxSecRes.value ?? 30;
      const durationMs = Math.min(maxSec * 1000, 3000);
      return sanitizeRecordResult({
        cancelled: false,
        handle: "rec_preview_01",
        durationMs,
        bytes: 48000,
      });
    },
  },
  {
    id: "voice.transcribe",
    version: 1,
    grant: "voice",
    location: "server",
    // Registry offline: "unavailable" (RR12-007): nothing is queued; the dispatcher
    // answers OFFLINE for server methods while the offline sim is on.
    offline: "unavailable",
    handler(args, ctx) {
      const badKey = rejectUnexpectedKeys(args, TRANSCRIBE_KEYS, "voice.transcribe");
      if (badKey) return badKey;

      const handle = args["handle"];
      if (handle !== undefined && (typeof handle !== "string" || !VOICE_HANDLE_RE.test(handle))) {
        return fail("INVALID_ARGUMENT", "voice.transcribe handle must match ^[A-Za-z0-9_-]{8,64}$");
      }

      const provider = args["provider"];
      if (provider !== undefined && (typeof provider !== "string" || !VOICE_PROVIDER_RE.test(provider))) {
        return fail("INVALID_ARGUMENT", "voice.transcribe provider must match ^[a-z][a-z0-9-]{0,63}$");
      }

      if (typeof ctx.sim.dictationText === "string") {
        return sanitizeTranscribeResult({ text: ctx.sim.dictationText, language: "en", durationMs: 1200 });
      }
      return fail("UNAVAILABLE", "No canned transcription or dictationText simulated");
    },
  },
];
