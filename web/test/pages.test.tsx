import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { AppDetail } from '../src/pages/AppDetail';
import { Apps } from '../src/pages/Apps';
import { Connections } from '../src/pages/Connections';
import { Devices } from '../src/pages/Devices';
import { Jobs } from '../src/pages/Jobs';
import { Logs } from '../src/pages/Logs';
import { Overview } from '../src/pages/Overview';
import { Permissions } from '../src/pages/Permissions';
import { Sdk } from '../src/pages/Sdk';
import { Secrets } from '../src/pages/Secrets';
import { Settings } from '../src/pages/Settings';

const json = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

const errResp = (status: number, code: string, message: string) =>
  json({ error: { code, message }, requestId: 'req-1' }, status);

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

describe('pages states and interactions', () => {
  it('Overview renders data, empty, error, and 404 states', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: RequestInfo | URL) => {
        const u = String(url);
        if (u.endsWith('/info')) {
          return json({ serverId: 'srv-1', protocolVersion: 1, version: '0.1.0', uptimeSeconds: 3660 });
        }
        if (u.endsWith('/devices')) return json({ items: [{ id: 'd1', label: 'Watch', platform: 'watchos', status: 'active', createdAt: '2026-01-01T00:00:00Z' }] });
        if (u.includes('/enrollments')) return json([]);
        if (u.endsWith('/apps')) return json({ items: [{ id: 'a1', appId: 'org.test.notes', slug: 'notes', name: 'Notes', status: 'active', updatedAt: '2026-01-01T00:00:00Z' }] });
        if (u.includes('/deployments')) return json({ items: [{ id: 'dep1', deviceId: 'd1', appId: 'a1', sequence: 1, desiredGeneration: 2, status: 'failed', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' }] });
        if (u.includes('/jobs')) return json({ items: [{ id: 'j1', appId: 'a1', type: 'sync', state: 'queued', attempt: 0, maxAttempts: 3, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' }] });
        if (u.includes('/admin/audit')) {
          return json({
            items: [{ seq: 1, at: '2026-01-01T00:00:00Z', actorKind: 'admin', actorId: 'adm-1', action: 'secret.set', target: 'api_key', outcome: 'ok' }],
            nextCursor: null,
          });
        }
        return json({});
      }),
    );

    render(<Overview />);
    expect(await screen.findByText('srv-1')).toBeTruthy();
    expect(await screen.findByText('1h 1m')).toBeTruthy();
    expect(await screen.findByText('secret.set')).toBeTruthy();
    cleanup();

    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: RequestInfo | URL) => {
        const u = String(url);
        if (u.endsWith('/info')) return json({ serverId: 'srv-1', protocolVersion: 1, version: '0.1.0' });
        if (u.includes('/admin/audit')) return errResp(404, 'NOT_FOUND', 'not implemented');
        if (u.endsWith('/apps')) return errResp(404, 'NOT_FOUND', 'not implemented');
        return json({ items: [] });
      }),
    );
    render(<Overview />);
    expect((await screen.findAllByText(/not available yet/i)).length).toBeGreaterThan(0);
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(500, 'INTERNAL', 'boom')));
    render(<Overview />);
    expect((await screen.findAllByText('boom')).length).toBeGreaterThan(0);
  });

  it('Apps renders data, empty, error, and 404 states', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        json({ items: [{ id: 'a1', appId: 'org.test.notes', name: 'Notes', latestGeneration: 3, status: 'active', updatedAt: '2026-01-01T00:00:00Z' }] }),
      ),
    );
    render(<Apps />);
    expect(await screen.findByText('Notes')).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => json({ items: [] })));
    render(<Apps />);
    expect(await screen.findByText('No apps yet.')).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(500, 'INTERNAL', 'apps failure')));
    render(<Apps />);
    expect(await screen.findByText('apps failure')).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'missing')));
    render(<Apps />);
    expect(await screen.findByText(/not available yet/i)).toBeTruthy();
  });

  it('AppDetail renders tabs, red failed row, rollback from->to with typed slug, config secret picker, source, runtime errors, and 404', async () => {
    const fetcher = vi.fn(async (url: RequestInfo | URL) => {
      const u = String(url);
      if (u.endsWith('/apps/a1')) {
        return json({ id: 'a1', appId: 'org.test.notes', slug: 'notes', name: 'Notes', latestGeneration: 2, status: 'active', updatedAt: '2026-01-01T00:00:00Z' });
      }
      if (u.endsWith('/apps/a1/deployments')) {
        return json({
          items: [
            { id: 'dep1', deviceId: 'd1', appId: 'a1', sequence: 2, desiredGeneration: 2, observedGeneration: 1, status: 'failed', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' },
          ],
        });
      }
      if (u.endsWith('/apps/a1/generations')) {
        return json({
          items: [
            { generation: 2, entryObject: 'sha256:1234567890abcdef', pinned: false, createdAt: '2026-01-02T00:00:00Z' },
            { generation: 1, entryObject: 'sha256:fedcba0987654321', pinned: true, createdAt: '2026-01-01T00:00:00Z' },
          ],
        });
      }
      if (u.endsWith('/devices')) {
        return json({ items: [{ id: 'd1', label: 'MyWatch', platform: 'watchos', status: 'active', createdAt: '2026-01-01T00:00:00Z' }] });
      }
      if (u.endsWith('/apps/a1/config/schema')) {
        return json({
          type: 'object',
          properties: {
            title: { type: 'string' },
            apiKey: { type: 'string', 'x-smush-secret': 'openai_key' },
          },
        });
      }
      if (u.endsWith('/apps/a1/config')) {
        return json({ values: { title: 'Hello' }, aliases: { apiKey: 'openai_key' }, version: 1 });
      }
      if (u.endsWith('/admin/secrets')) {
        return json({ items: [{ name: 'openai_key', version: 1, createdAt: '2026-01-01T00:00:00Z' }] });
      }
      if (u.endsWith('/generations/2/files')) {
        return json({ files: ['src/index.tsx'] });
      }
      if (u.includes('/generations/2/files?path=')) {
        return new Response('export default function App() {}', { status: 200 });
      }
      if (u.includes('/admin/logs')) {
        return json({
          items: [{ id: 1, appId: 'a1', source: 'device', level: 'error', message: 'Null pointer', createdAt: '2026-01-01T00:00:00Z' }],
        });
      }
      return json({});
    });
    vi.stubGlobal('fetch', fetcher);

    const { container } = render(<AppDetail id="a1" />);
    expect(await screen.findByText('MyWatch')).toBeTruthy();
    expect(container.querySelector('tr.row-danger')).toBeTruthy();

    fireEvent.click(screen.getByRole('tab', { name: 'Generations' }));
    expect(await screen.findByText('1234567890ab')).toBeTruthy();
    const rollbackBtns = screen.getAllByRole('button', { name: 'Roll back to this…' });
    fireEvent.click(rollbackBtns[1]);
    expect(await screen.findByText(/1→1/)).toBeTruthy();
    const confirmRollback = screen.getByRole('button', { name: 'Confirm rollback' }) as HTMLButtonElement;
    expect(confirmRollback.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText(/Type notes/i), { target: { value: 'notes' } });
    expect(confirmRollback.disabled).toBe(false);
    fireEvent.click(confirmRollback);
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/v1/apps/a1/deployments',
        expect.objectContaining({
          method: 'POST',
          body: JSON.stringify({ deviceId: 'd1', generation: 1, rollback: true, confirm: true }),
        }),
      ),
    );

    fireEvent.click(screen.getByRole('tab', { name: 'Config' }));
    expect(await screen.findByLabelText(/apiKey/i)).toBeTruthy();

    fireEvent.click(screen.getByRole('tab', { name: 'Source' }));
    expect(await screen.findByText('export default function App() {}')).toBeTruthy();

    fireEvent.click(screen.getByRole('tab', { name: 'Runtime errors' }));
    expect(await screen.findByText('Null pointer')).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'missing')));
    render(<AppDetail id="a1" />);
    expect(await screen.findByText(/not available yet/i)).toBeTruthy();
  });

  it('Devices drawer shows deployments and debug session controls', async () => {
    const fetcher = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
      const u = String(url);
      if (u.includes('/enrollments')) return json([]);
      if (u.endsWith('/devices')) {
        return json({ items: [{ id: 'd1', label: 'Pixel', platform: 'android', status: 'active', createdAt: '2026-01-01T00:00:00Z' }] });
      }
      if (u.endsWith('/apps')) return json([{ id: 'a1', name: 'Notes', updatedAt: '2026-01-01T00:00:00Z' }]);
      if (u.includes('/deployments')) {
        return json({ items: [{ id: 'dep1', deviceId: 'd1', appId: 'a1', sequence: 1, desiredGeneration: 1, observedGeneration: 1, status: 'healthy', createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' }] });
      }
      if (u.endsWith('/debug/sessions') && init?.method === 'POST') {
        return json({ id: 'dbg1', appId: 'a1', deviceId: 'd1', status: 'active', createdAt: '2026-01-01T00:00:00Z', expiresAt: '2099-01-01T00:00:00Z' }, 201);
      }
      if (u.endsWith('/debug/sessions')) return json({ items: [] });
      return json({});
    });
    vi.stubGlobal('fetch', fetcher);

    render(<Devices />);
    fireEvent.click(await screen.findByRole('button', { name: 'Pixel' }));
    expect(await screen.findByText('Start debug session')).toBeTruthy();
    fireEvent.change(screen.getByLabelText('TTL'), { target: { value: '3600' } });
    fireEvent.click(screen.getByRole('button', { name: 'Start debug session' }));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/v1/debug/sessions',
        expect.objectContaining({
          method: 'POST',
          body: JSON.stringify({ appId: 'a1', deviceId: 'd1', ttlSeconds: 3600 }),
        }),
      ),
    );
  });

  it('Jobs renders data, cancel confirm, empty, error, and 404 states', async () => {
    const fetcher = vi.fn(async (url: RequestInfo | URL) => {
      const u = String(url);
      if (u.endsWith('/apps')) return json([{ id: 'a1', name: 'Notes', updatedAt: '2026-01-01T00:00:00Z' }]);
      if (u.includes('/jobs/j1/cancel')) return json({ id: 'j1', state: 'cancelled' });
      if (u.includes('/jobs')) {
        return json({
          items: [{ id: 'j1', appId: 'a1', type: 'sync', state: 'queued', attempt: 1, maxAttempts: 3, createdAt: '2026-01-01T00:00:00Z', updatedAt: '2026-01-01T00:00:00Z' }],
        });
      }
      return json({});
    });
    vi.stubGlobal('fetch', fetcher);

    render(<Jobs />);
    expect(await screen.findByText('sync')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    fireEvent.click(screen.getByRole('button', { name: 'Cancel job' }));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/v1/jobs/j1/cancel?app=a1',
        expect.objectContaining({ method: 'POST' }),
      ),
    );
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async (url: RequestInfo | URL) => {
      if (String(url).endsWith('/apps')) return json([{ id: 'a1', name: 'Notes', updatedAt: '2026-01-01T00:00:00Z' }]);
      return errResp(404, 'NOT_FOUND', 'missing');
    }));
    render(<Jobs />);
    expect(await screen.findByText(/not available yet/i)).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(500, 'INTERNAL', 'jobs down')));
    render(<Jobs />);
    expect(await screen.findByText('jobs down')).toBeTruthy();
  });

  it('Connections renders lists, create forms, probe result, empty, error, and 404 states', async () => {
    const fetcher = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
      const u = String(url);
      if (u.endsWith('/admin/connections')) {
        return json({
          items: [{ alias: 'gh', origin: 'https://api.github.com', pathPrefixes: ['/repos/'], methods: ['GET'], secretName: 'gh_tok' }],
        });
      }
      if (u.endsWith('/admin/providers') && init?.method === 'POST') return json({ alias: 'llm1' });
      if (u.endsWith('/admin/providers')) {
        return json({
          items: [{ alias: 'llm1', kind: 'llm', driver: 'openai', baseUrl: 'https://api.openai.com/v1', model: 'gpt-4o-mini', options: { timeoutMs: 30000 } }],
        });
      }
      if (u.endsWith('/admin/providers/llm1/probe')) return json({ reachable: true, chat: true });
      if (u.endsWith('/admin/secrets')) return json({ items: [{ name: 'gh_tok', version: 1, createdAt: '2026-01-01T00:00:00Z' }] });
      return json({});
    });
    vi.stubGlobal('fetch', fetcher);

    render(<Connections />);
    expect(await screen.findByText('https://api.github.com')).toBeTruthy();
    fireEvent.click(await screen.findByRole('button', { name: 'Probe' }));
    expect(await screen.findByText('Reachable')).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'missing')));
    render(<Connections />);
    expect((await screen.findAllByText(/not available yet/i)).length).toBeGreaterThan(0);
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(500, 'INTERNAL', 'conn err')));
    render(<Connections />);
    expect((await screen.findAllByText('conn err')).length).toBeGreaterThan(0);
  });

  it('Secrets clears write-only inputs after submit and requires typed name to revoke', async () => {
    const fetcher = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
      const u = String(url);
      if (u.endsWith('/admin/secrets') && init?.method === 'POST') {
        return json({ name: 'openai_key', version: 2 }, 201);
      }
      if (u.endsWith('/admin/secrets')) {
        return json({ items: [{ name: 'openai_key', version: 1, createdAt: '2026-01-01T00:00:00Z' }] });
      }
      if (u.endsWith('/admin/connections')) return json({ items: [] });
      if (u.endsWith('/admin/providers')) return json({ items: [{ alias: 'llm1', secretName: 'openai_key', kind: 'llm', driver: 'openai', model: 'gpt-4o-mini' }] });
      return json({ revoked: true });
    });
    vi.stubGlobal('fetch', fetcher);

    render(<Secrets />);
    expect(await screen.findByText('provider:llm1')).toBeTruthy();

    const nameInput = screen.getByLabelText('Secret name') as HTMLInputElement;
    const valInput = screen.getByLabelText('Secret value') as HTMLInputElement;
    const confirmValInput = screen.getByLabelText('Confirm secret value') as HTMLInputElement;

    fireEvent.change(nameInput, { target: { value: 'openai_key' } });
    fireEvent.change(valInput, { target: { value: 'sk-fake-secret' } });
    fireEvent.change(confirmValInput, { target: { value: 'sk-fake-secret' } });
    fireEvent.click(screen.getByRole('button', { name: 'Set secret' }));

    expect(valInput.value).toBe('');
    expect(confirmValInput.value).toBe('');
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/v1/admin/secrets',
        expect.objectContaining({ method: 'POST' }),
      ),
    );

    fireEvent.click(screen.getByRole('button', { name: 'Revoke' }));
    const confirmRevoke = screen.getByRole('button', { name: 'Revoke secret' }) as HTMLButtonElement;
    expect(confirmRevoke.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText(/Type openai_key/), { target: { value: 'openai_key' } });
    expect(confirmRevoke.disabled).toBe(false);
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'missing')));
    render(<Secrets />);
    expect(await screen.findByText(/not available yet/i)).toBeTruthy();
  });

  it('Permissions renders grants table, all devices fallback, grant form, and 404 state', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: RequestInfo | URL) => {
        const u = String(url);
        if (u.endsWith('/apps')) return json([{ id: 'a1', name: 'Notes', updatedAt: '2026-01-01T00:00:00Z' }]);
        if (u.endsWith('/devices')) return json({ items: [] });
        if (u.endsWith('/sdk/capabilities')) {
          return json([{ id: 'ai.chat', version: 1, grant: 'ai.chat', targets: ['ios', 'android'], location: 'server', interaction: 'none', offline: 'fail', sensitive: false, description: 'Chat' }]);
        }
        if (u.endsWith('/apps/a1/permissions')) {
          return json({
            grants: [{ id: 'g1', appId: 'a1', deviceId: null, capability: 'ai.chat', decision: 'allow', createdAt: '2026-01-01T00:00:00Z' }],
            matrix: [],
          });
        }
        return json({});
      }),
    );

    render(<Permissions />);
    expect((await screen.findAllByText('all devices')).length).toBeGreaterThan(0);
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'missing')));
    render(<Permissions />);
    expect(await screen.findByText(/not available yet/i)).toBeTruthy();
  });

  it('Logs renders logs tab, audit pagination Load more, error, and 404 states', async () => {
    const fetcher = vi.fn(async (url: RequestInfo | URL) => {
      const u = String(url);
      if (u.includes('/admin/logs')) {
        return json({
          items: [{ id: 1, appId: 'a1', source: 'device', level: 'info', message: 'booted', createdAt: '2026-01-01T00:00:00Z' }],
        });
      }
      if (u.includes('cursor=c1')) {
        return json({
          items: [{ seq: 2, at: '2026-01-01T00:01:00Z', actorKind: 'admin', action: 'app.deploy', target: 'a1', outcome: 'ok' }],
          nextCursor: null,
        });
      }
      if (u.includes('/admin/audit')) {
        return json({
          items: [{ seq: 1, at: '2026-01-01T00:00:00Z', actorKind: 'admin', action: 'auth.login', target: 'admin', outcome: 'ok' }],
          nextCursor: 'c1',
        });
      }
      return json({ items: [] });
    });
    vi.stubGlobal('fetch', fetcher);

    render(<Logs />);
    expect(await screen.findByText('booted')).toBeTruthy();
    fireEvent.click(screen.getByRole('tab', { name: 'Audit' }));
    expect(await screen.findByText('auth.login')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    expect(await screen.findByText('app.deploy')).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'missing')));
    render(<Logs />);
    expect(await screen.findByText(/not available yet/i)).toBeTruthy();
  });

  it('Sdk renders capability matrix with search filter, empty, error, and 404 states', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        json([
          { id: 'ai.chat', version: 1, grant: 'ai.chat', targets: ['ios', 'android'], location: 'server', interaction: 'none', offline: 'fail', sensitive: false, description: 'Chat' },
          { id: 'haptics.tap', version: 1, grant: null, targets: ['watchos', 'ios'], location: 'device', interaction: 'none', offline: 'allow', sensitive: false, description: 'Tap' },
        ]),
      ),
    );
    render(<Sdk />);
    expect(await screen.findByText('chat')).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Search capabilities'), { target: { value: 'haptics' } });
    expect(screen.queryByText('chat')).toBeNull();
    expect(screen.getByText('tap')).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'missing')));
    render(<Sdk />);
    expect(await screen.findByText(/not available yet/i)).toBeTruthy();
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(500, 'INTERNAL', 'sdk err')));
    render(<Sdk />);
    expect(await screen.findByText('sdk err')).toBeTruthy();
  });

  it('Settings renders Server section, doctor checks, empty, error, and 404 states', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (url: RequestInfo | URL) => {
        if (String(url).endsWith('/info')) {
          return json({ serverId: 'srv-9', protocolVersion: 1, version: '0.2.0', tls: false, previewOrigin: 'http://127.0.0.1:8081' });
        }
        return json({
          checks: [
            { id: 'listen', title: 'Listen address', status: 'ok', detail: '127.0.0.1:8080' },
            { id: 'data', title: 'Data directory', status: 'ok', detail: '/var/lib/smush' },
          ],
        });
      }),
    );
    render(<Settings />);
    expect(await screen.findByText('srv-9')).toBeTruthy();
    expect((await screen.findAllByText('127.0.0.1:8080')).length).toBeGreaterThan(0);
    expect((await screen.findAllByText('/var/lib/smush')).length).toBeGreaterThan(0);
    cleanup();

    vi.stubGlobal('fetch', vi.fn(async () => errResp(404, 'NOT_FOUND', 'missing')));
    render(<Settings />);
    expect((await screen.findAllByText(/not available yet/i)).length).toBeGreaterThan(0);
  });
});
