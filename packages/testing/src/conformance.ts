import { readdir, readFile } from "node:fs/promises";
import { join } from "node:path";
import { validateTree, validateEvent, validateBridgeRequest, validateBridgeResponse } from "@smush/protocol";
import { call } from "@smush/runtime";
import { createMockHost } from "./index.js";

function validateEnvelope(data: Record<string, unknown>): { ok: boolean } {
  const keys = Object.keys(data);
  switch (data["type"]) {
    case "log": return { ok: keys.every(k => ["type", "level", "message"].includes(k)) && ["debug", "info", "warn", "error"].includes(String(data["level"])) && typeof data["message"] === "string" };
    case "ready": return { ok: keys.every(k => ["type", "entryKind"].includes(k)) && ["script", "react"].includes(String(data["entryKind"])) };
    case "fatal": return { ok: keys.every(k => ["type", "message", "stack"].includes(k)) && typeof data["message"] === "string" && (data["stack"] === undefined || typeof data["stack"] === "string") };
    case "lifecycle": return { ok: keys.every(k => ["type", "phase"].includes(k)) && ["start", "resume", "suspend", "stop"].includes(String(data["phase"])) };
    default: return { ok: false };
  }
}

export interface ConformanceResult { id: string; passed: boolean; detail: string }
export async function runConformance(fixturesDir: string): Promise<ConformanceResult[]> {
  const results: ConformanceResult[] = [];
  for (const dir of ["ui", "bridge"]) {
    for (const name of (await readdir(join(fixturesDir, dir))).filter(n => n.endsWith(".json")).sort()) {
      const id = `${dir}/${name}`;
      try {
        const data = JSON.parse(await readFile(join(fixturesDir, dir, name), "utf8")) as Record<string, unknown>;
        const verdict = dir === "ui" ? validateTree(data, "watch") : "type" in data ? validateEnvelope(data) : "eventType" in data ? validateEvent(data) : "method" in data ? validateBridgeRequest(data) : validateBridgeResponse(data);
        const expected = !name.startsWith("invalid-");
        results.push({ id, passed: verdict.ok === expected, detail: `expected ${expected ? "valid" : "invalid"}, got ${verdict.ok ? "valid" : "invalid"}` });
      } catch (err) { results.push({ id, passed: false, detail: String(err) }); }
    }
  }
  async function scenario(id: string, fn: () => Promise<void>) { try { await fn(); results.push({ id, passed: true, detail: "mock" }); } catch (err) { results.push({ id, passed: false, detail: String(err) }); } }
  async function expectCode(p: Promise<unknown>, code: string) { try { await p; throw new Error(`expected ${code}`); } catch (e) { if ((e as { code?: string }).code !== code) throw e; } }
  await scenario("mock/timeout", async () => { const h = createMockHost(); try { h.fake("storage.get", () => new Promise(() => {})); const p = call("storage.get", {}, { timeoutMs: 1 }); h.advance(1); await expectCode(p, "TIMEOUT"); } finally { h.dispose(); } });
  await scenario("mock/cancellation", async () => { const h = createMockHost(); try { h.fake("storage.get", () => new Promise(() => {})); const p = call("storage.get", {}, { timeoutMs: 0 }); h.shutdown(); await expectCode(p, "CANCELLED"); } finally { h.dispose(); } });
  await scenario("mock/quota", async () => { const h = createMockHost(); try { h.fake("storage.get", () => new Promise(() => {})); const pending = Array.from({ length: 256 }, () => call("storage.get", {}, { timeoutMs: 0 }).catch(() => undefined)); await expectCode(call("storage.get", {}, { timeoutMs: 0 }), "QUOTA"); h.shutdown(); await Promise.all(pending); } finally { h.dispose(); } });
  await scenario("mock/denied-unavailable", async () => { const h = createMockHost(); try { h.fake("storage.get", () => { throw Object.assign(new Error("denied"), { code: "DENIED" }); }); await expectCode(call("storage.get"), "DENIED"); await expectCode(call("storage.set"), "UNAVAILABLE"); } finally { h.dispose(); } });
  for (const result of results) process.stdout.write(`${result.passed ? "PASS" : "FAIL"}\t${result.id}\t${result.detail}\n`);
  process.stdout.write(`Summary: ${results.filter(r => r.passed).length}/${results.length} passed (mock evidence)\n`);
  return results;
}
