/**
 * Extra counter-react coverage (EX-01, SDK-02, AC-26): the parity example through the react
 * entry. `tests/main.test.ts` walks the happy path and the double-tap guard; `tests/contract.test.ts`
 * runs the shared Counter contract. Left untested were the two error copies the component renders,
 * and the restart over one shared @smush/testing storage fake. Asserted from the committed UI
 * tree. Mock evidence only.
 */
import { describe, expect, it } from 'vitest';
import { storageFakes } from '@smush/testing';
import type { Fake } from '@smush/testing';
import Counter from '../src/main.tsx';
import { bootReact, methods, propsOf, settle, textOf, type Host } from './harness.ts';

/** One storage fake instance, reused across boots, so a restart really reads the same bytes. */
function sharedStorage(initial: Record<string, unknown> = {}): { fakes: Record<string, Fake>; store: Map<string, unknown> } {
  const fake = storageFakes();
  for (const [key, value] of Object.entries(initial)) fake.state.values.set(key, value);
  return { fakes: fake.fakes, store: fake.state.values };
}

function childTypes(host: Host): string[] {
  return (host.tree()?.root.children ?? []).flatMap(stack => stack.children.map(child => child.type));
}

describe('counter-react example (coverage 2)', () => {
  it('survives a simulated restart over the same storage fake', async () => {
    const store = sharedStorage({ count: 10 });

    const first: Host = await bootReact(Counter, { fakes: store.fakes });
    try {
      expect(textOf(first, 'count')).toBe('10');
      first.tap('increment');
      await settle();
      expect(textOf(first, 'count')).toBe('11');
      expect(store.store.get('count')).toBe(11);
      expect(first.find('status')).toBeUndefined(); // no error line while things work
    } finally {
      first.dispose();
    }

    // A new runtime instance, the same storage: what watch restore looks like in a mock.
    const second: Host = await bootReact(Counter, { fakes: store.fakes });
    try {
      expect(textOf(second, 'count')).toBe('11');
      // The restored value is on screen before the first press, and the button is live again.
      expect(propsOf(second, 'increment')['disabled']).toBe(false);
      second.tap('increment');
      await settle();
      expect(textOf(second, 'count')).toBe('12');
      expect(store.store.get('count')).toBe(12);
      const calls = methods(second);
      expect(calls.indexOf('storage.get')).toBeGreaterThanOrEqual(0);
      expect(calls.indexOf('storage.get')).toBeLessThan(calls.indexOf('storage.set'));
    } finally {
      second.dispose();
    }
  });

  it('shows a placeholder, not zero, until the stored count arrives', async () => {
    const store = sharedStorage({ count: 42 });
    let release: ((value: { found: boolean; value: unknown }) => void) | undefined;
    const host = await bootReact(Counter, {
      fakes: {
        ...store.fakes,
        'storage.get': () => new Promise<{ found: boolean; value: unknown }>(resolve => {
          release = resolve;
        }),
      },
    });
    try {
      // The first commit is the loading screen; a slow host must not read as "0".
      expect(textOf(host, 'count')).toBe('…');
      expect(propsOf(host, 'increment')['disabled']).toBe(true);
      release?.({ found: true, value: 42 });
      await settle(6);
      expect(textOf(host, 'count')).toBe('42');
      expect(propsOf(host, 'increment')['disabled']).toBe(false);
    } finally {
      host.dispose();
    }
  });

  it('renders “Not loaded: CODE” and still allows a retry when the read is refused', async () => {
    const host = await bootReact(Counter, {
      fakes: {
        'storage.get': () => {
          throw Object.assign(new Error('storage is off for this app'), { code: 'DENIED' });
        },
      },
    });
    try {
      expect(textOf(host, 'status')).toBe('Not loaded: DENIED');
      // The counter starts from zero rather than freezing, and the error line is its own node.
      expect(textOf(host, 'count')).toBe('0');
      expect(propsOf(host, 'status')['style']).toMatchObject({ fontSize: 'caption', color: 'danger' });
      expect(childTypes(host)).toEqual(['Text', 'Button', 'Text']);

      // A later press writes normally: the failure was the read, not the button.
      host.tap('increment');
      await settle();
      expect(textOf(host, 'count')).toBe('1');
      expect(textOf(host, 'status')).toBe('Not loaded: DENIED'); // the old line is not rewritten by a success
    } finally {
      host.dispose();
    }
  });

  it('keeps the shown count and says “Not saved: QUOTA” when the write is refused', async () => {
    const store = storageFakes({ quotaBytes: 4 });
    store.state.values.set('count', 99999); // already over the tiny quota
    const host = await bootReact(Counter, { fakes: store.fakes });
    try {
      expect(textOf(host, 'count')).toBe('99999');
      host.tap('increment');
      await settle(6);
      expect(textOf(host, 'status')).toBe('Not saved: QUOTA');
      expect(textOf(host, 'count')).toBe('99999');
      expect(store.state.values.get('count')).toBe(99999);
      // Still pressable: the user can retry once the host frees space.
      expect(propsOf(host, 'increment')['disabled']).toBe(false);
    } finally {
      host.dispose();
    }
  });
});
