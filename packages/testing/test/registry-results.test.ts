/**
 * Every success result the in-memory fakes produce must satisfy the registry output schema of its own
 * method (SDK-03, SDK-07). This is the gate against the drift that made the mocks lie twice: the `log.*`
 * fakes answered `{written:true}` where `protocol/capabilities/log.json` requires `{accepted:true}` (so
 * the mock host answered its own guest `INTERNAL`), and an id-less `db.insert` stored/returned the literal
 * id `"undefined"` where every host mints a key.
 *
 * The scenario below walks one successful call per faked method. Any new fake therefore has to be added
 * here too — `covers every method the mock host fakes` fails otherwise — and any result that stops
 * matching its schema fails right here instead of surfacing as an `INTERNAL` inside an app test.
 * Mock evidence only; nothing about a device.
 */
import { describe, expect, it } from "vitest";
import { call } from "@smush/runtime";
import { capabilityRegistry, validateWithSchema } from "@smush/protocol";
import { createMockHost, dbFakes, filesFakes, jobsFakes, logFakes, memoryFakes, outboxFakes, storageFakes, voiceFakes } from "../src/index.js";
import type { MemoryFakes } from "../src/index.js";

interface RegistryRow {
  id: string;
  output?: Record<string, unknown>;
}

const ROWS = new Map<string, RegistryRow>(
  (capabilityRegistry as unknown as RegistryRow[]).map((row) => [row.id, row]),
);

/** Validate one fake result against the registry output schema of `method`, the way the host gates it. */
function expectMatchesRegistryOutput(method: string, result: unknown): void {
  const schema = ROWS.get(method)?.output;
  if (schema === undefined) throw new Error(`${method} has no output schema in the registry`);
  const errors = validateWithSchema(result, schema, schema, {}, "$");
  expect(errors, `${method} answered ${JSON.stringify(result)}: ${JSON.stringify(errors)}`).toEqual([]);
}

/** A registry error as the runtime surfaces it. */
interface BridgeFailure {
  code?: string;
  details?: Record<string, unknown>;
}

/**
 * The methods the mock host actually serves from the in-memory fakes: everything else answers
 * `UNAVAILABLE` with `reason: "not-faked"` before its arguments are ever looked at (AC-30).
 */
async function fakedMethods(): Promise<string[]> {
  const host = createMockHost({ now: 0 });
  memoryFakes(host, { dictation: [] });
  const faked: string[] = [];
  try {
    for (const row of capabilityRegistry as unknown as RegistryRow[]) {
      let unfaked = false;
      try {
        await call(row.id, {});
      } catch (err) {
        const failure = err as BridgeFailure;
        unfaked = failure.code === "UNAVAILABLE" && failure.details?.["reason"] === "not-faked";
      }
      if (!unfaked) faked.push(row.id);
    }
  } finally {
    host.dispose();
  }
  return faked.sort((a, b) => a.localeCompare(b));
}

/**
 * One successful call per faked method, in the order the state they depend on comes into existence.
 * `step` validates the result against the registry schema as it goes.
 */
async function successfulCalls(state: MemoryFakes, covered: Set<string>): Promise<void> {
  const step = async (method: string, args: Record<string, unknown> = {}): Promise<unknown> => {
    const result = await call(method, args);
    expectMatchesRegistryOutput(method, result);
    covered.add(method);
    return result;
  };

  // storage.*
  await step("storage.set", { key: "counter", value: 1 });
  await step("storage.get", { key: "counter" });
  await step("storage.keys", { prefix: "count" });
  await step("storage.transaction", { ops: [{ op: "set", key: "draft", value: "x" }] });
  await step("storage.delete", { key: "draft" });

  // db.*: declared, then an id-less insert (host-minted key), a keyed one, and every read/write path.
  await step("db.createCollection", {
    name: "entries",
    primaryKey: "id",
    fields: {
      id: { type: "string", required: true },
      body: { type: "string", required: true },
      score: { type: "integer" },
    },
  });
  await step("db.collections");
  const minted = (await step("db.insert", { collection: "entries", record: { body: "no key given" } })) as {
    id: string;
    created: boolean;
  };
  // The host minted a key rather than storing the record under the literal string "undefined".
  expect(minted.id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/u);
  expect(minted.id).not.toBe("undefined");
  const keyed = (await step("db.insert", { collection: "entries", record: { id: "e2", body: "keyed", score: 2 } })) as {
    id: string;
  };
  await step("db.query", { collection: "entries", where: [{ field: "body", op: "=", value: "keyed" }], orderBy: [{ field: "id" }] });
  await step("db.update", { collection: "entries", id: keyed.id, patch: { body: "edited" } });
  await step("db.transaction", {
    ops: [
      { op: "insert", collection: "entries", record: { body: "inside the batch" } },
      { op: "update", collection: "entries", id: keyed.id, patch: { score: 3 } },
    ],
  });
  await step("db.delete", { collection: "entries", id: keyed.id });

  // files.*
  await step("files.write", { path: "notes/a.txt", data: "hello" });
  await step("files.read", { path: "notes/a.txt" });
  await step("files.list", { dir: "notes" });
  await step("files.remove", { path: "notes/a.txt" });

  // jobs.*
  const job = (await step("jobs.submit", { type: "research", input: { q: "x" }, idempotencyKey: "krn-0001" })) as { id: string };
  await step("jobs.get", { id: job.id });
  await step("jobs.list", {});
  await step("jobs.cancel", { id: job.id });

  // outbox.*
  const queued = (await step("outbox.enqueue", {
    operation: "jobs.submit",
    payload: { type: "research" },
    idempotencyKey: "obx-0001",
  })) as { id: string };
  await step("outbox.status", { id: queued.id });
  await step("outbox.retry", { id: queued.id });
  await step("outbox.cancel", { id: queued.id });

  // voice.*
  await step("voice.dictate", {});
  const recording = (await step("voice.record", {})) as { handle: string };
  await step("voice.transcribe", { handle: recording.handle });

  // log.* — the four levels share one output schema, and the app's log lines land in the mock ring.
  await step("log.debug", { message: "debug line", data: { step: 1 } });
  await step("log.info", { message: "info line" });
  await step("log.warn", { message: "warn line" });
  await step("log.error", { message: "error line", data: ["a"] });
  expect(state.logs.map((line) => line.level)).toEqual(["debug", "info", "warn", "error"]);
  expect(state.logs.map((line) => line.message)).toEqual(["debug line", "info line", "warn line", "error line"]);
}

