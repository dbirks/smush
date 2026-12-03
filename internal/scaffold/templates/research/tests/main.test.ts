import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import Research from '../src/main.tsx';
import { bootReact, fixture, propsOf, settle, type } from './harness.ts';

interface ResearchFixture {
  topic: string;
  provider: string;
  jobId: string;
  jobScript: Array<{ state: string; error?: string }>;
  failedScript: Array<{ state: string; error?: string }>;
}

/** Scripted `jobs.get` answers, one per poll, plus the submit ack. */
function fakeJobs(data: ResearchFixture): { fakes: Record<string, Fake>; submits: Array<Record<string, unknown>>; gets: number } {
  const state = { gets: 0, submits: [] as Array<Record<string, unknown>> };
  return {
    submits: state.submits,
    gets: state.gets,
    fakes: {
      'jobs.submit': args => {
        state.submits.push(args);
        return { id: data.jobId, state: 'queued' };
      },
      'jobs.get': () => {
        const step = data.jobScript[Math.min(state.gets, data.jobScript.length - 1)] ?? { state: 'succeeded' };
        state.gets += 1;
        return {
          id: data.jobId,
          type: 'research',
          state: step.state,
          attempts: state.gets,
          createdAt: '2026-01-01T00:00:00Z',
          updatedAt: '2026-01-01T00:00:01Z',
          ...(step.error === undefined ? {} : { error: step.error }),
        };
      },
    },
  };
}

const countCalls = (host: Awaited<ReturnType<typeof bootReact>>, method: string) =>
  host.messages().filter(message => message['type'] === 'bridge.request' && (message['request'] as { method: string }).method === method).length;

describe('research example', () => {
  it('starts idle and refuses to submit an empty topic', async () => {
    const data = fixture<ResearchFixture>();
    const jobs = fakeJobs(data);
    const host = await bootReact(Research, { fakes: jobs.fakes });
    try {
      expect(propsOf(host, 'state')['text']).toBe('Ready');
      expect(propsOf(host, 'submit')['disabled']).toBe(true);
      host.tap('submit');
      await settle();
      expect(countCalls(host, 'jobs.submit')).toBe(0);
    } finally {
      host.dispose();
    }
  });

  it('types, submits, then polls every 2 s until the job succeeds', async () => {
    const data = fixture<ResearchFixture>();
    const jobs = fakeJobs(data);
    const host = await bootReact(Research, { fakes: jobs.fakes });
    try {
      type(host, 'topic', data.topic);
      await settle();
      expect(propsOf(host, 'submit')['disabled']).toBe(false);
      host.tap('submit');
      await settle();
      expect(countCalls(host, 'jobs.submit')).toBe(1);
      expect(jobs.submits[0]).toMatchObject({ type: 'research', input: { text: data.topic } });
      expect(String((jobs.submits[0] ?? {})['idempotencyKey']).length).toBeGreaterThanOrEqual(8);
      expect(propsOf(host, 'state')['text']).toBe('queued');

      expect(countCalls(host, 'jobs.get')).toBe(0);
      host.advance(1999);
      await settle();
      expect(countCalls(host, 'jobs.get')).toBe(0);
      host.advance(1);
      await settle();
      expect(propsOf(host, 'state')['text']).toBe('running');

      host.advance(2000);
      await settle();
      expect(propsOf(host, 'state')['text']).toBe('succeeded');
      const after = countCalls(host, 'jobs.get');
      host.advance(10000);
      await settle();
      expect(countCalls(host, 'jobs.get')).toBe(after);
    } finally {
      host.dispose();
    }
  });

  it('stops polling while suspended and resumes on resume', async () => {
    const data = fixture<ResearchFixture>();
    const jobs = fakeJobs(data);
    const host = await bootReact(Research, { fakes: jobs.fakes });
    try {
      type(host, 'topic', data.topic);
      await settle();
      host.tap('submit');
      await settle();
      host.send({ type: 'lifecycle', phase: 'suspend' });
      await settle();
      host.advance(6000);
      await settle();
      expect(countCalls(host, 'jobs.get')).toBe(0);
      host.send({ type: 'lifecycle', phase: 'resume' });
      await settle();
      host.advance(2000);
      await settle();
      expect(countCalls(host, 'jobs.get')).toBe(1);
    } finally {
      host.dispose();
    }
  });

  it('shows the failure text when the job fails', async () => {
    const data = fixture<ResearchFixture>();
    let gets = 0;
    const host = await bootReact(Research, {
      fakes: {
        'jobs.submit': () => ({ id: data.jobId, state: 'queued' }),
        'jobs.get': () => {
          const step = data.failedScript[Math.min(gets, data.failedScript.length - 1)] ?? { state: 'failed' };
          gets += 1;
          return {
            id: data.jobId,
            type: 'research',
            state: step.state,
            attempts: gets,
            createdAt: '2026-01-01T00:00:00Z',
            updatedAt: '2026-01-01T00:00:01Z',
            ...(step.error === undefined ? {} : { error: step.error }),
          };
        },
      },
    });
    try {
      type(host, 'topic', data.topic);
      await settle();
      host.tap('submit');
      await settle();
      host.advance(2000);
      await settle();
      expect(propsOf(host, 'state')['text']).toBe('running');
      host.advance(2000);
      await settle();
      expect(propsOf(host, 'state')['text']).toBe('failed');
      expect(propsOf(host, 'detail')['text']).toBe('Failed: fake provider timed out');
    } finally {
      host.dispose();
    }
  });

  it('shows the registry code when the job cannot be fetched', async () => {
    const data = fixture<ResearchFixture>();
    const host = await bootReact(Research, {
      fakes: {
        'jobs.submit': () => ({ id: data.jobId, state: 'queued' }),
        'jobs.get': () => {
          throw Object.assign(new Error('job is gone'), { code: 'NOT_FOUND' });
        },
      },
    });
    try {
      type(host, 'topic', data.topic);
      await settle();
      host.tap('submit');
      await settle();
      host.advance(2000);
      await settle();
      expect(propsOf(host, 'state')['text']).toBe('unknown');
      expect(propsOf(host, 'detail')['text']).toBe('Not loaded: NOT_FOUND');
    } finally {
      host.dispose();
    }
  });
});
