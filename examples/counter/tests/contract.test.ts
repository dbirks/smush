/**
 * AC-26 / P-17: examples/counter must satisfy the shared Counter contract — the same behaviour
 * `examples/counter-react` is held to, through the same mock host and bridge (see
 * `packages/testing/src/contracts/counter.ts`). Mock evidence only (SDK-07), never hardware.
 */
import { counterContract } from '@smush/testing/contracts/counter';
import type { CounterHarness } from '@smush/testing/contracts/counter';
import type { Fake } from '@smush/testing';
import main from '../src/main.ts';
import { bootScript, settle } from './harness.ts';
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

/** A cold start of the script entry over the caller's storage. */
function mount(store: Map<string, unknown>): Promise<Host> {
  return bootScript(main, { fakes: storageFakes(store) });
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
