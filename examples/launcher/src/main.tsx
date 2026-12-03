import { useEffect, useState } from 'react';
import { Button, EmptyState, Screen, Text, VStack } from '@smush/react';
import { apps, navigation } from '@smush/sdk';
import type { ReactElement } from 'react';

interface InstalledApp {
  appId: string;
  name: string;
  generation: number;
}

/**
 * Launcher (EX-01): an app that may list and open other apps. This is a UI
 * affordance only — the native recovery menu is always available from the host
 * OS and no app, including this one, can hide or replace it.
 */
export default function Launcher(): ReactElement {
  const [items, setItems] = useState<InstalledApp[]>([]);
  const [status, setStatus] = useState('Loading');
  const [openFailure, setOpenFailure] = useState('');

  useEffect(() => {
    void apps
      .listInstalled()
      .then(rows => {
        setItems(rows);
        setStatus(rows.length === 0 ? 'No apps installed' : `${String(rows.length)} apps`);
      })
      .catch((err: unknown) => setStatus(`Not loaded: ${codeOf(err)}`));
  }, []);

  async function open(appId: string): Promise<void> {
    setOpenFailure('');
    try {
      await navigation.openApp(appId);
    } catch (err: unknown) {
      setOpenFailure(`Not opened: ${codeOf(err)}`);
    }
  }

  return (
    <Screen title="Apps">
      <VStack spacing={12}>
        <Text testId="status" style={{ fontSize: 'caption', color: 'textSecondary' }}>
          {status}
        </Text>
        {items.map(app => (
          <Button
            key={app.appId}
            testId={`open-${app.appId}`}
            label={app.name}
            onPress={() => {
              void open(app.appId);
            }}
          />
        ))}
        {openFailure === '' ? null : <Text testId="failure">{openFailure}</Text>}
        {items.length === 0 && status !== 'Loading' ? <EmptyState title="Nothing installed" message="Deploy an app first." /> : null}
      </VStack>
    </Screen>
  );
}

/** Registry error codes surface as `…: CODE` (SDK-04). */
function codeOf(err: unknown): string {
  return typeof err === 'object' && err !== null && 'code' in err ? String((err as { code: unknown }).code) : 'INTERNAL';
}
