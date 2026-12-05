/**
 * Extra research coverage (EX-01, J-01, R-04): the job lifecycle `tests/main.test.ts` leaves
 * alone — a submit the host refuses, the idempotency key that must change per submission, the
 * terminal `blocked` state, a job that vanishes between polls, and the one-poll-per-interval
 * rule while a job runs. Asserted from the committed UI tree. Mock evidence only: the
 * server-side provider is a fake, and nothing here implies a real research agent.
 */
import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import Research from '../src/main.tsx';
import { bootReact, fixture, methods, propsOf, settle, textOf, type Host } from './harness.ts';

interface ResearchFixture {
  topic: string;
  jobId: string;
  jobScript: Array<{ state: string; error?: string }>;
}

const UUID_A = '3f2a1c4d-0b5e-4a7f-9c1d-223344556677';
const UUID_B = '11111111-2222-4333-8444-555566667777';

/** Keystrokes through the bridge (the harness exports this as `type`). */
function typeInto(host: Host, testId: string, value: string): void {
  const tree = host.tree();
  const node = host.find(testId);
  const handlerId = node?.props['onChange'];
  if (tree === undefined || node === undefined || typeof handlerId !== 'string') {
    throw new Error(`no change handler on committed node ${testId}`);
  }
  host.send({
    type: 'ui.event',
    event: { instanceId: tree.instanceId, revision: tree.revision, nodeId: node.id, eventType: 'change', handlerId, payload: { value } },
  });
}

function jobRecord(id: string, step: { state: string; error?: string }, attempts: number): Record<string, unknown> {
  return {
    id,
    type: 'research',
    state: step.state,
    attempts,
    createdAt: '2026-01-01T00:00:00Z',
    updatedAt: '2026-01-01T00:00:01Z',
    ...(step.error === undefined ? {} : { error: step.error }),
  };
}

/** A `jobs.submit` fake that hands out ids in order and records what the app asked for. */
function submitter(ids: string[], failure?: { code: string }): { fakes: Record<string, Fake>; submits: Array<Record<string, unknown>> } {
  const submits: Array<Record<string, unknown>> = [];
  let taken = 0;
  return {
    submits,
    fakes: {
      'jobs.submit': args => {
        submits.push(args);
        if (failure !== undefined) throw Object.assign(new Error(`submit ${failure.code}`), { code: failure.code });
        const id = ids[Math.min(taken, ids.length - 1)] ?? '';
        taken += 1;
        return { id, state: 'queued' };
      },
    },
  };
}

function stateLines(host: Host): { state: string; detail: string } {
  return { state: textOf(host, 'state'), detail: textOf(host, 'detail') };
}

