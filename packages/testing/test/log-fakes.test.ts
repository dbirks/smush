/**
 * RR36-009: the `log.*` fakes must answer a caller bug like the platform they stand in for, not like a
 * server fault. `789d5d8` made their *results* registry-shaped but left two argument-side shapes
 * diverging: a cyclic `data` escaped `JSON.stringify` as a bare `TypeError`, which `host.ts:190-196`
 * maps to `INTERNAL` (a non-retryable server-fault code for a caller mistake), where the preview
 * provider answers `INVALID_ARGUMENT` with `data contains a circular reference`
 * (`packages/preview/src/providers/log.ts` `validateJsonValue`, a code `log.*` does declare); and the
 * ring held 1000 lines where the preview host trims at 500 (`packages/preview/src/host.ts`
 * `MAX_LOG_RING`), so a test could assert history a device had already dropped.
 *
 * Both are asserted here at the fake level, because a cyclic argument cannot survive the guest's own
 * JSON serialization on the way to the host. Mock evidence only; nothing about a device.
 */
import { describe, expect, it } from "vitest";
import { call } from "@smush/runtime";
import { createMockHost, logFakes, memoryFakes } from "../src/index.js";
import type { Fake } from "../src/host.js";

/**
 * Exactly the messages `packages/preview/src/providers/log.ts` produces for these inputs, measured
 * against the built provider rather than inferred: `log.ts:134-137` passes `validateJsonValue`'s text
 * to `fail` untouched, so the fake's answer is the whole payload with no method-id prefix — RR38-004
 * removed the `log.<level>: ` prefix this suite used to assert, on the strength of a claim about the
 * preview that only `rejectUnexpectedKeys` and the QUOTA line actually honour.
 */
const CIRCULAR = "data.self contains a circular reference";
const NOT_JSON = "data must be a JSON value";
const NOT_FINITE = "data must be a finite number";

function fake(method: string, args: Record<string, unknown>): unknown {
  const { fakes } = logFakes(() => 0);
  return fakes[method]!(args, { requestId: "r1", method, methodVersion: 1, args } as never);
}

/** The preview provider passes the validator's text through bare, so the fake must add nothing. */
function expectInvalid(level: string, data: unknown, payload: string): void {
  let caught: unknown;
  try {
    fake(`log.${level}`, { message: "m", data });
  } catch (err) {
    caught = err;
  }
  const error = caught as { name?: string; code?: string; message?: string };
  expect(error, `log.${level} accepted ${String(error.name)}`).toMatchObject({
    name: "FakeError",
    code: "INVALID_ARGUMENT",
  });
  expect(error.message).toBe(payload);
}

function cyclic(): Record<string, unknown> {
  const value: Record<string, unknown> = { a: 1 };
  value["self"] = value;
  return value;
}

describe("log fakes answer bad data like the preview provider (RR36-009)", () => {
  it("rejects cyclic data with INVALID_ARGUMENT and the preview wording, not a bare TypeError", () => {
    for (const level of ["debug", "info", "warn", "error"]) {
      expectInvalid(level, cyclic(), CIRCULAR);
    }
    // Byte-for-byte, not "contains": a prefixed copy of the preview's text is still a different answer
    // from the one the platform under test gives (RR38-004).
    let caught: unknown;
    try {
      fake("log.warn", { message: "m", data: cyclic() });
    } catch (err) {
      caught = err;
    }
    expect((caught as { message?: string }).message).toBe(CIRCULAR);
  });

  it("finds the cycle wherever the registry's jsonValue grammar would", () => {
    const list: unknown[] = [];
    list.push(list);
    expectInvalid("info", list, "data[0] contains a circular reference");
    expectInvalid("warn", { nested: { deep: [1, cyclic()] } }, "data.nested.deep[1].self contains a circular reference");
  });

  it("rejects the other values JSON cannot carry, with the preview's codes and texts", () => {
    expectInvalid("info", 10n, NOT_JSON);
    expectInvalid("info", { fn: () => 1 }, "data.fn must be a JSON value");
    expectInvalid("info", { when: new Date(0) }, "data.when must be a JSON value");
    expectInvalid("info", Number.NaN, NOT_FINITE);
    expectInvalid("info", { n: Number.POSITIVE_INFINITY }, "data.n must be a finite number");
    expectInvalid("info", Symbol("s"), NOT_JSON);
  });

  it("still accepts the JSON values a real host accepts", () => {
    for (const data of [null, true, 0, -1.5, "text", [1, [2]], { a: { b: ["c"] } }]) {
      expect(fake("log.info", { message: "m", data })).toEqual({ accepted: true });
    }
    expect(fake("log.info", { message: "m" })).toEqual({ accepted: true });
  });

  it("keeps the registry's own argument answers: empty message INVALID_ARGUMENT, oversized data QUOTA", () => {
    let empty: unknown;
    try {
      fake("log.info", { message: "" });
    } catch (err) {
      empty = err;
    }
    expect(empty).toMatchObject({ code: "INVALID_ARGUMENT" });

    const big = "x".repeat(9000);
    let quota: unknown;
    try {
      fake("log.info", { message: "m", data: { big } });
    } catch (err) {
      quota = err;
    }
    expect(quota).toMatchObject({ code: "QUOTA" });
  });

  it("trims the ring at the preview host's bound, and at whatever a device model asks for", () => {
    const ring = logFakes(() => 0, { maxPerMinute: Number.MAX_SAFE_INTEGER });
    for (let i = 0; i < 601; i++) {
      (ring.fakes["log.info"] as Fake)({ message: `line-${String(i)}` }, { requestId: "r", method: "log.info", methodVersion: 1, args: {} } as never);
    }
    // @smush/preview host.ts MAX_LOG_RING = 500: the oldest 101 lines are gone, newest kept.
    expect(ring.state.lines).toHaveLength(500);
    expect(ring.state.lines[0]?.message).toBe("line-101");
    expect(ring.state.lines.at(-1)?.message).toBe("line-600");

    const watchSized = logFakes(() => 0, { maxPerMinute: Number.MAX_SAFE_INTEGER, maxLines: 200 });
    for (let i = 0; i < 201; i++) {
      (watchSized.fakes["log.info"] as Fake)({ message: `w${String(i)}` }, { requestId: "r", method: "log.info", methodVersion: 1, args: {} } as never);
    }
    expect(watchSized.state.lines).toHaveLength(200);
    expect(watchSized.state.lines[0]?.message).toBe("w1");
  });

  it("reports a rejected line as an INVALID_ARGUMENT through the host, never an INTERNAL", async () => {
    const host = createMockHost({ now: 0 });
    const state = memoryFakes(host, []);
    try {
      // The guest serializes its own request, so an unserializable `data` is refused on the way out
      // with the same code; the fake-level guard above is what keeps a hand-built bridge request (or a
      // cycle the guest copied into a plain object) from surfacing as an INTERNAL.
      await expect(call("log.info", { message: "m", data: { bad: 10n } })).rejects.toMatchObject({
        code: "INVALID_ARGUMENT",
      });
      // The ring only ever holds accepted lines.
      expect(state.logs).toEqual([]);
      // And a plain line still works after the refusal — the fake is not left in a broken state.
      expect(await call("log.info", { message: "after" })).toEqual({ accepted: true });
      expect(state.logs.map((line) => line.message)).toEqual(["after"]);
    } finally {
      host.dispose();
    }
  });
});
