import { describe, expect, it } from 'vitest';
import { handle } from '../backend/handler.ts';
import type { BackendContext } from '@smush/server';
import { fixture } from './harness.ts';

/** The sandbox store, as a Map — same contract ctx.db has in the WASM host. */
function memoryContext(seed: Record<string, unknown> = {}): { ctx: BackendContext; store: Map<string, unknown>; logs: string[] } {
  const store = new Map<string, unknown>(Object.entries(seed));
  const logs: string[] = [];
  const ctx: BackendContext = {
    appId: 'dev.smush.example.backend-demo',
    deviceId: 'device-mock',
    generation: 1,
    log: (level, message) => logs.push(`${level} ${message}`),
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
        return [...store.keys()].filter(key => key.startsWith(prefix)).slice(0, limit);
      },
    },
  };
  return { ctx, store, logs };
}

const request = (method: string, path: string, body?: unknown) => ({ method, path, headers: {}, requestId: 'req-1', ...(body === undefined ? {} : { body }) });

describe('backend handler', () => {
  it('assigns deterministic ids from a stored counter', async () => {
    const data = fixture<{ seed: { seq: number }; expected: { createdId: string } }>();
    const { ctx, store } = memoryContext();
    const first = await handle(request('POST', '/notes', { text: 'First' }), ctx);
    expect(first.status).toBe(200);
    expect(first.body).toEqual({ id: data.expected.createdId });
    const second = await handle(request('POST', '/notes', { text: 'Second' }), ctx);
    expect(second.body).toEqual({ id: 'note-0002' });
    expect(store.get('seq')).toBe(2);
    expect(store.get('note-0001')).toEqual({ id: 'note-0001', text: 'First' });
  });

  it('is deterministic: the same writes over the same store give the same ids', async () => {
    const texts = ['a', 'b', 'c'];
    const run = async () => {
      const { ctx } = memoryContext();
      const ids: string[] = [];
      for (const text of texts) {
        const response = await handle(request('POST', '/notes', { text }), ctx);
        ids.push(String((response.body as { id: string }).id));
      }
      return ids;
    };
    expect(await run()).toEqual(await run());
  });

  it('lists what was created, in key order', async () => {
    const { ctx } = memoryContext();
    await handle(request('POST', '/notes', { text: 'One' }), ctx);
    await handle(request('POST', '/notes', { text: 'Two' }), ctx);
    const response = await handle(request('GET', '/notes'), ctx);
    expect(response.status).toBe(200);
    expect(response.body).toEqual({ notes: [{ id: 'note-0001', text: 'One' }, { id: 'note-0002', text: 'Two' }] });
  });

  it('answers 400 without text and 404 on unknown routes', async () => {
    const { ctx } = memoryContext();
    expect((await handle(request('POST', '/notes', { text: '   ' }), ctx)).status).toBe(400);
    expect((await handle(request('GET', '/nope'), ctx)).status).toBe(404);
    expect((await handle(request('DELETE', '/notes'), ctx)).status).toBe(404);
  });

  it('logs what it did through the sandbox logger', async () => {
    const { ctx, logs } = memoryContext();
    await handle(request('POST', '/notes', { text: 'Logged' }), ctx);
    expect(logs).toContain('info created note-0001');
    void ctx;
  });

  it('honours a seeded counter (fixture data)', async () => {
    const data = fixture<{ seed: { seq: number } }>();
    const { ctx } = memoryContext({ seq: data.seed.seq });
    const response = await handle(request('POST', '/notes', { text: 'Seeded' }), ctx);
    expect(response.body).toEqual({ id: 'note-0001' });
  });
});
