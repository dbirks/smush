import { describe, expect, it } from 'vitest';
import { jobs } from '../backend/handler.ts';
import type { JobContext } from '@smush/server';

interface ResearchResult {
  ideaId: string;
  summary: string;
  words: number;
}

/** The sandbox store as a Map — same contract ctx.db has in the WASM host. */
function jobContext(seed: Record<string, unknown> = {}): { ctx: JobContext; store: Map<string, unknown> } {
  const store = new Map<string, unknown>(Object.entries(seed));
  const ctx: JobContext = {
    appId: 'dev.smush.example.idea-inbox',
    deviceId: 'device-mock',
    generation: 1,
    log: () => undefined,
    db: {
      async get(key) {
        return store.get(key);
      },
      async set(key, value) {
        store.set(key, value);
      },
      async delete(key) {
        store.delete(key);
      },
      async list(prefix, limit) {
        return [...store.keys()].filter((key) => key.startsWith(prefix)).slice(0, limit);
      },
    },
    job: { id: 'job-1', type: 'research', attempt: 1 },
  };
  return { ctx, store };
}

const run = async (input: unknown, ctx: JobContext): Promise<ResearchResult> =>
  (await jobs.research(input, ctx)) as ResearchResult;

describe('research job (J-01)', () => {
  it('summarises the text, stores research/<ideaId> and returns the same value', async () => {
    const { ctx, store } = jobContext();
    const result = await run({ ideaId: 'idea-1', text: '  Ship the idea inbox with a research job.  ' }, ctx);
    expect(result).toEqual({ ideaId: 'idea-1', summary: 'Ship the idea inbox with a research job.', words: 8 });
    expect(store.get('research/idea-1')).toEqual(result);
  });

  it('truncates the summary at 80 characters but counts every word', async () => {
    const text = Array.from({ length: 30 }, (_, i) => `word${i}`).join(' ');
    const { ctx, store } = jobContext();
    const result = await run({ ideaId: 'idea-2', text }, ctx);
    expect(result.summary.length).toBe(80);
    expect(result.words).toBe(30);
    expect(store.get('research/idea-2')).toEqual(result);
  });

  it('is idempotent: replaying the submission stores the same key with the same value', async () => {
    const input = { ideaId: 'idea-3', text: 'A very deterministic idea about deterministic ideas' };
    const first = jobContext();
    const second = jobContext();
    const r1 = await run(input, first.ctx);
    const r2 = await run(input, second.ctx);
    expect(r2).toEqual(r1);
    expect(first.store.get('research/idea-3')).toEqual(second.store.get('research/idea-3'));
  });

  it('rejects bad input with a non-retryable error and stores nothing', async () => {
    const bad: unknown[] = [
      null,
      { ideaId: 'x' },
      { text: 'hello' },
      { ideaId: '', text: 'hello' },
      { ideaId: 'x', text: '   ' },
    ];
    for (const input of bad) {
      const { ctx, store } = jobContext();
      let caught: unknown;
      try {
        await jobs.research(input, ctx);
      } catch (err) {
        caught = err;
      }
      expect(caught, `input ${JSON.stringify(input)}`).toBeInstanceOf(Error);
      expect((caught as { retryable?: boolean }).retryable).toBe(false);
      expect(store.size).toBe(0);
    }
  });
});
