/**
 * idea-inbox (EX-01, AC-10, AC-11) over @smush/testing's own `dbFakes`, so the app's ordering
 * clause, field validation and CONFLICT-on-an-existing-collection behaviour are the same code a
 * device enforces — a hand-rolled fake that ignores `orderBy` proves nothing about newest-first.
 * `coverage2.test.ts` covers the offline/outbox story on the same fakes; the upgrade case (a
 * collection an earlier build of this example created without `createdAt`) is at the bottom here.
 * Mock evidence only.
 */
import { describe, expect, it } from 'vitest';
import { dbFakes } from '@smush/testing';
import type { DbState, Fake } from '@smush/testing';
import IdeaInbox from '../src/main.tsx';
import { bootReact, fixture, methods, propsOf, settle, textOf, type Host } from './harness.ts';

interface InboxFixture {
  dictation: Array<{ cancelled: boolean; source: string; text: string }>;
  ideas: Array<{ text: string; status: string }>;
  outbox: { status: string };
  haptics: { played: boolean; simulated: boolean };
}

/** The declaration `src/main.tsx` sends: `createdAt` indexed, and not required. */
const IDEAS_DECL = {
  name: 'ideas',
  primaryKey: 'id',
  fields: {
    id: { type: 'string', indexed: true },
    text: { type: 'string', required: true },
    status: { type: 'string' },
    createdAt: { type: 'datetime', indexed: true },
  },
};

/** The same collection as an earlier build of this example created it: no `createdAt` at all. */
const LEGACY_DECL = {
  name: 'ideas',
  primaryKey: 'id',
  fields: {
    id: { type: 'string', indexed: true },
    text: { type: 'string', required: true },
    status: { type: 'string' },
  },
};

/** Call a fake the way the host does, with a registry-shaped request. */
function hostCall(fake: Fake | undefined, method: string, args: Record<string, unknown>): Record<string, unknown> {
  if (fake === undefined) throw new Error(`the fake has no ${method}`);
  return fake(args, { v: 1, requestId: 'host-side', method, methodVersion: 1, args }) as Record<string, unknown>;
}

/** The live `ideas` rows in device storage order (insertion order), not display order. */
function stored(state: DbState): Array<Record<string, unknown>> {
  const collection = state.collections.get('ideas');
  if (collection === undefined) throw new Error('the ideas collection is not declared');
  return [...collection.rows.values()];
}

/** Bridge requests in the order the app posted them, with their args. */
function requests(host: Host): Array<{ method: string; args: Record<string, unknown> }> {
  return host
    .messages()
    .filter(message => message['type'] === 'bridge.request')
    .map(message => message['request'] as unknown as { method: string; args: Record<string, unknown> });
}

/** The app's own database: a fresh `dbFakes` collection, optionally pre-declared and pre-filled. */
function device(decl?: typeof IDEAS_DECL | typeof LEGACY_DECL, seed: Array<Record<string, unknown>> = []) {
  const db = dbFakes();
  if (decl !== undefined) {
    hostCall(db.fakes['db.createCollection'], 'db.createCollection', { ...decl });
    for (const row of seed) {
      hostCall(db.fakes['db.insert'], 'db.insert', { collection: 'ideas', record: row });
    }
  }
  return db;
}

/** The mock host has no haptics device; answer `played: true` like a watch would. */
const hapticsOk: Fake = () => ({ played: true, simulated: true });

/** Boot the app over `db` (fresh by default); `extra` fakes win over the shared ones. */
async function boot(options: { dictation?: string[]; db?: ReturnType<typeof dbFakes>; extra?: Record<string, Fake> } = {}) {
  const db = options.db ?? device();
  const host = await bootReact(IdeaInbox, {
    dictation: options.dictation ?? [],
    fakes: { 'haptics.play': hapticsOk, ...db.fakes, ...options.extra },
  });
  // The CONFLICT path costs the app one extra round trip (`db.collections`), so flush generously.
  await settle(4);
  return { host, db };
}