describe('research example (coverage 2)', () => {
  it('reports a refused submission without inventing a job id', async () => {
    const submit = submitter([], { code: 'QUOTA' });
    const host = await bootReact(Research, { fakes: submit.fakes });
    try {
      typeInto(host, 'topic', 'Battery use per watch face');
      await settle();
      host.tap('submit');
      await settle();
      expect(stateLines(host)).toEqual({ state: 'not submitted', detail: 'Not submitted: QUOTA' });
      // No job id was shown, so there is nothing for the poll loop to chase.
      expect(methods(host)).not.toContain('jobs.get');
      expect(propsOf(host, 'submit')['disabled']).toBe(false);
      // A second press is a second attempt, not a silent drop.
      host.tap('submit');
      await settle();
      expect(submit.submits).toHaveLength(2);
    } finally {
      host.dispose();
    }
  });

  it('uses a fresh idempotency key per submission', async () => {
    const data = fixture<ResearchFixture>();
    const submit = submitter([UUID_A, UUID_B]);
    const host = await bootReact(Research, {
      fakes: { ...submit.fakes, 'jobs.get': () => jobRecord(UUID_A, { state: 'succeeded' }, 1) },
    });
    try {
      typeInto(host, 'topic', data.topic);
      await settle();
      host.tap('submit');
      await settle();
      expect(textOf(host, 'state')).toBe('queued');

      // A finished job frees the button for the next topic, under a different key.
      host.advance(2000);
      await settle();
      expect(textOf(host, 'state')).toBe('succeeded');

      typeInto(host, 'topic', 'Second topic');
      await settle();
      host.tap('submit');
      await settle();

      const keys = submit.submits.map(row => String(row['idempotencyKey']));
      expect(keys).toHaveLength(2);
      expect(new Set(keys).size).toBe(2);
      expect(keys[1]).toMatch(/^research-\d{6}$/);
      // Every submission carries the trimmed topic, never the raw field contents.
      expect(submit.submits[1]).toMatchObject({ type: 'research', input: { text: 'Second topic' } });
    } finally {
      host.dispose();
    }
  });

  it('treats blocked as terminal: the last state stays on screen', async () => {
    const submit = submitter([UUID_A]);
    let gets = 0;
    const host = await bootReact(Research, {
      fakes: {
        ...submit.fakes,
        'jobs.get': () => {
          gets += 1;
          return jobRecord(UUID_A, { state: 'blocked', error: 'waiting for approval' }, gets);
        },
      },
    });
    try {
      typeInto(host, 'topic', 'Blocked topic');
      await settle();
      host.tap('submit');
      await settle();
      host.advance(2000);
      await settle();
      expect(stateLines(host)).toEqual({ state: 'blocked', detail: 'Failed: waiting for approval' });
      expect(gets).toBe(1);
      host.advance(20000);
      await settle();
      expect(gets).toBe(1); // blocked is terminal: the poll loop stops
    } finally {
      host.dispose();
    }
  });

  it('shows a plain success with no invented detail line', async () => {
    const submit = submitter([UUID_A]);
    let gets = 0;
    const host = await bootReact(Research, {
      fakes: {
        ...submit.fakes,
        'jobs.get': args => {
          gets += 1;
          expect(String(args['id'])).toBe(UUID_A); // the app polls the job it was given
          return jobRecord(UUID_A, { state: 'succeeded' }, gets);
        },
      },
    });
    try {
      typeInto(host, 'topic', 'Battery');
      await settle();
      host.tap('submit');
      await settle();
      host.advance(2000);
      await settle();
      expect(textOf(host, 'state')).toBe('succeeded');
      // jobs.get carries no result payload in the registry, so a clean success shows no detail.
      expect(textOf(host, 'detail')).toBe('');
      expect(gets).toBe(1);
    } finally {
      host.dispose();
    }
  });

  it('keeps retrying a job that vanished mid-flight, once per interval', async () => {
    const submit = submitter([UUID_A]);
    let gets = 0;
    const host = await bootReact(Research, {
      fakes: {
        ...submit.fakes,
        'jobs.get': () => {
          gets += 1;
          if (gets === 1) return jobRecord(UUID_A, { state: 'running' }, 1);
          throw Object.assign(new Error('job record was pruned'), { code: 'NOT_FOUND' });
        },
      },
    });
    try {
      typeInto(host, 'topic', 'Doomed topic');
      await settle();
      host.tap('submit');
      await settle();
      host.advance(2000);
      await settle();
      expect(textOf(host, 'state')).toBe('running');

      host.advance(2000);
      await settle();
      expect(stateLines(host)).toEqual({ state: 'unknown', detail: 'Not loaded: NOT_FOUND' });
      const after = gets;
      // `unknown` is not terminal, so the app tries again — but only on the next tick.
      host.advance(2000);
      await settle();
      expect(gets).toBe(after + 1);

      // The failure is recoverable from the keyboard: a new topic, a new job.
      typeInto(host, 'topic', 'Fresh topic');
      await settle();
      host.tap('submit');
      await settle();
      expect(submit.submits).toHaveLength(2);
      expect(propsOf(host, 'state')['text']).toBe('queued');
    } finally {
      host.dispose();
    }
  });

  it('keeps the typed topic while a job runs, and polls at most once per interval', async () => {
    const submit = submitter([UUID_A]);
    let gets = 0;
    const host = await bootReact(Research, {
      fakes: {
        ...submit.fakes,
        'jobs.get': () => {
          gets += 1;
          return jobRecord(UUID_A, { state: 'running' }, gets);
        },
      },
    });
    try {
      typeInto(host, 'topic', 'Slow topic');
      await settle();
      host.tap('submit');
      await settle();
      host.advance(2000);
      await settle();
      host.advance(2000);
      await settle();
      expect(gets).toBe(2); // one poll per elapsed interval, never two at once
      host.advance(2000);
      await settle();
      expect(gets).toBe(3);
      // The field still holds the user's text and the button stays live while the job runs.
      expect(propsOf(host, 'topic')['value']).toBe('Slow topic');
      expect(propsOf(host, 'submit')['disabled']).toBe(false);
    } finally {
      host.dispose();
    }
  });
});
