import { describe, expect, it } from 'vitest';
import type { BackendContext } from '@smush/server';
import type { Fake } from '@smush/testing';
import main from '../src/main.ts';
import { handle } from '../backend/handler.ts';
import { bootScript, methods, propsOf, settle, type } from './harness.ts';

/**
 * The mock host's `backend.request` answer runs the real handler against an
 * in-memory sandbox store, so UI and backend are exercised over one bridge.
 */
function backendOverHandler(seed: Record<string, unknown> = {}): {
  fakes: Record<string, Fake>;
  store: Map<string, unknown>;
  calls: Array<Record<string, unknown>>;
} {
  const store = new Map<string, unknown>(Object.entries(seed));
  const calls: Array<Record<string, unknown>> = [];
  const ctx: BackendContext = {
    appId: 'dev.smush.example.backend-demo',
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
        return [...store.keys()].filter(key => key.startsWith(prefix)).slice(0, limit);
      },
    },
  };
  return {
    store,
    calls,
    fakes: {
      'backend.request': async args => {
        calls.push(args);
        const response = await handle(
          {
            method: String(args['method']),
            path: String(args['path']),
            headers: {},
            requestId: 'ui-request',
            ...(args['body'] === undefined ? {} : { body: args['body'] }),
          },
          ctx,
        );
        return { status: response.status, headers: response.headers ?? {}, body: response.body ?? null };
      },
    },
  };
}

describe('backend-demo example', () => {
  it('loads the empty list from the backend on start', async () => {
    const backend = backendOverHandler();
    const host = await bootScript(main, { fakes: backend.fakes });
    try {
      expect(host.tree()?.root.props['title']).toBe('Notes');
      expect(propsOf(host, 'status')['text']).toBe('0 notes');
      expect(backend.calls[0]).toMatchObject({ method: 'GET', path: '/notes' });
    } finally {
      host.dispose();
    }
  });

  it('types, taps Add note, stores through the backend, and re-renders the list', async () => {
    const backend = backendOverHandler();
    const host = await bootScript(main, { fakes: backend.fakes });
    try {
      type(host, 'text', 'Buy more watch bands');
      host.tap('add');
      await settle(6);
      expect(propsOf(host, 'status')['text']).toBe('Saved note-0001');
      expect(propsOf(host, 'note-0')['text']).toBe('Buy more watch bands');
      expect(backend.store.get('note-0001')).toEqual({ id: 'note-0001', text: 'Buy more watch bands' });
      expect(backend.store.get('seq')).toBe(1);
      expect(methods(host).filter(method => method === 'backend.request')).toHaveLength(3);
      // The text input is cleared after a successful save.
      expect(propsOf(host, 'text')['value']).toBe('');

      type(host, 'text', 'Second note');
      host.tap('add');
      await settle(6);
      expect(propsOf(host, 'note-1')['text']).toBe('Second note');
      expect(propsOf(host, 'status')['text']).toBe('Saved note-0002');
      expect(backend.store.get('seq')).toBe(2);
    } finally {
      host.dispose();
    }
  });

  it('refuses to post an empty note', async () => {
    const backend = backendOverHandler();
    const host = await bootScript(main, { fakes: backend.fakes });
    try {
      host.tap('add');
      await settle();
      expect(propsOf(host, 'status')['text']).toBe('Type something first');
      expect(backend.calls.filter(call => call['method'] === 'POST')).toHaveLength(0);
    } finally {
      host.dispose();
    }
  });

  it('shows the registry code when the backend call fails', async () => {
    const host = await bootScript(main, {
      fakes: {
        'backend.request': () => {
          // UNAVAILABLE is one of the codes the registry declares for backend.request.
          throw Object.assign(new Error('backend not deployed'), { code: 'UNAVAILABLE' });
        },
      },
    });
    try {
      expect(propsOf(host, 'status')['text']).toBe('Not loaded: UNAVAILABLE');
    } finally {
      host.dispose();
    }
  });

  it('renders the backend HTTP status when it is not a success', async () => {
    const host = await bootScript(main, {
      fakes: {
        'backend.request': () => ({ status: 503, headers: { 'content-type': 'application/json' }, body: { error: 'warm-up' } }),
      },
    });
    try {
      expect(propsOf(host, 'status')['text']).toBe('Backend said 503');
    } finally {
      host.dispose();
    }
  });
});
