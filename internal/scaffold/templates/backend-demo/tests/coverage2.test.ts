/**
 * Extra backend-demo coverage (EX-01): the error paths `tests/main.test.ts` and
 * `tests/handler.test.ts` do not walk — a refused save, a successful POST followed by a
 * failing list, a sandbox store that throws, malformed list bodies, and the handler's own
 * HTTP error contracts. Asserted against the committed UI tree where the app is involved.
 * Mock evidence only (never a deployed WASM runtime).
 */
import { describe, expect, it } from 'vitest';
import { handle } from '../backend/handler.ts';
import main from '../src/main.ts';
import { bootScript, propsOf, settle, type Host } from './harness.ts';

/** Keystrokes through the bridge, exactly as a host dispatches them (same as harness.type). */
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

/** props.text of a committed node. */
function textOf(host: Host, testId: string): string {
  return String(propsOf(host, testId)['text'] ?? '');
}

/** The committed node types inside the app's single VStack. */
function childTypes(host: Host): string[] {
  return (host.tree()?.root.children ?? []).flatMap(stack => stack.children.map(child => child.type));
}

/** One canned backend.request answer: an HTTP response, or a bridge failure to raise. */
type Answer = { response: Record<string, unknown> } | { code: string } | { raw: unknown };

/** `backend.request` fake that answers by method, in call order per method. */
function scriptedBackend(script: Record<string, Answer[]>): { fakes: Record<string, (args: Record<string, unknown>) => unknown>; calls: Record<string, unknown>[] } {
  const calls: Record<string, unknown>[] = [];
  const taken = new Map<string, number>();
  return {
    calls,
    fakes: {
      'backend.request': args => {
        calls.push(args);
        const method = String(args['method']);
        const index = taken.get(method) ?? 0;
        taken.set(method, index + 1);
        const row = script[method]?.[index] ?? script[method]?.[(script[method]?.length ?? 1) - 1];
        if (row === undefined) throw new Error(`no scripted answer for ${method}`);
        if ('code' in row) throw Object.assign(new Error(`backend ${row.code}`), { code: row.code });
        if ('raw' in row) throw row.raw;
        return row.response;
      },
    },
  };
}

/** Sandbox store: a working Map, with `get`/`set` set to fail when `failOn` names them. */
function storeContext(seed: Record<string, unknown> = {}, failOn?: 'get' | 'set'): { ctx: Parameters<typeof handle>[1]; store: Map<string, unknown> } {
  const store = new Map<string, unknown>(Object.entries(seed));
  const boom = async (): Promise<never> => {
    throw new Error('sandbox store is read-only');
  };
  return {
    store,
    ctx: {
      appId: 'dev.smush.example.backend-demo',
      deviceId: 'device-mock',
      generation: 1,
      log: () => undefined,
      db: {
        get: async (key: string) => (failOn === 'get' ? await boom() : store.get(key)),
        set: async (key: string, value: unknown) => {
          if (failOn === 'set') await boom();
          store.set(key, value);
        },
        delete: async (key: string) => {
          store.delete(key);
        },
        list: async (prefix: string, limit: number) =>
          [...store.keys()].filter(key => key.startsWith(prefix)).slice(0, limit),
      },
    },
  };
}

const request = (method: string, path: string, body?: unknown) =>
  ({ method, path, headers: {}, requestId: 'req-1', ...(body === undefined ? {} : { body }) }) as Parameters<typeof handle>[0];

