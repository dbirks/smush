import { useCallback, useEffect, useRef, useState } from 'react';
import type { ReactElement } from 'react';
import { Button, Screen, Text, VStack } from '@smush/react';
import { storage } from '@smush/sdk';

/**
 * Counter in the React model (EX-01, SDK-02, AC-26): the same behaviour as
 * `examples/counter` — same `testId`s, same `storage.local` key — written with
 * `useState`. A ref guard, not the `disabled` prop, prevents a double submit:
 * the committed tree the host taps still points at the previous closure.
 */
export default function Counter(): ReactElement {
  const [count, setCount] = useState<number | undefined>(undefined);
  const [error, setError] = useState('');
  const busy = useRef(false);

  useEffect(() => {
    void storage
      .get<number>('count')
      .then(value => setCount(value ?? 0))
      .catch((err: unknown) => {
        setError(`Not loaded: ${code(err)}`);
        setCount(0);
      });
  }, []);

  const increment = useCallback(async () => {
    if (busy.current) return;
    busy.current = true;
    try {
      const next = (count ?? 0) + 1;
      await storage.set('count', next);
      setCount(next);
    } catch (err: unknown) {
      setError(`Not saved: ${code(err)}`);
    } finally {
      busy.current = false;
    }
  }, [count]);

  return (
    <Screen title="Counter">
      <VStack spacing={12} alignment="center">
        <Text testId="count" style={{ fontSize: 'title' }}>
          {count === undefined ? '…' : String(count)}
        </Text>
        <Button testId="increment" label="Increment" disabled={count === undefined} onPress={() => { void increment(); }} />
        {error === '' ? null : <Text testId="status" style={{ fontSize: 'caption', color: 'danger' }}>{error}</Text>}
      </VStack>
    </Screen>
  );
}

/** Registry error codes surface as `Not saved: CODE` (SDK-04). */
function code(err: unknown): string {
  return typeof err === 'object' && err !== null && 'code' in err ? String((err as { code: unknown }).code) : 'INTERNAL';
}
