/**
 * Extra idea-inbox coverage (EX-01, AC-10, AC-11): the offline/sync story that
 * `tests/main.test.ts` only touches on the copy line. The app's outbox leg is served by
 * @smush/testing's own `outboxFakes`, so the durable queue is inspected the way the host
 * sees it: queued while offline, never duplicated on replay, still pending after a
 * restart, cancellable before delivery. Ideas are read from the committed UI tree.
 * Mock evidence only (never a synced server).
 */
import { describe, expect, it } from 'vitest';
import { outboxFakes } from '@smush/testing';
import type { Fake, OutboxRecord } from '@smush/testing';
import IdeaInbox from '../src/main.tsx';
import { bootReact, fixture, methods, propsOf, settle, textOf, type Host } from './harness.ts';

interface InboxFixture {
  dictation: Array<{ cancelled: boolean; source: string; text: string }>;
}

/** Host-shaped row ids; also a legal outbox idempotency key (^[A-Za-z0-9_-]{8,64}$). */
function ideaId(index: number): string {
  return `idea00000000000000000000000000${String(index).padStart(2, '0')}`;
}

interface Inbox {
  host: Host;
  /** Live `ideas` rows, newest first — the app's local database. */
  rows: Array<Record<string, unknown>>;
  /** Live outbox queue, as the host holds it. */
  queue: OutboxRecord[];
  /** Drive the queue's own fakes (replay, status, retry, cancel) as the host would. */
  call(method: string, args: Record<string, unknown>): Record<string, unknown>;
}

/**
 * Boot the app over: an in-memory `ideas` collection with host-generated ids, the real
 * `outboxFakes` queue, and a watch-shaped haptic answer. `carry` restarts a previous boot's
 * state, which is what a device coming back online looks like.
 */
async function bootInbox(
  options: {
    dictation?: string[];
    carry?: { rows: Array<Record<string, unknown>>; queue: OutboxRecord[] };
    extra?: Record<string, Fake>;
    outboxMaxItems?: number;
  } = {},
): Promise<Inbox> {
  const rows = (options.carry?.rows ?? []).map(row => ({ ...row }));
  const seq = { value: rows.length };
  const queue = outboxFakes(() => 0, options.outboxMaxItems === undefined ? {} : { maxItems: options.outboxMaxItems });
  for (const item of options.carry?.queue ?? []) queue.state.items.push(item);

  const db: Record<string, Fake> = {
    'db.createCollection': ({ name }) => ({ name: String(name), created: true, version: 1 }),
    'db.query': ({ limit }) => ({ records: rows.slice(0, Number(limit) || rows.length), truncated: false }),
    'db.insert': ({ record }) => {
      const id = ideaId(seq.value);
      seq.value += 1;
      rows.unshift({ id, ...(record as Record<string, unknown>) });
      return { id, created: true };
    },
  };

  const host = await bootReact(IdeaInbox, {
    dictation: options.dictation ?? [],
    fakes: { 'haptics.play': () => ({ played: true, simulated: false }), ...queue.fakes, ...db, ...options.extra },
  });

  return {
    host,
    rows,
    queue: queue.state.items,
    call: (method, args) => {
      const fake = queue.fakes[method];
      if (fake === undefined) throw new Error(`the outbox fake has no ${method}`);
      return fake(args, { v: 1, requestId: 'host-side', method, methodVersion: 1, args }) as Record<string, unknown>;
    },
  };
}

/** Committed idea rows, newest first. */
function ideaTexts(host: Host): string[] {
  const out: string[] = [];
  for (let index = 0; ; index += 1) {
    const node = host.find(`idea-${String(index)}`);
    if (node === undefined) return out;
    out.push(String(node.props['text'] ?? ''));
  }
}

