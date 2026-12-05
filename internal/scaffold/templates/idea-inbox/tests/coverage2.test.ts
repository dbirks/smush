/**
 * Extra idea-inbox coverage (EX-01, AC-10, AC-11): the offline/sync story that
 * `tests/main.test.ts` only touches on the copy line. The app's local database is served by
 * @smush/testing's own `dbFakes` (the same validated collections, ordering and pagination the
 * hosts implement) and its outbox leg by `outboxFakes`, so the durable queue is inspected the
 * way the host sees it: queued while offline, never duplicated on replay, still pending after a
 * restart, cancellable before delivery. Ideas are read from the committed UI tree.
 * Mock evidence only (never a synced server).
 */
import { describe, expect, it, vi } from 'vitest';
import { dbFakes, outboxFakes } from '@smush/testing';
import type { DbState, Fake, OutboxRecord } from '@smush/testing';
import IdeaInbox from '../src/main.tsx';
import { bootReact, fixture, methods, propsOf, settle, textOf, type Host } from './harness.ts';

/** Bridge requests in the order the app posted them, with their args. */
function hostRequests(host: Host): Array<{ method: string; args: Record<string, unknown> }> {
  return host
    .messages()
    .filter(message => message['type'] === 'bridge.request')
    .map(message => message['request'] as unknown as { method: string; args: Record<string, unknown> });
}

interface InboxFixture {
  dictation: Array<{ cancelled: boolean; source: string; text: string }>;
}

/** Host-shaped row ids; also a legal outbox idempotency key (^[A-Za-z0-9_-]{8,64}$). */
function ideaId(index: number): string {
  return `idea00000000000000000000000000${String(index).padStart(2, '0')}`;
}

/** The app's own `ideas` declaration (src/main.tsx), replayed through the fake's validator. */
const IDEAS_DECL = {
  name: 'ideas',
  primaryKey: 'id',
  fields: {
    id: { type: 'string', indexed: true },
    text: { type: 'string', required: true },
    status: { type: 'string' },
    // Indexed, and NOT required: K-03 registers no ALTER, so a device whose `ideas` predates the
    // stamp keeps its stampless field list forever (see src/main.tsx, and the upgrade test below).
    createdAt: { type: 'datetime', indexed: true },
  },
};

/** Call a fake the way the host does, with a registry-shaped request. */
function hostCall(fake: Fake | undefined, method: string, args: Record<string, unknown>): Record<string, unknown> {
  if (fake === undefined) throw new Error(`the fake has no ${method}`);
  return fake(args, { v: 1, requestId: 'host-side', method, methodVersion: 1, args }) as Record<string, unknown>;
}

/** The live `ideas` rows as the mock device stores them, oldest insert first. */
function storedRows(state: DbState): Array<Record<string, unknown>> {
  const collection = state.collections.get('ideas');
  if (collection === undefined) throw new Error('the ideas collection is not declared');
  return [...collection.rows.values()];
}

interface Inbox {
  host: Host;
  /** Live `ideas` rows, newest first — the app's local database. */
  rows(): Array<Record<string, unknown>>;
  /** The same rows in device storage order, oldest first: what a restart carries over. */
  stored(): Array<Record<string, unknown>>;
  /** Live outbox queue, as the host holds it. */
  queue: OutboxRecord[];
  /** Drive the queue's own fakes (replay, status, retry, cancel) as the host would. */
  call(method: string, args: Record<string, unknown>): Record<string, unknown>;
}

/**
 * Boot the app over: the @smush/testing `dbFakes` collection (pre-declared, so the app's own
 * `db.createCollection` answers CONFLICT like it does on a device that already has the ideas),
 * the real `outboxFakes` queue, and a watch-shaped haptic answer. `carry` restarts a previous
 * boot's state, which is what a device coming back online looks like.
 */
async function bootInbox(
  options: {
    dictation?: string[];
    carry?: { rows: Array<Record<string, unknown>>; queue: OutboxRecord[] };
    extra?: Record<string, Fake>;
    outboxMaxItems?: number;
  } = {},
): Promise<Inbox> {
  const db = dbFakes();
  hostCall(db.fakes['db.createCollection'], 'db.createCollection', { ...IDEAS_DECL });
  for (const row of options.carry?.rows ?? []) {
    hostCall(db.fakes['db.insert'], 'db.insert', { collection: 'ideas', record: row });
  }

  const queue = outboxFakes(() => 0, options.outboxMaxItems === undefined ? {} : { maxItems: options.outboxMaxItems });
  for (const item of options.carry?.queue ?? []) queue.state.items.push(item);

  const host = await bootReact(IdeaInbox, {
    dictation: options.dictation ?? [],
    // The app's database and outbox come from the shared fakes; only the haptic is scripted here.
    fakes: { 'haptics.play': () => ({ played: true, simulated: false }), ...queue.fakes, ...db.fakes, ...options.extra },
  });

  return {
    host,
    rows: () => storedRows(db.state).reverse(),
    stored: () => storedRows(db.state).map(row => ({ ...row })),
    queue: queue.state.items,
    call: (method, args) => hostCall(queue.fakes[method], method, args),
  };
}

