import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import main from '../src/main.ts';
import { bootScript, fixture, methods, propsOf, settle } from './harness.ts';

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

describe('counter example', () => {
  it('restores the persisted count and renders it', async () => {
    const data = fixture<{ initialCount: number }>();
    const storage = fakeStorage({ count: data.initialCount });
    const host = await bootScript(main, { fakes: storage.fakes });
    try {
      expect(propsOf(host, 'count')['text']).toBe(String(data.initialCount));
      // Same shell as every other example: Screen → centred VStack, testIds intact.
      const root = host.tree()?.root;
      expect(root?.type).toBe('Screen');
      expect(root?.props['title']).toBe('Counter');
      expect(root?.children[0]?.type).toBe('VStack');
      expect(root?.children[0]?.props['alignment']).toBe('center');
      expect(propsOf(host, 'count')['style']).toMatchObject({ fontSize: 'largeTitle' });
    } finally {
      host.dispose();
    }
  });

  it('increments through a press, writes storage, and re-commits the tree', async () => {
    const storage = fakeStorage({});
    const host = await bootScript(main, { fakes: storage.fakes });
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
      expect(methods(host).filter(method => method === 'storage.set')).toHaveLength(2);
    } finally {
      host.dispose();
    }
  });

  it('uses no capability beyond storage.local', async () => {
    const storage = fakeStorage({ count: 7 });
    const host = await bootScript(main, { fakes: storage.fakes });
    try {
      host.tap('increment');
      await settle();
      expect(new Set(methods(host))).toEqual(new Set(['storage.get', 'storage.set']));
    } finally {
      host.dispose();
    }
  });
});
