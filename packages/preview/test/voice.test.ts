import { describe, expect, it } from "vitest";
import { PreviewHost } from "../src/host.js";
import { createProviderRegistry } from "../src/providers/index.js";
import {
  MAX_DICTATE_TEXT_CHARS,
  MAX_TRANSCRIBE_TEXT_CHARS,
  MAX_VOICE_BYTES,
  MAX_VOICE_DURATION_MS,
  MAX_VOICE_LANGUAGE_LEN,
  MAX_VOICE_PROMPT_LEN,
  MAX_VOICE_SECONDS,
  sanitizeDictateResult,
  sanitizeRecordResult,
  sanitizeTranscribeResult,
  VOICE_HANDLE_RE,
} from "../src/providers/voice.js";

function makeHost(grants: string[] = ["voice"]) {
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: () => {},
    onFatal: () => {},
  });
  host.configure({
    profile: "watch",
    manifest: { appId: "com.example.voice", grants },
  });
  return host;
}

describe("voice.* preview provider (RR13-002)", () => {
  it("registers voice methods with registry grants and offline metadata", () => {
    const byId = new Map(createProviderRegistry().listMethods().map((m) => [m.id, m] as const));

    const dictate = byId.get("voice.dictate");
    expect(dictate).toMatchObject({ version: 1, grant: "voice", location: "device", offline: "platform-dependent" });

    const record = byId.get("voice.record");
    expect(record).toMatchObject({ version: 1, grant: "voice", location: "device", offline: "platform-dependent" });

    const transcribe = byId.get("voice.transcribe");
    expect(transcribe).toMatchObject({ version: 1, grant: "voice", location: "server", offline: "unavailable" });
  });

  it("validates voice.dictate inputs and bounds and clamps oversized dictationText", () => {
    const host = makeHost();

    for (const valid of [
      {},
      { mode: "capture" },
      { mode: "short", prompt: "a", maxSeconds: 1 },
      { mode: "capture", prompt: "a".repeat(MAX_VOICE_PROMPT_LEN), maxSeconds: MAX_VOICE_SECONDS },
    ]) {
      expect(host.invokeProvider("voice.dictate", valid), JSON.stringify(valid)).toEqual({
        ok: true,
        result: { cancelled: true, source: "typed" },
      });
    }

    for (const invalid of [
      { extra: true },
      { mode: "long" },
      { mode: null },
      { prompt: "" },
      { prompt: "a".repeat(MAX_VOICE_PROMPT_LEN + 1) },
      { prompt: 123 },
      { maxSeconds: 0 },
      { maxSeconds: -1 },
      { maxSeconds: MAX_VOICE_SECONDS + 1 },
      { maxSeconds: 1.5 },
      { maxSeconds: "30" },
      { maxSeconds: Number.NaN },
      { maxSeconds: Number.POSITIVE_INFINITY },
      { maxSeconds: null },
    ]) {
      expect(host.invokeProvider("voice.dictate", invalid), JSON.stringify(invalid)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }

    // Boundary exact maxLength is preserved; oversized canned text is clamped
    const exact = "x".repeat(MAX_DICTATE_TEXT_CHARS);
    host.updateSim({ dictationText: exact });
    expect(host.invokeProvider("voice.dictate", {})).toEqual({
      ok: true,
      result: { cancelled: false, text: exact, source: "typed" },
    });

    host.updateSim({ dictationText: "y".repeat(MAX_DICTATE_TEXT_CHARS + 50) });
    const clamped = host.invokeProvider("voice.dictate", {});
    expect(clamped.ok).toBe(true);
    const res = (clamped as { ok: true; result: { cancelled: boolean; text: string; source: string } }).result;
    expect(res.cancelled).toBe(false);
    expect(res.text).toHaveLength(MAX_DICTATE_TEXT_CHARS);
    expect(res.source).toBe("typed");
  });

  it("validates voice.record maxSeconds bounds and unknown keys and bounds output", () => {
    const host = makeHost();

    for (const invalid of [
      { extra: true },
      { maxSeconds: -1 },
      { maxSeconds: 0 },
      { maxSeconds: MAX_VOICE_SECONDS + 1 },
      { maxSeconds: 2.5 },
      { maxSeconds: "10" },
      { maxSeconds: Number.NaN },
      { maxSeconds: null },
    ]) {
      expect(host.invokeProvider("voice.record", invalid), JSON.stringify(invalid)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }

    // Invalid args must still fail even when dictationText === null (cancelled sim)
    host.updateSim({ dictationText: null });
    expect(host.invokeProvider("voice.record", { maxSeconds: -1 })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    expect(host.invokeProvider("voice.record", {})).toEqual({
      ok: true,
      result: { cancelled: true },
    });

    host.updateSim({ dictationText: undefined });
    const minRec = host.invokeProvider("voice.record", { maxSeconds: 1 });
    expect(minRec).toEqual({
      ok: true,
      result: { cancelled: false, handle: "rec_preview_01", durationMs: 1000, bytes: 48000 },
    });

    const maxRec = host.invokeProvider("voice.record", { maxSeconds: MAX_VOICE_SECONDS });
    expect(maxRec.ok).toBe(true);
    const maxResult = (maxRec as { ok: true; result: { handle: string; durationMs: number; bytes: number } }).result;
    expect(maxResult.handle).toMatch(VOICE_HANDLE_RE);
    expect(maxResult.durationMs).toBeGreaterThanOrEqual(0);
    expect(maxResult.durationMs).toBeLessThanOrEqual(MAX_VOICE_DURATION_MS);
    expect(maxResult.bytes).toBeGreaterThanOrEqual(0);
    expect(maxResult.bytes).toBeLessThanOrEqual(MAX_VOICE_BYTES);
  });

  it("validates voice.transcribe handle, provider, and unknown keys and clamps oversized output", () => {
    const host = makeHost();
    host.updateSim({ dictationText: "retry the bridge on timeout" });

    for (const valid of [
      {},
      { handle: "a".repeat(8) },
      { handle: "a".repeat(64) },
      { handle: "rec_7f3a91c4", provider: "a" },
      { handle: "rec_7f3a91c4", provider: `a${"b".repeat(63)}` },
    ]) {
      expect(host.invokeProvider("voice.transcribe", valid), JSON.stringify(valid)).toEqual({
        ok: true,
        result: { text: "retry the bridge on timeout", language: "en", durationMs: 1200 },
      });
    }

    for (const invalid of [
      { extra: true },
      { handle: "" },
      { handle: "short77" },
      { handle: "a".repeat(65) },
      { handle: "../secret" },
      { handle: "subdir/rec_123456" },
      { handle: "rec_1234.m4a" },
      { handle: "rec_123456\n" },
      { handle: 123 },
      { handle: null },
      { provider: "" },
      { provider: "BAD" },
      { provider: "1provider" },
      { provider: "a_b" },
      { provider: `a${"b".repeat(64)}` },
      { provider: null },
      { provider: 42 },
    ]) {
      expect(host.invokeProvider("voice.transcribe", invalid), JSON.stringify(invalid)).toMatchObject({
        ok: false,
        error: { code: "INVALID_ARGUMENT" },
      });
    }

    host.updateSim({ dictationText: "z".repeat(MAX_TRANSCRIBE_TEXT_CHARS + 50) });
    const clamped = host.invokeProvider("voice.transcribe", { handle: "rec_7f3a91c4" });
    expect(clamped.ok).toBe(true);
    const res = (clamped as { ok: true; result: { text: string; language: string; durationMs: number } }).result;
    expect(res.text).toHaveLength(MAX_TRANSCRIBE_TEXT_CHARS);
    expect(res.durationMs).toBeGreaterThanOrEqual(0);

    host.updateSim({ dictationText: undefined });
    expect(host.invokeProvider("voice.transcribe", { handle: "rec_7f3a91c4" })).toMatchObject({
      ok: false,
      error: { code: "UNAVAILABLE" },
    });
  });

  it("clamps or rejects malformed canned voice outputs against output schemas", () => {
    expect(sanitizeDictateResult({ cancelled: false, text: "a".repeat(MAX_DICTATE_TEXT_CHARS + 10), source: "bogus" })).toEqual({
      ok: true,
      result: { cancelled: false, text: "a".repeat(MAX_DICTATE_TEXT_CHARS), source: "typed" },
    });
    expect(sanitizeDictateResult({ cancelled: false, source: "native" })).toMatchObject({
      ok: false,
      error: { code: "INTERNAL" },
    });

    expect(
      sanitizeRecordResult({
        cancelled: false,
        handle: "rec_valid_01",
        durationMs: -500,
        bytes: MAX_VOICE_BYTES + 100,
      }),
    ).toEqual({
      ok: true,
      result: { cancelled: false, handle: "rec_valid_01", durationMs: 0, bytes: MAX_VOICE_BYTES },
    });
    expect(
      sanitizeRecordResult({
        cancelled: false,
        handle: "rec_valid_01",
        durationMs: MAX_VOICE_DURATION_MS + 5000,
        bytes: -10,
      }),
    ).toEqual({
      ok: true,
      result: { cancelled: false, handle: "rec_valid_01", durationMs: MAX_VOICE_DURATION_MS, bytes: 0 },
    });
    expect(
      sanitizeRecordResult({
        cancelled: false,
        handle: "bad",
        durationMs: 1000,
        bytes: 100,
      }),
    ).toMatchObject({
      ok: false,
      error: { code: "INTERNAL" },
    });

    expect(
      sanitizeTranscribeResult({
        text: "b".repeat(MAX_TRANSCRIBE_TEXT_CHARS + 5),
        language: "l".repeat(MAX_VOICE_LANGUAGE_LEN + 10),
        durationMs: -1,
      }),
    ).toEqual({
      ok: true,
      result: {
        text: "b".repeat(MAX_TRANSCRIBE_TEXT_CHARS),
        language: "l".repeat(MAX_VOICE_LANGUAGE_LEN),
        durationMs: 0,
      },
    });
  });
});