/** A host-shaped row id; the fake mints UUIDv4-shaped keys for an id-less insert. */
function storedId(row: Record<string, unknown> | undefined): string {
  return String(row?.['id'] ?? '');
}

describe('idea-inbox example', () => {
  it('declares the ideas collection on start and reports Ready', async () => {
    const { host, db } = await boot();
    try {
      expect(textOf(host, 'status')).toBe('Ready');
      expect(methods(host)).toContain('db.createCollection');
      expect(methods(host)).toContain('db.query');
      // The app declared `ideas` itself (nothing was pre-created), and declared the stamp.
      expect([...db.state.collections.keys()]).toEqual(['ideas']);
      expect(requests(host).find(r => r.method === 'db.createCollection')?.args).toEqual({ ...IDEAS_DECL });
    } finally {
      host.dispose();
    }
  });

  it('keeps working when the collection already exists (CONFLICT ignored)', async () => {
    const db = device(IDEAS_DECL, [{ text: 'Earlier idea', status: 'captured', createdAt: '2026-01-01T00:00:00Z' }]);
    const { host } = await boot({ db });
    try {
      expect(textOf(host, 'status')).toBe('Ready');
      expect(propsOf(host, 'idea-0')['text']).toBe('Earlier idea');
      // The fake answers CONFLICT for any existing collection, so the app had to look up what the
      // device stores rather than assume: the probe is what says the stamp is usable here.
      expect(methods(host)).toContain('db.collections');
    } finally {
      host.dispose();
    }
  });

  it('capture → dictate → insert → haptic → outbox, in that order', async () => {
    const data = fixture<InboxFixture>();
    const spoken = data.dictation[0] ?? { cancelled: false, source: 'typed', text: '' };
    const { host, db } = await boot({ db: device(), dictation: [spoken.text] });
    try {
      host.tap('capture');
      await settle(6);
      const calls = methods(host);
      expect(textOf(host, 'status')).not.toBe('Loading');
      const dictated = calls.indexOf('voice.dictate');
      const inserted = calls.indexOf('db.insert');
      const hapticked = calls.indexOf('haptics.play');
      const queued = calls.indexOf('outbox.enqueue');
      expect([dictated, inserted, hapticked, queued]).toEqual([dictated, inserted, hapticked, queued]);
      expect(dictated).toBeGreaterThan(-1);
      expect(queued).toBeGreaterThan(hapticked);
      expect(textOf(host, 'status')).toBe('Saved; queued');
      const rows = stored(db.state);
      expect(rows).toHaveLength(1);
      expect(rows[0]).toMatchObject({ text: spoken.text, status: 'captured' });
      // The row carries the capture stamp the list is ordered by.
      expect(String(rows[0]?.['createdAt'])).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$/u);
      const enqueued = requests(host).find(r => r.method === 'outbox.enqueue');
      expect(enqueued?.args['operation']).toBe('jobs.submit');
      expect(String(enqueued?.args['idempotencyKey'])).toBe(storedId(rows[0]));
      expect(enqueued?.args['payload']).toEqual({ type: 'research', input: { ideaId: storedId(rows[0]), text: spoken.text } });
    } finally {
      host.dispose();
    }
  });

  it('says Saved; submitted when the outbox reports the entry as delivered', async () => {
    const { host } = await boot({
      dictation: ['Deliver this idea'],
      extra: { 'outbox.enqueue': () => ({ id: '3f2a1b6c-0d0e-4a5b-8c9d-000000000001', status: 'delivered' }) },
    });
    try {
      host.tap('capture');
      await settle(6);
      expect(textOf(host, 'status')).toBe('Saved; submitted');
    } finally {
      host.dispose();
    }
  });

  it('reports Cancelled and writes nothing when dictation is cancelled', async () => {
    const data = fixture<InboxFixture>();
    const { host, db } = await boot({ extra: { 'voice.dictate': () => data.dictation[2] } });
    try {
      // The fixture's third answer is the user dismissing the dictation sheet.
      host.tap('capture');
      await settle(6);
      expect(textOf(host, 'status')).toBe('Cancelled');
      expect(methods(host)).not.toContain('db.insert');
      expect(methods(host)).not.toContain('haptics.play');
      expect(methods(host)).not.toContain('outbox.enqueue');
      expect(stored(db.state)).toHaveLength(0);
    } finally {
      host.dispose();
    }
  });

  it('reports Not saved: <code> and skips the success haptic on failure', async () => {
    const { host, db } = await boot({
      db: device(),
      dictation: ['Will not be stored'],
      extra: {
        'db.insert': () => {
          // QUOTA is one of the codes the registry declares for db.insert.
          throw Object.assign(new Error('app database is full'), { code: 'QUOTA' });
        },
      },
    });
    try {
      host.tap('capture');
      await settle(6);
      expect(textOf(host, 'status')).toBe('Not saved: QUOTA');
      expect(methods(host)).not.toContain('haptics.play');
      expect(methods(host)).not.toContain('outbox.enqueue');
      expect(stored(db.state)).toHaveLength(0);
    } finally {
      host.dispose();
    }
  });

  it('reports Saved; sync failed: <code> when the row is in but the outbox call fails', async () => {
    const { host, db } = await boot({
      dictation: ['Stored but not queued'],
      extra: {
        'outbox.enqueue': () => {
          // DENIED is what the preview answers when the outbox grant is off (AC-11 copy).
          throw Object.assign(new Error('outbox grant is off'), { code: 'DENIED' });
        },
      },
    });
    try {
      host.tap('capture');
      await settle(6);
      expect(textOf(host, 'status')).toBe('Saved; sync failed: DENIED');
      // The insert and the success haptic both happened: nothing claims the row is missing.
      expect(methods(host)).toContain('db.insert');
      expect(methods(host)).toContain('haptics.play');
      expect(stored(db.state)[0]).toMatchObject({ text: 'Stored but not queued', status: 'captured' });
      expect(textOf(host, 'status')).not.toMatch(/Not saved/);
    } finally {
      host.dispose();
    }
  });

  it('reports Saved; sync failed: <code> when the refresh after the queue fails', async () => {
    const db = device();
    const query = db.fakes['db.query'] as Fake;
    let queries = 0;
    const { host } = await boot({
      db,
      dictation: ['Stored, list stale'],
      extra: {
        'db.query': (args, request) => {
          queries += 1;
          if (queries > 1) throw Object.assign(new Error('query failed'), { code: 'INTERNAL' });
          return query(args, request);
        },
      },
    });
    try {
      host.tap('capture');
      await settle(6);
      expect(queries).toBe(2);
      expect(textOf(host, 'status')).toBe('Saved; sync failed: INTERNAL');
    } finally {
      host.dispose();
    }
  });

  it('shows the newest five idea rows, newest first', async () => {
    // Seeded oldest first, the way a device stores them: the screen only reads Ideas 6..2 if
    // refresh() really asks db.query for the registry's createdAt desc ordering.
    const seed = Array.from({ length: 7 }, (_unused, index) => ({
      id: `idea0000000000000000000000000${String(index).padStart(3, '0')}`,
      text: `Idea ${index}`,
      status: 'captured',
      createdAt: `2026-01-0${String(index + 1)}T00:00:00Z`,
    }));
    const db = device(IDEAS_DECL, seed);
    const { host } = await boot({ db });
    try {
      for (const [slot, index] of [6, 5, 4, 3, 2].entries()) {
        expect(propsOf(host, `idea-${slot}`)['text']).toBe(`Idea ${index}`);
      }
      expect(host.find('idea-5')).toBeUndefined();
      // The ordering clause is on the wire, not a hopeful assumption about storage order.
      expect(requests(host).find(r => r.method === 'db.query')?.args['orderBy']).toEqual([{ field: 'createdAt', dir: 'desc' }]);
    } finally {
      host.dispose();
    }
  });

  it('ignores a second tap while the first capture is still running', async () => {
    const { host, db } = await boot({ dictation: ['One idea only', 'Second idea'] });
    try {
      host.tap('capture');
      host.tap('capture');
      await settle(8);
      expect(methods(host).filter(method => method === 'voice.dictate')).toHaveLength(1);
      expect(methods(host).filter(method => method === 'db.insert')).toHaveLength(1);
      expect(stored(db.state)).toHaveLength(1);
    } finally {
      host.dispose();
    }
  });

  it('upgrades a collection created without createdAt: reads it unordered and saves anyway', async () => {
    // The real upgrade case: `ideas` exists from an earlier build, so this build's
    // createCollection answers CONFLICT, `db.collections` reports no `createdAt`, and every host
    // refuses both the ordering clause and an undeclared `createdAt` on the record.
    const db = device(LEGACY_DECL, [
      { id: 'idea0000000000000000000000000000', text: 'Older idea', status: 'captured' },
    ]);
    const { host } = await boot({ db, dictation: ['Saved on a legacy schema'] });
    try {
      expect(textOf(host, 'status')).toBe('Ready');
      expect(propsOf(host, 'idea-0')['text']).toBe('Older idea');
      // It knew: the query went out with no ordering clause at all.
      const query = requests(host).find(r => r.method === 'db.query');
      expect(query?.args['orderBy']).toBeUndefined();
      expect(query?.args['limit']).toBe(5);

      host.tap('capture');
      await settle(6);
      expect(textOf(host, 'status')).toBe('Saved; queued');
      const rows = stored(db.state);
      expect(rows).toHaveLength(2);
      // The row went in, and without a stamp the device would not have stored.
      expect(rows[1]).toEqual({ id: expect.stringMatching(/^00000000-0000-4000-8000-/u), text: 'Saved on a legacy schema', status: 'captured' });
      // Device storage order: the idea the app just wrote is the row at the end of the list.
      expect(propsOf(host, 'idea-1')['text']).toBe('Saved on a legacy schema');
    } finally {
      host.dispose();
    }
  });

  it('drops the ordering clause when the host refuses the ordering field', async () => {
    // The other half of the upgrade story: the stored declaration says the stamp is there, but the
    // host still answers INVALID_ARGUMENT for the ordering field (what preview
    // `providers/db.ts:400`, Android `AppCollectionsSqlite.kt:278` and Apple
    // `AppCollections.swift:282` all do for a table that does not really have the column). The
    // screen must still read, and must stop writing the field the device just refused.
    const db = device(IDEAS_DECL, [{ text: 'Stamped old idea', status: 'captured', createdAt: '2026-01-02T00:00:00Z' }]);
    const query = db.fakes['db.query'] as Fake;
    const { host } = await boot({
      db,
      dictation: ['Saved after the ordered read failed'],
      extra: {
        'db.query': (args, request) => {
          if (args['orderBy'] !== undefined) throw Object.assign(new Error("ideas: orderBy field 'createdAt' is not declared"), { code: 'INVALID_ARGUMENT' });
          return query(args, request);
        },
      },
    });
    try {
      // The screen recovered instead of blaming the user for a schema the device owns.
      expect(textOf(host, 'status')).toBe('Ready');
      expect(propsOf(host, 'idea-0')['text']).toBe('Stamped old idea');

      host.tap('capture');
      await settle(6);
      expect(textOf(host, 'status')).toBe('Saved; queued');
      const rows = stored(db.state);
      expect(rows).toHaveLength(2);
      // After the refusal the app stopped stamping: the new row has no createdAt either.
      expect(rows[1]?.['createdAt']).toBeUndefined();
    } finally {
      host.dispose();
    }
  });
});
