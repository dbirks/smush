import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import Launcher from '../src/main.tsx';
import { bootReact, fixture, methods, propsOf, settle } from './harness.ts';

interface LauncherFixture {
  installed: Array<{ appId: string; name: string; generation: number }>;
  openResult: { opened: boolean };
}

describe('launcher example', () => {
  it('lists one button per installed app', async () => {
    const data = fixture<LauncherFixture>();
    const host = await bootReact(Launcher, { fakes: { 'apps.listInstalled': () => data.installed } });
    try {
      expect(host.tree()?.root.props['title']).toBe('Apps');
      expect(propsOf(host, 'status')['text']).toBe(`${String(data.installed.length)} apps`);
      for (const app of data.installed) {
        expect(propsOf(host, `open-${app.appId}`)['label']).toBe(app.name);
      }
    } finally {
      host.dispose();
    }
  });

  it('tapping a row opens that app through the host', async () => {
    const data = fixture<LauncherFixture>();
    const opened: Array<Record<string, unknown>> = [];
    const fake: Fake = args => {
      opened.push(args);
      return data.openResult;
    };
    const host = await bootReact(Launcher, { fakes: { 'apps.listInstalled': () => data.installed, 'navigation.openApp': fake } });
    try {
      host.tap('open-dev.smush.example.counter');
      await settle();
      expect(opened).toEqual([{ appId: 'dev.smush.example.counter' }]);
      expect(host.find('failure')).toBeUndefined();
    } finally {
      host.dispose();
    }
  });

  it('reports the code when the host refuses to open an app', async () => {
    const data = fixture<LauncherFixture>();
    const host = await bootReact(Launcher, {
      fakes: {
        'apps.listInstalled': () => data.installed,
        'navigation.openApp': () => {
          throw Object.assign(new Error('app not deployed on this device'), { code: 'NOT_FOUND' });
        },
      },
    });
    try {
      host.tap('open-dev.smush.example.hello');
      await settle();
      expect(propsOf(host, 'failure')['text']).toBe('Not opened: NOT_FOUND');
    } finally {
      host.dispose();
    }
  });

  it('shows an empty state instead of a blank list', async () => {
    const host = await bootReact(Launcher, { fakes: { 'apps.listInstalled': () => [] } });
    try {
      expect(propsOf(host, 'status')['text']).toBe('No apps installed');
      expect(methods(host)).toContain('apps.listInstalled');
      expect(host.find('open-dev.smush.example.hello')).toBeUndefined();
    } finally {
      host.dispose();
    }
  });
});
