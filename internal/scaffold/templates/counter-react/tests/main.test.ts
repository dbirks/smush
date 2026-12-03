import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import Counter from '../src/main.tsx';
import { bootReact, fixture, methods, propsOf, settle } from './harness.ts';

/** Key/value answers backed by a Map, so tests can see what was persisted. */
function fakeStorage(initial: Record<string, unknown>): { store: Map<string, unknown>; fakes: Record<string, Fake> } {
  const store = new Map<string, unknown>(Object.entries(initial));
  return {
    store,
    fakes: {
      'storage.get': ({ key }) => ({ found: store.has(String(key)), value: store.get(String(key)) ?? null }),
      'storage.set': ({ key, value }) => {
        store.set(String(key), value);
        return { applied: true };
      },
    },
  };
}

describe('counter-react example', () => {
  it('mounts through the react entry path and restores the persisted count', async () => {
    const data = fixture<{ initialCount: number }>();
    const storage = fakeStorage({ count: data.initialCount });
    const host = await bootReact(Counter, { fakes: storage.fakes });
    try {
      expect(host.tree()?.root.type).toBe('Screen');
      expect(host.tree()?.root.props['title']).toBe('Counter');
      expect(propsOf(host, 'count')['text']).toBe(String(data.initialCount));
      expect(propsOf(host, 'increment')['label']).toBe('Increment');
    } finally {
      host.dispose();
    }
  });

  it('tapping increment writes storage and re-commits the tree', async () => {
    const storage = fakeStorage({});
    const host = await bootReact(Counter, { fakes: storage.fakes });
    try {
      expect(propsOf(host, 'count')['text']).toBe('0');
      host.tap('increment');
      await settle();
      expect(propsOf(host, 'count')['text']).toBe('1');
      expect(storage.store.get('count')).toBe(1);
      host.tap('increment');
      await settle();
      expect(propsOf(host, 'count')['text']).toBe('2');
      expect(storage.store.get('count')).toBe(2);
    } finally {
      host.dispose();
    }
  });

  it('ignores a second tap that arrives before the tree is re-committed', async () => {
    const storage = fakeStorage({});
    const host = await bootReact(Counter, { fakes: storage.fakes });
    try {
      host.tap('increment');
      host.tap('increment');
      await settle();
      await settle();
      expect(propsOf(host, 'count')['text']).toBe('1');
      expect(methods(host).filter(method => method === 'storage.set')).toHaveLength(1);
    } finally {
      host.dispose();
    }
  });
});
