import { fail, ok, type MethodMetadata } from "./types.js";

export interface JobRecord {
  id: string;
  type: string;
  input: unknown;
  idempotencyKey: string;
  state: "queued" | "running" | "succeeded" | "failed" | "cancelled";
  attempts: number;
  createdAt: string;
  updatedAt: string;
  error?: { code: string; message: string; retryable: boolean };
}

export interface JobQueue {
  submit(type: string, input: unknown, idempotencyKey: string, nowMs: number, outcome?: "succeeded" | "failed" | "running" | "queued"): { id: string; state: JobRecord["state"]; duplicate?: boolean };
  get(id: string): JobRecord | undefined;
  list(state?: string, limit?: number): JobRecord[];
  cancel(id: string, nowMs: number): JobRecord | undefined;
  reset(): void;
}

export function createJobQueue(): JobQueue {
  const jobs = new Map<string, JobRecord>();
  const byIdem = new Map<string, string>();
  let seq = 1;

  function makeId(n: number): string {
    return `3f2a1b6c-0d0e-4a5b-8c9d-${n.toString(16).padStart(12, "0")}`;
  }

  return {
    submit(type, input, idempotencyKey, nowMs, outcome) {
      const existingId = byIdem.get(idempotencyKey);
      if (existingId) {
        const existing = jobs.get(existingId);
        if (existing) {
          return { id: existing.id, state: existing.state, duplicate: true };
        }
      }
      const id = makeId(seq++);
      const ts = new Date(nowMs).toISOString();
      const finalState: JobRecord["state"] = outcome ?? "succeeded";
      const rec: JobRecord = {
        id,
        type,
        input,
        idempotencyKey,
        state: finalState === "queued" || finalState === "running" ? finalState : "queued",
        attempts: finalState === "queued" ? 0 : 1,
        createdAt: ts,
        updatedAt: ts,
      };
      // Store simulated target outcome so jobs.get reflects sim.jobOutcome
      if (finalState === "failed") {
        rec.state = "failed";
        rec.error = { code: "INTERNAL", message: "Simulated job failure", retryable: true };
      } else if (finalState === "succeeded") {
        rec.state = "succeeded";
      }
      jobs.set(id, rec);
      byIdem.set(idempotencyKey, id);
      return { id, state: "queued" };
    },

    get(id) {
      return jobs.get(id);
    },

    list(state, limit = 50) {
      let all = Array.from(jobs.values());
      if (state) all = all.filter((j) => j.state === state);
      return all.slice(0, limit);
    },

    cancel(id, nowMs) {
      const rec = jobs.get(id);
      if (!rec) return undefined;
      rec.state = "cancelled";
      rec.updatedAt = new Date(nowMs).toISOString();
      return rec;
    },

    reset() {
      jobs.clear();
      byIdem.clear();
      seq = 1;
    },
  };
}

export function createJobsMethods(queue: JobQueue): MethodMetadata[] {
  return [
    {
      id: "jobs.submit",
      version: 1,
      grant: "jobs.submit",
      location: "server",
      offline: "queued",
      handler(args, ctx) {
        const type = args["type"];
        const idempotencyKey = args["idempotencyKey"];
        if (typeof type !== "string" || type.length === 0) {
          return fail("INVALID_ARGUMENT", "type is required");
        }
        if (typeof idempotencyKey !== "string" || idempotencyKey.length === 0) {
          return fail("INVALID_ARGUMENT", "idempotencyKey is required");
        }
        if (!("input" in args)) {
          return fail("INVALID_ARGUMENT", "input is required");
        }
        const res = queue.submit(type, args["input"], idempotencyKey, ctx.now(), ctx.sim.jobOutcome);
        return ok(res);
      },
    },
    {
      id: "jobs.get",
      version: 1,
      grant: "jobs.submit",
      location: "server",
      offline: "unavailable",
      handler(args, ctx) {
        const id = args["id"];
        if (typeof id !== "string" || id.length === 0) {
          return fail("INVALID_ARGUMENT", "job id is required");
        }
        const job = queue.get(id);
        if (!job) return fail("NOT_FOUND", `job '${id}' not found`);
        const state = job.state === "cancelled" ? "cancelled" : (ctx.sim.jobOutcome ?? job.state);
        return ok({
          id: job.id,
          type: job.type,
          state,
          attempts: state === "queued" ? 0 : Math.max(1, job.attempts),
          createdAt: job.createdAt,
          updatedAt: job.updatedAt,
          ...(state === "failed"
            ? { error: job.error ?? { code: "INTERNAL", message: "Simulated job failure", retryable: true } }
            : {}),
        });
      },
    },
    {
      id: "jobs.list",
      version: 1,
      grant: "jobs.submit",
      location: "server",
      offline: "unavailable",
      handler(args) {
        const state = typeof args["state"] === "string" ? args["state"] : undefined;
        const limit = typeof args["limit"] === "number" ? args["limit"] : 50;
        return ok({
          jobs: queue.list(state, limit).map((j) => ({
            id: j.id,
            type: j.type,
            state: j.state,
            attempts: j.attempts,
            createdAt: j.createdAt,
            updatedAt: j.updatedAt,
          })),
        });
      },
    },
    {
      id: "jobs.cancel",
      version: 1,
      grant: "jobs.submit",
      location: "server",
      offline: "unavailable",
      handler(args, ctx) {
        const id = args["id"];
        if (typeof id !== "string" || id.length === 0) {
          return fail("INVALID_ARGUMENT", "job id is required");
        }
        const job = queue.cancel(id, ctx.now());
        if (!job) return fail("NOT_FOUND", `job '${id}' not found`);
        return ok({ id: job.id, state: job.state });
      },
    },
  ];
}
