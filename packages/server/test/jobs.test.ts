import { describe, expect, it } from "vitest";
import { defineJobs } from "../src/index.js";
import type { JobContext, JobHandler } from "../src/index.js";

const ctx: JobContext = {
  appId: "app.one",
  deviceId: "dev-1",
  generation: 7,
  job: { id: "job-1", type: "research", attempt: 1 },
  db: {
    get: async () => undefined,
    set: async () => undefined,
    delete: async () => undefined,
    list: async () => [],
  },
  log: () => undefined,
};

// J-01 / ARCHITECTURE §12: a declared kind's handler is a JobHandler, i.e. it
// receives `unknown` input and narrows it itself (defineJobs' constraint is
// Record<string, JobHandler>, so only unknown-input handlers satisfy it).

describe("defineJobs (J-01)", () => {
  it("is an identity function: the returned object is the one passed in", () => {
    const research: JobHandler = async () => ({ ok: true });
    const jobs = defineJobs({ research });
    expect(jobs.research).toBe(research);
    expect(Object.keys(jobs)).toEqual(["research"]);
  });

  it("hands the input and the job context to the handler and returns its result", async () => {
    const research: JobHandler = async (input, c) => {
      const { ideaId } = input as { ideaId: string };
      return { ideaId, job: c.job.id, attempt: c.job.attempt };
    };
    const jobs = defineJobs({ research });
    const out = await jobs.research({ ideaId: "idea-9" }, ctx);
    expect(out).toEqual({ ideaId: "idea-9", job: "job-1", attempt: 1 });
  });

  it("supports multiple kinds and sync handlers", async () => {
    const research: JobHandler = async () => "researched";
    const summarize: JobHandler = () => 42;
    const jobs = defineJobs({ research, summarize });
    expect(await jobs.research(undefined, ctx)).toBe("researched");
    expect(jobs.summarize(undefined, ctx)).toBe(42);
  });
});
