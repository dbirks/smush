import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import IdeaInbox from '../src/main.tsx';
import { bootReact, fixture, methods, propsOf, settle } from './harness.ts';

interface InboxFixture {
  dictation: Array<{ cancelled: boolean; source: string; text: string }>;
  ideas: Array<{ text: string; status: string }>;
  outbox: { status: string };
  haptics: { played: boolean; simulated: boolean };
}

interface FakeDb {
  fakes: Record<string, Fake>;
  rows: Array<Record<string, unknown>>;
  created: string[];
}

/**
 * In-memory `ideas` collection with host-shaped answers: `db.insert` returns the
 * generated id (that id becomes the outbox idempotency key), and an existing
 * collection answers CONFLICT like the device does.
 */
function fakeIdeas(initial: Array<Record<string, unknown>> = [], exists = false): FakeDb {
  const rows = initial.map((row, index) => ({ id: `idea-${String(index).padStart(6, '0')}-inbox`, ...row }));
  let seq = rows.length;
  const created: string[] = [];
  return {
    rows,
    created,
    fakes: {
      'db.createCollection': ({ name }) => {
        if (exists && created.length === 0) {
          throw Object.assign(new Error('collection exists'), { code: 'CONFLICT' });
        }
        created.push(String(name));
        return { name: String(name), created: true, version: 1 };
      },
      'db.query': ({ limit }) => ({ records: rows.slice(0, Number(limit) || rows.length), truncated: false }),
      'db.insert': ({ record }) => {
        const id = `idea-${String(seq).padStart(6, '0')}-inbox`;
        seq += 1;
        rows.unshift({ id, ...(record as Record<string, unknown>) });
        return { id, created: true };
      },
    },
  };
}

/** The mock host has no haptics device; answer `played: true` like a watch would. */
const hapticsOk: Fake = () => ({ played: true, simulated: true });

async function boot(options: { dictation?: string[]; db: FakeDb; extra?: Record<string, Fake> }) {
  const host = await bootReact(IdeaInbox, {
    dictation: options.dictation ?? [],
    fakes: { 'haptics.play': hapticsOk, ...options.db.fakes, ...options.extra },
  });
  return host;
}

