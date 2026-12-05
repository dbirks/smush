/**
 * Extra counter coverage (EX-01, SDK-02): what `tests/main.test.ts` does not walk —
 * a simulated restart over one shared @smush/testing storage fake, the failure paths
 * of the two storage calls, and the fact that the app only ever reads/writes `count`.
 * Asserted against the committed UI tree. Mock evidence only.
 */
import { describe, expect, it } from 'vitest';
import { storageFakes } from '@smush/testing';
import type { Fake } from '@smush/testing';
import main from '../src/main.ts';
import { bootScript, fixture, methods, propsOf, settle, type Host } from './harness.ts';

/** One storage fake reused across boots, so a restart really sees the same bytes. */
function sharedStorage(initial: Record<string, unknown> = {}): { fakes: Record<string, Fake>; store: Map<string, unknown> } {
  const fake = storageFakes();
  for (const [key, value] of Object.entries(initial)) fake.state.values.set(key, value);
  return { fakes: fake.fakes, store: fake.state.values };
}

function childTypes(host: Host): string[] {
  return (host.tree()?.root.children ?? []).map(child => child.type);
}

function texts(host: Host): string[] {
  const out: string[] = [];
  const walk = (node: NonNullable<ReturnType<Host['tree']>>['root']): void => {
    if (node.type === 'Text') out.push(String(node.props['text'] ?? ''));
    for (const child of node.children) walk(child);
  };
  const tree = host.tree();
  if (tree !== undefined) walk(tree.root);
  return out;
}

describe('counter example (coverage 2)', () => {
  it('survives a simulated restart: a new guest instance reads the same storage fake', async () => {
    const store = sharedStorage({ count: 4 });

    const first: Host = await bootScript(main, { fakes: store.fakes });
    try {
      expect(propsOf(first, 'count')['text']).toBe('4');
      first.tap('increment');
      await settle();
      expect(propsOf(first, 'count')['text']).toBe('5');
      expect(store.store.get('count')).toBe(5);
      // The restarted value must not come from the fixture or from a fresh zero.
      expect(store.store.get('count')).not.toBe(fixture<{ initialCount: number }>().initialCount);
      expect(store.store.get('count')).not.toBe(0);
    } finally {
      first.dispose();
    }

    // Same storage, brand-new runtime instance: this is what a watch restore looks like.
    const second: Host = await bootScript(main, { fakes: store.fakes });
    try {
      expect(propsOf(second, 'count')['text']).toBe('5');
      expect(second.tree()?.root.props['title']).toBe('Counter');
      expect(childTypes(second)).toEqual(['VStack']);
      second.tap('increment');
      await settle();
      expect(propsOf(second, 'count')['text']).toBe('6');
      expect(store.store.get('count')).toBe(6);
      // The fresh instance read the value before it ever wrote one.
      const calls = methods(second);
      expect(calls.indexOf('storage.get')).toBeLessThan(calls.indexOf('storage.set'));
    } finally {
      second.dispose();
    }
  });

  it('starts from zero when the storage fake has no count key at all', async () => {
    const store = sharedStorage();
    const host = await bootScript(main, { fakes: store.fakes });
    try {
      expect(propsOf(host, 'count')['text']).toBe('0');
      expect(store.store.size).toBe(0); // nothing is persisted before the first press
      host.tap('increment');
      await settle();
      expect(store.store.get('count')).toBe(1);
      expect(texts(host)).toEqual(['1']);
    } finally {
      host.dispose();
    }
  });

  it('keeps the shown count when a storage write is refused (QUOTA)', async () => {
    const store = storageFakes({ quotaBytes: 4 });
    store.state.values.set('count', 12345); // already over the tiny quota
    const host = await bootScript(main, { fakes: store.fakes });
    try {
      expect(propsOf(host, 'count')['text']).toBe('12345');
      host.tap('increment');
      await settle(6);
      // The write failed, so the on-screen number and the stored value stay in agreement.
      expect(propsOf(host, 'count')['text']).toBe('12345');
      expect(store.state.values.get('count')).toBe(12345);
      expect(store.state.usedBytes()).toBeGreaterThan(4);
    } finally {
      host.dispose();
    }
  });

  it('posts a fatal instead of a half-rendered screen when the first read is refused', async () => {
    // The script entry reads storage before it renders anything, so a DENIED read
    // leaves the app un-mounted; what must not happen is a counter that looks fine.
    const writes: unknown[] = [];
    const host = await bootScript(main, {
      fakes: {
        'storage.get': () => {
          throw Object.assign(new Error('storage is off for this app'), { code: 'DENIED' });
        },
        'storage.set': args => {
          writes.push(args);
          return { applied: true };
        },
      },
    });
    try {
      expect(host.tree()).toBeUndefined();
      const fatal = host.messages().filter(message => message['type'] === 'fatal');
      expect(fatal).toHaveLength(1);
      expect(String(fatal[0]?.['message'])).toContain('storage is off for this app');
      expect(writes).toEqual([]);
    } finally {
      host.dispose();
    }
  });

  it('uses the count key only, on both sides of the bridge', async () => {
    const store = sharedStorage({ count: 1, 'other-key': 'untouched' });
    const host = await bootScript(main, { fakes: store.fakes });
    try {
      host.tap('increment');
      await settle();
      expect(new Set(methods(host))).toEqual(new Set(['storage.get', 'storage.set']));
      expect([...store.store.keys()].sort()).toEqual(['count', 'other-key']);
      expect(store.store.get('other-key')).toBe('untouched');
      expect(store.store.get('count')).toBe(2);
    } finally {
      host.dispose();
    }
  });
});
