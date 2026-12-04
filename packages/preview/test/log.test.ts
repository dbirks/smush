import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { PreviewDebugger } from "../src/debug.js";
import { MAX_LOG_RING, PreviewHost } from "../src/host.js";
import { createProviderRegistry } from "../src/providers/index.js";
import {
  MAX_LOG_DATA_BYTES,
  MAX_LOG_MESSAGE_BYTES,
  MAX_LOGS_PER_MINUTE,
} from "../src/providers/log.js";

const registryPath = new URL("../../../protocol/capabilities/log.json", import.meta.url);
const registry = JSON.parse(readFileSync(registryPath, "utf8")) as {
  methods: Array<{ id: string; output: { required: string[]; additionalProperties: boolean } }>;
};

function makeHost(startMs = 1_700_000_000_000) {
  let nowMs = startMs;
  const deliveredLogs: Array<{ level: string; message: string }> = [];
  const host = new PreviewHost({
    deliverToGuest: () => {},
    onTree: () => {},
    onInvalidTree: () => {},
    onLog: (level, message) => deliveredLogs.push({ level, message }),
    onFatal: () => {},
    now: () => nowMs,
  });
  host.configure({ profile: "watch" });
  return {
    host,
    deliveredLogs,
    advanceMs: (ms: number) => {
      nowMs += ms;
    },
  };
}

describe("log.* preview provider", () => {
  it("registers all four log methods with grant-free metadata", () => {
    const registryMethods = createProviderRegistry().listMethods();
    const byId = new Map(registryMethods.map((m) => [m.id, m] as const));
    for (const method of registry.methods) {
      const meta = byId.get(method.id);
      expect(meta, method.id).toBeDefined();
      expect(meta?.version).toBe(1);
      expect(meta?.grant).toBeNull();
      expect(meta?.location).toBe("device");
      expect(meta?.offline).toBe("works");
    }
  });

  it("appends debug, info, warn, and error entries to the preview log buffer and debugger logs", async () => {
    const { host, deliveredLogs } = makeHost();
    const dbg = new PreviewDebugger({ host });

    for (const level of ["debug", "info", "warn", "error"] as const) {
      const res = host.invokeProvider(`log.${level}`, {
        message: `msg-${level}`,
        data: { step: level, ok: true },
      });
      expect(res).toEqual({ ok: true, result: { accepted: true } });
    }

    const logs = host.getLogs();
    expect(logs).toHaveLength(4);
    expect(logs.map((entry) => [entry.level, entry.message])).toEqual([
      ["debug", 'msg-debug {"step":"debug","ok":true}'],
      ["info", 'msg-info {"step":"info","ok":true}'],
      ["warn", 'msg-warn {"step":"warn","ok":true}'],
      ["error", 'msg-error {"step":"error","ok":true}'],
    ]);
    expect(deliveredLogs).toHaveLength(4);

    const dbgRes = await dbg.execute("logs", { limit: 10 });
    expect(dbgRes.ok).toBe(true);
    expect((dbgRes as { ok: true; result: { logs: unknown[] } }).result.logs).toHaveLength(4);
  });

  it("works offline and even without manifest grants", () => {
    const { host } = makeHost();
    host.configure({ profile: "watch", manifest: { grants: [] } });
    host.updateSim({ offline: true });

    expect(host.invokeProvider("log.info", { message: "offline log" })).toEqual({
      ok: true,
      result: { accepted: true },
    });
    expect(host.getLogs()).toHaveLength(1);
  });

  it("validates message, data jsonValue shape, and unexpected keys with INVALID_ARGUMENT", () => {
    const { host } = makeHost();

    // Missing or invalid message
    expect(host.invokeProvider("log.info", {})).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    expect(host.invokeProvider("log.info", { message: "" })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    expect(host.invokeProvider("log.info", { message: 123 })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    expect(host.invokeProvider("log.info", { message: "a".repeat(MAX_LOG_MESSAGE_BYTES + 1) })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    // Multi-byte UTF-8 message <= 4096 chars but > 4096 UTF-8 bytes
    expect(host.invokeProvider("log.info", { message: "é".repeat(2049) })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });

    // Unexpected extra argument (additionalProperties: false)
    expect(host.invokeProvider("log.info", { message: "ok", extra: 1 })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });

    // Invalid data shapes
    expect(host.invokeProvider("log.warn", { message: "nan", data: Number.NaN })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    expect(host.invokeProvider("log.warn", { message: "inf", data: Number.POSITIVE_INFINITY })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    const cyclic: Record<string, unknown> = {};
    cyclic["self"] = cyclic;
    expect(host.invokeProvider("log.warn", { message: "cycle", data: cyclic })).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    expect(
      host.invokeProvider("log.warn", {
        message: "too many items",
        data: Array.from({ length: 1025 }, (_, i) => i),
      }),
    ).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });
    expect(
      host.invokeProvider("log.warn", {
        message: "long key",
        data: { ["k".repeat(257)]: 1 },
      }),
    ).toMatchObject({
      ok: false,
      error: { code: "INVALID_ARGUMENT" },
    });

    expect(host.getLogs()).toHaveLength(0);
  });

  it("enforces maxDataBytes (8192) and maxPerMinute (120) with QUOTA, and bounds log ring to 500", () => {
    const { host, advanceMs } = makeHost();

    // Data > 8192 UTF-8 bytes -> QUOTA
    expect(
      host.invokeProvider("log.error", {
        message: "big payload",
        data: { blob: "x".repeat(MAX_LOG_DATA_BYTES) },
      }),
    ).toMatchObject({
      ok: false,
      error: { code: "QUOTA" },
    });

    // 120 calls in one minute succeed; 121st fails with QUOTA
    for (let i = 0; i < MAX_LOGS_PER_MINUTE; i++) {
      expect(host.invokeProvider("log.debug", { message: `tick-${i}` })).toEqual({
        ok: true,
        result: { accepted: true },
      });
    }
    expect(host.invokeProvider("log.debug", { message: "overflow" })).toMatchObject({
      ok: false,
      error: { code: "QUOTA" },
    });

    // Advancing 60s clears the sliding window; ring buffer remains capped at MAX_LOG_RING (500)
    for (let round = 0; round < 5; round++) {
      advanceMs(60_000);
      for (let i = 0; i < 100; i++) {
        expect(host.invokeProvider("log.info", { message: `r${round}-${i}` }).ok).toBe(true);
      }
    }
    const ring = host.getLogs(1000);
    expect(ring).toHaveLength(MAX_LOG_RING);
    expect(ring[ring.length - 1]?.message).toBe("r4-99");

    // Resetting session clears rate-limit state immediately
    host.resetSession();
    expect(host.invokeProvider("log.info", { message: "after reset" })).toEqual({
      ok: true,
      result: { accepted: true },
    });
  });
});
