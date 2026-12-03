import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { api, ApiError, setCsrfToken } from '../src/api/client';
import { App } from '../src/App';
import { Devices } from '../src/pages/Devices';

const json = (data: unknown, status = 200) =>
  new Response(JSON.stringify(data), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  setCsrfToken('');
  location.hash = '';
});

describe('console', () => {
  it('parses API errors', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        json({ error: { code: 'DENIED', message: 'No', details: { x: 1 } }, requestId: 'req' }, 403),
      ),
    );
    try {
      await api.get('/x');
      throw Error('expected error');
    } catch (e) {
      expect(e).toBeInstanceOf(ApiError);
      expect(e).toMatchObject({
        status: 403,
        code: 'DENIED',
        message: 'No',
        requestId: 'req',
        details: { x: 1 },
      });
    }
  });

  it('logs in, saves CSRF and renders a routed page', async () => {
    let logged = false;
    const fetcher = vi.fn(async (url: RequestInfo | URL) => {
      const p = String(url);
      if (p.endsWith('/auth/login')) {
        logged = true;
        return json({ csrfToken: 'fake-csrf' });
      }
      if (p.endsWith('/auth/me')) {
        return logged ? json({ username: 'admin' }) : json({ error: { code: 'UNAUTHENTICATED' } }, 401);
      }
      if (p.endsWith('/auth/logout')) return json({});
      return json({ items: [], nextCursor: null });
    });
    vi.stubGlobal('fetch', fetcher);
    location.hash = '#/apps';
    render(<App />);
    fireEvent.change(await screen.findByLabelText('Username'), { target: { value: 'admin' } });
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'password' } });
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }));
    expect(await screen.findByText('No apps yet.')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Log out' }));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/v1/auth/logout',
        expect.objectContaining({
          headers: expect.objectContaining({ 'X-CSRF-Token': 'fake-csrf' }),
        }),
      ),
    );
  });

  it('approves and requires the device label for revoke', async () => {
    const fetcher = vi.fn(async (url: RequestInfo | URL) =>
      String(url).includes('enrollments')
        ? json({
            items: [
              {
                id: 'p1',
                label: 'Watch',
                platform: 'watch',
                fingerprint: 'abc',
                expiresAt: '2099-01-01T00:00:00Z',
                clientIp: '127.0.0.1',
              },
            ],
            nextCursor: null,
          })
        : json({
            items: [
              {
                id: 'd1',
                label: 'Phone',
                platform: 'ios',
                status: 'active',
                createdAt: '2026-01-01T00:00:00Z',
              },
            ],
            nextCursor: null,
          }),
    );
    vi.stubGlobal('fetch', fetcher);
    HTMLDialogElement.prototype.showModal = function () {
      this.setAttribute('open', '');
    };
    render(<Devices />);
    fireEvent.click(await screen.findByText('Approve'));
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/v1/admin/enrollments/p1/approve',
        expect.objectContaining({ method: 'POST' }),
      ),
    );
    fireEvent.click(await screen.findByText('Revoke'));
    const confirm = screen.getByRole('button', { name: 'Confirm' }) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    fireEvent.change(screen.getByLabelText(/Type Phone/), { target: { value: 'Phone' } });
    expect(confirm.disabled).toBe(false);
    fireEvent.click(confirm);
    await waitFor(() =>
      expect(fetcher).toHaveBeenCalledWith(
        '/api/v1/devices/d1/revoke',
        expect.objectContaining({ method: 'POST', body: '{"confirm":true}' }),
      ),
    );
  });

  it('never uses raw HTML rendering', () => {
    function scan(dir: string): string[] {
      return readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
        e.isDirectory() ? scan(join(dir, e.name)) : [join(dir, e.name)],
      );
    }
    for (const file of scan('src')) {
      expect(readFileSync(file, 'utf8')).not.toContain('dangerously' + 'SetInnerHTML');
    }
  });
});