describe('backend-demo example (coverage 2)', () => {
  it('keeps the typed draft and the existing list when the save is refused', async () => {
    const backend = scriptedBackend({
      POST: [{ code: 'OFFLINE' }],
      GET: [{ response: { status: 200, headers: {}, body: { notes: [{ id: 'note-0001', text: 'Kept note' }] } } }],
    });
    const host = await bootScript(main, { fakes: backend.fakes });
    try {
      expect(textOf(host, 'note-0')).toBe('Kept note');
      typeInto(host, 'text', 'Note that will not save');
      host.tap('add');
      await settle(6);
      expect(textOf(host, 'status')).toBe('Not saved: OFFLINE');
      // Nothing was lost: the draft is still in the field and the old row is still listed.
      expect(propsOf(host, 'text')['value']).toBe('Note that will not save');
      expect(textOf(host, 'note-0')).toBe('Kept note');
      expect(childTypes(host)).toEqual(['TextInput', 'Button', 'Text', 'Text']);
      expect(backend.calls.filter(call => call['method'] === 'POST')).toHaveLength(1);
    } finally {
      host.dispose();
    }
  });

  it('reports the backend status when the POST comes back with an HTTP error', async () => {
    const backend = scriptedBackend({
      POST: [{ response: { status: 400, headers: {}, body: { error: 'text is required' } } }],
      GET: [{ response: { status: 200, headers: {}, body: { notes: [] } } }],
    });
    const host = await bootScript(main, { fakes: backend.fakes });
    try {
      typeInto(host, 'text', 'Post this');
      host.tap('add');
      await settle(6);
      // The 400 body names the reason; the app shows the status line and clears nothing it kept.
      expect(textOf(host, 'status')).toBe('Backend said 400');
      expect(propsOf(host, 'text')['value']).toBe('');
      expect(host.find('note-0')).toBeUndefined();
    } finally {
      host.dispose();
    }
  });

  it('still reports the saved id when the list refresh after the save fails', async () => {
    let gets = 0;
    const host = await bootScript(main, {
      fakes: {
        'backend.request': args => {
          if (args['method'] === 'GET') {
            gets += 1;
            if (gets > 1) throw Object.assign(new Error('list failed'), { code: 'TIMEOUT' });
            return { status: 200, headers: {}, body: { notes: [] } };
          }
          return { status: 200, headers: {}, body: { id: 'note-0001' } };
        },
      },
    });
    try {
      typeInto(host, 'text', 'Saved but unseen');
      host.tap('add');
      await settle(6);
      expect(gets).toBe(2);
      // The acknowledgement wins over the failing refresh: the note exists, the list may be stale.
      expect(textOf(host, 'status')).toBe('Saved note-0001');
      expect(host.find('note-0')).toBeUndefined();
    } finally {
      host.dispose();
    }
  });

  it('shows only the rows a malformed list body can be trusted for', async () => {
    const host = await bootScript(main, {
      fakes: {
        'backend.request': () => ({
          status: 200,
          headers: {},
          body: { notes: [{ id: 'ok', text: 'One good row' }, { id: 'no-text' }, { text: 7 }, 'junk', null] },
        }),
      },
    });
    try {
      // Rows without a string `text` are dropped: a broken body cannot render junk.
      expect(textOf(host, 'status')).toBe('1 notes');
      expect(textOf(host, 'note-0')).toBe('One good row');
      expect(host.find('note-1')).toBeUndefined();
    } finally {
      host.dispose();
    }
  });

  it('notes with no id still render their text', async () => {
    const host = await bootScript(main, {
      fakes: {
        'backend.request': () => ({ status: 200, headers: {}, body: { notes: [{ text: 'Id-less note' }] } }),
      },
    });
    try {
      expect(textOf(host, 'status')).toBe('1 notes');
      expect(textOf(host, 'note-0')).toBe('Id-less note');
    } finally {
      host.dispose();
    }
  });

  it('reports INTERNAL when the sandbox store itself fails', async () => {
    const broken = storeContext({ seq: 1, 'note-0001': { id: 'note-0001', text: 'Unreadable' } }, 'get');
    const host = await bootScript(main, {
      fakes: {
        'backend.request': async () => {
          // A non-HttpError escapes the handler, exactly as it escapes a real WASM call.
          return await handle(request('GET', '/notes'), broken.ctx);
        },
      },
    });
    try {
      expect(textOf(host, 'status')).toBe('Not loaded: INTERNAL');
      expect(childTypes(host)).toEqual(['TextInput', 'Button', 'Text']);
    } finally {
      host.dispose();
    }
  });
});

describe('backend handler (coverage 2)', () => {
  it('answers unknown routes and empty bodies with JSON errors', async () => {
    const { ctx } = storeContext(); // never reached: these calls do not touch the store
    const missing = await handle(request('GET', '/unknown'), ctx);
    expect(missing.status).toBe(404);
    expect(missing.body).toEqual({ error: 'Not found' });

    const noBody = await handle(request('POST', '/notes'), ctx);
    expect(noBody.status).toBe(400);
    expect(noBody.body).toEqual({ error: 'text is required' });

    const wrongMethod = await handle(request('PUT', '/notes', { text: 'x' }), ctx);
    expect(wrongMethod.status).toBe(404);
  });

  it('strips the query string before routing', async () => {
    const { ctx } = storeContext({ seq: 1, 'note-0001': { id: 'note-0001', text: 'Seeded note' } });
    const response = await handle(request('GET', '/notes?limit=1&x=y'), ctx);
    expect(response.status).toBe(200);
    expect(response.body).toEqual({ notes: [{ id: 'note-0001', text: 'Seeded note' }] });
  });

  it('escapes a store failure instead of inventing an HTTP status', async () => {
    const { ctx } = storeContext({}, 'set');
    let caught: unknown;
    try {
      await handle(request('POST', '/notes', { text: 'Will not persist' }), ctx);
    } catch (err) {
      caught = err;
    }
    expect(caught).toBeInstanceOf(Error);
    expect((caught as Error).message).toBe('sandbox store is read-only');
  });

  it('lists at most MAX_NOTES rows, so a large store cannot blow the response', async () => {
    const seed: Record<string, unknown> = { seq: 100 };
    for (let index = 1; index <= 100; index += 1) {
      const id = `note-${String(index).padStart(4, '0')}`;
      seed[id] = { id, text: `Note ${String(index)}` };
    }
    const { ctx } = storeContext(seed);
    const created = await handle(request('POST', '/notes', { text: 'Hundred and one' }), ctx);
    expect(created.status).toBe(200);
    const list = await handle(request('GET', '/notes'), ctx);
    const notes = (list.body as { notes: unknown[] }).notes;
    expect(notes).toHaveLength(100); // the newest row is outside the listing window
  });
});