describe('idea-inbox example', () => {
  it('declares the ideas collection on start and reports Ready', async () => {
    const db = fakeIdeas();
    const host = await boot({ db });
    try {
      expect(propsOf(host, 'status')['text']).toBe('Ready');
      expect(methods(host)).toContain('db.createCollection');
      expect(methods(host)).toContain('db.query');
      expect(db.created).toEqual(['ideas']);
    } finally {
      host.dispose();
    }
  });

  it('keeps working when the collection already exists (CONFLICT ignored)', async () => {
    const db = fakeIdeas([{ text: 'Earlier idea', status: 'captured' }], true);
    const host = await boot({ db });
    try {
      expect(propsOf(host, 'status')['text']).toBe('Ready');
      expect(propsOf(host, 'idea-0')['text']).toBe('Earlier idea');
    } finally {
      host.dispose();
    }
  });

  it('capture → dictate → insert → haptic → outbox, in that order', async () => {
    const data = fixture<InboxFixture>();
    const db = fakeIdeas();
    const spoken = data.dictation[0] ?? { cancelled: false, source: 'typed', text: '' };
    const host = await boot({ db, dictation: [spoken.text] });
    try {
      host.tap('capture');
      await settle(6);
      const calls = methods(host);
      expect(propsOf(host, 'status')['text']).not.toBe('Loading');
      const dictated = calls.indexOf('voice.dictate');
      const inserted = calls.indexOf('db.insert');
      const hapticked = calls.indexOf('haptics.play');
      const queued = calls.indexOf('outbox.enqueue');
      expect([dictated, inserted, hapticked, queued]).toEqual([dictated, inserted, hapticked, queued]);
      expect(dictated).toBeGreaterThan(-1);
      expect(queued).toBeGreaterThan(hapticked);
      expect(propsOf(host, 'status')['text']).toBe('Saved; queued');
      expect(db.rows[0]).toMatchObject({ text: spoken.text, status: 'captured' });
      const enqueued = host
        .messages()
        .filter(message => message['type'] === 'bridge.request')
        .map(message => message['request'] as { method: string; args: Record<string, unknown> })
        .find(request => request.method === 'outbox.enqueue');
      expect(enqueued?.args['operation']).toBe('jobs.submit');
      expect(String(enqueued?.args['idempotencyKey'])).toBe(db.rows[0]?.['id']);
      expect(enqueued?.args['payload']).toEqual({ type: 'research', input: { ideaId: db.rows[0]?.['id'], text: spoken.text } });
    } finally {
      host.dispose();
    }
  });

  it('says Saved; submitted when the outbox reports the entry as delivered', async () => {
    const db = fakeIdeas();
    const host = await boot({
      db,
      dictation: ['Deliver this idea'],
      extra: { 'outbox.enqueue': () => ({ id: '3f2a1b6c-0d0e-4a5b-8c9d-000000000001', status: 'delivered' }) },
    });
    try {
      host.tap('capture');
      await settle(6);
      expect(propsOf(host, 'status')['text']).toBe('Saved; submitted');
    } finally {
      host.dispose();
    }
  });

  it('reports Cancelled and writes nothing when dictation is cancelled', async () => {
    const data = fixture<InboxFixture>();
    const db = fakeIdeas();
    const host = await boot({ db, extra: { 'voice.dictate': () => data.dictation[2] } });
    try {
      // The fixture's third answer is the user dismissing the dictation sheet.
      host.tap('capture');
      await settle(6);
      expect(propsOf(host, 'status')['text']).toBe('Cancelled');
      expect(methods(host)).not.toContain('db.insert');
      expect(methods(host)).not.toContain('haptics.play');
      expect(methods(host)).not.toContain('outbox.enqueue');
    } finally {
      host.dispose();
    }
  });

  it('reports Not saved: <code> and skips the success haptic on failure', async () => {
    const db = fakeIdeas();
    const host = await boot({
      db,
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
      expect(propsOf(host, 'status')['text']).toBe('Not saved: QUOTA');
      expect(methods(host)).not.toContain('haptics.play');
      expect(methods(host)).not.toContain('outbox.enqueue');
    } finally {
      host.dispose();
    }
  });

  it('reports Saved; sync failed: <code> when the row is in but the outbox call fails', async () => {
    const db = fakeIdeas();
    const host = await boot({
      db,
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
      expect(propsOf(host, 'status')['text']).toBe('Saved; sync failed: DENIED');
      // The insert and the success haptic both happened: nothing claims the row is missing.
      expect(methods(host)).toContain('db.insert');
      expect(methods(host)).toContain('haptics.play');
      expect(db.rows[0]).toMatchObject({ text: 'Stored but not queued', status: 'captured' });
      expect(propsOf(host, 'status')['text']).not.toMatch(/Not saved/);
    } finally {
      host.dispose();
    }
  });

  it('reports Saved; sync failed: <code> when the refresh after the queue fails', async () => {
    const db = fakeIdeas();
    let queries = 0;
    const host = await boot({
      db: {
        ...db,
        fakes: {
          ...db.fakes,
          'db.query': () => {
            queries += 1;
            if (queries > 1) throw Object.assign(new Error('query failed'), { code: 'INTERNAL' });
            return { records: [], truncated: false };
          },
        },
      },
      dictation: ['Stored, list stale'],
    });
    try {
      host.tap('capture');
      await settle(6);
      expect(queries).toBe(2);
      expect(propsOf(host, 'status')['text']).toBe('Saved; sync failed: INTERNAL');
    } finally {
      host.dispose();
    }
  });

  it('shows at most five idea rows', async () => {
    const many = Array.from({ length: 7 }, (_unused, index) => ({ text: `Idea ${index}`, status: 'captured' }));
    const db = fakeIdeas(many);
    const host = await boot({ db });
    try {
      for (let index = 0; index < 5; index += 1) {
        expect(propsOf(host, `idea-${index}`)['text']).toBe(`Idea ${index}`);
      }
      expect(host.find('idea-5')).toBeUndefined();
    } finally {
      host.dispose();
    }
  });

  it('ignores a second tap while the first capture is still running', async () => {
    const db = fakeIdeas();
    const host = await boot({ db, dictation: ['One idea only', 'Second idea'] });
    try {
      host.tap('capture');
      host.tap('capture');
      await settle(8);
      expect(methods(host).filter(method => method === 'voice.dictate')).toHaveLength(1);
      expect(methods(host).filter(method => method === 'db.insert')).toHaveLength(1);
    } finally {
      host.dispose();
    }
  });
});
