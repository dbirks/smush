import { describe, expect, it } from "vitest";
import { formatConformance, runConformance } from "../src/index.js";
import { validateEnvelope } from "../src/envelope.js";

const fixtures = new URL("../../../protocol/fixtures", import.meta.url).pathname;

describe("conformance runner", () => {
  it("passes every fixture and mock-host scenario against the shared fixtures", async () => {
    const results = await runConformance(fixtures);
    const failed = results.filter((result) => !result.passed);
    expect(failed.map((result) => `${result.id}: ${result.detail}`)).toEqual([]);
    // The golden fixtures plus the bridge scenarios required by AC-30.
    for (const id of [
      "mock/stale-instance-event-ignored",
      "mock/stale-revision-events-ignored",
      "mock/timeout",
      "mock/cancellation-on-shutdown",
      "mock/quota-at-257-pending",
      "mock/denied-vs-unavailable",
      "mock/argument-validation",
      "mock/memory-capabilities",
      "mock/storage-quota",
      "mock/db-transaction-rollback",
    ]) {
      expect(results.map((result) => result.id)).toContain(id);
    }
    expect(results.every((result) => result.detail === "mock" || result.detail.startsWith("expected"))).toBe(true);
    expect(results.length).toBeGreaterThanOrEqual(15);
  }, 20_000);

  it("reports a missing fixture directory instead of throwing", async () => {
    const results = await runConformance(new URL("./no-such-dir", import.meta.url).pathname);
    const failed = results.filter((result) => !result.passed);
    // Both fixture directories are reported unusable, and the run is not silently green.
    expect(failed.map((result) => result.id)).toEqual(["ui/(directory)", "bridge/(directory)"]);
    expect(results.filter((result) => result.passed).map((result) => result.id)).toContain("mock/timeout");
    expect(formatConformance(results)).toMatch(/Summary: \d+/);
    expect(formatConformance(results)).toContain("(mock evidence)");
  });

  it("formats a report that never claims more than mock evidence", async () => {
    const report = formatConformance([
      { id: "x/y", passed: true, detail: "mock" },
      { id: "x/z", passed: false, detail: "boom" },
    ]);
    expect(report.split("\n")).toEqual(["PASS\tx/y\tmock", "FAIL\tx/z\tboom", "Summary: 1/2 passed (mock evidence)"]);
  });
});

describe("envelope validation", () => {
  it("accepts the documented guest and host envelopes", () => {
    expect(validateEnvelope({ type: "log", level: "info", message: "hello" }).ok).toBe(true);
    expect(validateEnvelope({ type: "ready", entryKind: "react" }).ok).toBe(true);
    expect(validateEnvelope({ type: "fatal", message: "boom" }).ok).toBe(true);
    expect(validateEnvelope({ type: "fatal", message: "boom", stack: "at once" }).ok).toBe(true);
    expect(validateEnvelope({ type: "lifecycle", phase: "suspend" }).ok).toBe(true);
    expect(validateEnvelope({ type: "bridge.request", request: { v: 1 } }).ok).toBe(true);
  });

  it("rejects unknown levels, phases, kinds, properties and types", () => {
    expect(validateEnvelope({ type: "log", level: "shout", message: "x" }).ok).toBe(false);
    expect(validateEnvelope({ type: "log", level: "info", message: 7 }).ok).toBe(false);
    expect(validateEnvelope({ type: "log", level: "info", message: "x", extra: 1 }).ok).toBe(false);
    expect(validateEnvelope({ type: "ready", entryKind: "svelte" }).ok).toBe(false);
    expect(validateEnvelope({ type: "lifecycle", phase: "restart" }).ok).toBe(false);
    expect(validateEnvelope({ type: "teleport" }).ok).toBe(false);
    expect(validateEnvelope("nope").ok).toBe(false);
    expect(validateEnvelope(null).ok).toBe(false);
    expect(validateEnvelope({ type: "lifecycle", phase: "stop" }).ok).toBe(true);
  });
});