/**
 * Run a whole test with the JS clock pinned. The app stamps `createdAt` from `new Date()`, so a
 * test that captures twice fixes the times it wants instead of racing the difference between two
 * real milliseconds. Only `Date` is faked; the mock host's own virtual clock and the harness's
 * real-timer `settle()` are untouched.
 */
async function withClock<T>(startMs: number, run: () => Promise<T>): Promise<T> {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(startMs);
  try {
    return await run();
  } finally {
    vi.useRealTimers();
  }
}

/** Move the pinned clock on, the way a user pausing between two ideas does. */
function later(ms: number): void {
  vi.setSystemTime(Date.now() + ms);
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

/** A carried row the app never wrote: an idea from an earlier session. */
function seeded(index: number, text: string, createdAt: string): Record<string, unknown> {
  return { id: ideaId(index), text, status: 'captured', createdAt };
}

describe('idea-inbox example (coverage 2)', () => {
  it('shows the ideas already in the local database newest first', async () => {
    // Inserted oldest first, as a device stores them: the screen can only read
    // newest-first if refresh() asks db.query for the registry's createdAt desc ordering.
    const app = await bootInbox({
      carry: {
        rows: [
          seeded(0, 'Oldest idea', '2026-01-01T00:00:00Z'),
          seeded(1, 'Middle idea', '2026-01-02T00:00:00Z'),
          seeded(2, 'Newest idea', '2026-01-03T00:00:00Z'),
        ],
        queue: [],
      },
    });
    try {
      expect(textOf(app.host, 'status')).toBe('Ready');
      expect(ideaTexts(app.host)).toEqual(['Newest idea', 'Middle idea', 'Oldest idea']);
      // The query says so on the wire; it does not rely on the host's storage order.
      const query = hostRequests(app.host).find(request => request.method === 'db.query');
      expect(query?.args['orderBy']).toEqual([{ field: 'createdAt', dir: 'desc' }]);
      // An existing collection answers CONFLICT before the fake looks at its fields, so pin the
      // declaration this test mirrored against the one the app actually sends.
      const create = hostRequests(app.host).find(request => request.method === 'db.createCollection');
      expect(create?.args).toEqual({ ...IDEAS_DECL });
    } finally {
      app.host.dispose();
    }
  });

  it('captures offline into the outbox fake, without ever calling jobs.submit', async () => {
    const data = fixture<InboxFixture>();
    const spoken = data.dictation[0]?.text ?? '';
    await withClock(Date.UTC(2026, 0, 4, 9, 0, 0), async () => {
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
        expect(item?.payload).toEqual({ type: 'research', input: { ideaId: app.rows()[0]?.['id'], text: spoken } });
        expect(item?.idempotencyKey).toBe(app.rows()[0]?.['id']);
        expect(app.call('outbox.status', {}).pending).toBe(1);
        expect(ideaTexts(app.host)).toEqual([spoken]);
        // The row is stamped with the capture time it is ordered by.
        expect(app.rows()[0]?.['createdAt']).toBe('2026-01-04T09:00:00.000Z');
      } finally {
        app.host.dispose();
      }
      });
  });

  it('replays a queued idea under the same key without queueing it twice', async () => {
    await withClock(Date.UTC(2026, 0, 4, 9, 0, 0), async () => {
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

        // A genuinely new idea is genuinely new work, and lands above the one before it.
        later(60_000);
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
  });

  it('restarts with the idea and its queued sync, and retries it exactly once per attempt', async () => {
    // Assigned inside the pinned-clock body; the restart below asserts it is really one idea.
    let carried: { rows: Array<Record<string, unknown>>; queue: OutboxRecord[] } = { rows: [], queue: [] };
    await withClock(Date.UTC(2026, 0, 4, 9, 0, 0), async () => {
        const offline = await bootInbox({ dictation: ['Idea kept offline'] });
        try {
          offline.host.tap('capture');
          await settle(6);
          carried = { rows: offline.stored(), queue: offline.queue.map(item => ({ ...item })) };
          expect(carried.queue[0]?.status).toBe('queued_local');
        } finally {
          offline.host.dispose();
        }
      });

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
    await withClock(Date.UTC(2026, 0, 4, 9, 0, 0), async () => {
      const app = await bootInbox({ dictation: ['First idea', 'Second idea'], outboxMaxItems: 1 });
      try {
        app.host.tap('capture');
        await settle(6);
        expect(app.queue).toHaveLength(1); // the only slot is taken
        expect(textOf(app.host, 'status')).toBe('Saved; queued');

        later(60_000);
        app.host.tap('capture');
        await settle(6);
        // The insert happened, so the copy must not claim the idea is missing.
        expect(textOf(app.host, 'status')).toBe('Saved; sync failed: QUOTA');
        expect(app.rows()).toHaveLength(2);
        expect(app.rows()[0]).toMatchObject({ text: 'Second idea', status: 'captured' });
        expect(app.queue).toHaveLength(1);
        // A refused enqueue is a sync failure, not a lost idea: the list still refreshes,
        // so the committed UI matches the local database instead of lagging one idea behind.
        expect(ideaTexts(app.host)).toEqual(['Second idea', 'First idea']);
        expect(app.host.find('idea-1')).not.toBeUndefined();
      } finally {
        app.host.dispose();
      }
      });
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

