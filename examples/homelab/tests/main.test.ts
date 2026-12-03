import { describe, expect, it } from 'vitest';
import type { Fake } from '@smush/testing';
import main from '../src/main.ts';
import { bootScript, fixture, methods, propsOf, settle } from './harness.ts';

interface HomelabFixture {
  config: { values: { refreshSeconds: number }; aliases: Record<string, string> };
  connections: Array<{ alias: string; methods: string[]; pathPrefixes: string[] }>;
  connectionResponse: { status: number; headers: Record<string, string>; bodyText: string; truncated: boolean };
}

describe('homelab example', () => {
  it('lists one button per configured alias and shows the refresh setting', async () => {
    const data = fixture<HomelabFixture>();
    const host = await bootScript(main, {
      fakes: {
        'config.get': () => data.config,
        'connections.list': () => data.connections,
        'connections.request': () => data.connectionResponse,
      },
    });
    try {
      expect(host.tree()?.root.props['title']).toBe('Homelab');
      expect(propsOf(host, 'alias-heater')['label']).toBe('heater');
      expect(propsOf(host, 'alias-lamp')['label']).toBe('lamp');
      expect(propsOf(host, 'refresh')['text']).toBe('Refresh: 5s');
      expect(propsOf(host, 'status')['text']).toBe('Tap a device');
    } finally {
      host.dispose();
    }
  });

  it('taps a device → brokered GET /status → status code and body text', async () => {
    const data = fixture<HomelabFixture>();
    const asked: Array<Record<string, unknown>> = [];
    const respond: Fake = args => {
      asked.push(args);
      return data.connectionResponse;
    };
    const host = await bootScript(main, {
      fakes: {
        'config.get': () => data.config,
        'connections.list': () => data.connections,
        'connections.request': respond,
      },
    });
    try {
      host.tap('alias-heater');
      await settle();
      expect(propsOf(host, 'status')['text']).toContain('200 heater');
      expect(propsOf(host, 'status')['text']).toContain('{"on":true');
      expect(asked[0]).toEqual({ alias: 'heater', method: 'GET', path: '/status' });
      // No URL, header or token ever appears in what the app posts (§6.1 message log).
      expect(JSON.stringify(host.messages())).not.toContain('homelab-token');
      expect(JSON.stringify(host.messages())).not.toContain('https://');
    } finally {
      host.dispose();
    }
  });

  it('re-polls on the configured interval using the host timer', async () => {
    const data = fixture<HomelabFixture>();
    const host = await bootScript(main, {
      fakes: {
        'config.get': () => data.config,
        'connections.list': () => data.connections,
        'connections.request': () => ({ ...data.connectionResponse, bodyText: 'second sample' }),
      },
    });
    try {
      host.tap('alias-lamp');
      await settle();
      expect(methods(host).filter(method => method === 'connections.request')).toHaveLength(1);
      host.advance(4999);
      await settle();
      expect(methods(host).filter(method => method === 'connections.request')).toHaveLength(1);
      host.advance(1);
      await settle();
      expect(methods(host).filter(method => method === 'connections.request')).toHaveLength(2);
      expect(propsOf(host, 'status')['text']).toContain('second sample');
    } finally {
      host.dispose();
    }
  });

  it('reports the registry code when the broker denies the request', async () => {
    const data = fixture<HomelabFixture>();
    const host = await bootScript(main, {
      fakes: {
        'config.get': () => data.config,
        'connections.list': () => data.connections,
        'connections.request': () => {
          throw Object.assign(new Error('alias not allowed for this device'), { code: 'DENIED' });
        },
      },
    });
    try {
      host.tap('alias-heater');
      await settle();
      expect(propsOf(host, 'status')['text']).toBe('Not available: DENIED');
    } finally {
      host.dispose();
    }
  });

  it('falls back to the schema default when config is unavailable', async () => {
    const data = fixture<HomelabFixture>();
    const host = await bootScript(main, {
      fakes: {
        'config.get': () => {
          throw Object.assign(new Error('no config yet'), { code: 'NOT_FOUND' });
        },
        'connections.list': () => data.connections,
        'connections.request': () => data.connectionResponse,
      },
    });
    try {
      expect(propsOf(host, 'refresh')['text']).toBe('Refresh: 30s');
    } finally {
      host.dispose();
    }
  });

  it('renders an empty state when no connections are configured', async () => {
    const data = fixture<HomelabFixture>();
    const host = await bootScript(main, {
      fakes: {
        'config.get': () => data.config,
        'connections.list': () => [],
        'connections.request': () => data.connectionResponse,
      },
    });
    try {
      expect(propsOf(host, 'status')['text']).toBe('No connections configured');
      expect(host.find('alias-heater')).toBeUndefined();
    } finally {
      host.dispose();
    }
  });
});