describe('idea-inbox example (coverage 2)', () => {
  it('captures offline into the outbox fake, without ever calling jobs.submit', async () => {
    const data = fixture<InboxFixture>();
    const spoken = data.dictation[0]?.text ?? '';
    const app = await bootInbox({ dictation: [spoken] });
    try {
      expect(textOf(app.host, 'status')).toBe('Ready');
      app.host.tap('capture');
      await settle(6);

      expect(textOf(app.host, 'status')).toBe('Saved; queued');
      const calls = methods(app.host);
      expect(calls).toContain('outbox.enqueue');
      expect(calls).not.toContain('jobs.submit'); // the device never submits directly (AC-11)

      expect(app.queue).toHaveLength(1);
      const item = app.queue[0];
      expect(item?.status).toBe('queued_local');
      expect(item?.attempts).toBe(0);
      expect(item?.operation).toBe('jobs.submit');
      expect(item?.payload).toEqual({ type: 'research', input: { ideaId: app.rows[0]?.['id'], text: spoken } });
      expect(item?.idempotencyKey).toBe(app.rows[0]?.['id']);
      expect(app.call('outbox.status', {}).pending).toBe(1);
      expect(ideaTexts(app.host)).toEqual([spoken]);
    } finally {
      app.host.dispose();
    }
  });

  it('replays a queued idea under the same key without queueing it twice', async () => {
    const app = await bootInbox({ dictation: ['First idea', 'Second idea'] });
    try {
      app.host.tap('capture');
      await settle(6);
      const queued = app.queue[0];
      expect(queued?.status).toBe('queued_local');

      // A flaky sync layer re-sends the same submission; the queue must not grow.
      const replay = app.call('outbox.enqueue', {
        operation: String(queued?.operation ?? ''),
        payload: queued?.payload,
        idempotencyKey: String(queued?.idempotencyKey ?? ''),
      });
      expect(replay['id']).toBe(queued?.id);
      expect(replay['status']).toBe('queued_local');
      expect(app.queue).toHaveLength(1);
      expect(propsOf(app.host, 'status')['text']).toBe('Saved; queued');

      // A genuinely new idea is genuinely new work.
      app.host.tap('capture');
      await settle(6);
      expect(app.queue).toHaveLength(2);
      expect(app.queue[1]?.idempotencyKey).not.toBe(queued?.idempotencyKey);
      expect(app.call('outbox.status', {}).pending).toBe(2);
      expect(ideaTexts(app.host)).toEqual(['Second idea', 'First idea']);
    } finally {
      app.host.dispose();
    }
  });

  it('restarts with the idea and its queued sync, and retries it exactly once per attempt', async () => {
    const offline = await bootInbox({ dictation: ['Idea kept offline'] });
    let carried: { rows: Array<Record<string, unknown>>; queue: OutboxRecord[] };
    try {
      offline.host.tap('capture');
      await settle(6);
      carried = { rows: offline.rows.map(row => ({ ...row })), queue: offline.queue.map(item => ({ ...item })) };
      expect(carried.queue[0]?.status).toBe('queued_local');
    } finally {
      offline.host.dispose();
    }

    // Same local database, same durable queue: the app restarted, the idea did not.
    const back = await bootInbox({ carry: carried });
    try {
      expect(textOf(back.host, 'status')).toBe('Ready');
      expect(ideaTexts(back.host)).toEqual(['Idea kept offline']);
      // Startup must not re-capture, re-insert or re-enqueue anything.
      expect(methods(back.host)).not.toContain('db.insert');
      expect(methods(back.host)).not.toContain('outbox.enqueue');
      expect(back.queue).toHaveLength(1);
      expect(back.call('outbox.status', {}).pending).toBe(1);

      // The host takes the entry out for delivery; attempts count, the id does not change.
      const retried = back.call('outbox.retry', { id: String(back.queue[0]?.id ?? '') });
      expect(retried['id']).toBe(back.queue[0]?.id);
      expect(retried['status']).toBe('sending');
      expect(back.queue[0]?.attempts).toBe(1);
      // The row survives on screen throughout: the idea was never only in flight.
      expect(ideaTexts(back.host)).toEqual(['Idea kept offline']);
    } finally {
      back.host.dispose();
    }
  });

  it('says Saved; submitted when the host reports the entry as already delivered', async () => {
    const app = await bootInbox({
      dictation: ['Immediately delivered'],
      extra: { 'outbox.enqueue': () => ({ id: '00000000-0000-4000-8000-000000000001', status: 'delivered' }) },
    });
    try {
      app.host.tap('capture');
      await settle(6);
      expect(textOf(app.host, 'status')).toBe('Saved; submitted');
      expect(ideaTexts(app.host)).toEqual(['Immediately delivered']);
    } finally {
      app.host.dispose();
    }
  });

  it('keeps both ideas on the device when a full outbox refuses the second one (QUOTA)', async () => {
    const app = await bootInbox({ dictation: ['First idea', 'Second idea'], outboxMaxItems: 1 });
    try {
      app.host.tap('capture');
      await settle(6);
      expect(app.queue).toHaveLength(1); // the only slot is taken
      expect(textOf(app.host, 'status')).toBe('Saved; queued');

      app.host.tap('capture');
      await settle(6);
      // The insert happened, so the copy must not claim the idea is missing.
      expect(textOf(app.host, 'status')).toBe('Saved; sync failed: QUOTA');
      expect(app.rows).toHaveLength(2);
      expect(app.rows[0]).toMatchObject({ text: 'Second idea', status: 'captured' });
      expect(app.queue).toHaveLength(1);
      // A refused enqueue is a sync failure, not a lost idea: the list still refreshes,
      // so the committed UI matches the local database instead of lagging one idea behind.
      expect(ideaTexts(app.host)).toEqual(['Second idea', 'First idea']);
      expect(app.host.find('idea-1')).not.toBeUndefined();
    } finally {
      app.host.dispose();
    }
  });

  it('cancels a queued idea through the fake and leaves the row on screen', async () => {
    const app = await bootInbox({ dictation: ['Idea I take back'] });
    try {
      app.host.tap('capture');
      await settle(6);
      const id = String(app.queue[0]?.id ?? '');
      expect(id).not.toBe('');

      expect(app.call('outbox.cancel', { id }).status).toBe('cancelled');
      // Cancelling twice is safe, and a cancelled entry is never pending again.
      expect(app.call('outbox.cancel', { id }).status).toBe('cancelled');
      expect(app.call('outbox.status', {}).pending).toBe(0);
      // The row the user dictated is still in the local database and still on screen.
      expect(ideaTexts(app.host)).toEqual(['Idea I take back']);
      // And the fake refuses to "retry" work the user cancelled.
      let caught: unknown;
      try {
        app.call('outbox.retry', { id });
      } catch (err) {
        caught = err;
      }
      expect((caught as { code?: string }).code).toBe('CONFLICT');
    } finally {
      app.host.dispose();
    }
  });
});
