/**
 * AC-26 / P-17: examples/counter-react must satisfy the shared Counter contract — the same behaviour
 * `examples/counter` is held to, through the same mock host and bridge (see
 * `packages/testing/src/contracts/counter.ts`). Mounted on the react entry path, exactly as a native
 * host mounts it. Mock evidence only (SDK-07), never hardware.
 */
import { counterContract } from '@smush/testing/contracts/counter';
import type { CounterHarness } from '@smush/testing/contracts/counter';
import type { Fake } from '@smush/testing';
import Counter from '../src/main.tsx';
import { bootReact, settle } from './harness.ts';
import type { Host } from './harness.ts';

/** Key/value answers backed by one Map, so a restart reads back what the app wrote. */
function storageFakes(store: Map<string, unknown>): Record<string, Fake> {
  return {
    'storage.get': ({ key }) => ({ found: store.has(String(key)), value: store.get(String(key)) ?? null }),
    'storage.set': ({ key, value }) => {
      store.set(String(key), value);
      return { applied: true };
    },
  };
}

/** A cold start of the react entry over the caller's storage. */
function mount(store: Map<string, unknown>): Promise<Host> {
  return bootReact(Counter, { fakes: storageFakes(store) });
}

counterContract(async (): Promise<CounterHarness> => {
  const store = new Map<string, unknown>();
  let host = await mount(store);
  return {
    get host() {
      return host;
    },
    settle,
    async restart() {
      host.dispose();
      host = await mount(store);
    },
  };
});