describe("fake results match the registry output schemas (SDK-03)", () => {
  it("answers a schema-valid result for every method the mock host fakes", async () => {
    const implemented = await fakedMethods();
    // `memoryFakes` installs exactly the groups it exports, one method per registry id.
    const declared = new Set([
      ...Object.keys(storageFakes().fakes),
      ...Object.keys(dbFakes().fakes),
      ...Object.keys(filesFakes().fakes),
      ...Object.keys(jobsFakes(() => 0).fakes),
      ...Object.keys(outboxFakes(() => 0).fakes),
      ...Object.keys(voiceFakes({}).fakes),
      ...Object.keys(logFakes(() => 0).fakes),
    ]);
    expect(implemented).toEqual([...declared].sort((a, b) => a.localeCompare(b)));
    // The guard below is only meaningful if the walk really covers the capability namespaces.
    expect(implemented.length).toBeGreaterThan(25);
    const host = createMockHost({ now: 0 });
    const state = memoryFakes(host, { dictation: ["spoken text"], recordings: [{ text: "transcribed text" }] });
    const covered = new Set<string>();
    try {
      await successfulCalls(state, covered);
      expect([...covered].sort((a, b) => a.localeCompare(b))).toEqual(implemented);
    } finally {
      host.dispose();
    }
  });

  it("answers the registry's {accepted:true} for every log level", async () => {
    const host = createMockHost({ now: 0 });
    memoryFakes(host, []);
    try {
      for (const level of ["debug", "info", "warn", "error"]) {
        expect(await call(`log.${level}`, { message: `a ${level} line` })).toEqual({ accepted: true });
      }
    } finally {
      host.dispose();
    }
  });

  it("refuses the legacy {written:true} log answer, which is why the fakes answer {accepted:true}", async () => {
    const host = createMockHost({ now: 0 });
    memoryFakes(host, []);
    try {
      // A fake that answers the old shape is not a silent lie: the host validates the result against the
      // registry and answers its own INTERNAL, exactly the symptom this task set out to remove.
      host.fake("log.info", () => ({ written: true }));
      await expect(call("log.info", { message: "legacy" })).rejects.toMatchObject({ code: "INTERNAL" });
    } finally {
      host.dispose();
    }
  });

  it("keeps the logged lines and holds the log budgets the registry declares", async () => {
    const host = createMockHost({ now: 0 });
    const state = memoryFakes(host, { logMaxPerMinute: 4 });
    try {
      for (const [index, level] of ["debug", "info", "warn", "error"].entries()) {
        expect(await call(`log.${level}`, { message: `line ${String(index)}` })).toEqual({ accepted: true });
      }
      expect(state.logs.map((line) => line.message)).toEqual(["line 0", "line 1", "line 2", "line 3"]);
      expect(state.logs.map((line) => line.at)).toEqual([0, 0, 0, 0]);
      // The registry budget is `maxPerMinute`; this test shrinks it, and the host clock resets the window.
      await expect(call("log.info", { message: "over budget" })).rejects.toMatchObject({ code: "QUOTA" });
      host.advance(60_000);
      expect(await call("log.info", { message: "a minute later" })).toEqual({ accepted: true });
      // The input schema is enforced too: an empty message is never accepted.
      await expect(call("log.info", { message: "" })).rejects.toMatchObject({ code: "INVALID_ARGUMENT" });
    } finally {
      host.dispose();
    }
  });
});
