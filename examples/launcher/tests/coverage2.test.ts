/**
 * Extra launcher coverage (EX-01): the paths `tests/main.test.ts` does not walk —
 * navigating between two different apps in one session, recovering after a failed
 * open, the order of the committed rows, and the EmptyState node itself.
 * Everything is asserted against the committed UI tree. Mock evidence only.
 */
import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import Launcher from '../src/main.tsx';
import { bootReact, fixture, propsOf, settle, textOf, type Host } from './harness.ts';

interface LauncherFixture {
  installed: Array<{ appId: string; name: string; generation: number }>;
  openResult: { opened: boolean };
}

/** Fake `navigation.openApp` that records the app ids it was asked to open. */
function openRecorder(results: Record<string, { code?: string; opened?: boolean }> = {}): {
  fake: Fake;
  opened: string[];
} {
  const opened: string[] = [];
  return {
    opened,
    fake: args => {
      const appId = String(args['appId']);
      opened.push(appId);
      const outcome = results[appId] ?? {};
      if (outcome.code !== undefined) {
        throw Object.assign(new Error(`refused ${appId}`), { code: outcome.code });
      }
      return { opened: outcome.opened ?? true };
    },
  };
}

function childTypes(host: Host): string[] {
  const body = host.tree()?.root.children[0];
  return (body?.children ?? []).map(child => child.type);
}

describe('launcher example (coverage 2)', () => {
  it('opens two different apps from one session, in tap order', async () => {
    const data = fixture<LauncherFixture>();
    const opener = openRecorder();
    const host = await bootReact(Launcher, {
      fakes: { 'apps.listInstalled': () => data.installed, 'navigation.openApp': opener.fake },
    });
    try {
      const hello = data.installed[0];
      const counter = data.installed[1];
      expect(hello).toBeDefined();
      expect(counter).toBeDefined();

      host.tap(`open-${hello?.appId}`);
      await settle();
      expect(opener.opened).toEqual([hello?.appId]);
      expect(host.find('failure')).toBeUndefined();

      host.tap(`open-${counter?.appId}`);
      await settle();
      // Both presses reached the host; the second one is not swallowed.
      expect(opener.opened).toEqual([hello?.appId, counter?.appId]);
      expect(host.find('failure')).toBeUndefined();
      // The list itself is untouched: one button per app, labels unchanged.
      expect(propsOf(host, `open-${hello?.appId}`)['label']).toBe(hello?.name);
      expect(propsOf(host, `open-${counter?.appId}`)['label']).toBe(counter?.name);
      expect(propsOf(host, 'status')['text']).toBe(`${String(data.installed.length)} apps`);
    } finally {
      host.dispose();
    }
  });

  it('clears an earlier failure once a later app opens', async () => {
    const data = fixture<LauncherFixture>();
    const hello = data.installed[0];
    const counter = data.installed[1];
    const opener = openRecorder({ [String(hello?.appId)]: { code: 'DENIED' } });
    const host = await bootReact(Launcher, {
      fakes: { 'apps.listInstalled': () => data.installed, 'navigation.openApp': opener.fake },
    });
    try {
      host.tap(`open-${hello?.appId}`);
      await settle();
      expect(textOf(host, 'failure')).toBe('Not opened: DENIED');

      host.tap(`open-${counter?.appId}`);
      await settle();
      // The old error line is gone rather than left behind under a working list.
      expect(host.find('failure')).toBeUndefined();
      expect(opener.opened).toEqual([hello?.appId, counter?.appId]);
      expect(childTypes(host)).toEqual(['Text', 'Button', 'Button', 'Button']);
    } finally {
      host.dispose();
    }
  });

  it('renders the installed apps as buttons in list order under the status line', async () => {
    const data = fixture<LauncherFixture>();
    const host = await bootReact(Launcher, { fakes: { 'apps.listInstalled': () => data.installed } });
    try {
      expect(host.tree()?.root.type).toBe('Screen');
      expect(host.tree()?.root.props['title']).toBe('Apps');
      expect(childTypes(host)).toEqual(['Text', 'Button', 'Button', 'Button']);
      const labels = data.installed.map(app => propsOf(host, `open-${app.appId}`)['label']);
      expect(labels).toEqual(data.installed.map(app => app.name));
      // No navigation happens on its own: listing is read-only.
      expect(host.messages().some(message => (message['request'] as { method?: string } | undefined)?.method === 'navigation.openApp')).toBe(false);
    } finally {
      host.dispose();
    }
  });

  it('keeps the EmptyState node and the status line when nothing is installed', async () => {
    const host = await bootReact(Launcher, { fakes: { 'apps.listInstalled': () => [] } });
    try {
      expect(textOf(host, 'status')).toBe('No apps installed');
      const body = host.tree()?.root.children[0];
      const empty = (body?.children ?? []).find(child => child.type === 'EmptyState');
      expect(empty?.props['title']).toBe('Nothing installed');
      expect(empty?.props['message']).toBe('Deploy an app first.');
      expect(childTypes(host)).toEqual(['Text', 'EmptyState']);
    } finally {
      host.dispose();
    }
  });

  it('surfaces a non-registry rejection as INTERNAL instead of an empty list', async () => {
    const host = await bootReact(Launcher, {
      fakes: {
        'apps.listInstalled': () => {
          // A host bug (not a registry code) must still be visible on screen.
          throw new Error('broker exploded');
        },
      },
    });
    try {
      expect(textOf(host, 'status')).toBe('Not loaded: INTERNAL');
      // A failed load is not an empty device, but the list still cannot render rows:
      // the app falls back to the EmptyState node under the error line.
      expect(childTypes(host)).toEqual(['Text', 'EmptyState']);
      expect(host.find('open-dev.smush.example.hello')).toBeUndefined();
    } finally {
      host.dispose();
    }
  });
});
